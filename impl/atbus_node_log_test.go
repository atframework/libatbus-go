// Copyright 2026 atframework
//
// Debug logging of a node. A Debug entry on a hot path is formatted by its caller only when
// the entry is going to be written; the entry itself stays.

package libatbus_impl

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	utils_log "github.com/atframework/atframe-utils-go/log"
	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureLogWriter is a log writer that keeps what is written to it.
type captureLogWriter struct {
	mutex sync.Mutex
	lines []byte
}

func (w *captureLogWriter) Write(p []byte) (int, error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	w.lines = append(w.lines, p...)
	return len(p), nil
}

func (w *captureLogWriter) Close() {}

func (w *captureLogWriter) Flush() error { return nil }

func (w *captureLogWriter) content() string {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	return string(w.lines)
}

// attachLogger gives the node a logger that writes into the returned writer, admitting the
// levels from minLevel up.
func attachLogger(node *Node, minLevel slog.Level) *captureLogWriter {
	var cache sync.Map
	out := &captureLogWriter{}
	handler := utils_log.NewLogHandlerImpl(&cache, "")
	writer := utils_log.CreateLogHandlerWriter(out)
	writer.MinLevel = minLevel
	writer.EnableStackTrace = false
	handler.AppendWriter(writer)
	node.SetLogger(utils_log.NewLogger(handler, &utils_log.DefaultGetTime{}))
	return out
}

// connectLogTestNodes brings up a sender and a receiver over the loopback and waits until
// the sender can send to the receiver.
func connectLogTestNodes(t *testing.T) (sender *Node, receiver *Node) {
	t.Helper()
	var conf types.NodeConfigure
	types.SetDefaultNodeConfigure(&conf)

	receiver = &Node{}
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Init(0x200000011, &conf))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Listen(reserveTCPListenAddress(t)))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Start())
	t.Cleanup(func() { receiver.Reset() })

	sender = &Node{}
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Init(0x200000012, &conf))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Listen(reserveTCPListenAddress(t)))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Start())
	t.Cleanup(func() { sender.Reset() })
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Connect(receiver.GetListenList()[0].GetAddress()))
	waitForNodeCondition(t, 8*time.Second, func() bool {
		return sender.IsEndpointAvailable(receiver.GetId()) && receiver.IsEndpointAvailable(sender.GetId())
	}, sender, receiver)
	return sender, receiver
}

// sendLogTestMessage sends one message and waits until the receiver got it.
func sendLogTestMessage(t *testing.T, sender *Node, receiver *Node) {
	t.Helper()
	var mutex sync.Mutex
	received := false
	receiver.SetEventHandleOnForwardRequest(func(_ types.Node, _ types.Endpoint, _ types.Connection, _ *types.Message, _ []byte) error_code.ErrorType {
		mutex.Lock()
		received = true
		mutex.Unlock()
		return error_code.EN_ATBUS_ERR_SUCCESS
	})
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.SendData(receiver.GetId(), 10001, packTestBytes(1024)))
	waitForNodeCondition(t, 8*time.Second, func() bool {
		mutex.Lock()
		defer mutex.Unlock()
		return received
	}, sender, receiver)
}

func TestNodeDebugLogStaysSilentBelowDebugLevel(t *testing.T) {
	sender, receiver := connectLogTestNodes(t)
	senderOut := attachLogger(sender, slog.LevelError)
	receiverOut := attachLogger(receiver, slog.LevelError)

	assert.False(t, sender.IsDebugLogEnabled())
	assert.False(t, receiver.IsDebugLogEnabled())

	// Nothing is written for the Debug entries of the send and the receive path.
	sendLogTestMessage(t, sender, receiver)
	assert.Empty(t, senderOut.content())
	assert.Empty(t, receiverOut.content())
}

func TestNodeDebugLogIsWrittenAtDebugLevel(t *testing.T) {
	sender, receiver := connectLogTestNodes(t)
	senderOut := attachLogger(sender, slog.LevelDebug)
	receiverOut := attachLogger(receiver, slog.LevelDebug)

	assert.True(t, sender.IsDebugLogEnabled())
	assert.True(t, receiver.IsDebugLogEnabled())

	// The entries are still there once their level is admitted.
	sendLogTestMessage(t, sender, receiver)
	assert.Contains(t, senderOut.content(), fmt.Sprintf("node send message(version=%d,", sender.GetProtocolVersion()))
	assert.Contains(t, senderOut.content(), "write data(")
	assert.Contains(t, receiverOut.content(), "node receive data length")
	assert.False(t, strings.Contains(receiverOut.content(), "= %v"), "the length is an attribute, not an unexpanded verb")
}

func TestNodeDebugLogWithoutLogger(t *testing.T) {
	sender, receiver := connectLogTestNodes(t)

	assert.False(t, sender.IsDebugLogEnabled())
	assert.NotPanics(t, func() { sender.LogDebug(nil, nil, nil, "unformatted %d") })
	sendLogTestMessage(t, sender, receiver)
}
