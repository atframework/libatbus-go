// Copyright 2026 atframework
//
// Receiver role: a node that counts the data-transform messages sent by the sender role and
// writes per-second samples plus final statistics as JSON, so a runner can collect QPS,
// throughput, CPU time and memory. recvMain lists the exit conditions.

package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
)

// recvOptions are the settings of the receiver role.
type recvOptions struct {
	nodeOptions
	listen      []string      // listen addresses, e.g. ipv4://127.0.0.1:15000
	busID       uint64        // bus id of the node
	payloadSize int           // expected message length, 0 disables the check
	perConn     bool          // count the messages of every connection (costs receiver CPU)
	quiet       bool          // no per-second progress line
	idleExit    time.Duration // exit once the stream has been idle this long
	maxRuntime  time.Duration // exit after this time whatever happened, 0 = never
	readyFile   string        // created once every address listens
	parentPID   int           // exit when this process is no longer the parent, 0 = nobody
	cpu         string        // CPUs to pin the process to, such as "0" or "0-3"; empty leaves it on every CPU
	cpuProfile  string        // write a CPU profile to this file
	memProfile  string        // write a heap profile to this file
	heapDir     string        // write a heap profile into this directory every heapEvery, see heapProfileSeries
	heapEvery   time.Duration // seconds between two of those heap profiles
	stayOpen    bool          // keep listening after the last connection closed; -idle-exit ends the run
	jsonPath    string        // report file, empty = stdout
	stop        *stopFlag     // nil: SIGINT and SIGTERM stop the role
}

// recvState holds the counters of a run. msgs and bytes are atomic because the sampler reads
// them; every other field belongs to the node loop goroutine, except idleSec (sampler).
type recvState struct {
	opts recvOptions

	msgs  atomic.Uint64
	bytes atomic.Uint64
	done  atomic.Bool

	errors     uint64 // duplicated or out-of-order messages, see onMessage
	seqGaps    uint64
	sizeErrors uint64
	lastSeq    uint64
	hasSeq     bool

	negotiated *negotiatedInfo
	// signal wakes the node loop once the I/O goroutines queued an event, see eventSignal.
	signal *eventSignal
	// live holds every connection from its creation to its close.
	live map[types.Connection]struct{}
	// connStats is the per-connection traffic, only filled when perConn is set; it outlives
	// the connections so that the report can list them after they closed.
	connStats       map[types.Connection]*connStat
	connectionsSeen int
	// Before the first message the sampler has no stream to time. The node loop
	// arms this deadline only when the last connection of an empty round closes.
	emptyRoundDeadline time.Time
	// tailAt is when the first connection closed after messages had arrived; see markTailSamples.
	tailAt  atomic.Int64
	idleSec float64
}

func (st *recvState) onMessage(_ types.Node, _ types.Endpoint, conn types.Connection, _ *types.Message, data []byte) error_code.ErrorType {
	st.msgs.Add(1)
	st.bytes.Add(uint64(len(data)))

	if st.negotiated == nil && conn != nil {
		// The negotiated algorithms are read once, from the connection of the first message.
		context := conn.GetConnectionContext()
		st.negotiated = &negotiatedInfo{
			Crypto:      cryptoAlgorithmName(context.GetCryptoSelectAlgorithm()),
			Compression: compressionAlgorithmName(context.GetCompressSelectAlgorithm()),
		}
	}

	// --per-conn tells whether the payload travels on one connection or is split across the
	// ctrl/data pair. Off by default: a map lookup per message costs the receiver being measured.
	if st.opts.perConn {
		if stat := st.connStats[conn]; stat != nil {
			stat.Msgs++
			stat.Bytes += uint64(len(data))
		}
	}

	if st.opts.payloadSize > 0 && len(data) != st.opts.payloadSize {
		st.sizeErrors++
	}

	// Light integrity check: the first 8 bytes carry a per-sender increasing sequence. With
	// several senders every connection has its own sequence, so the counters are only
	// meaningful for a single sender.
	if len(data) >= seqSize {
		seq := binary.LittleEndian.Uint64(data)
		if st.hasSeq {
			if seq <= st.lastSeq {
				st.errors++ // duplicated or out-of-order message
			} else if seq != st.lastSeq+1 {
				st.seqGaps++
			}
		}
		st.lastSeq = seq
		st.hasSeq = true
	}
	return error_code.EN_ATBUS_ERR_SUCCESS
}

func (st *recvState) onNewConnection(_ types.Node, conn types.Connection) error_code.ErrorType {
	st.emptyRoundDeadline = time.Time{}
	st.connectionsSeen++
	st.live[conn] = struct{}{}
	if st.opts.perConn {
		st.connStats[conn] = &connStat{}
	}
	return error_code.EN_ATBUS_ERR_SUCCESS
}

func (st *recvState) onCloseConnection(_ types.Node, _ types.Endpoint, conn types.Connection) error_code.ErrorType {
	delete(st.live, conn)
	received := st.msgs.Load() > 0
	if received {
		// From here on the receiver only drains what the senders left behind.
		st.tailAt.CompareAndSwap(0, time.Now().UnixNano())
	}
	// The ctrl/data pair means atbus opens and closes several connections; the run only ends
	// when every connection is gone, unless the receiver waits for more senders.
	if len(st.live) == 0 && st.connectionsSeen > 0 {
		if !st.opts.stayOpen {
			st.done.Store(true)
		} else if !received {
			st.emptyRoundDeadline = time.Now().Add(st.opts.idleExit)
		}
	}
	return error_code.EN_ATBUS_ERR_SUCCESS
}

func (st *recvState) onInvalidConnection(_ types.Node, conn types.Connection, errCode error_code.ErrorType) error_code.ErrorType {
	if st.opts.verbose {
		address := ""
		if conn != nil && conn.GetAddress() != nil {
			address = conn.GetAddress().GetAddress()
		}
		fmt.Fprintf(os.Stderr, "[conn] invalid connection %s: %s\n", address, errCode)
	}
	return error_code.EN_ATBUS_ERR_SUCCESS
}

// addRoleFlags binds the options shared by both roles to the flag set.
func addRoleFlags(fs *flag.FlagSet, quiet *bool, cpu *string, parentPID *int, cpuProfile, memProfile, jsonPath *string) {
	fs.BoolVar(quiet, "quiet", false, "do not print the per-second progress line")
	fs.StringVar(cpu, "cpu", "", "pin the process to these CPUs, such as 0 or 0-3 (Linux)")
	fs.IntVar(parentPID, "parent-pid", 0, "exit when this process is no longer the parent")
	fs.StringVar(cpuProfile, "cpuprofile", "", "write a CPU profile to this file")
	fs.StringVar(memProfile, "memprofile", "", "write a heap profile to this file")
	fs.StringVar(jsonPath, "json", "", "report file (default stdout)")
}

// addNodeFlags binds the algorithm and limit options of a node to the flag set.
func addNodeFlags(fs *flag.FlagSet, opts *nodeOptions) {
	fs.StringVar(&opts.crypto, "crypto", "none", "none or a cipher: aes-128-gcm, aes-192-gcm, aes-256-gcm, chacha20, chacha20-poly1305-ietf, ...")
	fs.StringVar(&opts.compression, "compression", "none", "none, lz4, zstd, snappy or zlib")
	fs.StringVar(&opts.level, "level", "balanced", "compression level for outgoing messages")
	fs.Uint64Var(&opts.sendBuffer, "send-buffer", 0, "send buffer limit in bytes, 0 keeps the default of 8MB")
	fs.IntVar(&opts.backlog, "backlog", 0, "limit for connections that have not finished their handshake, 0 keeps the default")
	fs.BoolVar(&opts.verbose, "verbose", false, "libatbus-go debug log to stderr")
}

// runRecvCommand is the "recv" subcommand; it returns the process exit code.
func runRecvCommand(args []string) int {
	var opts recvOptions
	listen := ""
	fs := flag.NewFlagSet("recv", flag.ContinueOnError)
	addNodeFlags(fs, &opts.nodeOptions)
	addRoleFlags(fs, &opts.quiet, &opts.cpu, &opts.parentPID, &opts.cpuProfile, &opts.memProfile, &opts.jsonPath)
	fs.Uint64Var(&opts.busID, "id", 200000001, "bus id of the receiver node")
	fs.IntVar(&opts.payloadSize, "payload-size", 0, "expected message size in bytes (integrity check only)")
	fs.BoolVar(&opts.perConn, "per-conn", false, "count the messages of every connection (costs receiver CPU)")
	fs.DurationVar(&opts.idleExit, "idle-exit", 10*time.Second, "exit once the stream has been idle this long")
	fs.DurationVar(&opts.maxRuntime, "max-runtime", 0, "exit after this duration whatever happened")
	fs.StringVar(&opts.readyFile, "ready-file", "", "create this file once every address listens")
	fs.StringVar(&opts.heapDir, "heap-profile-dir", "", "write the heap profile to this directory every -heap-profile-every seconds, as heap-<sec>.pprof")
	fs.DurationVar(&opts.heapEvery, "heap-profile-every", 10*time.Second, "time between two heap profiles of -heap-profile-dir")
	fs.BoolVar(&opts.stayOpen, "stay-open", false, "keep listening after the last connection closed and end the run on -idle-exit; for connect/send/disconnect rounds")
	fs.StringVar(&listen, "listen", "", "listen address, several are separated by commas")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: benchmark_node_stream recv -listen <addr>[,<addr>...] [-id <bus id>] [options]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	for _, addr := range strings.Split(listen, ",") {
		if addr = strings.TrimSpace(addr); addr != "" {
			opts.listen = append(opts.listen, addr)
		}
	}
	if len(opts.listen) == 0 {
		fmt.Fprintln(os.Stderr, "recv: -listen is required")
		return 2
	}
	stop := &stopFlag{}
	opts.stop = stop
	installSignalHandler(stop)

	report, err := recvMain(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recv: %v\n", err)
	}
	if report != nil {
		if writeErr := report.write(opts.jsonPath); writeErr != nil {
			fmt.Fprintf(os.Stderr, "recv: %v\n", writeErr)
			err = writeErr
		}
	}
	if err != nil {
		return 1
	}
	return 0
}

// recvMain runs the receiver until the run ends and returns its report.
//
// The run ends on the last disconnect unless stayOpen is set, on idle timeout,
// after maxRuntime, or when a signal, the parent or opts.stop asks for it.
func recvMain(opts recvOptions) (*benchReport, error) {
	stop := opts.stop
	if stop == nil {
		return nil, fmt.Errorf("recvOptions.stop must be set")
	}
	if err := pinToCPUsSpec(opts.cpu); err != nil {
		return nil, err
	}
	if _, err := raiseFileLimit(); err != nil {
		return nil, fmt.Errorf("raise the file descriptor limit: %w", err)
	}
	if err := startProfiles(opts.cpuProfile); err != nil {
		return nil, err
	}

	node, err := newBenchNode(opts.busID, opts.nodeOptions)
	if err != nil {
		return nil, err
	}
	defer node.Reset()

	st := &recvState{
		opts:      opts,
		live:      map[types.Connection]struct{}{},
		connStats: map[types.Connection]*connStat{},
		signal:    newEventSignal(node),
	}
	node.SetEventHandleOnForwardRequest(st.onMessage)
	node.SetEventHandleOnNewConnection(st.onNewConnection)
	node.SetEventHandleOnCloseConnection(st.onCloseConnection)
	node.SetEventHandleOnInvalidConnection(st.onInvalidConnection)

	for _, addr := range opts.listen {
		if errCode := node.Listen(addr); errCode != error_code.EN_ATBUS_ERR_SUCCESS {
			return nil, fmt.Errorf("listen %s: %s", addr, errCode)
		}
	}
	listened := make([]string, 0, len(opts.listen))
	for _, addr := range node.GetListenList() {
		listened = append(listened, addr.GetAddress())
	}
	address := strings.Join(listened, ",")

	if opts.readyFile != "" {
		if err := os.WriteFile(opts.readyFile, []byte(address), 0o644); err != nil {
			return nil, fmt.Errorf("create the ready file %s: %w", opts.readyFile, err)
		}
	}

	start := time.Now()
	watcher := newParentWatcher(opts.parentPID, stop)
	heapProfiles, err := newHeapProfileSeries(opts.heapDir, opts.heapEvery)
	if err != nil {
		return nil, err
	}
	sampler := startSampler(&st.msgs, &st.bytes, "recv", opts.quiet, func(current sample) {
		watcher.check()
		heapProfiles.write(current.Sec)
		// Safety exit: stop once the stream of messages has been idle for idleExit seconds, so
		// a lost sender cannot keep the receiver running forever.
		if st.msgs.Load() == 0 {
			return
		}
		if current.Msgs > 0 {
			st.idleSec = 0
			return
		}
		st.idleSec += current.Interval
		if st.idleSec >= opts.idleExit.Seconds() {
			st.done.Store(true)
		}
	})

	for !st.done.Load() && !stop.stopped() {
		if opts.maxRuntime > 0 && time.Since(start) > opts.maxRuntime {
			break
		}
		wait := eventWaitTimeout
		if !st.emptyRoundDeadline.IsZero() {
			wait = min(wait, time.Until(st.emptyRoundDeadline))
			if wait <= 0 {
				break
			}
		}
		// Sleep until the I/O goroutines queued something, then drain the queue.
		st.signal.wait(wait)
		for !st.done.Load() && !stop.stopped() && pump(node) > 0 {
		}
	}
	samples := sampler.stop()
	if ns := st.tailAt.Load(); ns != 0 {
		markTailSamples(samples, time.Unix(0, ns))
	}

	report := newReport("recv", address, opts.nodeOptions, opts.cpu)
	report.Listen = address
	report.BusID = opts.busID
	report.Config.PayloadSize = opts.payloadSize
	report.Negotiated = st.negotiated
	report.Totals = totalsInfo{
		Msgs:         st.msgs.Load(),
		PayloadBytes: st.bytes.Load(),
		Errors:       st.errors,
		SeqGaps:      st.seqGaps,
		SizeErrors:   st.sizeErrors,
		ElapsedSec:   time.Since(start).Seconds(),
	}
	times := readProcTimes()
	report.CPU = cpuInfo{
		UserSec:    times.User,
		SystemSec:  times.System,
		TotalSec:   times.total(),
		PercentAvg: percentOfCore(times.total(), report.Totals.ElapsedSec),
	}
	peak, currentRSS := readProcMemory()
	report.PeakRSSKB = int64(peak >> 10)
	report.RSSKB = int64(currentRSS >> 10)
	report.Runtime = readRuntimeInfo()
	report.Samples = samples
	if opts.perConn {
		report.PerConn = perConnectionStats(st.connStats)
	}
	if err := stopProfiles(opts.memProfile); err != nil {
		return report, err
	}
	return report, nil
}

// perConnectionStats lists the connections that carried messages, largest traffic first.
func perConnectionStats(live map[types.Connection]*connStat) []connStat {
	var stats []connStat
	for conn, stat := range live {
		if stat == nil || stat.Msgs == 0 {
			continue
		}
		address := ""
		if conn.GetAddress() != nil {
			address = conn.GetAddress().GetAddress()
		}
		stats = append(stats, connStat{Address: address, Msgs: stat.Msgs, Bytes: stat.Bytes})
	}
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].Bytes != stats[j].Bytes {
			return stats[i].Bytes > stats[j].Bytes
		}
		return stats[i].Address < stats[j].Address
	})
	return stats
}
