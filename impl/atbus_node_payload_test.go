// Copyright 2026 atframework
//
// Large payloads between two nodes. A message above the small-frame limit of the io_stream
// channel takes another path than a small one: its bytes are read into a buffer of its own,
// which the node keeps without copying. These tests send both kinds through real nodes.

package libatbus_impl

import (
	"bytes"
	"sync"
	"testing"
	"time"

	io_stream "github.com/atframework/libatbus-go/channel/io_stream"
	error_code "github.com/atframework/libatbus-go/error_code"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNodeLargePayloadsArriveIntact sends payloads below and above the small-frame limit of
// the channel, without and with a cipher and compression, and checks that every one arrives
// unchanged.
func TestNodeLargePayloadsArriveIntact(t *testing.T) {
	const (
		cipherNone    = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE
		compactNone   = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_NONE
		cipherAESGCM  = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_GCM
		compactLZ4    = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_LZ4
		compactZstd   = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZSTD
		compactSnappy = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_SNAPPY
	)
	cases := []struct {
		name        string
		cipher      protocol.ATBUS_CRYPTO_ALGORITHM_TYPE
		compression protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE
	}{
		{"plaintext", cipherNone, compactNone},
		{"aes-128-gcm", cipherAESGCM, compactNone},
		{"lz4", cipherNone, compactLZ4},
		{"zstd", cipherNone, compactZstd},
		{"snappy", cipherNone, compactSnappy},
		{"aes-128-gcm+lz4", cipherAESGCM, compactLZ4},
	}
	// The first two fit into the read buffer of a connection, the others need a buffer of their own.
	sizes := []int{200, io_stream.DataSmallSize - 128, io_stream.DataSmallSize + 128, 200 * 1024}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var conf types.NodeConfigure
			types.SetDefaultNodeConfigure(&conf)
			conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE
			conf.CryptoAllowAlgorithms = nil
			if tc.cipher != cipherNone {
				conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519
				conf.CryptoAllowAlgorithms = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{tc.cipher}
			}
			conf.CompressionAllowAlgorithms = nil
			if tc.compression != compactNone {
				conf.CompressionAllowAlgorithms = []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{tc.compression}
			}

			var receiver, sender Node
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Init(0x200000001, &conf))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Listen(reserveTCPListenAddress(t)))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Start())
			t.Cleanup(func() { receiver.Reset() })
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Init(0x200000002, &conf))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Listen(reserveTCPListenAddress(t)))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Start())
			t.Cleanup(func() { sender.Reset() })
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Connect(receiver.GetListenList()[0].GetAddress()))
			waitForNodeCondition(t, 8*time.Second, func() bool {
				return sender.IsEndpointAvailable(receiver.GetId()) && receiver.IsEndpointAvailable(sender.GetId())
			}, &receiver, &sender)

			var mutex sync.Mutex
			received := map[int][]byte{}
			receiver.SetEventHandleOnForwardRequest(func(_ types.Node, _ types.Endpoint, _ types.Connection, _ *types.Message, content []byte) error_code.ErrorType {
				mutex.Lock()
				received[len(content)] = bytes.Clone(content)
				mutex.Unlock()
				return error_code.EN_ATBUS_ERR_SUCCESS
			})

			for _, size := range sizes {
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.SendData(receiver.GetId(), 10001, packTestBytes(size)))
			}
			waitForNodeCondition(t, 15*time.Second, func() bool {
				mutex.Lock()
				defer mutex.Unlock()
				return len(received) == len(sizes)
			}, &receiver, &sender)

			mutex.Lock()
			defer mutex.Unlock()
			for _, size := range sizes {
				assert.True(t, bytes.Equal(packTestBytes(size), received[size]), "payload of %d bytes", size)
			}
		})
	}
}
