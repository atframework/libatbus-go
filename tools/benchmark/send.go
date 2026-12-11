// Copyright 2026 atframework
//
// Sender role: connects to a benchmark receiver node and floods data-transform messages of a
// fixed payload size until the duration elapses, then drains what is still in flight and
// writes per-second samples and final statistics as JSON.

package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	io_stream "github.com/atframework/libatbus-go/channel/io_stream"
	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
)

// sendOptions are the settings of the sender role.
type sendOptions struct {
	nodeOptions
	connectAddr string        // address of the receiver node
	listenAddr  string        // address this node listens on, empty = none
	busID       uint64        // bus id of this node
	targetID    uint64        // bus id of the receiver node
	payloadSize int           // message size in bytes
	duration    time.Duration // how long to flood
	gatePath    string        // wait for this file before flooding, empty = start at once
	quiet       bool
	maxRuntime  time.Duration // give up after this time whatever happened, 0 = never
	parentPID   int           // exit when this process is no longer the parent, 0 = nobody
	cpu         string        // CPUs to pin the process to, such as "0" or "0-3"; empty leaves it on every CPU
	cpuProfile  string
	memProfile  string
	heapDir     string // write a heap profile into this directory every heapEvery, see heapProfileSeries
	heapEvery   time.Duration
	jsonPath    string    // report file, empty = stdout
	stop        *stopFlag // nil: SIGINT and SIGTERM stop the role
}

const (
	errorBackoff   = time.Millisecond
	connectTimeout = 30 * time.Second
	gateTimeout    = 5 * time.Minute
	gatePoll       = 10 * time.Millisecond
	drainTimeout   = 2 * time.Second
	// settleTimeout keeps the loop running after the drain until the control traffic of the
	// run is answered, see settle.
	settleTimeout = 300 * time.Millisecond
	// queueWaitTimeout bounds the wait for the written notifications of a full queue; it is
	// only reached while the peer takes the data away slower than that.
	queueWaitTimeout = 50 * time.Millisecond
	// clockCheckEvery is the number of sends between two looks at the clock.
	clockCheckEvery = 64

	// frameOverheadBytes bounds the protobuf head and the frame header around a payload.
	frameOverheadBytes = 128
)

// sendState holds the counters of a run. msgs and bytes are atomic because the sampler reads
// them; every other field belongs to the goroutine that floods.
type sendState struct {
	msgs         atomic.Uint64
	bytes        atomic.Uint64
	done         atomic.Bool
	verbose      bool
	backpressure uint64 // BUFF_LIMIT retries
	errors       uint64
	seq          uint64
	peerLost     bool

	// signal wakes the flooding goroutine once the channel reported written frames, see flood.
	signal *eventSignal
}

func (st *sendState) onNewConnection(_ types.Node, conn types.Connection) error_code.ErrorType {
	st.signal.watch(conn)
	return error_code.EN_ATBUS_ERR_SUCCESS
}

func (st *sendState) onCloseConnection(_ types.Node, _ types.Endpoint, conn types.Connection) error_code.ErrorType {
	// A closed connection ends the stream: the benchmark never closes one on its own.
	if st.verbose {
		address := ""
		if conn.GetAddress() != nil {
			address = conn.GetAddress().GetAddress()
		}
		fmt.Fprintf(os.Stderr, "[conn] connection to %s closed\n", address)
	}
	st.done.Store(true)
	return error_code.EN_ATBUS_ERR_SUCCESS
}

// runSendCommand is the "send" subcommand; it returns the process exit code.
func runSendCommand(args []string) int {
	var opts sendOptions
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	addNodeFlags(fs, &opts.nodeOptions)
	addRoleFlags(fs, &opts.quiet, &opts.cpu, &opts.parentPID, &opts.cpuProfile, &opts.memProfile, &opts.jsonPath)
	fs.StringVar(&opts.heapDir, "heap-profile-dir", "", "write the heap profile to this directory every -heap-profile-every seconds, as heap-<sec>.pprof")
	fs.DurationVar(&opts.heapEvery, "heap-profile-every", 10*time.Second, "time between two heap profiles of -heap-profile-dir")
	fs.Uint64Var(&opts.busID, "id", 200000002, "bus id of this node")
	fs.Uint64Var(&opts.targetID, "target", 200000001, "bus id of the receiver node")
	fs.IntVar(&opts.payloadSize, "size", 1024, "payload size in bytes")
	fs.DurationVar(&opts.duration, "duration", 15*time.Second, "how long to flood")
	fs.StringVar(&opts.connectAddr, "connect", "", "address of the receiver node")
	fs.StringVar(&opts.listenAddr, "listen", "", "address this node listens on, so the peer's connect-back builds the ctrl/data pair")
	fs.StringVar(&opts.gatePath, "gate", "", "publish <gate>.ready.<id> once registered and flood when <gate> exists")
	fs.DurationVar(&opts.maxRuntime, "max-runtime", 0, "give up after this duration whatever happened")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: benchmark_node_stream send -connect <addr> [-id <bus id>] [-target <bus id>] [options]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if opts.connectAddr == "" {
		fmt.Fprintln(os.Stderr, "send: -connect is required")
		return 2
	}
	if opts.payloadSize < 0 || opts.duration <= 0 {
		fmt.Fprintln(os.Stderr, "send: -size must not be negative and -duration must be positive")
		return 2
	}
	stop := &stopFlag{}
	opts.stop = stop
	installSignalHandler(stop)

	report, err := sendMain(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "send: %v\n", err)
	}
	if report != nil {
		if writeErr := report.write(opts.jsonPath); writeErr != nil {
			fmt.Fprintf(os.Stderr, "send: %v\n", writeErr)
			err = writeErr
		}
	}
	if err != nil {
		return 1
	}
	return 0
}

// senderRun is the state of one sender while it floods.
type senderRun struct {
	opts    sendOptions
	node    types.Node
	peer    types.Endpoint
	target  types.BusIdType
	payload []byte
	st      *sendState
	stop    *stopFlag
	watcher *parentWatcher
}

// sendMain floods the peer for the configured duration and returns the report.
func sendMain(opts sendOptions) (*benchReport, error) {
	stop := opts.stop
	if stop == nil {
		return nil, fmt.Errorf("sendOptions.stop must be set")
	}
	if err := pinToCPUsSpec(opts.cpu); err != nil {
		return nil, err
	}
	if err := startProfiles(opts.cpuProfile); err != nil {
		return nil, err
	}
	payload := buildPayload(opts.payloadSize)

	node, err := newBenchNode(opts.busID, opts.nodeOptions)
	if err != nil {
		return nil, err
	}
	defer node.Reset()

	st := &sendState{verbose: opts.verbose, signal: newEventSignal()}
	node.SetEventHandleOnNewConnection(st.onNewConnection)
	node.SetEventHandleOnCloseConnection(st.onCloseConnection)

	// Listening makes this node advertise an address, so the peer's connect-back builds the
	// designed ctrl/data connection pair instead of a degenerate self loop.
	if opts.listenAddr != "" {
		if errCode := node.Listen(opts.listenAddr); errCode != error_code.EN_ATBUS_ERR_SUCCESS {
			return nil, fmt.Errorf("listen %s: %s", opts.listenAddr, errCode)
		}
	}
	if errCode := node.Connect(opts.connectAddr); errCode != error_code.EN_ATBUS_ERR_SUCCESS {
		return nil, fmt.Errorf("connect %s: %s", opts.connectAddr, errCode)
	}

	watcher := newParentWatcher(opts.parentPID, stop)
	target := types.BusIdType(opts.targetID)
	// The measurement window starts once the data channel exists, not when the process starts,
	// so the connect handshake does not eat into it.
	readyDeadline := time.Now().Add(connectTimeout)
	for !node.IsEndpointAvailable(target) {
		if st.done.Load() || stop.stopped() {
			return nil, fmt.Errorf("the peer closed the connection before it was registered")
		}
		if time.Now().After(readyDeadline) {
			return nil, fmt.Errorf("connect timeout, peer not registered in %s", connectTimeout)
		}
		// The handshake of the peer's connect-back is driven by the queued events.
		st.signal.wait(eventWaitTimeout)
		pump(node)
	}
	if err := waitForGate(opts.gatePath, opts.busID, stop, watcher); err != nil {
		return nil, err
	}
	peer := node.GetEndpoint(target)
	if peer == nil {
		return nil, fmt.Errorf("the endpoint of node %d is missing", opts.targetID)
	}

	start := time.Now()
	heapProfiles, err := newHeapProfileSeries(opts.heapDir, opts.heapEvery)
	if err != nil {
		return nil, err
	}
	sampler := startSampler(&st.msgs, &st.bytes, "sent", opts.quiet, func(current sample) {
		watcher.check()
		heapProfiles.write(current.Sec)
	})
	run := &senderRun{opts: opts, node: node, peer: peer, target: target, payload: payload, st: st, stop: stop, watcher: watcher}
	run.flood(start)
	run.drain()
	run.settle()
	samples := sampler.stop()

	report := newReport("send", opts.connectAddr, opts.nodeOptions, opts.cpu)
	report.Listen = opts.listenAddr
	report.BusID = opts.busID
	report.TargetID = opts.targetID
	report.Config.PayloadSize = len(payload)
	report.Config.DurationSec = opts.duration.Seconds()
	report.Config.SendBufferBytes = opts.effectiveSendBufferBytes()
	report.Totals = totalsInfo{
		Msgs:         st.msgs.Load(),
		PayloadBytes: st.bytes.Load(),
		Backpressure: st.backpressure,
		Errors:       st.errors,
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
	if compressedSize, ok := measureCompressionRatio(opts.compression, payload, node.GetConfigure().CompressionLevel); ok {
		original := len(payload) - seqSize
		report.Compression = &compressionInfo{
			PayloadSize:    original,
			CompressedSize: compressedSize,
			Ratio:          float64(compressedSize) / float64(original),
			Level:          opts.level,
		}
	}
	report.Runtime = readRuntimeInfo()
	report.Samples = samples
	if err := stopProfiles(opts.memProfile); err != nil {
		return report, err
	}
	if st.peerLost {
		return report, fmt.Errorf("the peer was lost after %d messages", st.msgs.Load())
	}
	return report, nil
}

// waitForGate publishes the ready file of this sender and blocks until the gate file exists.
// A runner creates the gate once every sender has registered, so all of them flood from the
// same instant however long launching and registering them took.
func waitForGate(gatePath string, busID uint64, stop *stopFlag, watcher *parentWatcher) error {
	if gatePath == "" {
		return nil
	}
	ready := gatePath + ".ready." + strconv.FormatUint(busID, 10)
	if err := os.WriteFile(ready, nil, 0o644); err != nil {
		return fmt.Errorf("create the ready file %s: %w", ready, err)
	}
	deadline := time.Now().Add(gateTimeout)
	for {
		if _, err := os.Stat(gatePath); err == nil {
			return nil
		}
		watcher.check()
		if stop.stopped() {
			return fmt.Errorf("stopped while waiting for the gate %s", gatePath)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the gate %s was not opened in %s", gatePath, gateTimeout)
		}
		time.Sleep(gatePoll)
	}
}

// flood sends messages until the duration elapses, the peer is lost or the role is stopped.
//
// A pass pushes until the queue of the channel is full (BUFF_LIMIT) or the emulated send
// buffer holds enough (see inflightCap). It then waits for the written notifications instead of
// sleeping for a fixed time: the write goroutine of libatbus-go reports every written frame
// through a callback that blocks once the event queue of the node is full, and only the node
// loop drains that queue. A sender that slept would stall its own writer for the whole sleep;
// waiting for the events lets the loop drain them as they come, like the blocking poll() of
// the C++ sender, and the sender costs no CPU while the peer is busy.
func (r *senderRun) flood(start time.Time) {
	st, node, peer := r.st, r.node, r.peer
	deadline := start.Add(r.opts.duration)
	hardDeadline := time.Time{}
	if r.opts.maxRuntime > 0 {
		hardDeadline = start.Add(r.opts.maxRuntime)
	}
	expired := func() bool {
		now := time.Now()
		return !now.Before(deadline) || (!hardDeadline.IsZero() && !now.Before(hardDeadline))
	}
	// inflightCap is the number of messages the emulated send buffer holds; 0 means the frame
	// limit of the channel applies first.
	inflightCap := inflightCap(r.opts.effectiveSendBufferBytes(), len(r.payload))

	for {
		// Every pass dispatches the written notifications, which settle the in-flight figure.
		pump(node)
		if st.done.Load() || expired() {
			return
		}
		pushed := 0
		failed := false
		// Looking at the clock for every message would cost a share of the send path.
		clockCountdown := clockCheckEvery
		for {
			if st.done.Load() || r.stop.stopped() {
				return
			}
			if pushed == clockCountdown {
				if expired() {
					return
				}
				clockCountdown += clockCheckEvery
			}
			if inflightCap > 0 && inflight(peer) >= uint64(inflightCap) {
				break // the emulated send buffer is full
			}
			binary.LittleEndian.PutUint64(r.payload, st.seq+1)
			res := node.SendData(r.target, benchmarkMessageType, r.payload)
			if res == error_code.EN_ATBUS_ERR_SUCCESS {
				st.seq++
				st.msgs.Add(1)
				st.bytes.Add(uint64(len(r.payload)))
				pushed++
				continue
			}
			// The sequence number is not consumed: the message is retried.
			if res == error_code.EN_ATBUS_ERR_BUFF_LIMIT {
				st.backpressure++
				break // the write queue of the channel is full
			}
			st.errors++
			failed = true
			if st.errors <= 10 {
				fmt.Fprintf(os.Stderr, "[bench] send_data failed: %s\n", res)
			}
			switch res {
			case error_code.EN_ATBUS_ERR_ATNODE_NO_CONNECTION, error_code.EN_ATBUS_ERR_NODE_TIMEOUT,
				error_code.EN_ATBUS_ERR_CLOSING, error_code.EN_ATBUS_ERR_NO_DATA:
				st.peerLost = true
				st.done.Store(true)
				return
			}
			break
		}
		if st.done.Load() || r.stop.stopped() {
			return
		}
		if failed {
			time.Sleep(errorBackoff)
			continue
		}
		// The queue is full: block until frames were written, then refill. A token that is
		// already pending belongs to an event the next pass dispatches, so none is dropped.
		r.st.signal.wait(queueWaitTimeout)
	}
}

// drain keeps dispatching until everything pushed to the peer was written, or for drainTimeout.
func (r *senderRun) drain() {
	deadline := time.Now().Add(drainTimeout)
	for !r.st.done.Load() && time.Now().Before(deadline) {
		pump(r.node)
		if inflight(r.peer) == 0 {
			return
		}
		r.st.signal.wait(queueWaitTimeout)
	}
}

// settle keeps the node loop running for a moment after the drain.
//
// The ping/pong traffic of the run may still be in flight then. A process that closes its
// socket while data from the peer is unread makes the kernel reset the connection, and the
// reset discards what is still queued on the peer: the tail of the stream. Answering whatever
// arrives keeps the receive queue empty, so the sockets close with a plain FIN.
func (r *senderRun) settle() {
	deadline := time.Now().Add(settleTimeout)
	for !r.st.done.Load() && time.Now().Before(deadline) {
		pump(r.node)
		r.st.signal.wait(20 * time.Millisecond)
	}
}

// inflight is the number of messages this node pushed to the peer that were not reported as
// written yet. Both sides of the difference are updated on the node loop, so the figure is
// consistent for the goroutine that floods.
func inflight(peer types.Endpoint) uint64 {
	pushed := peer.GetStatisticPushStartTimes()
	settled := peer.GetStatisticPushSuccessTimes() + peer.GetStatisticPushFailedTimes()
	if pushed <= settled {
		return 0
	}
	return pushed - settled
}

// inflightCap converts the byte limit of the emulated send buffer into a number of messages.
//
// libatbus-go bounds its write queue by frames (io_stream.DefaultWriteQueueSize) and does not
// apply NodeConfigure.SendBufferSize, so the channel alone lets a sender of 300 KB payloads hold
// more than 300 MB in user space before it reports BUFF_LIMIT. The sender stops pushing at this
// cap instead, which reproduces the byte limit of the C++ io_stream channel.
// The result is 0 when the frame limit of the channel comes first.
func inflightCap(sendBufferBytes uint64, payloadSize int) int {
	frameBytes := uint64(payloadSize) + frameOverheadBytes
	capacity := (sendBufferBytes + frameBytes - 1) / frameBytes
	if capacity == 0 || capacity >= io_stream.DefaultWriteQueueSize {
		return 0
	}
	return int(capacity)
}
