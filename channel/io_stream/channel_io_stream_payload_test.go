// Copyright 2026 atframework
//
// Ownership and delivery of received payloads. A large frame hands its buffer to the received
// callback instead of leaving it to be copied, and its bytes are read straight into that
// buffer even when the peer sends them in many pieces.

package libatbus_channel_iostream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	channel_utility "github.com/atframework/libatbus-go/channel/utility"
	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// receivedPayload is one payload as the received callback saw it.
type receivedPayload struct {
	status int32
	owned  bool
	data   []byte // kept without copying, the way a node that queues payloads does
}

type streamReaderConn struct {
	net.Conn
	reader io.Reader
}

func (c *streamReaderConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func TestReadLoopDeliversFinalBytesWithEOF(t *testing.T) {
	for _, size := range []int{24, 2 * DefaultReadBufferSize} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			ch := NewIoStreamChannel(context.Background(), nil)
			defer ch.Close()
			local, peer := net.Pipe()
			defer peer.Close()
			want := testPayload(42, size)
			wire := frameOf(t, want)
			conn := ch.createConnection(&streamReaderConn{local, iotest.DataErrReader(bytes.NewReader(wire))}, nil, IoStreamConnectionFlagAccept)
			var got []byte
			ch.GetEventHandleSet().SetCallback(IoStreamCallbackEventTypeReceived, func(_ types.IoStreamChannel, _ types.IoStreamConnection, _ int32, value any, _ bool) {
				got = bytes.Clone(value.([]byte))
			})
			ch.readLoop(conn)
			require.True(t, bytes.Equal(want, got), "received %d of %d bytes", len(got), len(want))
			require.True(t, conn.IsPeerClosed())
		})
	}
}

func TestReadLargeFrameReusesAvailableSpace(t *testing.T) {
	ch := NewIoStreamChannel(context.Background(), nil)
	defer ch.Close()
	frame := &readLargeFrameState{buffer: make([]byte, 8), writePos: 4, msgLen: 3 * DefaultReadBufferSize}
	conn := &IoStreamConnection{conn: &streamReaderConn{reader: bytes.NewReader([]byte{1, 2})}, readLargeFrame: frame}
	require.True(t, ch.readLargeFrameRest(conn))
	require.Equal(t, 6, frame.writePos)
	require.Len(t, frame.buffer, 8)
}

func TestReceivedHandlersCanKeepOwnedPayload(t *testing.T) {
	ch := NewIoStreamChannel(context.Background(), nil)
	defer ch.Close()
	conn := &IoStreamConnection{}
	var kept []byte
	ch.GetEventHandleSet().SetCallback(IoStreamCallbackEventTypeReceived, func(_ types.IoStreamChannel, _ types.IoStreamConnection, _ int32, value any, owned bool) {
		require.True(t, owned)
		kept = value.([]byte)
	})
	conn.GetEventHandleSet().SetCallback(IoStreamCallbackEventTypeReceived, func(_ types.IoStreamChannel, _ types.IoStreamConnection, _ int32, value any, owned bool) {
		require.True(t, owned)
		value.([]byte)[0] = 'x'
	})
	ch.fireReceived(conn, 0, []byte("abc"), true)
	require.Equal(t, "abc", string(kept))
}

// startPayloadChannel listens with the default configuration and records every received
// payload together with the ownership its callback was told about.
func startPayloadChannel(t *testing.T) (addr string, received func() []receivedPayload) {
	t.Helper()
	var conf IoStreamConfigure
	SetDefaultIoStreamConfigure(&conf)
	svr := NewIoStreamChannel(context.Background(), &conf)
	t.Cleanup(func() { svr.Close() })

	var mutex sync.Mutex
	var payloads []receivedPayload
	svr.GetEventHandleSet().SetCallback(IoStreamCallbackEventTypeReceived, func(_ types.IoStreamChannel, _ types.IoStreamConnection, status int32, value any, owned bool) {
		payload, _ := value.([]byte)
		mutex.Lock()
		payloads = append(payloads, receivedPayload{status: status, owned: owned, data: payload})
		mutex.Unlock()
	})

	listen := fmt.Sprintf("ipv4://127.0.0.1:%d", getFreePort(t))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, svr.Listen(listen))
	return listen, func() []receivedPayload {
		mutex.Lock()
		defer mutex.Unlock()
		return append([]receivedPayload(nil), payloads...)
	}
}

// testPayload returns n bytes of a repeating pattern.
func testPayload(seed byte, n int) []byte {
	payload := make([]byte, n)
	for i := range payload {
		payload[i] = seed + byte(i)
	}
	return payload
}

func frameOf(t *testing.T, payload []byte) []byte {
	t.Helper()
	frame := make([]byte, PackFrameSize(uint64(len(payload))))
	require.Equal(t, len(frame), PackFrame(payload, frame))
	return frame
}

// TestIoStreamLargeFrameHandsPayloadToCallback alternates small and large frames. A small
// frame is parsed from the read buffer of the connection, which is reused afterwards; a large
// frame owns its buffer, which the callback may keep as it is.
func TestIoStreamLargeFrameHandsPayloadToCallback(t *testing.T) {
	addr, received := startPayloadChannel(t)
	var conf IoStreamConfigure
	SetDefaultIoStreamConfigure(&conf)
	cli := NewIoStreamChannel(context.Background(), &conf)
	t.Cleanup(func() { cli.Close() })
	conn, code := cli.Connect(addr)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)

	small := testPayload(0x5a, 1024)
	large := testPayload(0xa5, 3*DefaultReadBufferSize+123)
	type expected struct {
		owned   bool
		payload []byte
	}
	var want []expected
	// Repeated, so that the read buffer is reused after large frames too.
	for range 3 {
		for _, item := range []expected{{false, small}, {true, large}} {
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, cli.Send(conn, item.payload))
			want = append(want, item)
		}
	}
	for range 16 {
		require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, cli.Send(conn, small))
	}
	require.Eventually(t, func() bool { return len(received()) >= len(want)+16 }, 10*time.Second, 5*time.Millisecond)

	got := received()
	for i, item := range want {
		assert.Equal(t, int32(0), got[i].status, "payload %d", i)
		assert.Equal(t, item.owned, got[i].owned, "payload %d", i)
		// The payloads were never copied: a buffer reused or freed too early shows up here.
		assert.True(t, bytes.Equal(item.payload, got[i].data), "payload %d changed after its callback returned", i)
	}
}

// TestIoStreamLargeFrameReadInPieces drives the read loop of a large frame with a raw peer
// that trickles its bytes, so that every read of the channel returns only a fraction of the
// frame and the rest has to be collected in the buffer of the frame.
func TestIoStreamLargeFrameReadInPieces(t *testing.T) {
	addr, received := startPayloadChannel(t)
	parsed, ok := channel_utility.MakeAddress(addr)
	require.True(t, ok)
	raw, err := net.Dial("tcp", net.JoinHostPort(parsed.GetHost(), strconv.Itoa(parsed.GetPort())))
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })

	small := testPayload(0x11, 700)
	large := testPayload(0x22, 2*DefaultReadBufferSize+7)
	var stream []byte
	stream = append(stream, frameOf(t, small)...)
	stream = append(stream, frameOf(t, large)...)
	stream = append(stream, frameOf(t, small)...)
	for offset := 0; offset < len(stream); offset += 1000 {
		end := min(offset+1000, len(stream))
		_, err := raw.Write(stream[offset:end])
		require.NoError(t, err)
		time.Sleep(200 * time.Microsecond)
	}

	require.Eventually(t, func() bool { return len(received()) >= 3 }, 10*time.Second, 5*time.Millisecond)
	got := received()
	require.Len(t, got, 3)
	for i, item := range []receivedPayload{{0, false, small}, {0, true, large}, {0, false, small}} {
		assert.Equal(t, item.status, got[i].status, "payload %d", i)
		assert.Equal(t, item.owned, got[i].owned, "payload %d", i)
		assert.True(t, bytes.Equal(item.data, got[i].data), "payload %d", i)
	}
}

// TestIoStreamCallbackCarriesPrivDataOwned fires the callbacks directly: a received payload
// reaches them with the ownership the read loop decided on, and every other event reports that
// its data is not to be kept.
func TestIoStreamCallbackCarriesPrivDataOwned(t *testing.T) {
	var conf IoStreamConfigure
	SetDefaultIoStreamConfigure(&conf)
	ch := NewIoStreamChannel(context.Background(), &conf)
	t.Cleanup(func() { ch.Close() })

	type seen struct {
		kind  IoStreamCallbackEventType
		owned bool
		data  string
	}
	var got []seen
	for _, kind := range [...]IoStreamCallbackEventType{IoStreamCallbackEventTypeReceived, IoStreamCallbackEventTypeWritten, IoStreamCallbackEventTypeConnected} {
		ch.GetEventHandleSet().SetCallback(kind, func(_ types.IoStreamChannel, _ types.IoStreamConnection, _ int32, value any, owned bool) {
			data, _ := value.([]byte)
			got = append(got, seen{kind: kind, owned: owned, data: string(data)})
		})
	}

	payload := []byte("payload")
	ch.fireCallbackWithData(IoStreamCallbackEventTypeReceived, nil, 0, payload, true)
	ch.fireCallbackWithData(IoStreamCallbackEventTypeWritten, nil, 0, payload, false)
	ch.fireCallback(IoStreamCallbackEventTypeConnected, nil, 0)
	assert.Equal(t, []seen{
		{IoStreamCallbackEventTypeReceived, true, "payload"},
		{IoStreamCallbackEventTypeWritten, false, "payload"},
		{IoStreamCallbackEventTypeConnected, false, ""},
	}, got)
}
