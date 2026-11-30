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
	io_stream "github.com/atframework/libatbus-go/channel/io_stream"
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

// eventSignal wakes the node loop once the I/O goroutines queued an event for it.
//
// libatbus-go has no blocking poll. A loop that polls would burn a core while idle, and one
// that sleeps between polls delays every event: with large payloads the read goroutine needs
// longer for a message than the node loop, so a fixed sleep per message would cap the
// throughput, and a sender that slept while its queue is full would also stall its write
// goroutine, whose written callbacks block until the loop drains the event queue. The signal
// is registered as the connection-level callback of every io_stream connection instead. The
// channel invokes it right after the node's own callback has queued the event, which gives the
// loop the blocking wait of the C++ event loop.
type eventSignal struct {
	tokens chan struct{}
}

func newEventSignal() *eventSignal {
	return &eventSignal{tokens: make(chan struct{}, 1)}
}

// notify is the callback the I/O goroutines run; wake-ups coalesce into one pending token.
func (s *eventSignal) notify(types.IoStreamChannel, types.IoStreamConnection, int32, interface{}, bool) {
	select {
	case s.tokens <- struct{}{}:
	default:
	}
}

// watch registers the wake-up callback for the received, written and disconnected events of
// the io_stream connection behind a libatbus connection. The node itself only uses the
// channel-level callbacks, so the connection-level ones are free.
func (s *eventSignal) watch(conn types.Connection) {
	stream, ok := conn.(interface {
		GetIoStreamConnection() *io_stream.IoStreamConnection
	})
	if !ok {
		return
	}
	ioConn := stream.GetIoStreamConnection()
	if ioConn == nil {
		return
	}
	handles := ioConn.GetEventHandleSet()
	for _, kind := range [...]types.IoStreamCallbackEventType{
		types.IoStreamCallbackEventType_Received,
		types.IoStreamCallbackEventType_Disconnected,
		types.IoStreamCallbackEventType_Written,
	} {
		handles.SetCallback(kind, s.notify)
	}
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
