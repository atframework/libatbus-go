package libatbus_channel_iostream

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"

	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/require"
)

type writeCompletionTestConn struct {
	net.Conn
	calls int
	fail  bool
}

func (c *writeCompletionTestConn) Write(p []byte) (int, error) {
	c.calls++
	if c.calls == 1 {
		return len(p) / 2, nil
	}
	if c.fail {
		return 1, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestMergedWriteCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		observer bool
		replaced bool
		fail     bool
	}{
		{name: "batch"},
		{name: "connection observer", observer: true},
		{name: "replaced channel callback", replaced: true},
		{name: "partial failure", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := NewIoStreamChannel(context.Background(), nil)
			defer channel.Close()
			local, peer := net.Pipe()
			defer peer.Close()
			backend := &writeCompletionTestConn{Conn: local, fail: tc.fail}
			conn := channel.createConnection(backend, nil, IoStreamConnectionFlagAccept)
			var events []string
			single := func(_ types.IoStreamChannel, _ types.IoStreamConnection, status int32, data interface{}, owned bool) {
				require.False(t, owned)
				require.Equal(t, 2, backend.calls)
				if tc.fail {
					require.Equal(t, int32(error_code.EN_ATBUS_ERR_WRITE_FAILED), status)
				} else {
					require.Zero(t, status)
				}
				events = append(events, string(data.([]byte)))
			}
			handles := channel.GetEventHandleSet()
			handles.SetWrittenCallbacks(single, func(actual types.IoStreamConnection, sizes []int, total int) {
				require.Same(t, conn, actual)
				require.Equal(t, 2, backend.calls)
				require.Equal(t, []int{3, 5}, sizes)
				require.Equal(t, 8, total)
				events = append(events, "batch")
			})
			if tc.replaced {
				handles.SetCallback(IoStreamCallbackEventTypeWritten, handles.GetCallback(IoStreamCallbackEventTypeWritten))
			}
			if tc.observer {
				conn.GetEventHandleSet().SetCallback(IoStreamCallbackEventTypeWritten,
					func(_ types.IoStreamChannel, _ types.IoStreamConnection, _ int32, data interface{}, _ bool) {
						events = append(events, "observed "+string(data.([]byte)))
					})
			}
			handles.SetCallback(IoStreamCallbackEventTypeDisconnected,
				func(types.IoStreamChannel, types.IoStreamConnection, int32, interface{}, bool) {
					events = append(events, "disconnected")
				})
			require.Zero(t, channel.Send(conn, []byte("abc")))
			require.Zero(t, channel.Send(conn, []byte("defgh")))
			// The writer can drain both frames before noticing the graceful disconnect.
			// Setting the status directly makes the ordering deterministic without a read goroutine.
			conn.SetStatus(IoStreamConnectionStatusDisconnecting)
			channel.writeLoop(conn)

			switch {
			case tc.observer:
				require.Equal(t, []string{"abc", "observed abc", "defgh", "observed defgh", "disconnected"}, events)
			case tc.replaced || tc.fail:
				require.Equal(t, []string{"abc", "defgh", "disconnected"}, events)
			default:
				require.Equal(t, []string{"batch", "disconnected"}, events)
			}
		})
	}
}

func TestMergedWriteNotifiesBothBatchHandlers(t *testing.T) {
	ch := NewIoStreamChannel(context.Background(), nil)
	defer ch.Close()
	conn := &IoStreamConnection{}
	frames := [][]byte{frameOf(t, []byte("abc")), frameOf(t, []byte("de"))}
	var calls []string
	for _, item := range []struct {
		handles *types.IoStreamCallbackEventHandleSet
		name    string
	}{{ch.GetEventHandleSet(), "channel"}, {conn.GetEventHandleSet(), "connection"}} {
		item.handles.SetWrittenCallbacks(nil, func(_ types.IoStreamConnection, sizes []int, total int) {
			calls = append(calls, item.name)
			require.True(t, ch.GetFlag(IoStreamChannelFlagInCallback))
			ch.fireCallback(IoStreamCallbackEventTypeConnected, conn, 0)
			require.True(t, ch.GetFlag(IoStreamChannelFlagInCallback), "the outer callback is still running")
			require.Equal(t, []int{3, 2}, sizes)
			require.Equal(t, 5, total)
			sizes[0] = 0 // The handler owns its slice.
		})
	}
	ch.notifyMergedWrite(conn, frames)
	require.Equal(t, []string{"channel", "connection"}, calls)
	require.False(t, ch.GetFlag(IoStreamChannelFlagInCallback))
}

type recordingWriteConn struct {
	net.Conn
	wire bytes.Buffer
}

func (c *recordingWriteConn) Write(p []byte) (int, error) { return c.wire.Write(p) }

func TestMixedFrameWritesRespectMergeLimit(t *testing.T) {
	ch := NewIoStreamChannel(context.Background(), nil)
	defer ch.Close()
	local, peer := net.Pipe()
	defer peer.Close()
	backend := &recordingWriteConn{Conn: local}
	conn := ch.createConnection(backend, nil, IoStreamConnectionFlagAccept)
	var want bytes.Buffer
	for _, size := range []int{12, 32, MergeBufferMaxSize + 1, 23} {
		payload := testPayload(byte(size), size)
		require.Zero(t, ch.Send(conn, payload))
		want.Write(frameOf(t, payload))
	}
	conn.SetStatus(IoStreamConnectionStatusDisconnecting)
	ch.writeLoop(conn)
	require.True(t, bytes.Equal(want.Bytes(), backend.wire.Bytes()))
	require.LessOrEqual(t, cap(conn.writeMergeBuf), MergeBufferMaxSize)
}
