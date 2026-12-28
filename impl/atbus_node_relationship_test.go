package libatbus_impl

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	error_code "github.com/atframework/libatbus-go/error_code"
	types "github.com/atframework/libatbus-go/types"
)

func TestNodeConfigureCopyAndNilDefaultHelpersMatchCppRelationshipCase(t *testing.T) {
	// Arrange: populate a non-trivial configuration so the copied value has visible state.
	var conf1 types.NodeConfigure
	types.SetDefaultNodeConfigure(&conf1)
	conf1.UpstreamAddress = "ipv4://127.0.0.1:12001"
	conf1.TopologyLabels = map[string]string{"zone": "test-a", "role": "lobby"}
	conf1.AccessTokens = [][]byte{[]byte("token-a"), []byte("token-b")}
	conf1.LoopTimes = 512

	var startConf types.StartConfigure
	startConf.TimerTimepoint = time.Now()

	// Act: copy the configuration by value, matching the C++ copy constructor coverage.
	conf2 := conf1

	// Assert: the copied value should preserve the original configuration fields.
	assert.Equal(t, conf1, conf2)

	// Act + Assert: nil inputs to default helpers must remain safe, matching the C++ smoke test.
	require.NotPanics(t, func() {
		types.SetDefaultNodeConfigure(nil)
	})
	require.NotPanics(t, func() {
		types.SetDefaultStartConfigure(nil)
	})

	// Act: apply the start defaults to a populated struct.
	types.SetDefaultStartConfigure(&startConf)

	// Assert: start defaults should reset the timer timepoint.
	assert.True(t, startConf.TimerTimepoint.Equal(time.Unix(0, 0)))
}

func TestChildEndpointOperationsMatchCppRelationshipCase(t *testing.T) {
	// Arrange: initialize a node as the owner of all child endpoints.
	var n Node
	ret := n.Init(0x12345678, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Act + Assert: insert the first endpoint.
	ep1 := CreateEndpoint(&n, 0x12345679, int64(n.GetPid()), n.GetHostname())
	require.NotNil(t, ep1)
	ret = n.AddEndpoint(ep1)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	assert.Len(t, n.GetImmediateEndpointSet(), 1)

	// Act + Assert: insert a second endpoint with a smaller bus id.
	ep2 := CreateEndpoint(&n, 0x12345589, int64(n.GetPid()), n.GetHostname())
	require.NotNil(t, ep2)
	ret = n.AddEndpoint(ep2)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	assert.Len(t, n.GetImmediateEndpointSet(), 2)

	// Act + Assert: inserting a duplicate id must not increase the endpoint count.
	beforeSize := len(n.GetImmediateEndpointSet())
	dup := CreateEndpoint(&n, 0x12345679, int64(n.GetPid()), n.GetHostname())
	require.NotNil(t, dup)
	ret = n.AddEndpoint(dup)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	assert.Len(t, n.GetImmediateEndpointSet(), beforeSize)
	assert.Same(t, ep1, n.GetEndpoint(ep1.GetId()))
	assert.Same(t, ep1, n.GetImmediateEndpointSet()[ep1.GetId()])
	assert.Equal(t, error_code.EN_ATBUS_ERR_ATNODE_NOT_FOUND, n.RemoveEndpoint(dup))

	// Act + Assert: insert one more distinct endpoint.
	ep3 := CreateEndpoint(&n, 0x12345680, int64(n.GetPid()), n.GetHostname())
	require.NotNil(t, ep3)
	ret = n.AddEndpoint(ep3)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	assert.Len(t, n.GetImmediateEndpointSet(), 3)

	// Act + Assert: removing a missing endpoint should report not found.
	ret = n.RemoveEndpointByID(0x12349999)
	assert.Equal(t, error_code.EN_ATBUS_ERR_ATNODE_NOT_FOUND, ret)

	// Act + Assert: removing existing child endpoints should succeed.
	ret = n.RemoveEndpointByID(0x12345589)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	ret = n.RemoveEndpointByID(0x12345680)
	assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Assert: the immediate endpoint set should only keep the duplicated id entry.
	assert.Len(t, n.GetImmediateEndpointSet(), 1)
	assert.NotNil(t, n.GetEndpoint(0x12345679))
	assert.Nil(t, n.GetEndpoint(0x12345589))
	assert.Nil(t, n.GetEndpoint(0x12345680))
}

func TestImmediateEndpointEventsFireOnAddAndRemove(t *testing.T) {
	// Arrange: initialize a node and install endpoint lifecycle callbacks.
	var n Node
	ret := n.Init(0x22345678, nil)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	addCalls := 0
	removeCalls := 0
	var addedID types.BusIdType
	var removedID types.BusIdType

	n.SetEventHandleOnAddEndpoint(func(node types.Node, ep types.Endpoint, status error_code.ErrorType) error_code.ErrorType {
		addCalls++
		addedID = ep.GetId()
		assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, status)
		return error_code.EN_ATBUS_ERR_SUCCESS
	})
	n.SetEventHandleOnRemoveEndpoint(func(node types.Node, ep types.Endpoint, status error_code.ErrorType) error_code.ErrorType {
		removeCalls++
		removedID = ep.GetId()
		assert.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, status)
		return error_code.EN_ATBUS_ERR_SUCCESS
	})

	ep := CreateEndpoint(&n, 0x22345679, int64(n.GetPid()), n.GetHostname())
	require.NotNil(t, ep)

	// Act: add and then remove the same endpoint.
	ret = n.AddEndpoint(ep)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)
	ret = n.RemoveEndpointByID(ep.GetId())
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ret)

	// Assert: both endpoint lifecycle callbacks should fire exactly once.
	assert.Equal(t, 1, addCalls)
	assert.Equal(t, 1, removeCalls)
	assert.Equal(t, ep.GetId(), addedID)
	assert.Equal(t, ep.GetId(), removedID)
}

func TestNodeParity_DuplicateRouteKeepsRegisteredEndpoint(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	original := CreateEndpoint(n, 2, 1, "original")
	duplicate := CreateEndpoint(n, 2, 2, "duplicate")
	var added []types.Endpoint
	n.SetEventHandleOnAddEndpoint(func(_ types.Node, ep types.Endpoint, _ error_code.ErrorType) error_code.ErrorType {
		added = append(added, ep)
		return 0
	})

	require.Zero(t, n.AddEndpoint(original))
	require.Zero(t, n.AddEndpoint(duplicate))
	require.Len(t, added, 1)
	require.Zero(t, n.AddEndpoint(original))
	require.Len(t, added, 2)
	assert.Same(t, original, added[1])
	assert.Equal(t, 1, n.eventTimer.pingList.Len())

	require.Zero(t, n.Disconnect(2))
	replacement := CreateEndpoint(n, 2, 3, "replacement")
	require.Zero(t, n.AddEndpoint(replacement))
	n.Poll()
	assert.Same(t, replacement, n.GetEndpoint(2))
	assert.True(t, replacement.GetFlag(types.EndpointFlag_HasPingTimer))
}

func TestNodeParity_ReparentKeepsEndpointTimersAndCurrentTopology(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())
	first := CreateEndpoint(n, 2, 1, "first")
	second := CreateEndpoint(n, 3, 2, "second")
	require.Zero(t, n.AddEndpoint(first))
	require.Zero(t, n.AddEndpoint(second))
	require.True(t, n.GetTopologyRegistry().UpdatePeer(1, 0, &types.TopologyData{Hostname: "updated"}))

	var updates []types.TopologyPeer
	n.SetEventHandleOnTopologyUpdateUpstream(func(_ types.Node, self, up types.TopologyPeer, data *types.TopologyData) error_code.ErrorType {
		updates = append(updates, up)
		assert.Same(t, self.GetTopologyData(), data)
		assert.Equal(t, "updated", data.Hostname)
		assert.Equal(t, self.GetUpstream() == nil, up == nil)
		return 0
	})
	n.SetTopologyUpstream(2)
	assert.Same(t, first, n.GetUpstreamEndpoint())
	assert.NotContains(t, n.GetImmediateEndpointSet(), first.GetId())
	n.SetTopologyUpstream(3)
	assert.Same(t, second, n.GetUpstreamEndpoint())
	assert.Same(t, first, n.GetImmediateEndpointSet()[first.GetId()])
	n.SetTopologyUpstream(0)
	require.Len(t, updates, 3)
	assert.True(t, updates[2] == nil)
	assert.Nil(t, n.GetUpstreamEndpoint())
	assert.Equal(t, 2, n.eventTimer.pingList.Len())

	_, code := n.Proc(n.GetTimerTick().Add(n.configure.FirstIdleTimeout + n.configure.PingInterval))
	require.Zero(t, code)
	assert.Empty(t, n.GetImmediateEndpointSet())
}

func TestNodeParity_ReinitDropsOldTopology(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	n.SetTopologyUpstream(2)
	require.True(t, n.GetTopologyRegistry().UpdatePeer(3, 1, nil))

	require.Zero(t, n.Init(4, nil))
	r := n.GetTopologyRegistry()
	assert.Nil(t, r.GetPeer(1))
	assert.Nil(t, r.GetPeer(2))
	assert.Nil(t, r.GetPeer(3))
	assert.NotNil(t, r.GetPeer(4))
}

func TestNodeParity_ReplaceUpstreamIgnoresStaleCleanup(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	require.Zero(t, n.Start())
	n.SetTopologyUpstream(2)
	old := CreateEndpoint(n, 2, 1, "old")
	current := CreateEndpoint(n, 2, 2, "current")
	require.Zero(t, n.AddEndpoint(old))
	require.Zero(t, n.AddEndpoint(current))
	assert.False(t, old.GetFlag(types.EndpointFlag_HasPingTimer))
	assert.True(t, current.GetFlag(types.EndpointFlag_HasPingTimer))

	old.Reset()
	n.Poll()
	require.Same(t, current, n.GetUpstreamEndpoint())
	assert.Equal(t, types.NodeState_Running, n.GetState())
	require.Zero(t, n.Disconnect(2))
	n.Poll()
	assert.Nil(t, n.GetUpstreamEndpoint())
	assert.Equal(t, types.NodeState_Running, n.GetState())
	assert.Zero(t, n.eventTimer.pingList.Len())
}

func TestNodeParity_DisconnectPreservesDataEndpointForCloseCallback(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	t.Cleanup(func() { n.Reset() })
	ep := CreateEndpoint(n, 2, 1, "remote")
	require.Zero(t, n.AddEndpoint(ep))
	ctrl := CreateConnection(n, "ipv4://127.0.0.1:10001", false)
	data := CreateConnection(n, "ipv4://127.0.0.1:10002", false)
	for _, conn := range []*Connection{ctrl, data} {
		conn.setStatus(types.ConnectionState_Connected)
		require.True(t, ep.AddConnection(conn, false))
	}
	var closed []types.Connection
	n.SetEventHandleOnCloseConnection(func(_ types.Node, peer types.Endpoint, conn types.Connection) error_code.ErrorType {
		closed = append(closed, conn)
		assert.Nil(t, n.GetEndpoint(2))
		assert.Nil(t, conn.GetBinding())
		if conn == data {
			assert.Same(t, ep, peer)
		} else {
			assert.Nil(t, peer)
		}
		return error_code.EN_ATBUS_ERR_PARAMS
	})

	require.Zero(t, n.Disconnect(2))
	n.Poll()
	require.Len(t, closed, 2)
	assert.Same(t, ctrl, closed[0])
	assert.Same(t, data, closed[1])
}

func TestNodeParity_ResetDetachesRoutesBeforeCallbacks(t *testing.T) {
	n := NewNode()
	require.Zero(t, n.Init(1, nil))
	for _, id := range []types.BusIdType{2, 3} {
		require.Zero(t, n.AddEndpoint(CreateEndpoint(n, id, 1, "remote")))
	}
	var removed []types.BusIdType
	n.SetEventHandleOnRemoveEndpoint(func(_ types.Node, ep types.Endpoint, _ error_code.ErrorType) error_code.ErrorType {
		assert.Empty(t, n.GetImmediateEndpointSet())
		removed = append(removed, ep.GetId())
		return 0
	})
	require.Zero(t, n.Reset())
	assert.ElementsMatch(t, []types.BusIdType{2, 3}, removed)
}
