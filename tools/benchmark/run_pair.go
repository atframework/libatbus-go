// Copyright 2026 atframework
//
// The single-pair runner: starts a receiver and a sender process for every combination of the
// crypto x compression matrix and every payload size, waits for both to write their reports
// and records the outcome of the run in facts.json.

package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	channel_utility "github.com/atframework/libatbus-go/channel/utility"
)

// pin modes of the pair runner.
const (
	pinNone       = "none"
	pinSingleCore = "single-core"
)

// pairRunner runs the single-pair matrix.
type pairRunner struct {
	runnerOptions
	recvAddr  string // listen address of the receiver, the sender connects to it
	sendAddr  string // listen address of the sender
	pinMode   string
	recvCPU   int
	sendCPU   int
	recvBusID uint64
	sendBusID uint64
	perConn   bool
	children  childRegistry
}

// pairFacts is what the runner knows about one run, next to the reports of the two processes.
// The rate figures are the receiver's steady state, see steady().
type pairFacts struct {
	Kind           string  `json:"kind"`
	Name           string  `json:"name"`
	Status         string  `json:"status"`
	Note           string  `json:"note,omitempty"`
	RecvExitCode   int     `json:"recv_exit_code"`
	SendExitCode   int     `json:"send_exit_code"`
	WallSec        float64 `json:"wall_sec"`
	MinMemAvailMB  int64   `json:"min_mem_available_mb"`
	SentMsgs       uint64  `json:"sent_msgs"`
	RecvMsgs       uint64  `json:"recv_msgs"`
	SentOverRecv   float64 `json:"sent_over_received"`
	QPS            float64 `json:"qps"`
	ThroughputBps  float64 `json:"throughput_bps"`
	SteadySec      float64 `json:"steady_sec"`
	RecvCPUPercent float64 `json:"recv_cpu_percent"`
	SendCPUPercent float64 `json:"send_cpu_percent"`
	StartedAt      string  `json:"started_at"`
}

// runPairCommand is the "pair" subcommand; it returns the process exit code.
func runPairCommand(args []string) int {
	var r pairRunner
	sizesSpec := "200,1024,8192,65536,307200"
	combosSpec := "all"
	envSpec := ""
	explicitExe := ""
	minAvailMB := int64(512)

	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.StringVar(&r.outDir, "out", "", "result directory, one sub-directory per combination (required)")
	fs.StringVar(&r.recvAddr, "address", "ipv4://127.0.0.1:15000", "listen address of the receiver")
	fs.StringVar(&r.sendAddr, "send-address", "", "listen address of the sender, the receiver port plus one by default")
	fs.StringVar(&sizesSpec, "sizes", sizesSpec, "comma separated payload sizes in bytes")
	fs.StringVar(&combosSpec, "combos", combosSpec, `all, or a comma separated list of "crypto|compression" keys`)
	fs.DurationVar(&r.duration, "duration", 15*time.Second, "flood duration of one run")
	fs.Uint64Var(&r.sendBuffer, "send-buffer", 0, "send buffer limit of the sender in bytes, 0 keeps the default of 8MB")
	fs.StringVar(&r.pinMode, "pin", pinNone, `none, or single-core: both processes pinned to one CPU each with GOMAXPROCS=1`)
	fs.IntVar(&r.recvCPU, "recv-cpu", 0, "CPU of the receiver with -pin=single-core")
	fs.IntVar(&r.sendCPU, "send-cpu", 1, "CPU of the sender with -pin=single-core")
	fs.Uint64Var(&r.recvBusID, "recv-id", 200000001, "bus id of the receiver node")
	fs.Uint64Var(&r.sendBusID, "send-id", 200000002, "bus id of the sender node")
	fs.StringVar(&envSpec, "env", "", `extra environment of both processes, e.g. "GOGC=800,GOMEMLIMIT=1GiB"`)
	fs.StringVar(&explicitExe, "exe", "", "the benchmark binary to start, this one by default")
	fs.Int64Var(&minAvailMB, "min-avail-mb", minAvailMB, "do not start a run while less memory than this is available")
	fs.BoolVar(&r.force, "force", false, "run combinations again whose results are complete")
	fs.BoolVar(&r.dryRun, "dry-run", false, "list the runs without starting anything")
	fs.BoolVar(&r.perConn, "per-conn", false, "let the receiver count the messages of every connection")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: benchmark_node_stream pair -out <dir> [options]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if r.outDir == "" {
		fmt.Fprintln(os.Stderr, "pair: -out is required")
		return 2
	}
	sizes, err := parseIntList(sizesSpec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pair: -sizes: %v\n", err)
		return 2
	}
	combos, err := selectCombos(combosSpec, singlePairCombos())
	if err != nil {
		fmt.Fprintf(os.Stderr, "pair: -combos: %v\n", err)
		return 2
	}
	env, err := parseEnvSpec(envSpec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pair: -env: %v\n", err)
		return 2
	}
	r.env = env
	r.minAvailMB = minAvailMB
	if r.pinMode != pinNone && r.pinMode != pinSingleCore {
		fmt.Fprintf(os.Stderr, "pair: unknown -pin mode %q\n", r.pinMode)
		return 2
	}
	if r.pinMode == pinSingleCore && r.recvCPU == r.sendCPU {
		fmt.Fprintln(os.Stderr, "pair: -recv-cpu and -send-cpu must differ with -pin=single-core")
		return 2
	}
	if r.sendAddr == "" {
		if r.sendAddr, err = senderListenAddress(r.recvAddr); err != nil {
			fmt.Fprintf(os.Stderr, "pair: %v\n", err)
			return 2
		}
	}
	if r.exe, err = resolveExe(explicitExe); err != nil {
		fmt.Fprintf(os.Stderr, "pair: %v\n", err)
		return 2
	}
	if _, err := raiseFileLimit(); err != nil {
		fmt.Fprintf(os.Stderr, "pair: %v\n", err)
		return 2
	}
	r.log = log.New(os.Stdout, "", log.LstdFlags)

	total := len(sizes) * len(combos)
	if r.dryRun {
		for run, plan := range pairPlan(sizes, combos) {
			r.printf("[dry-run %d/%d] %s", run+1, total, plan.combo.dirName(plan.size))
		}
		return 0
	}
	installRunnerSignalHandler(&r.children)
	if err := os.MkdirAll(r.outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "pair: %v\n", err)
		return 1
	}

	run, failed, skipped := 0, 0, 0
	for _, plan := range pairPlan(sizes, combos) {
		run++
		name := plan.combo.dirName(plan.size)
		dir := runDirPath(r.outDir, name)
		if !r.force && runSucceeded(dir) {
			skipped++
			r.printf("[%d/%d] SKIP %s (complete)", run, total, name)
			continue
		}
		if !r.awaitMemory() {
			failed++
			r.printf("[%d/%d] FAIL %s: less than %dMB of memory available", run, total, name, r.minAvailMB)
			continue
		}
		facts, err := r.runOne(plan.combo, plan.size)
		if err != nil {
			facts.Status = "FAIL"
			facts.Note = joinNotes(facts.Note, err.Error())
		}
		if writeErr := writeJSONFile(filepath.Join(dir, "facts.json"), facts); writeErr != nil {
			r.printf("[%d/%d] FAIL %s: %v", run, total, name, writeErr)
			failed++
			continue
		}
		r.printf("[%d/%d] %s %s recv_qps=%.0f steady_sec=%.1f recv=%d sent=%d cpu_recv=%.0f%% cpu_send=%.0f%% wall=%.1fs min_avail_mb=%d%s",
			run, total, facts.Status, name, facts.QPS, facts.SteadySec, facts.RecvMsgs, facts.SentMsgs,
			facts.RecvCPUPercent, facts.SendCPUPercent, facts.WallSec, facts.MinMemAvailMB, noteSuffix(facts.Note))
		if facts.Status != "OK" {
			failed++
		}
	}
	r.printf("=== pair matrix done: %d runs, %d failed, %d skipped, results in %s ===", run, failed, skipped, r.outDir)
	if failed > 0 {
		return 1
	}
	return 0
}

// pairPlanItem is one run of the matrix: a combination at a payload size.
type pairPlanItem struct {
	combo combo
	size  int
}

// pairPlan orders the runs by payload size, then by combination, as the C++ matrix script does.
func pairPlan(sizes []int, combos []combo) []pairPlanItem {
	var plan []pairPlanItem
	for _, size := range sizes {
		for _, c := range combos {
			plan = append(plan, pairPlanItem{combo: c, size: size})
		}
	}
	return plan
}

// senderListenAddress derives the listen address of the sender from the receiver address: the
// same host, the port plus one.
func senderListenAddress(recvAddr string) (string, error) {
	parsed, ok := channel_utility.MakeAddress(recvAddr)
	if !ok || parsed == nil || parsed.Port <= 0 {
		return "", fmt.Errorf("-send-address is required: the receiver address %q has no port", recvAddr)
	}
	return channel_utility.MakeAddressFromComponents(parsed.Scheme, parsed.Host, parsed.Port+1).GetAddress(), nil
}

// parseEnvSpec splits "NAME=value,NAME=value" into environment entries.
func parseEnvSpec(spec string) ([]string, error) {
	var env []string
	for _, field := range strings.Split(spec, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if !strings.Contains(field, "=") {
			return nil, fmt.Errorf("%q is not NAME=value", field)
		}
		env = append(env, field)
	}
	return env, nil
}

// runOne starts the receiver, then the sender, waits for both and rates the run.
func (r *pairRunner) runOne(c combo, size int) (pairFacts, error) {
	dir := runDirPath(r.outDir, c.dirName(size))
	facts := pairFacts{Kind: "pair", Name: c.dirName(size), StartedAt: time.Now().Format(time.RFC3339)}
	if err := removeStale(dir); err != nil {
		return facts, err
	}
	facts.MinMemAvailMB = memAvailableMB()
	wallStart := time.Now()

	recvLog, err := appendLog(filepath.Join(dir, "recv.log"))
	if err != nil {
		return facts, err
	}
	recvJSON := filepath.Join(dir, "recv.json")
	readyFile := filepath.Join(dir, "recv.ready")
	recvArgs := []string{
		"recv", "-listen", r.recvAddr, "-id", strconv.FormatUint(r.recvBusID, 10),
		"-crypto", c.Crypto, "-compression", c.Compression, "-payload-size", strconv.Itoa(size),
		"-json", recvJSON, "-ready-file", readyFile, "-quiet",
		"-parent-pid", strconv.Itoa(os.Getpid()), "-max-runtime", (r.duration + 10*time.Minute).String(),
	}
	var recvEnv []string
	if r.pinMode == pinSingleCore {
		recvArgs = append(recvArgs, "-cpu", strconv.Itoa(r.recvCPU))
		recvEnv = []string{"GOMAXPROCS=1"}
	}
	if r.perConn {
		recvArgs = append(recvArgs, "-per-conn")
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

	sendLog, err := appendLog(filepath.Join(dir, "send.log"))
	if err != nil {
		recv.stop(5 * time.Second)
		return facts, err
	}
	sendJSON := filepath.Join(dir, "send.json")
	sendArgs := []string{
		"send", "-connect", r.recvAddr, "-id", strconv.FormatUint(r.sendBusID, 10),
		"-target", strconv.FormatUint(r.recvBusID, 10), "-size", strconv.Itoa(size),
		"-duration", r.duration.String(), "-crypto", c.Crypto, "-compression", c.Compression,
		"-listen", r.sendAddr, "-json", sendJSON, "-quiet",
		"-parent-pid", strconv.Itoa(os.Getpid()), "-max-runtime", (r.duration + 5*time.Minute).String(),
	}
	var sendEnv []string
	if r.sendBuffer > 0 {
		sendArgs = append(sendArgs, "-send-buffer", strconv.FormatUint(r.sendBuffer, 10))
	}
	if r.pinMode == pinSingleCore {
		sendArgs = append(sendArgs, "-cpu", strconv.Itoa(r.sendCPU))
		sendEnv = []string{"GOMAXPROCS=1"}
	}
	send, err := startChild(r.exe, "send", sendArgs, r.childEnv(sendEnv...), sendLog)
	if err != nil {
		sendLog.Close()
		recv.stop(5 * time.Second)
		return facts, err
	}
	r.children.add(send)
	defer r.children.remove(send)
	defer send.closeLog()

	// The sender floods for the duration, then drains for at most two seconds.
	exited, sendErr := send.wait(r.duration + 2*drainTimeout + time.Minute)
	if !exited {
		send.stop(5 * time.Second)
		facts.Note = joinNotes(facts.Note, "the sender did not exit in time")
	}
	facts.SendExitCode = exitCodeOf(sendErr)

	// The receiver exits when the sender disconnects; do not hang forever.
	exited, recvErr := recv.wait(time.Minute)
	if !exited {
		recv.stop(10 * time.Second)
		facts.Note = joinNotes(facts.Note, "the receiver did not exit in time")
	}
	facts.RecvExitCode = exitCodeOf(recvErr)
	facts.WallSec = time.Since(wallStart).Seconds()
	if avail := memAvailableMB(); avail < facts.MinMemAvailMB {
		facts.MinMemAvailMB = avail
	}

	return r.rate(dir, facts, sendErr, recvErr)
}

// rate reads the two reports and decides whether the run counts.
func (r *pairRunner) rate(dir string, facts pairFacts, sendErr, recvErr error) (pairFacts, error) {
	if facts.SendExitCode != 0 {
		facts.Note = joinNotes(facts.Note, fmt.Sprintf("the sender exited with %d", facts.SendExitCode))
	}
	if facts.RecvExitCode != 0 {
		facts.Note = joinNotes(facts.Note, fmt.Sprintf("the receiver exited with %d", facts.RecvExitCode))
	}
	var recv, send benchReport
	if err := readJSONFile(filepath.Join(dir, "recv.json"), &recv); err != nil {
		return facts, fmt.Errorf("the receiver wrote no report: %w", err)
	}
	if err := readJSONFile(filepath.Join(dir, "send.json"), &send); err != nil {
		return facts, fmt.Errorf("the sender wrote no report: %w", err)
	}
	facts.RecvMsgs = recv.Totals.Msgs
	facts.SentMsgs = send.Totals.Msgs
	if send.Totals.Msgs > 0 && recv.Totals.Msgs > 0 {
		facts.SentOverRecv = float64(send.Totals.Msgs) / float64(recv.Totals.Msgs)
	}
	if send.Totals.Errors > 0 {
		facts.Note = joinNotes(facts.Note, fmt.Sprintf("the sender reported %d errors", send.Totals.Errors))
	}
	steadyRecv := steady(recv.Samples)
	if steadyRecv == nil {
		return facts, fmt.Errorf("the receiver has no steady samples")
	}
	facts.QPS = steadyRecv.QPS
	facts.SteadySec = steadyRecv.Seconds
	facts.RecvCPUPercent = steadyRecv.CPUPercent
	facts.ThroughputBps = steadyRecv.BytesPerSec
	facts.SendCPUPercent = send.CPU.PercentAvg
	if sendErr != nil || recvErr != nil {
		facts.Status = "FAIL"
		return facts, nil
	}
	facts.Status = "OK"
	return facts, nil
}

// awaitMemory waits for the previous processes to release their memory before the next run.
func (r *pairRunner) awaitMemory() bool {
	return waitForMemory(r.minAvailMB, 30*time.Second)
}

// waitForMemory waits up to the timeout for MemAvailable to reach the minimum.
func waitForMemory(minAvailMB int64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for memAvailableMB() < minAvailMB {
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(time.Second)
	}
	return true
}

// waitFileReady waits until the file exists; it fails early when the process exits before.
func waitFileReady(path string, proc *child, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if !proc.alive() {
			return fmt.Errorf("%s exited before creating %s", proc.name, filepath.Base(path))
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s did not create %s in %s", proc.name, filepath.Base(path), timeout)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// runSucceeded tells whether the directory holds the facts of a successful run.
func runSucceeded(dir string) bool {
	var facts struct {
		Status string `json:"status"`
	}
	if err := readJSONFile(filepath.Join(dir, "facts.json"), &facts); err != nil {
		return false
	}
	return facts.Status == "OK"
}

func joinNotes(notes ...string) string {
	var kept []string
	for _, note := range notes {
		if note != "" {
			kept = append(kept, note)
		}
	}
	return strings.Join(kept, "; ")
}

func noteSuffix(note string) string {
	if note == "" {
		return ""
	}
	return " (" + note + ")"
}

// childRegistry holds the running role processes so that a signal can stop them all.
type childRegistry struct {
	mutex sync.Mutex
	live  map[*child]struct{}
}

func (reg *childRegistry) add(children ...*child) {
	reg.mutex.Lock()
	defer reg.mutex.Unlock()
	if reg.live == nil {
		reg.live = map[*child]struct{}{}
	}
	for _, c := range children {
		reg.live[c] = struct{}{}
	}
}

func (reg *childRegistry) remove(c *child) {
	reg.mutex.Lock()
	defer reg.mutex.Unlock()
	delete(reg.live, c)
}

// stopAll terminates every running process: SIGTERM to all of them first, so that each one
// can still write its report, then SIGKILL to those that ignore it.
func (reg *childRegistry) stopAll(grace time.Duration) {
	reg.mutex.Lock()
	children := make([]*child, 0, len(reg.live))
	for c := range reg.live {
		children = append(children, c)
	}
	reg.mutex.Unlock()
	for _, c := range children {
		if c.cmd.Process != nil && c.cmd.Process.Signal(syscall.SIGTERM) != nil {
			_ = c.cmd.Process.Kill() // SIGTERM is not available there
		}
	}
	deadline := time.Now().Add(grace)
	for _, c := range children {
		for c.alive() && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if c.alive() && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	}
}

// installRunnerSignalHandler stops every role process when the runner is interrupted.
func installRunnerSignalHandler(reg *childRegistry) {
	notify := make(chan os.Signal, 2)
	signal.Notify(notify, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-notify
		reg.stopAll(5 * time.Second)
		os.Exit(130)
	}()
}
