// Copyright 2026 atframework
//
// The multi-node runner: one receiver (hub) and N-1 senders per run, N in {2, 10, 100, 1000},
// for every combination of the crypto x compression matrix and every payload size. The
// senders register first and wait at a gate file, then all of them flood from the same instant.

package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	channel_utility "github.com/atframework/libatbus-go/channel/utility"
)

// multiRunner runs the multi-node matrix.
type multiRunner struct {
	runnerOptions
	addressPrefix     string // "ipv4://127.0.0.1": the hub listens on portBase, sender i on portBase+i
	portBase          int
	nodes             []int
	warmupSec         float64
	largeFanoutNodes  int    // node counts above this use largeFanoutBuffer
	largeFanoutBuffer uint64 // send buffer limit per sender for large node counts
	recvBusID         uint64
	heapEvery         time.Duration // heap profiles every this long, 0 = none
	pin               bool          // keep the receiver and the senders on separate CPUs
	recvCPUs          string        // CPUs of the receiver with -pin
	sendCPUs          string        // CPUs the senders are spread over with -pin
	recvCPUList       []int         // recvCPUs parsed
	sendCPUList       []int         // sendCPUs parsed
	children          childRegistry
}

// multiFacts is what the runner knows about one run, next to the reports of the processes.
type multiFacts struct {
	Kind               string  `json:"kind"`
	Name               string  `json:"name"`
	Nodes              int     `json:"nodes"`
	Status             string  `json:"status"`
	Note               string  `json:"note,omitempty"`
	Pinned             bool    `json:"pinned"`              // receiver and senders kept on separate CPUs
	RecvCPUs           string  `json:"recv_cpus,omitempty"` // the CPUs of the receiver with pinning
	SendCPUs           string  `json:"send_cpus,omitempty"` // the CPUs the senders share with pinning
	Senders            int     `json:"senders"`
	SendersReported    int     `json:"senders_reported"`
	IdleSenders        int     `json:"idle_senders"` // reported, but sent nothing
	SenderExitBad      int     `json:"senders_failed"`
	RecvExitCode       int     `json:"recv_exit_code"`
	SentMsgs           uint64  `json:"sent_msgs"`
	RecvMsgs           uint64  `json:"recv_msgs"`
	SentOverRecv       float64 `json:"sent_over_received"`
	SenderBackpressure uint64  `json:"sender_backpressure"`
	SenderPeakRSSMinKB int64   `json:"sender_peak_rss_min_kb"`
	SenderPeakRSSMaxKB int64   `json:"sender_peak_rss_max_kb"`
	RecvPeakRSSKB      int64   `json:"recv_peak_rss_kb"`
	SendBufferBytes    uint64  `json:"sender_send_buffer_bytes"`
	Backlog            int32   `json:"recv_backlog"`
	RegisterWaitSec    float64 `json:"register_wait_sec"`
	MinMemAvailableMB  int64   `json:"min_mem_available_mb"`
	LowMemory          bool    `json:"low_memory"`
	WallSec            float64 `json:"wall_sec"`
	QPS                float64 `json:"qps"`
	ThroughputBps      float64 `json:"throughput_bps"`
	PlateauSec         float64 `json:"plateau_sec"`
	RecvStallSec       float64 `json:"receiver_stall_sec"` // rated time below 20% of the peak after the plateau began
	RecvCPUPercent     float64 `json:"receiver_cpu_percent"`
	RecvGCCyclesPerSec float64 `json:"receiver_gc_per_sec"`
	RecvMaxIntervalSec float64 `json:"receiver_max_sample_interval_sec"`
	RecvWholeRunAvgQPS float64 `json:"receiver_whole_run_avg_qps"`
	StartedAt          string  `json:"started_at"`
}

// runMultiCommand is the "multinode" subcommand; it returns the process exit code.
func runMultiCommand(args []string) int {
	var r multiRunner
	sizesSpec := "200,256,1024,8192,32768,307200"
	nodesSpec := "2,10,100,1000"
	combosSpec := "all"
	envSpec := ""
	explicitExe := ""
	minAvailMB := int64(512)
	rerate := false

	fs := flag.NewFlagSet("multinode", flag.ContinueOnError)
	fs.StringVar(&r.outDir, "out", "", "result directory, one sub-directory per run (required)")
	fs.StringVar(&r.addressPrefix, "address", "ipv4://127.0.0.1", "address prefix: the hub listens on -port-base, sender i on -port-base+i")
	fs.IntVar(&r.portBase, "port-base", 15000, "port of the hub; keep it below the ephemeral port range")
	fs.StringVar(&nodesSpec, "nodes", nodesSpec, "comma separated node counts, each run has one receiver and N-1 senders")
	fs.StringVar(&sizesSpec, "sizes", sizesSpec, "comma separated payload sizes in bytes")
	fs.StringVar(&combosSpec, "combos", combosSpec, `all, or a comma separated list of "crypto|compression" keys`)
	fs.DurationVar(&r.duration, "duration", 10*time.Second, "flood duration of one run")
	fs.Float64Var(&r.warmupSec, "warmup", steadyWarmupSec, "receiver samples that end within this time are not rated")
	fs.Uint64Var(&r.sendBuffer, "send-buffer", 0, "send buffer limit per sender in bytes, 0 keeps the default of 8MB")
	fs.Uint64Var(&r.largeFanoutBuffer, "large-fanout-buffer", 1024*1024, "the same for node counts above -large-fanout-nodes")
	fs.IntVar(&r.largeFanoutNodes, "large-fanout-nodes", 256, "node-count threshold between the two send buffer limits")
	fs.Uint64Var(&r.recvBusID, "recv-id", 200000001, "bus id of the receiver node")
	fs.BoolVar(&r.pin, "pin", false, "pin the receiver to -recv-cpus and spread the senders over -send-cpus (Linux), so that CPU-hungry senders cannot starve the receiver")
	fs.StringVar(&r.recvCPUs, "recv-cpus", "0-3", "CPUs of the receiver with -pin; its GOMAXPROCS is set to their number")
	fs.StringVar(&r.sendCPUs, "send-cpus", "4-11", "CPUs the senders take turns on with -pin; every sender runs with GOMAXPROCS=1")
	fs.StringVar(&envSpec, "env", "", `extra environment of every process, e.g. "GOGC=800,GOMEMLIMIT=1GiB"`)
	fs.StringVar(&explicitExe, "exe", "", "the benchmark binary to start, this one by default")
	fs.Int64Var(&minAvailMB, "min-avail-mb", minAvailMB, "a run is stopped and counted as failed when less memory than this stays available")
	fs.BoolVar(&r.force, "force", false, "run combinations again whose results are complete")
	fs.BoolVar(&r.dryRun, "dry-run", false, "list the runs without starting anything")
	fs.DurationVar(&r.heapEvery, "heap-profile-every", 0, "write heap profiles of the receiver and of the first senders into <run>/heap*/ every this long, to tell a leak from a large heap; 0 = none")
	fs.BoolVar(&rerate, "rerate", false, "do not run: rate the runs already in -out again with the current rules and rewrite their facts.json")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: benchmark_node_stream multinode -out <dir> [options]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if r.outDir == "" {
		fmt.Fprintln(os.Stderr, "multinode: -out is required")
		return 2
	}
	if rerate {
		if err := r.rerate(); err != nil {
			fmt.Fprintf(os.Stderr, "multinode: %v\n", err)
			return 1
		}
		return 0
	}
	var err error
	if r.nodes, err = parseIntList(nodesSpec); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: -nodes: %v\n", err)
		return 2
	}
	for _, n := range r.nodes {
		if n < 2 {
			fmt.Fprintln(os.Stderr, "multinode: every node count needs at least 2 nodes")
			return 2
		}
	}
	var sizes []int
	if sizes, err = parseIntList(sizesSpec); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: -sizes: %v\n", err)
		return 2
	}
	combos, err := selectCombos(combosSpec, multinodeCombos())
	if err != nil {
		fmt.Fprintf(os.Stderr, "multinode: -combos: %v\n", err)
		return 2
	}
	if r.env, err = parseEnvSpec(envSpec); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: -env: %v\n", err)
		return 2
	}
	r.minAvailMB = minAvailMB
	if r.exe, err = resolveExe(explicitExe); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: %v\n", err)
		return 2
	}
	if limit, err := raiseFileLimit(); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: %v\n", err)
		return 2
	} else if needed := uint64(maxInt(r.nodes))*2 + 64; limit < needed {
		fmt.Fprintf(os.Stderr, "multinode: need %d file descriptors for %d nodes, the limit is %d\n", needed, maxInt(r.nodes), limit)
		return 2
	}
	if err := checkPortRange(r.portBase, maxInt(r.nodes)); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: %v\n", err)
		return 2
	}
	// With -pin the receiver owns its CPUs and the senders share theirs; without it a few
	// hundred CPU-hungry senders starve the receiver and the result is the scheduler's.
	if r.pin {
		if r.recvCPUList, err = parseCPUList(r.recvCPUs); err != nil {
			fmt.Fprintf(os.Stderr, "multinode: -recv-cpus: %v\n", err)
			return 2
		}
		if r.sendCPUList, err = parseCPUList(r.sendCPUs); err != nil {
			fmt.Fprintf(os.Stderr, "multinode: -send-cpus: %v\n", err)
			return 2
		}
		for _, cpu := range r.recvCPUList {
			if slices.Contains(r.sendCPUList, cpu) {
				fmt.Fprintf(os.Stderr, "multinode: -recv-cpus and -send-cpus both contain CPU %d\n", cpu)
				return 2
			}
		}
		if len(r.recvCPUList) == 0 || len(r.sendCPUList) == 0 {
			fmt.Fprintln(os.Stderr, "multinode: -pin needs both -recv-cpus and -send-cpus")
			return 2
		}
	}
	r.log = log.New(os.Stdout, "", log.LstdFlags)

	plan := multiPlan(r.nodes, sizes, combos)
	total := len(plan)
	if r.dryRun {
		for run, item := range plan {
			r.printf("[dry-run %d/%d] %s", run+1, total, item.name())
		}
		return 0
	}
	installRunnerSignalHandler(&r.children)
	if err := os.MkdirAll(r.outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "multinode: %v\n", err)
		return 1
	}

	run, failed, skipped := 0, 0, 0
	for _, item := range plan {
		run++
		name := item.name()
		dir := runDirPath(r.outDir, name)
		if !r.force && runSucceeded(dir) {
			skipped++
			r.printf("[%d/%d] SKIP %s (complete)", run, total, name)
			continue
		}
		if !waitForMemory(r.minAvailMB, 30*time.Second) {
			failed++
			r.printf("[%d/%d] FAIL %s: less than %dMB of memory available", run, total, name, r.minAvailMB)
			continue
		}
		facts, err := r.runOne(item)
		if err != nil {
			facts.Status = "FAIL"
			facts.Note = joinNotes(facts.Note, err.Error())
		}
		if writeErr := writeJSONFile(filepath.Join(dir, "facts.json"), facts); writeErr != nil {
			r.printf("[%d/%d] FAIL %s: %v", run, total, name, writeErr)
			failed++
			continue
		}
		r.printf("[%d/%d] %s %s qps=%.0f throughput=%.1fMB/s plateau_secs=%.1f recv=%d sent=%d senders=%d/%d idle_senders=%d "+
			"backpressure=%d send_rss_kb=%d-%d send_buffer=%d gate_wait_sec=%.1f recv_cpu=%.0f%% min_avail_mb=%d wall=%.1fs%s",
			run, total, facts.Status, name, facts.QPS, facts.ThroughputBps/(1024*1024), facts.PlateauSec, facts.RecvMsgs,
			facts.SentMsgs, facts.SendersReported, facts.Senders, facts.IdleSenders, facts.SenderBackpressure,
			facts.SenderPeakRSSMinKB, facts.SenderPeakRSSMaxKB, facts.SendBufferBytes, facts.RegisterWaitSec,
			facts.RecvCPUPercent, facts.MinMemAvailableMB, facts.WallSec, noteSuffix(facts.Note))
		if facts.Status != "OK" {
			failed++
		}
	}
	r.printf("=== multinode matrix done: %d runs, %d failed, %d skipped, results in %s ===", run, failed, skipped, r.outDir)
	if failed > 0 {
		return 1
	}
	return 0
}

// heapProfileSenders is how many senders of a multi-node run write heap profiles next to the
// receiver: a thousand of them would be a thousand equal profiles.
const heapProfileSenders = 3

// multiPlanItem is one run of the matrix: a node count, a combination and a payload size.
type multiPlanItem struct {
	nodes int
	combo combo
	size  int
}

func (item multiPlanItem) name() string {
	return "n" + strconv.Itoa(item.nodes) + "__" + item.combo.dirName(item.size)
}

// multiPlan orders the runs by node count, then payload size, then combination.
func multiPlan(nodes, sizes []int, combos []combo) []multiPlanItem {
	var plan []multiPlanItem
	for _, n := range nodes {
		for _, size := range sizes {
			for _, c := range combos {
				plan = append(plan, multiPlanItem{nodes: n, combo: c, size: size})
			}
		}
	}
	return plan
}

// checkPortRange refuses a port base whose senders would listen inside the ephemeral port range:
// outbound connections could land on a port that a sender is about to bind.
func checkPortRange(portBase, maxNodes int) error {
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return nil
	}
	var low, high int
	if _, err := fmt.Sscanf(string(data), "%d %d", &low, &high); err != nil {
		return nil
	}
	if last := portBase + maxNodes - 1; last >= low && portBase <= high {
		return fmt.Errorf("ports %d..%d overlap the ephemeral port range %d-%d; pick a -port-base below %d",
			portBase, last, low, high, low)
	}
	return nil
}

func maxInt(values []int) int {
	result := values[0]
	for _, v := range values[1:] {
		result = max(result, v)
	}
	return result
}

// sendBufferFor is the send buffer limit of one sender for the given node count. A sender that
// outruns the receiver fills its buffer; with a thousand of them the 8 MB default costs about
// 8 GB of process memory for 300 KB messages.
func (r *multiRunner) sendBufferFor(nodes int) uint64 {
	if nodes > r.largeFanoutNodes {
		return r.largeFanoutBuffer
	}
	return r.runnerOptions.sendBuffer
}

// runOne starts the hub and the senders of one run, opens the gate once every sender has
// registered, waits for all of them and rates the run.
func (r *multiRunner) runOne(item multiPlanItem) (multiFacts, error) {
	senders := item.nodes - 1
	dir := runDirPath(r.outDir, item.name())
	facts := multiFacts{
		Kind:      "multinode",
		Name:      item.name(),
		Nodes:     item.nodes,
		Status:    "FAIL",
		Senders:   senders,
		StartedAt: time.Now().Format(time.RFC3339),
	}
	if err := removeStale(dir); err != nil {
		return facts, err
	}
	facts.MinMemAvailableMB = memAvailableMB()
	wallStart := time.Now()
	hubAddr := r.senderAddress(0)
	gate := filepath.Join(dir, "go")
	recvJSON := filepath.Join(dir, "recv.json")
	readyFile := filepath.Join(dir, "recv.ready")
	// libatbus-go counts a connection against the backlog until its handshake is done, and
	// every sender opens two of them (ctrl and data).
	backlog := int32(2*senders + 512)
	facts.Backlog = backlog
	facts.SendBufferBytes = r.sendBufferFor(item.nodes)

	recvLog, err := appendLog(filepath.Join(dir, "recv.log"))
	if err != nil {
		return facts, err
	}
	recvArgs := []string{
		"recv", "-listen", hubAddr, "-id", strconv.FormatUint(r.recvBusID, 10),
		"-crypto", item.combo.Crypto, "-compression", item.combo.Compression,
		"-payload-size", strconv.Itoa(item.size), "-backlog", strconv.Itoa(int(backlog)),
		"-json", recvJSON, "-ready-file", readyFile, "-quiet",
		"-parent-pid", strconv.Itoa(os.Getpid()), "-max-runtime", (r.duration + 15*time.Minute).String(),
	}
	if r.heapEvery > 0 {
		recvArgs = append(recvArgs, "-heap-profile-dir", filepath.Join(dir, "heap"), "-heap-profile-every", r.heapEvery.String())
	}
	// With -pin the receiver owns its CPUs; its GOMAXPROCS follows their number.
	var recvEnv []string
	if r.pin {
		facts.Pinned, facts.RecvCPUs, facts.SendCPUs = true, formatCPUList(r.recvCPUList), formatCPUList(r.sendCPUList)
		recvArgs = append(recvArgs, "-cpu", facts.RecvCPUs)
		recvEnv = []string{"GOMAXPROCS=" + strconv.Itoa(len(r.recvCPUList))}
	}
	recv, err := startChild(r.exe, "recv", recvArgs, r.childEnv(recvEnv...), recvLog)
	if err != nil {
		recvLog.Close()
		return facts, err
	}
	r.children.add(recv)
	defer r.children.remove(recv)
	defer recv.closeLog()
	if err := waitFileReady(readyFile, recv, 30*time.Second); err != nil {
		recv.stop(5 * time.Second)
		return facts, fmt.Errorf("the receiver is not listening: %w", err)
	}

	// All senders share one log: with -quiet they only write when something goes wrong.
	sendersLog, err := appendLog(filepath.Join(dir, "senders.log"))
	if err != nil {
		recv.stop(5 * time.Second)
		return facts, err
	}
	defer sendersLog.Close()
	running := make([]*child, 0, senders)
	var startErr error
	for sid := 1; sid <= senders; sid++ {
		args := []string{
			"send", "-connect", hubAddr, "-id", strconv.FormatUint(r.recvBusID+uint64(sid), 10),
			"-target", strconv.FormatUint(r.recvBusID, 10), "-size", strconv.Itoa(item.size),
			"-duration", r.duration.String(), "-crypto", item.combo.Crypto, "-compression", item.combo.Compression,
			"-send-buffer", strconv.FormatUint(facts.SendBufferBytes, 10),
			"-listen", r.senderAddress(sid), "-gate", gate,
			"-json", filepath.Join(dir, "send_"+strconv.Itoa(sid)+".json"), "-quiet",
			"-parent-pid", strconv.Itoa(os.Getpid()), "-max-runtime", (r.duration + 10*time.Minute).String(),
		}
		// With -pin every sender takes turns on the sender CPUs and runs on one of them.
		var senderEnv []string
		if r.pin {
			args = append(args, "-cpu", strconv.Itoa(r.sendCPUList[(sid-1)%len(r.sendCPUList)]))
			senderEnv = []string{"GOMAXPROCS=1"}
		}
		if r.heapEvery > 0 && sid <= heapProfileSenders {
			args = append(args, "-heap-profile-dir", filepath.Join(dir, "heap_send_"+strconv.Itoa(sid)), "-heap-profile-every", r.heapEvery.String())
		}
		sender, err := startChild(r.exe, "send_"+strconv.Itoa(sid), args, r.childEnv(senderEnv...), sendersLog)
		if err != nil {
			startErr = fmt.Errorf("start sender %d: %w", sid, err)
			break
		}
		running = append(running, sender)
	}
	r.children.add(running...)
	defer r.children.removeList(running)
	if startErr != nil {
		for _, sender := range running {
			sender.signal(syscall.SIGKILL)
		}
		recv.stop(5 * time.Second)
		return facts, startErr
	}

	// Open the gate once every sender is registered (or one of them has already died).
	// Senders publish their ready file after their handshake, not at process start.
	minAvail := memAvailableMB()
	gateStart := time.Now()
	gateDeadline := gateStart.Add(time.Duration(senders/30)*time.Second + time.Minute)
	for {
		if ready := countFiles(gate + ".ready.*"); ready >= senders || !allAlive(running) || !recv.alive() {
			break
		}
		if !time.Now().Before(gateDeadline) {
			facts.Note = joinNotes(facts.Note, "not every sender registered before the gate deadline")
			break
		}
		minAvail = min(minAvail, memAvailableMB())
		time.Sleep(200 * time.Millisecond)
	}
	facts.RegisterWaitSec = time.Since(gateStart).Seconds()
	removeGlob(gate + ".ready.*")
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		for _, sender := range running {
			sender.signal(syscall.SIGKILL)
		}
		recv.stop(5 * time.Second)
		return facts, fmt.Errorf("open the gate: %w", err)
	}

	// Wait for the senders while tracking the memory floor; never hang on a stuck one, and
	// stop the senders before the machine runs out of memory (the run is a FAIL then).
	deadline := time.Now().Add(4*r.duration + 2*time.Minute)
	for allAlive(running) {
		minAvail = min(minAvail, memAvailableMB())
		if minAvail < r.minAvailMB {
			r.printf("    %s: only %dMB of memory available, stopping its senders", item.name(), minAvail)
			facts.LowMemory = true
			for _, sender := range running {
				sender.signal(syscall.SIGKILL)
			}
			break
		}
		if !time.Now().Before(deadline) {
			r.printf("    %s: the senders did not exit in time, killing them", item.name())
			facts.Note = joinNotes(facts.Note, "the senders did not exit in time")
			for _, sender := range running {
				sender.signal(syscall.SIGKILL)
			}
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	for _, sender := range running {
		if _, err := sender.wait(time.Minute); err != nil {
			facts.SenderExitBad++
		}
	}

	exited, recvErr := recv.wait(2 * time.Minute)
	if !exited {
		recv.stop(10 * time.Second)
		facts.Note = joinNotes(facts.Note, "the receiver did not exit in time")
	}
	facts.RecvExitCode = exitCodeOf(recvErr)
	facts.WallSec = time.Since(wallStart).Seconds()
	facts.MinMemAvailableMB = min(minAvail, memAvailableMB())
	_ = os.Remove(gate)

	if facts.LowMemory {
		return facts, fmt.Errorf("the senders brought the available memory below %dMB", r.minAvailMB)
	}
	return r.rate(dir, facts, senders, recvErr)
}

// senderAddress is the listen address of sender sid; sid 0 is the hub.
func (r *multiRunner) senderAddress(sid int) string {
	parsed, ok := channel_utility.MakeAddress(r.addressPrefix + ":0")
	if !ok || parsed == nil {
		return fmt.Sprintf("ipv4://%s:%d", r.addressPrefix, r.portBase+sid)
	}
	return channel_utility.MakeAddressFromComponents(parsed.Scheme, parsed.Host, r.portBase+sid).GetAddress()
}

// rate reads the reports and decides whether the run counts.
//
// A run only counts when the receiver reported, every sender reported and sent something, the
// rated plateau lasts at least minPlateauSec, the receiver did not stall and both processes
// exited normally.
func (r *multiRunner) rate(dir string, facts multiFacts, senders int, recvErr error) (multiFacts, error) {
	reasons, err := r.rateRecv(dir, &facts)
	if err != nil {
		return facts, err
	}

	for sid := 1; sid <= senders; sid++ {
		var send benchReport
		if err := readJSONFile(filepath.Join(dir, "send_"+strconv.Itoa(sid)+".json"), &send); err != nil {
			continue
		}
		facts.SendersReported++
		facts.SentMsgs += send.Totals.Msgs
		facts.SenderBackpressure += send.Totals.Backpressure
		if send.Totals.Msgs == 0 {
			facts.IdleSenders++
		}
		if facts.SendersReported == 1 || send.PeakRSSKB < facts.SenderPeakRSSMinKB {
			facts.SenderPeakRSSMinKB = send.PeakRSSKB
		}
		facts.SenderPeakRSSMaxKB = max(facts.SenderPeakRSSMaxKB, send.PeakRSSKB)
	}
	if facts.RecvMsgs > 0 {
		facts.SentOverRecv = float64(facts.SentMsgs) / float64(facts.RecvMsgs)
	}

	if facts.SendersReported != senders {
		reasons = append(reasons, fmt.Sprintf("%d of %d senders reported", facts.SendersReported, senders))
	}
	if facts.IdleSenders > 0 {
		reasons = append(reasons, fmt.Sprintf("%d senders sent nothing", facts.IdleSenders))
	}
	if facts.SenderExitBad > 0 {
		reasons = append(reasons, fmt.Sprintf("%d senders exited with an error", facts.SenderExitBad))
	}
	return settleRun(facts, reasons, recvErr), nil
}

// rateRecv rates the receiver samples of a run into facts and returns the reasons against the
// receiver: its exit code, the plateau and a stall.
func (r *multiRunner) rateRecv(dir string, facts *multiFacts) ([]string, error) {
	var recv benchReport
	if err := readJSONFile(filepath.Join(dir, "recv.json"), &recv); err != nil {
		return nil, fmt.Errorf("the receiver wrote no report: %w", err)
	}
	facts.RecvMsgs = recv.Totals.Msgs
	facts.RecvPeakRSSKB = recv.PeakRSSKB
	facts.RecvWholeRunAvgQPS = 0
	if recv.Totals.ElapsedSec > 0 {
		facts.RecvWholeRunAvgQPS = float64(recv.Totals.Msgs) / recv.Totals.ElapsedSec
	}
	facts.QPS, facts.ThroughputBps, facts.PlateauSec = 0, 0, 0
	facts.RecvCPUPercent, facts.RecvGCCyclesPerSec, facts.RecvMaxIntervalSec, facts.RecvStallSec = 0, 0, 0, 0
	if state := plateau(recv.Samples, r.warmupSec); state != nil {
		facts.QPS = state.QPS
		facts.ThroughputBps = state.BytesPerSec
		facts.PlateauSec = state.Seconds
		facts.RecvCPUPercent = state.CPUPercent
		facts.RecvGCCyclesPerSec = state.GCCyclesPerSec
		facts.RecvMaxIntervalSec = state.MaxIntervalSec
		facts.RecvStallSec = state.StallSeconds
	}

	var reasons []string
	if facts.RecvExitCode != 0 {
		reasons = append(reasons, fmt.Sprintf("the receiver exited with %d", facts.RecvExitCode))
	}
	if facts.PlateauSec < minPlateauSec-plateauSlack {
		reasons = append(reasons, fmt.Sprintf("the plateau lasts %.1fs", facts.PlateauSec))
	}
	if facts.RecvStallSec > 0 {
		reasons = append(reasons, fmt.Sprintf("the receiver stalled for %.1fs", facts.RecvStallSec))
	}
	return reasons, nil
}

// settleRun records the reasons against a run: a run with one does not count, and so does a
// run whose receiver did not end cleanly.
func settleRun(facts multiFacts, reasons []string, recvErr error) multiFacts {
	facts.Status = "FAIL"
	if len(reasons) > 0 {
		facts.Note = joinNotes(facts.Note, strings.Join(reasons, "; "))
		return facts
	}
	if recvErr != nil {
		facts.Note = joinNotes(facts.Note, recvErr.Error())
		return facts
	}
	facts.Status = "OK"
	return facts
}

// ruleNotePrefixes are the reasons rateRecv adds; rerate replaces them in a former note and
// keeps every other note of the run.
var ruleNotePrefixes = []string{"the receiver exited with", "the plateau lasts", "the receiver stalled for"}

// rerate rates the runs already in the output directory again with the current rules and
// rewrites their facts.json. Only the receiver report is needed; what the senders reported is
// what the run recorded.
func (r *multiRunner) rerate() error {
	files, err := filepath.Glob(filepath.Join(r.outDir, "*", "facts.json"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no runs with a facts.json under %s", r.outDir)
	}
	r.log = log.New(os.Stdout, "", log.LstdFlags)
	counted, kept := 0, 0
	for _, file := range files {
		var facts multiFacts
		if err := readJSONFile(file, &facts); err != nil {
			return err
		}
		before, beforeNote := facts.Status, facts.Note
		reasons := keepRunNotes(facts.Note)
		facts.Note = ""
		rated, err := r.rateRecv(filepath.Dir(file), &facts)
		if err != nil {
			// No receiver report to rate: the run keeps its former verdict.
			facts.Status, facts.Note = before, beforeNote
			kept++
		} else {
			facts = settleRun(facts, append(reasons, rated...), nil)
		}
		if err := writeJSONFile(file, facts); err != nil {
			return err
		}
		if facts.Status == "OK" {
			counted++
		}
		change := ""
		if facts.Status != before {
			change = " (" + before + " -> " + facts.Status + ")"
		}
		r.printf("%s %s qps=%.0f plateau_secs=%.1f%s%s", facts.Status, facts.Name, facts.QPS, facts.PlateauSec, change, noteSuffix(facts.Note))
	}
	r.printf("=== rated %d of %d runs again with the current rules, %d kept their former verdict ===", counted, len(files), kept)
	return nil
}

// keepRunNotes drops the reasons of the rating rules from a note.
func keepRunNotes(note string) []string {
	var kept []string
	for _, part := range strings.Split(note, "; ") {
		if part == "" || slices.ContainsFunc(ruleNotePrefixes, func(prefix string) bool { return strings.HasPrefix(part, prefix) }) {
			continue
		}
		kept = append(kept, part)
	}
	return kept
}

// allAlive tells whether every process of the list is still running.
func allAlive(children []*child) bool {
	for _, c := range children {
		if !c.alive() {
			return false
		}
	}
	return true
}

// countFiles counts the files that match a glob pattern.
func countFiles(pattern string) int {
	matches, _ := filepath.Glob(pattern)
	return len(matches)
}

// removeGlob deletes the files that match a glob pattern.
func removeGlob(pattern string) {
	matches, _ := filepath.Glob(pattern)
	for _, path := range matches {
		_ = os.Remove(path)
	}
}

// removeList removes several processes from the registry at once.
func (reg *childRegistry) removeList(children []*child) {
	reg.mutex.Lock()
	defer reg.mutex.Unlock()
	for _, c := range children {
		delete(reg.live, c)
	}
}
