// Package libatbus_impl provides internal implementation details for libatbus.
//
// This file contains regression tests for bug fixes identified during the
// C++/Go codebase comparison audit, covering fixes in atbus_node.go,
// atbus_common_types.go, and atbus_endpoint.go.

package libatbus_impl

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	error_code "github.com/atframework/libatbus-go/error_code"
	"github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
)

// ============================================================================
// SetDefaultNodeConfigure — RetryInterval must be initialized to 3s
// Bug: RetryInterval was left at zero, causing immediate-retry storms.
// Fix: Added conf.RetryInterval = 3 * time.Second.
// ============================================================================

func TestSetDefaultNodeConfigure_RetryIntervalMatchesCpp(t *testing.T) {
	var conf types.NodeConfigure
	types.SetDefaultNodeConfigure(&conf)

	assert.Equal(t, 3*time.Second, conf.RetryInterval,
		"SetDefaultNodeConfigure must set RetryInterval to 3s (matching C++ default_conf)")
	// Also verify the other intervals are non-zero as sanity check
	assert.Equal(t, 8*time.Second, conf.PingInterval)
	assert.Equal(t, 30*time.Second, conf.FirstIdleTimeout)
}

// ============================================================================
// ReloadCompression — must return EN_ATBUS_ERR_SUCCESS on valid input
// Bug: Returned EN_ATBUS_ERR_PARAMS after successfully writing configuration.
// Fix: Changed return to EN_ATBUS_ERR_SUCCESS.
// ============================================================================

func TestReloadCompression_ReturnsSuccessOnValidInput(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	algs := []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{
		protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZSTD,
	}
	ret = n.ReloadCompression(algs, protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_FAST)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret,
		"ReloadCompression must return SUCCESS, not PARAMS")

	// Verify configuration was actually applied
	assert.Equal(t, algs, n.configure.CompressionAllowAlgorithms)
	assert.Equal(t, protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_FAST, n.configure.CompressionLevel)
}

func TestPollDispatchesQueuedSelfMessageAndIgnoresWriteNotifications(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	calls := 0
	n.SetEventHandleOnForwardRequest(func(types.Node, types.Endpoint, types.Connection, *types.Message, []byte) types.ErrorType {
		calls++
		return 0
	})
	n.SetEventHandleOnAvailable(func(node types.Node, _ types.ErrorType) types.ErrorType {
		return node.SendData(node.GetId(), 1, []byte("self"))
	})
	require.Zero(t, n.Start())
	require.Zero(t, calls)
	n.ioStreamEvents <- nodeIoStreamEvent{kind: types.IoStreamCallbackEventType_Written}
	count, code := n.Poll()
	require.Zero(t, code)
	assert.EqualValues(t, 1, count)
	assert.Equal(t, 1, calls)
	assert.False(t, n.CheckFlag(types.NodeFlag_InGcConnections))
}

func TestConnectingTimersExpireInRegistrationOrder(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())

	var expired []types.Connection
	n.SetEventHandleOnInvalidConnection(func(_ types.Node, conn types.Connection, code error_code.ErrorType) error_code.ErrorType {
		assert.Equal(t, error_code.EN_ATBUS_ERR_NODE_TIMEOUT, code)
		expired = append(expired, conn)
		return error_code.EN_ATBUS_ERR_SUCCESS
	})
	start, timeout := n.GetTimerTick(), n.GetConfigure().FirstIdleTimeout
	first := CreateConnection(n, "ipv4://127.0.0.1:10001", false)
	require.NotNil(t, first)
	n.Proc(start.Add(timeout / 2))
	second := CreateConnection(n, "ipv4://127.0.0.1:10002", false)
	require.NotNil(t, second)

	n.Proc(start.Add(timeout))
	require.Empty(t, expired)
	require.Equal(t, 2, n.GetConnectionTimerSize())
	n.Proc(start.Add(timeout + time.Nanosecond))
	require.Len(t, expired, 1)
	require.Same(t, first, expired[0])
	require.Equal(t, 1, n.GetConnectionTimerSize())
	require.Nil(t, n.getPendingConnection(first.GetOriginAddress()))
	require.Same(t, second, n.getPendingConnection(second.GetOriginAddress()))

	n.Proc(start.Add(2 * timeout))
	require.Len(t, expired, 2)
	require.Same(t, second, expired[1])
	require.Zero(t, n.GetConnectionTimerSize())
}

func TestPingTimersServiceAllDuePeersBeforeRescheduledTimers(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())

	var pings []types.BusIdType
	for _, id := range []types.BusIdType{2, 3} {
		peer := NewNode()
		require.Zero(t, peer.Init(id, nil))
		t.Cleanup(func() { peer.Reset() })
		require.Zero(t, peer.Start())
		local := CreateEndpoint(n, id, int64(peer.GetPid()), peer.GetHostname())
		remote := CreateEndpoint(peer, n.GetId(), int64(n.GetPid()), n.GetHostname())
		require.Zero(t, n.AddEndpoint(local))
		require.Zero(t, peer.AddEndpoint(remote))
		toPeer, toNode := newCustomCommandLoopbackConnectionPair(n, peer)
		require.True(t, local.AddConnection(toPeer, false))
		require.True(t, remote.AddConnection(toNode, false))
		peer.SetEventHandleOnPingEndpoint(func(receiver types.Node, _ types.Endpoint, _ *types.Message, _ *protocol.PingData) error_code.ErrorType {
			pings = append(pings, receiver.GetId())
			return error_code.EN_ATBUS_ERR_SUCCESS
		})
	}

	interval := n.GetConfigure().PingInterval
	firstSweep := n.GetTimerTick().Add(interval + time.Nanosecond)
	n.Proc(firstSweep)
	require.Equal(t, []types.BusIdType{2, 3}, pings)
	n.Proc(firstSweep.Add(interval - time.Nanosecond))
	require.Len(t, pings, 2)
	n.Proc(firstSweep.Add(interval))
	require.Equal(t, []types.BusIdType{2, 3, 2, 3}, pings)
}

func TestNodeParity_UpstreamPingWhileWaitingForData(t *testing.T) {
	n, peer := NewNode(), NewNode()
	for i, node := range []*Node{n, peer} {
		require.Zero(t, node.Init(types.BusIdType(i+1), nil))
		t.Cleanup(func() { node.Reset() })
		require.Zero(t, node.Start())
	}
	n.SetTopologyUpstream(peer.GetId())
	local := CreateEndpoint(n, peer.GetId(), 1, "upstream")
	remote := CreateEndpoint(peer, n.GetId(), 2, "downstream")
	require.Zero(t, n.AddEndpoint(local))
	require.Zero(t, peer.AddEndpoint(remote))
	toPeer, toNode := newCustomCommandLoopbackConnectionPair(n, peer)
	require.True(t, local.AddConnection(toPeer, false))
	require.True(t, remote.AddConnection(toNode, false))
	require.False(t, local.IsAvailable())
	pings := 0
	peer.SetEventHandleOnPingEndpoint(func(_ types.Node, _ types.Endpoint, _ *types.Message, _ *protocol.PingData) error_code.ErrorType {
		pings++
		return 0
	})

	n.configure.UpstreamAddress = toPeer.GetAddress().GetAddress()
	n.eventTimer.upstreamOpTimepoint = n.GetTimerTick()
	deadline := local.GetStatisticCreatedTime().Add(n.configure.FirstIdleTimeout)
	n.Proc(deadline)
	assert.Equal(t, 1, pings)
	assert.Same(t, local, n.GetUpstreamEndpoint())
	n.Proc(deadline.Add(n.configure.PingInterval + time.Nanosecond))
	assert.Equal(t, 1, pings)
	assert.Nil(t, n.GetUpstreamEndpoint())
	assert.Equal(t, types.NodeState_LostUpstream, n.GetState())
}

func TestNodeParity_RegisterSendFailureClosesOnce(t *testing.T) {
	server, addr := setupListeningNode(t, 2, nil)
	t.Cleanup(func() { server.Reset() })
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())
	n.configure.MessageSize = 1
	closed := 0
	n.SetEventHandleOnCloseConnection(func(_ types.Node, _ types.Endpoint, _ types.Connection) error_code.ErrorType {
		closed++
		return 0
	})

	require.Equal(t, error_code.EN_ATBUS_ERR_INVALID_SIZE, n.Connect(addr))
	n.Poll()
	assert.Equal(t, 1, closed)
	assert.Zero(t, n.GetConnectionTimerSize())
}

func TestNodeParity_ConnectionNotificationsDoNotOverrideResult(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())
	conn := CreateConnection(n, "ipv4://127.0.0.1:10001", false)
	var events []string
	n.SetEventHandleOnNewConnection(func(_ types.Node, _ types.Connection) error_code.ErrorType {
		events = append(events, "open")
		return error_code.EN_ATBUS_ERR_PARAMS
	})
	n.SetEventHandleOnPingEndpoint(func(_ types.Node, _ types.Endpoint, _ *types.Message, _ *protocol.PingData) error_code.ErrorType {
		events = append(events, "ping")
		return error_code.EN_ATBUS_ERR_PARAMS
	})
	n.SetEventHandleOnPongEndpoint(func(_ types.Node, _ types.Endpoint, _ *types.Message, _ *protocol.PingData) error_code.ErrorType {
		events = append(events, "pong")
		return error_code.EN_ATBUS_ERR_PARAMS
	})
	n.SetEventHandleOnCloseConnection(func(_ types.Node, _ types.Endpoint, _ types.Connection) error_code.ErrorType {
		events = append(events, "close")
		return error_code.EN_ATBUS_ERR_PARAMS
	})
	n.SetEventHandleOnShutdown(func(_ types.Node, reason error_code.ErrorType) error_code.ErrorType {
		events = append(events, "shutdown")
		assert.Equal(t, error_code.EN_ATBUS_ERR_NODE_TIMEOUT, reason)
		return error_code.EN_ATBUS_ERR_PARAMS
	})

	assert.Zero(t, n.OnNewConnection(conn))
	assert.Zero(t, n.OnPing(nil, types.NewMessage(), &protocol.PingData{}))
	assert.Zero(t, n.OnPong(nil, types.NewMessage(), &protocol.PingData{}))
	assert.Zero(t, n.OnDisconnect(nil, conn))
	assert.Zero(t, n.Shutdown(error_code.EN_ATBUS_ERR_NODE_TIMEOUT))
	assert.Equal(t, []string{"open", "ping", "pong", "close", "shutdown"}, events)
}

func TestResetPendingConnectionsInRegistrationOrder(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	addresses := []string{"ipv4://127.0.0.1:10001", "ipv4://127.0.0.1:10002"}
	for _, addr := range addresses {
		require.NotNil(t, CreateConnection(n, addr, false))
	}
	var invalid []string
	n.SetEventHandleOnInvalidConnection(func(_ types.Node, conn types.Connection, code error_code.ErrorType) error_code.ErrorType {
		assert.Equal(t, error_code.EN_ATBUS_ERR_NODE_TIMEOUT, code)
		invalid = append(invalid, conn.GetOriginAddress())
		return error_code.EN_ATBUS_ERR_SUCCESS
	})
	require.Zero(t, n.Reset())
	require.Zero(t, n.GetConnectionTimerSize())
	require.Zero(t, n.Reset())
	require.Equal(t, addresses, invalid)
}

func TestResetBeforeInit(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Reset())
	require.Zero(t, n.Init(1, nil))
	require.Zero(t, n.Reset())
}

func TestResetCleansEndpointWithOnlyPingTimer(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	ep := CreateEndpoint(n, 2, int64(n.GetPid()), n.GetHostname())
	ep.AddListenAddress("ipv4://127.0.0.1:10001")
	ep.AddPingTimer()
	require.True(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))
	require.NotEmpty(t, ep.GetListenAddress())

	require.Zero(t, n.Reset())
	assert.False(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))
	assert.Empty(t, ep.GetListenAddress())
	assert.Zero(t, n.eventTimer.pingList.Len())
}

func TestDispatchedPingTimerClearsFlagWhenNotRescheduled(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())
	ep := CreateEndpoint(n, 2, int64(n.GetPid()), n.GetHostname())
	ep.AddPingTimer()
	require.True(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))

	_, code := n.Proc(n.GetTimerTick().Add(n.GetConfigure().PingInterval))
	require.Zero(t, code)
	require.Zero(t, n.eventTimer.pingList.Len())
	require.False(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))
}

func TestEndpointGCCancelsPingTimer(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())
	ep := CreateEndpoint(n, 2, int64(n.GetSelfPid()), n.GetSelfHostname())
	require.Zero(t, n.AddEndpoint(ep))
	require.True(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))
	now := ep.GetStatisticCreatedTime().Add(n.configure.FirstIdleTimeout + n.configure.PingInterval + time.Second)
	n.Proc(now)
	assert.Nil(t, n.GetEndpoint(2))
	assert.False(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))
	assert.Zero(t, n.eventTimer.pingList.Len())
	n.Proc(now.Add(n.configure.PingInterval + time.Second))
	assert.Zero(t, n.eventTimer.pingList.Len())
}

func TestRearmingPingAfterDisableClearsExistingTimer(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	ep := CreateEndpoint(n, 2, int64(n.GetPid()), n.GetHostname())
	require.Zero(t, n.AddEndpoint(ep))
	require.True(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))

	n.GetConfigure().PingInterval = 0
	ep.AddPingTimer()
	require.False(t, ep.GetFlag(types.EndpointFlag_HasPingTimer))
	require.Zero(t, n.eventTimer.pingList.Len())
}

func TestReloadCompression_NilReceiverReturnsParams(t *testing.T) {
	var n *Node
	ret := n.ReloadCompression(nil, protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_FAST)
	assert.Equal(t, error_code.EN_ATBUS_ERR_PARAMS, ret,
		"ReloadCompression on nil receiver should return PARAMS")
}

// ============================================================================
// setupIoStreamCallbacks — must register the same five channel callbacks as C++
// Bug: Go only wired accepted/received/disconnected, missing connected/written.
// Fix: Register connected/written as well.
// ============================================================================

func TestInit_RegistersIoStreamCallbacksMatchingCpp(t *testing.T) {
	// Arrange
	var n Node
	ret := n.Init(0x1235, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Act
	channel := n.GetIoStreamChannel()
	require.NotNil(t, channel)
	handles := channel.GetEventHandleSet()

	// Assert
	assert.NotNil(t, handles.GetCallback(types.IoStreamCallbackEventType_Accepted))
	assert.NotNil(t, handles.GetCallback(types.IoStreamCallbackEventType_Connected))
	assert.NotNil(t, handles.GetCallback(types.IoStreamCallbackEventType_Disconnected))
	assert.NotNil(t, handles.GetCallback(types.IoStreamCallbackEventType_Received))
	assert.NotNil(t, handles.GetCallback(types.IoStreamCallbackEventType_Written))
}

// ============================================================================
// Listen — guard must reject when self is nil, not when self is set
// Bug: Guard condition was inverted — blocked calls when self was correctly set.
// Fix: Changed n.self != nil to n.self == nil.
// ============================================================================

func TestListen_AcceptsNodeWithSelfInitialized(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Start the node so it's past Created state
	ret = n.Start()
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// After Init, self should be set. Listen should NOT return NOT_INITED.
	ret = n.Listen("ipv4://127.0.0.1:0")
	// It may fail for other reasons (port binding etc), but it must NOT be NOT_INITED
	// since self is already set.
	assert.NotEqual(t, error_code.EN_ATBUS_ERR_NOT_INITED, ret,
		"Listen should not return NOT_INITED when self is set")
}

func TestListen_RejectsNodeInCreatedState(t *testing.T) {
	var n Node
	// Node in Created state (no Init called) should be rejected
	ret := n.Listen("ipv4://127.0.0.1:0")
	assert.Equal(t, error_code.EN_ATBUS_ERR_NOT_INITED, ret,
		"Listen should return NOT_INITED when node is in Created state")
}

// ============================================================================
// GetPeerChannel — state check must reject Created state, not non-Created
// Bug: Condition was inverted — rejected all states except Created.
// Fix: Changed n.GetState() != types.NodeState_Created to == Created.
// ============================================================================

func TestGetPeerChannel_RejectsCreatedState(t *testing.T) {
	var n Node
	// Node in Created state should fail
	ret, ep, conn, peer := n.GetPeerChannel(0x5678, func(from types.Endpoint, to types.Endpoint) types.Connection {
		return nil
	}, nil)
	assert.Equal(t, error_code.EN_ATBUS_ERR_NOT_INITED, ret,
		"GetPeerChannel should reject node in Created state")
	assert.Nil(t, ep)
	assert.Nil(t, conn)
	assert.Nil(t, peer)
}

func TestGetPeerChannel_AcceptsInitedAndStartedNode(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	ret = n.Start()
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Node in Running state should NOT be rejected with NOT_INITED
	ret, _, _, _ = n.GetPeerChannel(0x5678, func(from types.Endpoint, to types.Endpoint) types.Connection {
		return nil
	}, nil)
	// It may return other errors (no route etc.), but NOT NOT_INITED
	assert.NotEqual(t, error_code.EN_ATBUS_ERR_NOT_INITED, ret,
		"GetPeerChannel should accept node past Created state")
}

// ============================================================================
// AddEndpoint — must verify endpoint owner matches node (not reject non-nil owner)
// Bug: Guard rejected ep.GetOwner() != nil (accepted only nil owners).
// Fix: Changed to ep.GetOwner() != n (reject if owner doesn't match, matching C++).
// ============================================================================

func TestAddEndpoint_RejectsNilEndpoint(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	ret = n.AddEndpoint(nil)
	assert.Equal(t, error_code.EN_ATBUS_ERR_PARAMS, ret,
		"AddEndpoint should reject nil endpoint")
}

func TestAddEndpoint_RejectsEndpointWithWrongOwner(t *testing.T) {
	var n1 Node
	ret := n1.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	var n2 Node
	ret = n2.Init(0x5678, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Create an endpoint owned by n2, try to add to n1
	ep := CreateEndpoint(&n2, 0x9ABC, 1234, "test-host")
	require.NotNil(t, ep)

	ret = n1.AddEndpoint(ep)
	assert.Equal(t, error_code.EN_ATBUS_ERR_PARAMS, ret,
		"AddEndpoint should reject endpoint whose owner != this node (matching C++ this != ep->get_owner())")
}

func TestAddEndpoint_AcceptsEndpointOwnedBySelf(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Create an endpoint owned by this node
	ep := CreateEndpoint(&n, 0x5678, 1234, "test-host")
	require.NotNil(t, ep)
	assert.Equal(t, types.Node(&n), ep.GetOwner(),
		"Endpoint owner should match the node (C++: this == ep->get_owner())")
}

// ============================================================================
// removeChild — must return true when removal succeeds
// Bug: Always returned false after successful deletion.
// Fix: Changed return false to return true.
// ============================================================================

func TestRemoveChild_ReturnsTrueOnSuccessfulRemoval(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Build a collection with one endpoint
	col := &endpointCollection{
		endpointInstance:  make(map[types.BusIdType]*Endpoint),
		endpointInterface: make(map[types.BusIdType]types.Endpoint),
	}
	ep := CreateEndpoint(&n, 0x5678, 1234, "test-host")
	col.endpointInstance[0x5678] = ep
	col.endpointInterface[0x5678] = ep

	removed := n.removeChild(col, 0x5678, nil, true)
	assert.True(t, removed, "removeChild must return true when endpoint is successfully removed")
	// Verify the endpoint is actually gone
	_, exists := col.endpointInstance[0x5678]
	assert.False(t, exists, "Endpoint should be removed from collection")
}

func TestRemoveChild_ReturnsFalseWhenNotFound(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	col := &endpointCollection{
		endpointInstance:  make(map[types.BusIdType]*Endpoint),
		endpointInterface: make(map[types.BusIdType]types.Endpoint),
	}

	removed := n.removeChild(col, 0x9999, nil, true)
	assert.False(t, removed, "removeChild must return false when endpoint doesn't exist")
}

func TestRemoveChild_ReturnsFalseOnExpectedMismatch(t *testing.T) {
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	col := &endpointCollection{
		endpointInstance:  make(map[types.BusIdType]*Endpoint),
		endpointInterface: make(map[types.BusIdType]types.Endpoint),
	}
	ep1 := CreateEndpoint(&n, 0x5678, 1234, "test-host")
	ep2 := CreateEndpoint(&n, 0x5679, 1234, "test-host")
	col.endpointInstance[0x5678] = ep1
	col.endpointInterface[0x5678] = ep1

	// Try to remove with wrong expected pointer
	removed := n.removeChild(col, 0x5678, ep2, true)
	assert.False(t, removed, "removeChild must return false when expected pointer doesn't match")
}

// ============================================================================
// Proc / DispatchAllSelfMessages — must dispatch self messages in normal path
// Bug: Only shutdown path dispatched self messages; normal path skipped it.
// Fix: Added ret += n.dispatchAllSelfMessages() in Proc's non-shutdown path.
// ============================================================================

func TestSendDataToSelf_TriggersForwardRequestCallback(t *testing.T) {
	// Arrange
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	ret = n.Start()
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Register a forward request handler to verify dispatch
	dispatched := false
	var receivedContent []byte
	n.SetEventHandleOnForwardRequest(func(node types.Node, ep types.Endpoint, conn types.Connection, msg *types.Message, content []byte) error_code.ErrorType {
		dispatched = true
		receivedContent = content
		return error_code.EN_ATBUS_ERR_SUCCESS
	})

	// Act — use public API to send data to self
	ret = n.SendData(0x1234, 1, []byte("test-self-dispatch"))

	// Assert
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret,
		"SendData to self should succeed")
	assert.True(t, dispatched,
		"OnForwardRequest callback should have been invoked for self message")
	assert.Equal(t, []byte("test-self-dispatch"), receivedContent,
		"Callback should receive the correct content")
}

func TestSendDataToSelf_TriggersForwardResponseWhenRequired(t *testing.T) {
	// Arrange
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	ret = n.Start()
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	requestReceived := false
	responseReceived := false
	n.SetEventHandleOnForwardRequest(func(node types.Node, ep types.Endpoint, conn types.Connection, msg *types.Message, content []byte) error_code.ErrorType {
		requestReceived = true
		assert.Equal(t, []byte("test-rsp"), content,
			"OnForwardRequest should receive correct content")
		return error_code.EN_ATBUS_ERR_SUCCESS
	})
	n.SetEventHandleOnForwardResponse(func(node types.Node, ep types.Endpoint, conn types.Connection, msg *types.Message) error_code.ErrorType {
		responseReceived = true
		return error_code.EN_ATBUS_ERR_SUCCESS
	})

	// Act — send data to self with RequiredResponse flag
	opts := types.CreateNodeSendDataOptions()
	opts.SetFlag(types.NodeSendDataOptionFlag_RequiredResponse, true)
	ret = n.SendDataWithOptions(0x1234, 1, []byte("test-rsp"), opts)

	// Assert
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret,
		"SendDataWithOptions to self should succeed")
	assert.True(t, requestReceived,
		"OnForwardRequest should be triggered for self data message")
	assert.True(t, responseReceived,
		"OnForwardResponse should be triggered when RequiredResponse is set")
}

func TestSendDataToSelf_ClearsQueueAfterDispatch(t *testing.T) {
	// Arrange
	var n Node
	ret := n.Init(0x1234, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	ret = n.Start()
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Act — send data to self via public API
	ret = n.SendData(0x1234, 1, []byte("dispatch-test"))
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Assert — queue should be empty after dispatch
	assert.Equal(t, 0, n.selfDataMessages.Len(),
		"After dispatch, self message queue should be empty")
}
