// Copyright 2026 atframework
//
// Node plumbing shared by the sender and the receiver roles.

package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	utils_log "github.com/atframework/atframe-utils-go/log"
	libatbus "github.com/atframework/libatbus-go"
	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
)

// benchmarkMessageType is the application type of every data-transform message of the benchmark.
const benchmarkMessageType int32 = 10001

// newBenchNode creates and starts a node with the benchmark algorithms. Start runs before any
// connection exists: the deadlines of connection timers are computed from the node tick, which
// Start moves from the zero time to now.
func newBenchNode(busID uint64, opts nodeOptions) (types.Node, error) {
	conf, err := buildNodeConfigure(opts)
	if err != nil {
		return nil, err
	}
	node, errCode := libatbus.CreateNode(types.BusIdType(busID), conf)
	if errCode != error_code.EN_ATBUS_ERR_SUCCESS {
		return nil, fmt.Errorf("create node %d: %s", busID, errCode)
	}
	node.SetLogger(newBenchLogger(opts.verbose))
	if errCode = node.Start(); errCode != error_code.EN_ATBUS_ERR_SUCCESS {
		node.Reset()
		return nil, fmt.Errorf("start node %d: %s", busID, errCode)
	}
	return node, nil
}

// newBenchLogger returns a logger for stderr that drops everything below the error level,
// unless verbose is set.
func newBenchLogger(verbose bool) *utils_log.Logger {
	handler := utils_log.NewLogHandlerImpl(&sync.Map{}, "[%L] ")
	writer := utils_log.CreateLogHandlerWriter(utils_log.NewlogStderrWriter())
	writer.MinLevel = slog.LevelError
	if verbose {
		writer.MinLevel = slog.LevelDebug
	}
	writer.EnableStackTrace = false
	handler.AppendWriter(writer)
	return utils_log.NewLogger(handler, &utils_log.DefaultGetTime{})
}

// pump dispatches the queued I/O events and the timers of a node once and returns the number of
// dispatched events. libatbus-go has no blocking poll: a caller that finds nothing pending has
// to wait by other means, see eventSignal.
func pump(node types.Node) int32 {
	count, _ := node.Poll()
	_, _ = node.Proc(time.Now())
	return count
}

// eventWaitTimeout bounds how long a node loop waits for an event before it looks at its stop
// flags; it is also the polling fallback where the event signal could not be registered.
const eventWaitTimeout = 200 * time.Millisecond

// eventSignal wakes the node loop after the I/O goroutines enqueue an event.
type eventSignal struct {
	tokens chan struct{}
}

func newEventSignal(node types.Node) *eventSignal {
	signal := &eventSignal{tokens: make(chan struct{}, 1)}
	if stream, ok := node.(interface{ SetIoStreamEventWakeup(chan<- struct{}) }); ok {
		stream.SetIoStreamEventWakeup(signal.tokens)
	}
	return signal
}

// wait blocks until an event was queued or the timeout passed.
func (s *eventSignal) wait(timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.tokens:
	case <-timer.C:
	}
}

// stopFlag is set when a role has to finish: the stream ended, the parent asked for it or a
// signal arrived.
type stopFlag struct {
	value atomic.Bool
}

func (s *stopFlag) stop()         { s.value.Store(true) }
func (s *stopFlag) stopped() bool { return s.value.Load() }

// installSignalHandler stops the role on SIGINT and SIGTERM so that it still writes its report;
// a second signal ends the process at once.
func installSignalHandler(stop *stopFlag) {
	notify := make(chan os.Signal, 2)
	signal.Notify(notify, os.Interrupt, syscall.SIGTERM)
	go func() {
		for range notify {
			if stop.stopped() {
				os.Exit(130)
			}
			stop.stop()
		}
	}()
}

// parentCheckInterval limits how often a role looks at its parent PID: reading it is a system
// call, and on Windows it walks the process list.
const parentCheckInterval = 500 * time.Millisecond

// parentWatcher ends the role when the runner that started it is gone. The runner passes its
// PID; an orphan is re-parented and sees a different parent PID on a later check.
type parentWatcher struct {
	parentPID int
	stop      *stopFlag
	lastCheck time.Time
}

func newParentWatcher(parentPID int, stop *stopFlag) *parentWatcher {
	return &parentWatcher{parentPID: parentPID, stop: stop}
}

func (w *parentWatcher) check() {
	if w == nil || w.parentPID <= 0 || time.Since(w.lastCheck) < parentCheckInterval {
		return
	}
	w.lastCheck = time.Now()
	if os.Getppid() != w.parentPID {
		fmt.Fprintf(os.Stderr, "[bench] runner (pid %d) is gone, exiting\n", w.parentPID)
		w.stop.stop()
	}
}
