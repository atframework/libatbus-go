package libatbus_channel_iostream

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	buffer "github.com/atframework/libatbus-go/buffer"
	channel_utility "github.com/atframework/libatbus-go/channel/utility"
	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
)

const (
	// DefaultWriteQueueSize is the default size of the write queue
	DefaultWriteQueueSize = 1024
	// DefaultReadBufferSize is the default read buffer size
	DefaultReadBufferSize = 64 * 1024
	// DataSmallSize matches C++ ATBUS_MACRO_DATA_SMALL_SIZE.
	// Small frames that fit within this size are parsed from a per-connection
	// static buffer without dynamic allocation.
	DataSmallSize = 7168
	// MessageMaxMergeSize, just like C++ ATBUS_MACRO_MESSAGE_MAX_MERGE_SIZE, is the maximum size of a single message that can be merged in the small-write merging logic.
	MessageMaxMergeSize = 64 * 1024
	// MergeBufferMaxSize is the maximum total size for small-write merging.
	// Matches C++ ATBUS_MACRO_TLS_MERGE_BUFFER_LEN.
	MergeBufferMaxSize = MessageMaxMergeSize - 256
)

// NewIoStreamChannel creates a new IO stream channel.
func NewIoStreamChannel(ctx context.Context, conf *IoStreamConfigure) *IoStreamChannel {
	if ctx == nil {
		ctx = context.Background()
	}

	channelCtx, cancel := context.WithCancel(ctx)

	channel := &IoStreamChannel{
		ctx:          channelCtx,
		cancel:       cancel,
		listeners:    make(map[string]net.Listener),
		addressLocks: make(map[string]*os.File),
		connections:  make(map[net.Conn]*IoStreamConnection),
	}

	if conf != nil {
		channel.conf = *conf
	} else {
		SetDefaultIoStreamConfigure(&channel.conf)
	}

	return channel
}

// Listen starts listening on the specified address.
// Supported address formats:
//   - ipv4://host:port - IPv4/IPv6 TCP
//   - ipv6://host:port - IPv4/IPv6 TCP
//   - atcp://host:port - IPv4/IPv6 TCP
//   - dns://host:port - DNS resolved TCP
//   - pipe://path - Pipe socket (canonical name, uses Unix domain socket on Unix, AF_UNIX on Windows)
//   - unix://path - Unix domain socket (backward-compatible alias for pipe://)
func (c *IoStreamChannel) Listen(addr string) error_code.ErrorType {
	if c.closed.Load() {
		return error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	}

	parsedAddr, ok := channel_utility.MakeAddress(addr)
	if !ok {
		return error_code.EN_ATBUS_ERR_PARAMS
	}

	network, address := c.resolveAddress(parsedAddr)
	if network == "" {
		return error_code.EN_ATBUS_ERR_PARAMS
	}

	// Filesystem sockets need path locking and cleanup.
	var lockFile *os.File
	if network == "pipe" && !IsNativePipePath(address) {
		// Resolve to absolute path for consistency
		absPath, err := filepath.Abs(address)
		if err == nil {
			address = absPath
		}

		if !c.conf.OverwriteListenPath {
			// Acquire file lock to prevent concurrent listen
			lockPath := address + ".lock"
			var lockOk bool
			lockFile, lockOk = tryFlockFile(lockPath)
			if !lockOk {
				return error_code.EN_ATBUS_ERR_PIPE_LOCK_PATH_FAILED
			}
		}

		// Remove existing socket file if present
		if _, statErr := os.Stat(address); statErr == nil {
			if removeErr := os.Remove(address); removeErr != nil {
				unlockFlockFile(lockFile)
				return error_code.EN_ATBUS_ERR_PIPE_REMOVE_FAILED
			}
		}
	}

	// libuv binds the IPv6 wildcard with IPV6_V6ONLY disabled.
	if network == "tcp6" && net.ParseIP(parsedAddr.Host).IsUnspecified() {
		network = "tcp"
	}
	listener, err := listenStream(network, address)
	if err != nil {
		unlockFlockFile(lockFile)
		return error_code.EN_ATBUS_ERR_SOCK_BIND_FAILED
	}

	c.mu.Lock()
	if c.closed.Load() {
		c.mu.Unlock()
		listener.Close()
		unlockFlockFile(lockFile)
		return error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	}
	c.listeners[addr] = listener
	if lockFile != nil {
		c.addressLocks[addr] = lockFile
	}
	c.mu.Unlock()

	// Start accepting connections in a goroutine
	go c.acceptLoop(listener, parsedAddr)

	return error_code.EN_ATBUS_ERR_SUCCESS
}

// Connect connects to the specified address.
// Returns the connection and error code.
func (c *IoStreamChannel) Connect(addr string) (types.IoStreamConnection, error_code.ErrorType) {
	if c.closed.Load() {
		return nil, error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	}

	parsedAddr, ok := channel_utility.MakeAddress(addr)
	if !ok {
		return nil, error_code.EN_ATBUS_ERR_PARAMS
	}

	network, address := c.resolveAddress(parsedAddr)
	if network == "" {
		return nil, error_code.EN_ATBUS_ERR_PARAMS
	}

	// Create dialer with timeout
	dialer := net.Dialer{
		Timeout:   c.conf.ConfirmTimeout,
		KeepAlive: c.conf.Keepalive,
	}

	conn, err := dialStream(c.ctx, &dialer, network, address)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
		}
		return nil, error_code.EN_ATBUS_ERR_SOCK_CONNECT_FAILED
	}

	// Set TCP options
	c.setTCPOptions(conn)

	// Create connection wrapper
	ioConn := c.createConnection(conn, parsedAddr, IoStreamConnectionFlagConnect)
	if ioConn == nil {
		return nil, error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	}

	// Fire connected callback
	c.fireCallback(IoStreamCallbackEventTypeConnected, ioConn, 0)

	// Start read goroutine
	go c.readLoop(ioConn)

	// Start write goroutine
	go c.writeLoop(ioConn)

	return ioConn, error_code.EN_ATBUS_ERR_SUCCESS
}

// Send sends data to the specified connection.
// The data will be automatically framed with hash and length prefix.
func (c *IoStreamChannel) Send(conn types.IoStreamConnection, data []byte) error_code.ErrorType {
	return c.send(conn, data, nil)
}

// SendBuffer transfers the block to the write queue on success.
// After a successful send, the write queue owns the block.
func (c *IoStreamChannel) SendBuffer(conn types.IoStreamConnection, block *buffer.StaticBufferBlock) error_code.ErrorType {
	return c.send(conn, block.UsedSpan(), block)
}

func (c *IoStreamChannel) send(conn types.IoStreamConnection, data []byte, block *buffer.StaticBufferBlock) error_code.ErrorType {
	if c.closed.Load() {
		return error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	}

	if conn == nil {
		return error_code.EN_ATBUS_ERR_CLOSING
	}

	ioConn, ok := conn.(*IoStreamConnection)
	if !ok || ioConn == nil || ioConn.channel != c || ioConn.closed.Load() {
		return error_code.EN_ATBUS_ERR_CLOSING
	}

	if ioConn.GetStatus() != IoStreamConnectionStatusConnected {
		return error_code.EN_ATBUS_ERR_CLOSING
	}

	// Check message size limit
	if c.conf.SendBufferLimitSize > 0 && uint64(len(data)) > c.conf.SendBufferLimitSize {
		return error_code.EN_ATBUS_ERR_INVALID_SIZE
	}

	frameSize := PackFrameSize(uint64(len(data)))
	headerSize := frameSize - len(data)
	frame := block.UsedSpanWithPrefix(headerSize)
	if frame != nil {
		packFrameHeader(data, frame[:headerSize])
	} else {
		frame = make([]byte, frameSize)
		packFrameHeader(data, frame[:headerSize])
		copy(frame[headerSize:], data)
	}

	if c.closed.Load() {
		return error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	}
	if ioConn.closed.Load() || ioConn.GetStatus() != IoStreamConnectionStatusConnected {
		return error_code.EN_ATBUS_ERR_CLOSING
	}

	// writeQueue is intentionally never closed; teardown signals via closedCh so
	// Send stays lock-free without risking a send-on-closed-channel panic.
	select {
	case <-ioConn.closedCh:
		return error_code.EN_ATBUS_ERR_CLOSING
	case <-c.ctx.Done():
		return error_code.EN_ATBUS_ERR_CHANNEL_CLOSING
	case ioConn.writeQueue <- frame:
		return error_code.EN_ATBUS_ERR_SUCCESS
	default:
		// Queue is full
		return error_code.EN_ATBUS_ERR_BUFF_LIMIT
	}
}

// Disconnect disconnects the specified connection.
func (c *IoStreamChannel) Disconnect(conn types.IoStreamConnection) error_code.ErrorType {
	if conn == nil {
		return error_code.EN_ATBUS_ERR_PARAMS
	}

	ioConn, ok := conn.(*IoStreamConnection)
	if !ok || ioConn == nil {
		return error_code.EN_ATBUS_ERR_PARAMS
	}

	return c.disconnectInternal(ioConn, false)
}

// Close closes the channel and all connections.
func (c *IoStreamChannel) Close() error_code.ErrorType {
	if c.closed.Swap(true) {
		return error_code.EN_ATBUS_ERR_SUCCESS
	}

	c.SetFlag(IoStreamChannelFlagClosing, true)

	// Cancel the context to stop all goroutines
	c.cancel()

	// Close all listeners
	c.mu.Lock()
	for addr, listener := range c.listeners {
		listener.Close()
		delete(c.listeners, addr)
	}
	// Release all address locks
	for addr, lockFile := range c.addressLocks {
		unlockFlockFile(lockFile)
		delete(c.addressLocks, addr)
	}

	// Detach the pool before closing transports or invoking callbacks.
	connections := make([]*IoStreamConnection, 0, len(c.connections))
	for _, conn := range c.connections {
		connections = append(connections, conn)
	}
	clear(c.connections)
	c.mu.Unlock()

	for _, conn := range connections {
		c.disconnectInternal(conn, true)
	}

	return error_code.EN_ATBUS_ERR_SUCCESS
}

// GetConnection returns all current connections.
func (c *IoStreamChannel) GetConnections() []*IoStreamConnection {
	c.mu.RLock()
	defer c.mu.RUnlock()

	connections := make([]*IoStreamConnection, 0, len(c.connections))
	for _, conn := range c.connections {
		connections = append(connections, conn)
	}
	return connections
}

// acceptLoop handles accepting new connections.
func (c *IoStreamChannel) acceptLoop(listener net.Listener, listenAddr *channel_utility.ChannelAddress) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			select {
			case <-c.ctx.Done():
				return
			default:
				// Log error but continue accepting
				continue
			}
		}

		// Check if channel is closing
		if c.closed.Load() {
			conn.Close()
			return
		}

		// Set TCP options
		c.setTCPOptions(conn)

		// Create connection wrapper with the actual remote address
		remoteAddr := conn.RemoteAddr().String()
		var parsedAddr *channel_utility.ChannelAddress

		// Determine the scheme based on the listener address
		switch listenAddr.Scheme {
		case "unix", "pipe":
			// Use platform-specific scheme: "pipe" on Windows, "unix" on Unix (matches C++ behavior)
			parsedAddr = channel_utility.MakeAddressFromComponents(pipeAcceptScheme(), remoteAddr, 0)
		default:
			// For TCP connections, parse the remote address
			host, port := parseHostPort(remoteAddr)
			parsedAddr = channel_utility.MakeAddressFromComponents(listenAddr.Scheme, host, port)
		}

		ioConn := c.createConnection(conn, parsedAddr, IoStreamConnectionFlagAccept)
		if ioConn == nil {
			return
		}

		// Fire accepted callback
		c.fireCallback(IoStreamCallbackEventTypeAccepted, ioConn, 0)

		// Start read goroutine
		go c.readLoop(ioConn)

		// Start write goroutine
		go c.writeLoop(ioConn)
	}
}

// readLoop handles reading data from a connection.
// Uses a two-phase approach matching C++ io_stream_on_recv_read_fn:
//   - Phase 1 (head): Small packets are parsed from a per-connection static buffer (readHead).
//   - Phase 2 (body): Large packets use a dynamically allocated buffer (readLargeFrame).
func (c *IoStreamChannel) readLoop(conn *IoStreamConnection) {
	defer func() {
		// Ensure the connection is fully torn down so writeLoop also exits
		c.disconnectInternal(conn, false)
	}()

	readBuf := make([]byte, DefaultReadBufferSize)

	for {
		// Check if we should stop
		select {
		case <-c.ctx.Done():
			return
		default:
		}

		if conn.closed.Load() || conn.GetStatus() != IoStreamConnectionStatusConnected {
			return
		}

		if conn.readLargeFrame != nil {
			// Phase 2 (body): the rest of a large frame goes straight into its buffer.
			if !c.readLargeFrameRest(conn) {
				return
			}
			continue
		}

		n, running := c.read(conn, readBuf)
		if n == 0 {
			if !running {
				return
			}
			continue
		}

		isFree := false
		incoming := readBuf[:n]

		// Feed incoming data to either the large frame buffer (body phase)
		// or the static head buffer (head phase).
		for len(incoming) > 0 {
			if conn.readLargeFrame != nil {
				// Phase 2 (body): feed data to the large frame buffer
				remaining := HashSize + conn.readLargeFrame.msgLen - conn.readLargeFrame.writePos
				copyLen := len(incoming)
				if copyLen > remaining {
					copyLen = remaining
				}
				conn.readLargeFrame.buffer = append(conn.readLargeFrame.buffer[:conn.readLargeFrame.writePos], incoming[:copyLen]...)
				conn.readLargeFrame.writePos += copyLen
				incoming = incoming[copyLen:]

				// Check if the large frame is complete
				if conn.readLargeFrame.writePos >= HashSize+conn.readLargeFrame.msgLen {
					if c.processCompleteLargeFrame(conn) {
						isFree = true
						break
					}
					conn.readLargeFrame = nil
				}
			} else {
				// Phase 1 (head): feed data to the static head buffer
				space := DataSmallSize - conn.readHead.len
				if space <= 0 {
					// Head buffer full but no frames could be parsed - data error
					isFree = true
					break
				}
				copyLen := len(incoming)
				if copyLen > space {
					copyLen = space
				}
				copy(conn.readHead.buffer[conn.readHead.len:], incoming[:copyLen])
				conn.readHead.len += copyLen
				incoming = incoming[copyLen:]

				// Parse complete frames from the head buffer
				if c.processReadHeadFrames(conn) {
					isFree = true
					break
				}
				// processReadHeadFrames may have set conn.readLargeFrame,
				// so loop back to feed remaining incoming data to the correct target.
			}
		}

		if isFree || !running {
			return
		}
	}
}

// read fills buf from the connection and handles the errors of the read loop. It returns how
// many bytes were read and false when the read loop has to stop.
func (c *IoStreamChannel) read(conn *IoStreamConnection, buf []byte) (int, bool) {
	// Set read deadline based on context
	if deadline, ok := c.ctx.Deadline(); ok {
		conn.conn.SetReadDeadline(deadline)
	}

	n, err := conn.conn.Read(buf)
	if n > 0 {
		atomic.StoreUint64(&conn.readEgainCount, 0)
	}
	if err != nil {
		if errors.Is(err, io.EOF) || isPeerReset(err) {
			if !c.closed.Load() && conn.GetStatus() == IoStreamConnectionStatusConnected {
				conn.peerClosed.Store(true)
			}
			return n, false
		}
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			// Timeout, check context and continue
			select {
			case <-c.ctx.Done():
				return n, false
			default:
				if n > 0 {
					return n, true
				}
				egainCount := atomic.AddUint64(&conn.readEgainCount, 1)
				atomic.AddUint64(&c.statisticReadNetEgainCount, 1)
				if egainCount > c.conf.MaxReadNetEgainCount {
					return 0, false
				}
			}
			return 0, true
		}
		// Other error, disconnect
		return n, false
	}
	return n, true
}

// readLargeFrameRest reads the rest of the large frame in progress into its own buffer and
// hands the frame over once it is complete. The bytes do not pass through the read buffer:
// that would cost a copy of every byte of the frame. It returns false when the read loop has
// to stop.
func (c *IoStreamChannel) readLargeFrameRest(conn *IoStreamConnection) bool {
	lf := conn.readLargeFrame
	end := HashSize + lf.msgLen
	if lf.writePos == len(lf.buffer) {
		// Use the reserved space first. Grow only after the reader fills it.
		if cap(lf.buffer) > lf.writePos {
			lf.buffer = lf.buffer[:min(cap(lf.buffer), end)]
		} else {
			grow := min(end-lf.writePos, DefaultReadBufferSize)
			lf.buffer = append(lf.buffer, make([]byte, grow)...)
		}
	}

	n, running := c.read(conn, lf.buffer[lf.writePos:])
	lf.writePos += n
	if lf.writePos >= end {
		if c.processCompleteLargeFrame(conn) {
			return false
		}
		conn.readLargeFrame = nil
	}
	return running
}

// processReadHeadFrames parses complete frames from the per-connection static head buffer.
// Small frames (total framed size <= DataSmallSize) are dispatched directly from the head
// buffer. When a large frame header is detected (payload won't fit in the head buffer),
// a dynamic buffer is allocated and the transition to body phase is initiated.
// Returns true if the connection should be forcibly closed.
func (c *IoStreamChannel) processReadHeadFrames(conn *IoStreamConnection) bool {
	isFree := false
	buffStart := 0
	buffLeftLen := conn.readHead.len

	for buffLeftLen > HashSize {
		// Try to read varint payload length
		msgLen, vintSize := buffer.ReadVint(conn.readHead.buffer[buffStart+HashSize : buffStart+buffLeftLen])
		if vintSize == 0 {
			// Incomplete varint, need more data
			break
		}

		if msgLen > uint64(math.MaxInt-HashSize-vintSize) {
			atomic.AddUint64(&conn.checkBlockSizeFailedCount, 1)
			atomic.AddUint64(&c.statisticCheckBlockSizeFailedCount, 1)
			return true
		}
		totalFrameSize := HashSize + vintSize + int(msgLen)

		if buffLeftLen >= totalFrameSize {
			// Complete frame in head buffer - process it directly
			payloadStart := buffStart + HashSize + vintSize
			payload := conn.readHead.buffer[payloadStart : payloadStart+int(msgLen)]

			expectedHash := binary.LittleEndian.Uint32(conn.readHead.buffer[buffStart:])
			if c.deliverFrame(conn, expectedHash, payload, false) {
				isFree = true
			}

			buffStart += totalFrameSize
			buffLeftLen -= totalFrameSize
		} else if totalFrameSize <= DataSmallSize {
			break
		} else {
			// Frame exceeds static head buffer capacity - use large frame path.
			// The receive pool bounds frame storage. The per-message limit is
			// reported to callbacks once the entire payload has arrived.
			largeBufSize := HashSize + int(msgLen)
			if c.conf.ReceiveBufferMaxSize > 0 && uint64(largeBufSize) > c.conf.ReceiveBufferMaxSize {
				atomic.AddUint64(&conn.checkBlockSizeFailedCount, 1)
				atomic.AddUint64(&c.statisticCheckBlockSizeFailedCount, 1)
				c.fireReceived(conn, int32(error_code.EN_ATBUS_ERR_INVALID_SIZE), conn.readHead.buffer[buffStart:buffStart+buffLeftLen], false)
				return true
			}
			remainingPayloadBytes := buffLeftLen - HashSize - vintSize
			capacity := largeBufSize
			if c.conf.ReceiveBufferLimitSize > 0 && msgLen > c.conf.ReceiveBufferLimitSize {
				// Grow an oversized frame only as bytes arrive from the peer.
				capacity = HashSize + remainingPayloadBytes
			}
			largeBuf := make([]byte, HashSize+remainingPayloadBytes, capacity)

			// Copy hash from head buffer
			copy(largeBuf[0:HashSize],
				conn.readHead.buffer[buffStart:buffStart+HashSize])

			// Copy remaining payload data from head buffer (data after the varint)
			if remainingPayloadBytes > 0 {
				copy(largeBuf[HashSize:],
					conn.readHead.buffer[buffStart+HashSize+vintSize:buffStart+buffLeftLen])
			}

			conn.readLargeFrame = &readLargeFrameState{
				buffer:   largeBuf,
				writePos: HashSize + remainingPayloadBytes,
				msgLen:   int(msgLen),
			}

			buffStart += buffLeftLen
			buffLeftLen = 0
			break
		}
	}

	// Compact: move leftover data to the front of the head buffer
	if buffStart > 0 && buffLeftLen > 0 {
		copy(conn.readHead.buffer[:], conn.readHead.buffer[buffStart:buffStart+buffLeftLen])
	}
	conn.readHead.len = buffLeftLen

	return isFree
}

// processCompleteLargeFrame processes a fully assembled large frame from the dynamic buffer.
// Returns true if the connection should be forcibly closed.
func (c *IoStreamChannel) processCompleteLargeFrame(conn *IoStreamConnection) bool {
	lf := conn.readLargeFrame
	if lf == nil {
		return false
	}

	return c.deliverFrame(conn, binary.LittleEndian.Uint32(lf.buffer[:HashSize]), lf.buffer[HashSize:HashSize+lf.msgLen], true)
}

func (c *IoStreamChannel) deliverFrame(conn *IoStreamConnection, expectedHash uint32, payload []byte, owned bool) bool {
	actualHash := CalculateHash(payload)

	if actualHash != expectedHash {
		count := atomic.AddUint64(&conn.checkHashFailedCount, 1)
		atomic.AddUint64(&c.statisticCheckHashFailedCount, 1)
		if count > c.conf.MaxReadCheckHashFailedCount {
			return true
		}
		return false
	}

	if c.conf.ReceiveBufferLimitSize > 0 && uint64(len(payload)) > c.conf.ReceiveBufferLimitSize {
		count := atomic.AddUint64(&conn.checkBlockSizeFailedCount, 1)
		atomic.AddUint64(&c.statisticCheckBlockSizeFailedCount, 1)
		c.fireReceived(conn, int32(error_code.EN_ATBUS_ERR_INVALID_SIZE), payload, owned)
		return count > c.conf.MaxReadCheckBlockSizeFailedCount
	}

	// Fire received callback
	c.fireReceived(conn, 0, payload, owned)
	return false
}

// fireReceived hands a received payload to the callbacks. owned tells them whether it has a
// buffer of its own that they may keep, see IoStreamCallbackFunc.
func (c *IoStreamChannel) fireReceived(conn *IoStreamConnection, status int32, payload []byte, owned bool) {
	c.fireCallbackWithData(IoStreamCallbackEventTypeReceived, conn, status, payload, owned)
}

// writeLoop handles writing data to a connection.
// Implements small-write merging matching C++ io_stream_try_write:
// when multiple small frames are queued, they are merged into a single
// write syscall to reduce overhead.
func (c *IoStreamChannel) writeLoop(conn *IoStreamConnection) {
	defer func() {
		c.disconnectRun(conn)
	}()

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-conn.closedCh:
			return
		case data := <-conn.writeQueue:
			if conn.closed.Load() {
				return
			}

			if !c.writeQueuedFrames(conn, data) {
				return
			}

			// if in disconnecting status and there is no more data to write, close it
			// (matches C++ io_stream_on_written_fn behavior)
			if conn.GetStatus() == IoStreamConnectionStatusDisconnecting {
				c.drainRemainingWrites(conn)
				return
			}
		case <-conn.disconnectCh:
			// Graceful disconnect signal: drain remaining writes then close
			c.drainRemainingWrites(conn)
			return
		}
	}
}

// writeFrameAndNotify writes a single frame to the connection and fires the written callback.
// Returns false on write error.
func (c *IoStreamChannel) writeFrameAndNotify(conn *IoStreamConnection, data []byte) bool {
	conn.SetFlag(IoStreamConnectionFlagWriting, true)
	payload := extractFramePayload(data)

	// Write the frame
	written := 0
	for written < len(data) {
		n, err := conn.conn.Write(data[written:])
		if err != nil {
			conn.SetFlag(IoStreamConnectionFlagWriting, false)
			c.fireCallbackWithData(IoStreamCallbackEventTypeWritten, conn, int32(error_code.EN_ATBUS_ERR_WRITE_FAILED), payload, false)
			return false
		}
		written += n
	}

	conn.SetFlag(IoStreamConnectionFlagWriting, false)

	// Fire written callback - extract payload from frame for callback
	// Frame format: [hash:4][varint:N][payload]
	c.fireCallbackWithData(IoStreamCallbackEventTypeWritten, conn, 0, payload, false)

	return true
}

func (c *IoStreamChannel) writeQueuedFrames(conn *IoStreamConnection, first []byte) bool {
	if len(first) > DataSmallSize || len(conn.writeQueue) == 0 {
		return c.writeFrameAndNotify(conn, first)
	}
	frames := [][]byte{first}
	totalSize := len(first)
	var next []byte

collect:
	for totalSize < MergeBufferMaxSize && !conn.closed.Load() {
		select {
		case <-conn.closedCh:
			break collect
		case data := <-conn.writeQueue:
			if len(data) > MergeBufferMaxSize-totalSize {
				next = data
				break collect
			}
			frames = append(frames, data)
			totalSize += len(data)
		default:
			break collect
		}
	}
	var written bool
	if len(frames) == 1 {
		written = c.writeFrameAndNotify(conn, first)
	} else {
		written = c.writeMergedFramesAndNotify(conn, frames)
	}
	if next == nil {
		return written
	}
	// The first frame that did not fit has already left the queue.
	if !written {
		c.fireCallbackWithData(IoStreamCallbackEventTypeWritten, conn, int32(error_code.EN_ATBUS_ERR_WRITE_FAILED), extractFramePayload(next), false)
		return false
	}
	return c.writeFrameAndNotify(conn, next)
}

// writeMergedFramesAndNotify writes merged frames and reports completion after the last byte.
// This matches the C++ io_stream_try_write small-buffer merge optimization.
func (c *IoStreamChannel) writeMergedFramesAndNotify(conn *IoStreamConnection, frames [][]byte) bool {
	conn.SetFlag(IoStreamConnectionFlagWriting, true)

	// Merge into the scratch buffer of the connection: it is grown once and reused since.
	totalSize := 0
	for _, f := range frames {
		totalSize += len(f)
	}

	merged := conn.writeMergeBuf[:0]
	if cap(merged) < totalSize {
		merged = make([]byte, 0, totalSize)
	}
	for _, f := range frames {
		merged = append(merged, f...)
	}
	conn.writeMergeBuf = merged[:0]

	// Write merged buffer in one syscall
	written := 0
	for written < len(merged) {
		n, err := conn.conn.Write(merged[written:])
		if err != nil {
			conn.SetFlag(IoStreamConnectionFlagWriting, false)
			for _, frame := range frames {
				c.fireCallbackWithData(IoStreamCallbackEventTypeWritten, conn, int32(error_code.EN_ATBUS_ERR_WRITE_FAILED), extractFramePayload(frame), false)
			}
			return false
		}
		written += n
	}

	conn.SetFlag(IoStreamConnectionFlagWriting, false)

	c.notifyMergedWrite(conn, frames)
	return true
}

func (c *IoStreamChannel) notifyMergedWrite(conn *IoStreamConnection, frames [][]byte) {
	channelSingle, channelBatch := c.eventHandleSet.GetWrittenCallbacks()
	connSingle, connBatch := conn.eventHandleSet.GetWrittenCallbacks()
	// Keep per-frame channel/connection ordering when a per-frame observer needs it.
	if (channelBatch == nil && connBatch == nil) ||
		(channelSingle != nil && connSingle != nil && (channelBatch == nil || connBatch == nil)) {
		for _, frame := range frames {
			c.fireCallbackWithData(IoStreamCallbackEventTypeWritten, conn, 0, extractFramePayload(frame), false)
		}
		return
	}

	c.activeCallbacks.Add(1)
	defer c.activeCallbacks.Add(-1)
	notify := func(single IoStreamCallbackFunc, batch func(types.IoStreamConnection, []int, int)) {
		if batch == nil {
			if single != nil {
				for _, frame := range frames {
					single(c, conn, 0, extractFramePayload(frame), false)
				}
			}
			return
		}
		sizes := make([]int, len(frames))
		total := 0
		for i, frame := range frames {
			sizes[i] = len(extractFramePayload(frame))
			total += sizes[i]
		}
		batch(conn, sizes, total)
	}
	notify(channelSingle, channelBatch)
	notify(connSingle, connBatch)
}

func extractFramePayload(frame []byte) []byte {
	if len(frame) <= HashSize {
		return nil
	}

	payloadLen, headerSize, _ := TryUnpackFrameHeader(frame)
	if headerSize <= 0 || len(frame) < headerSize+int(payloadLen) {
		return nil
	}

	return frame[headerSize : headerSize+int(payloadLen)]
}

// drainRemainingWrites drains all pending write data from the queue, writing each frame.
// This is called during graceful disconnect to flush buffered data before closing.
func (c *IoStreamChannel) drainRemainingWrites(conn *IoStreamConnection) {
	for {
		if conn.closed.Load() {
			return
		}
		select {
		case <-conn.closedCh:
			return
		case data := <-conn.writeQueue:
			if conn.closed.Load() {
				return
			}
			if !c.writeFrameAndNotify(conn, data) {
				return
			}
		default:
			return
		}
	}
}

// createConnection creates a new IoStreamConnection wrapper.
func (c *IoStreamChannel) createConnection(conn net.Conn, addr *channel_utility.ChannelAddress, flag IoStreamConnectionFlag) *IoStreamConnection {
	ioConn := &IoStreamConnection{
		channel:           c,
		conn:              conn,
		address:           addr,
		readBufferManager: buffer.NewBufferManager(),
		writeQueue:        make(chan []byte, DefaultWriteQueueSize),
		disconnectCh:      make(chan struct{}),
		closedCh:          make(chan struct{}),
	}
	ioConn.status.Store(int32(IoStreamConnectionStatusConnected))
	ioConn.flags.Store(uint32(flag))

	// Configure buffer manager
	if c.conf.ReceiveBufferMaxSize > 0 {
		ioConn.readBufferManager.SetLimit(int(c.conf.ReceiveBufferMaxSize), 0)
	}

	c.mu.Lock()
	if c.closed.Load() {
		c.mu.Unlock()
		conn.Close()
		return nil
	}
	c.connections[conn] = ioConn
	c.mu.Unlock()

	return ioConn
}

// disconnectInternal initiates disconnection of a connection.
//
// When force=false (user's Disconnect(), readLoop exit), if a write is in progress
// (kWriting flag set), the actual shutdown is deferred — writeLoop will complete pending
// writes and then call disconnectRun. This matches C++ io_stream_disconnect_internal behavior.
//
// When force=true (channel Close()), shutdown proceeds immediately regardless of
// pending writes.
func (c *IoStreamChannel) disconnectInternal(conn *IoStreamConnection, force bool) error_code.ErrorType {
	if conn == nil {
		return error_code.EN_ATBUS_ERR_PARAMS
	}

	for {
		curStatus := conn.GetStatus()
		if curStatus != IoStreamConnectionStatusConnected && curStatus != IoStreamConnectionStatusCreated {
			if force {
				// Force close even if already disconnecting
				return c.disconnectRun(conn)
			}
			return error_code.EN_ATBUS_ERR_SUCCESS
		}
		if conn.status.CompareAndSwap(int32(curStatus), int32(IoStreamConnectionStatusDisconnecting)) {
			break
		}
	}

	// if there is any writing data, closing this connection later
	// (matches C++ io_stream_disconnect_internal: defer if kWriting && !force)
	if !force && conn.GetFlag(IoStreamConnectionFlagWriting) {
		return error_code.EN_ATBUS_ERR_SUCCESS
	}

	if !force {
		// Signal writeLoop to drain remaining writes and close gracefully
		conn.disconnectOnce.Do(func() {
			close(conn.disconnectCh)
		})
		return error_code.EN_ATBUS_ERR_SUCCESS
	}

	return c.disconnectRun(conn)
}

// disconnectRun performs the actual connection teardown.
// It is idempotent — protected by conn.closed atomic swap.
// This matches C++ io_stream_disconnect_run + io_stream_shutdown_connection + on_close callback.
func (c *IoStreamChannel) disconnectRun(conn *IoStreamConnection) error_code.ErrorType {
	if conn.closed.Swap(true) {
		return error_code.EN_ATBUS_ERR_SUCCESS
	}

	conn.SetFlag(IoStreamConnectionFlagClosing, true)
	close(conn.closedCh)

	// Close the underlying connection
	if conn.conn != nil {
		conn.conn.Close()
	}

	// Remove from connections map
	c.mu.Lock()
	delete(c.connections, conn.conn)
	c.mu.Unlock()

	conn.SetStatus(IoStreamConnectionStatusDisconnected)

	// Fire disconnected callback
	c.fireCallback(IoStreamCallbackEventTypeDisconnected, conn, 0)

	return error_code.EN_ATBUS_ERR_SUCCESS
}

// resolveAddress normalizes transport names before platform-specific network selection.
func (c *IoStreamChannel) resolveAddress(addr *channel_utility.ChannelAddress) (network string, address string) {
	scheme := strings.ToLower(addr.Scheme)

	switch scheme {
	case "atcp", "ipv4", "ipv6":
		if strings.Contains(addr.Host, ":") {
			return "tcp6", fmt.Sprintf("[%s]:%d", addr.Host, addr.Port)
		} else {
			return "tcp4", fmt.Sprintf("%s:%d", addr.Host, addr.Port)
		}
	case "dns":
		// DNS uses regular TCP, Go's net package handles DNS resolution
		return "tcp", fmt.Sprintf("%s:%d", addr.Host, addr.Port)
	case "unix", "pipe":
		return "pipe", addr.Host
	default:
		return "", ""
	}
}

// setTCPOptions sets TCP socket options.
func (c *IoStreamChannel) setTCPOptions(conn net.Conn) {
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}

	if c.conf.NoDelay {
		tcpConn.SetNoDelay(true)
	}

	if c.conf.Keepalive > 0 {
		tcpConn.SetKeepAlive(true)
		tcpConn.SetKeepAlivePeriod(c.conf.Keepalive)
	}
}

// fireCallback fires a callback event that carries no data.
func (c *IoStreamChannel) fireCallback(eventType IoStreamCallbackEventType, conn *IoStreamConnection, status int32) {
	c.fireCallbackWithData(eventType, conn, status, nil, false)
}

// fireCallbackWithData fires a callback event with its data and tells the callbacks whether
// they own it, see IoStreamCallbackFunc.
func (c *IoStreamChannel) fireCallbackWithData(eventType IoStreamCallbackEventType, conn *IoStreamConnection, status int32, data []byte, owned bool) {
	if eventType < 0 || eventType >= IoStreamCallbackEventTypeMax {
		return
	}

	c.activeCallbacks.Add(1)
	defer c.activeCallbacks.Add(-1)

	// Channel-level callback
	channelCallback := c.eventHandleSet.GetCallback(eventType)
	connData := data
	var connCallback IoStreamCallbackFunc
	if owned && conn != nil {
		// Both recipients may keep the payload as soon as their callback starts.
		connCallback = conn.eventHandleSet.GetCallback(eventType)
		if channelCallback != nil && connCallback != nil {
			connData = bytes.Clone(data)
		}
	}
	if channelCallback != nil {
		channelCallback(c, conn, status, data, owned)
	}

	// Connection-level callback
	if conn != nil && !owned {
		connCallback = conn.eventHandleSet.GetCallback(eventType)
	}
	if connCallback != nil {
		connCallback(c, conn, status, connData, owned)
	}
}

// parseHostPort parses a host:port string.
func parseHostPort(addr string) (host string, port int) {
	// Handle IPv6 addresses like [::1]:8080
	if strings.HasPrefix(addr, "[") {
		closeBracket := strings.LastIndex(addr, "]")
		if closeBracket > 0 {
			host = addr[1:closeBracket]
			if len(addr) > closeBracket+2 && addr[closeBracket+1] == ':' {
				fmt.Sscanf(addr[closeBracket+2:], "%d", &port)
			}
			return
		}
	}

	// Regular host:port
	lastColon := strings.LastIndex(addr, ":")
	if lastColon > 0 {
		host = addr[:lastColon]
		fmt.Sscanf(addr[lastColon+1:], "%d", &port)
	} else {
		host = addr
	}
	return
}

// Ensure IoStreamChannel implements types.IoStreamChannel
var _ types.IoStreamChannel = (*IoStreamChannel)(nil)
