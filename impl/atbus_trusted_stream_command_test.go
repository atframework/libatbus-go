package libatbus_impl

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	error_code "github.com/atframework/libatbus-go/error_code"
	message_handle "github.com/atframework/libatbus-go/message_handle"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
)

func trustedTestNode(t *testing.T, id types.BusIdType, conf *types.NodeConfigure) *Node {
	t.Helper()
	n := &Node{}
	require.Zero(t, n.Init(id, conf))
	t.Cleanup(func() { n.Reset() })
	return n
}

func trustedTestPipe(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(`pipe://\\.\pipe\libatbus-trusted-%d-%d`, os.Getpid(), time.Now().UnixNano())
	}
	dir, err := os.MkdirTemp("", "atbus-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(dir) })
	return "pipe://" + filepath.Join(dir, "bus")
}

type trustedTestFrame struct {
	conn types.IoStreamConnection
	data []byte
}

func captureTrustedTestFrames(n *Node) chan trustedTestFrame {
	frames := make(chan trustedTestFrame, 32)
	handles := n.ioStreamChannel.GetEventHandleSet()
	kind := types.IoStreamCallbackEventType_Received
	next := handles.GetCallback(kind)
	handles.SetCallback(kind, func(ch types.IoStreamChannel, conn types.IoStreamConnection, status int32, priv interface{}, owned bool) {
		if data, ok := priv.([]byte); ok && status == 0 {
			select {
			case frames <- trustedTestFrame{conn, bytes.Clone(data)}:
			default:
			}
		}
		next(ch, conn, status, priv, owned)
	})
	return frames
}

func assertTrustedTestCommand(t *testing.T, frames chan trustedTestFrame, response, signed bool, algorithm protocol.ATBUS_CRYPTO_ALGORITHM_TYPE) {
	t.Helper()
	for len(frames) > 0 {
		frame := <-frames
		conn, ok := frame.conn.GetPrivateData().(*Connection)
		if !ok {
			continue
		}
		msg := types.NewMessage()
		// Normal frame decoding is sufficient for trusted and legacy commands.
		if conn.GetConnectionContext().UnpackMessage(msg, frame.data, 65536) != 0 {
			continue
		}
		command := msg.GetBody().GetCustomCommandReq()
		if response {
			command = msg.GetBody().GetCustomCommandRsp()
		}
		if command != nil {
			require.False(t, msg.IsTrusted(), "unpacking itself must not assign transport trust")
			require.Equal(t, signed, command.GetAccessKey() != nil)
			require.Equal(t, algorithm, msg.GetHead().GetCrypto().GetAlgorithm())
			return
		}
	}
	t.Fatal("expected command in the received frames")
}

func TestTrustedStreamCommands(t *testing.T) {
	const (
		plain = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE
		gcm   = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_GCM
		cbc   = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_CBC
	)
	token := []byte("shared-test-credential")
	for _, tc := range []struct {
		name      string
		algorithm protocol.ATBUS_CRYPTO_ALGORITHM_TYPE
		tokens    [][]byte
		pipe      bool
		clientID  types.BusIdType
		trusted   bool
	}{
		{"TCP plaintext", plain, [][]byte{token}, false, 0x70002, true},
		{"TCP AEAD", gcm, [][]byte{token}, false, 0x70002, true},
		{"PIPE CBC temporary", cbc, [][]byte{token}, true, 0, true},
		{"no token", plain, nil, false, 0, false},
		{"empty token", plain, [][]byte{nil}, false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var conf types.NodeConfigure
			types.SetDefaultNodeConfigure(&conf)
			conf.AccessTokens = tc.tokens
			if tc.algorithm != plain {
				conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519
				conf.CryptoAllowAlgorithms = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{tc.algorithm}
			}
			address := reserveTCPListenAddress(t)
			if tc.pipe {
				address = trustedTestPipe(t)
			}
			server := trustedTestNode(t, 0x70001, &conf)
			client := trustedTestNode(t, tc.clientID, &conf)
			serverFrames, clientFrames := captureTrustedTestFrames(server), captureTrustedTestFrames(client)
			require.Zero(t, server.Listen(address))
			require.Zero(t, server.Start())
			require.Zero(t, client.Start())
			require.Zero(t, client.Connect(address))

			args := [][]byte{{1, 0, 255}, nil}
			var serverConn types.Connection
			var responded bool
			server.SetEventHandleOnCustomCommandRequest(func(_ types.Node, ep types.Endpoint, conn types.Connection, from types.BusIdType, got [][]byte) (types.ErrorType, [][]byte) {
				require.Equal(t, tc.clientID, from)
				require.Equal(t, tc.clientID == 0, ep == nil)
				require.Equal(t, tc.trusted, conn.CheckFlag(types.ConnectionFlag_Trusted))
				require.Equal(t, args, got)
				serverConn = conn
				return 0, got
			})
			client.SetEventHandleOnCustomCommandResponse(func(_ types.Node, _ types.Endpoint, conn types.Connection, from types.BusIdType, got [][]byte, seq uint64) types.ErrorType {
				require.Equal(t, server.GetId(), from)
				require.Equal(t, uint64(42), seq)
				require.Equal(t, tc.trusted, conn.CheckFlag(types.ConnectionFlag_Trusted))
				require.Equal(t, args, got)
				responded = true
				return 0
			})

			waitForNodeCondition(t, 5*time.Second, func() bool { return client.IsEndpointAvailable(server.GetId()) }, client, server)
			options := types.CreateNodeSendDataOptions()
			options.SetSequence(42)
			require.Zero(t, client.SendCustomCommandWithOptions(server.GetId(), args, options))
			waitForNodeCondition(t, 5*time.Second, func() bool { return responded }, client, server)
			assertTrustedTestCommand(t, serverFrames, false, !tc.trusted && len(tc.tokens) > 0, tc.algorithm)
			assertTrustedTestCommand(t, clientFrames, true, !tc.trusted, tc.algorithm)

			if tc.algorithm == gcm {
				clientConn, _ := client.self.GetCtrlConnection(client.GetEndpoint(server.GetId())).(*Connection)
				require.NotNil(t, clientConn)
				ctx := clientConn.connectionContext
				oldKey := bytes.Clone(ctx.GetWriteCrypto().Key)
				ctx.handshakeStartTime = time.Now().Add(-2 * conf.CryptoKeyRefreshInterval)
				require.Zero(t, message_handle.SendPing(client, clientConn, client.AllocateMessageSequence()))
				waitForNodeCondition(t, 5*time.Second, func() bool { return !bytes.Equal(ctx.GetWriteCrypto().Key, oldKey) }, client, server)
				require.True(t, clientConn.CheckFlag(types.ConnectionFlag_Trusted))
			}

			serverConn.Reset()
			require.False(t, serverConn.CheckFlag(types.ConnectionFlag_Trusted))
		})
	}
}

func TestTrustedStreamCommandsRejectWrongCredential(t *testing.T) {
	var conf types.NodeConfigure
	types.SetDefaultNodeConfigure(&conf)
	conf.AccessTokens = [][]byte{[]byte("server-test-credential")}
	server := trustedTestNode(t, 0x70001, &conf)
	conf.AccessTokens = [][]byte{[]byte("wrong-test-credential")}
	client := trustedTestNode(t, 0, &conf)
	address := reserveTCPListenAddress(t)
	require.Zero(t, server.Listen(address))
	require.Zero(t, server.Start())
	require.Zero(t, client.Start())
	denied := false
	client.SetEventHandleOnRegister(func(_ types.Node, _ types.Endpoint, conn types.Connection, code types.ErrorType) types.ErrorType {
		require.Equal(t, error_code.EN_ATBUS_ERR_ACCESS_DENY, code)
		require.False(t, conn.CheckFlag(types.ConnectionFlag_Trusted))
		denied = true
		return 0
	})
	require.Zero(t, client.Connect(address))
	waitForNodeCondition(t, 5*time.Second, func() bool { return denied }, client, server)
}
