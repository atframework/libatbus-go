// Copyright 2026 atframework
//
// The wire format of PackMessage. The pack path writes the head, the body and the AEAD
// ciphertext straight into the output block; these tests pin the bytes it produces to the
// plain serialization of the message.

package libatbus_impl

import (
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	buffer "github.com/atframework/libatbus-go/buffer"
	error_code "github.com/atframework/libatbus-go/error_code"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const packTestMaxBodySize = 2 * 1024 * 1024

// packTestBytes returns n bytes of a compressible pattern.
func packTestBytes(n int) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(i*31 + 7)
	}
	return data
}

// packTestMessage builds a data-transform request with a payload of n bytes.
func packTestMessage(n int) *types.Message {
	m := types.NewMessage()
	req := m.MutableBody().MutableDataTransformReq()
	req.From = 0x1234
	req.To = 0x5678
	req.AppendRouter(0x1234)
	req.Content = packTestBytes(n)
	head := m.MutableHead()
	head.Version = 5
	head.Type = 10001
	head.Sequence = 42
	head.SourceBusId = 0x1234
	return m
}

var packTestAEAD = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_GCM,
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_192_GCM,
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_256_GCM,
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_CHACHA20_POLY1305_IETF,
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_XCHACHA20_POLY1305_IETF,
}

// TestConnectionContextPackMatchesPlainSerialization packs messages of sizes around the
// buffer classes of the output block and compares the frame with the serialization it stands
// for: the length of the head as vint, the head, then the body.
func TestConnectionContextPackMatchesPlainSerialization(t *testing.T) {
	ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
	for _, size := range []int{0, 1, 63, 64, 65, 511, 512, 513, 4096, 7168, 7169, 8192, 8193, 65536, 307200} {
		t.Run(fmt.Sprintf("size=%d", size), func(t *testing.T) {
			m := packTestMessage(size)
			buf, code := ctx.PackMessage(m, 5, packTestMaxBodySize)
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)

			headBytes, err := proto.Marshal(m.GetHead())
			require.NoError(t, err)
			bodyBytes, err := proto.Marshal(m.GetBody())
			require.NoError(t, err)
			want := make([]byte, 0, buffer.VintEncodedSize(uint64(len(headBytes)))+len(headBytes)+len(bodyBytes))
			want = append(want, make([]byte, buffer.VintEncodedSize(uint64(len(headBytes))))...)
			require.Equal(t, len(want), buffer.WriteVint(uint64(len(headBytes)), want))
			want = append(want, headBytes...)
			want = append(want, bodyBytes...)

			assert.Equal(t, want, buf.UsedSpan())
			assert.Equal(t, len(want), buf.Used())

			got := types.NewMessage()
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.UnpackMessage(got, buf.UsedSpan(), packTestMaxBodySize))
			assert.True(t, proto.Equal(m.GetBody(), got.GetBody()))
		})
	}
}

// TestConnectionContextPackAEADSealsBehindHead checks the frame of every AEAD cipher: the
// head carries the IV of the message, and the body behind it is the seal of the serialized
// body over that IV and the AAD.
func TestConnectionContextPackAEADSealsBehindHead(t *testing.T) {
	for _, algorithm := range packTestAEAD {
		for _, withAAD := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/aad=%v", cryptoAlgorithmString(algorithm), withAAD), func(t *testing.T) {
				ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.SetupCryptoWithKey(algorithm,
					packTestBytes(cryptoAlgorithmKeySize(algorithm)), packTestBytes(cryptoAlgorithmIVSize(algorithm))))

				m := packTestMessage(70000)
				aad := []byte(nil)
				if withAAD {
					aad = []byte("pack-test-aad")
					m.MutableHead().Crypto = &protocol.MessageHeadCrypto{Algorithm: algorithm, Aad: aad}
				}
				buf, code := ctx.PackMessage(m, 5, packTestMaxBodySize)
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)

				wire := buf.UsedSpan()
				require.Equal(t, buf.Used(), len(wire))
				headSize, vintSize := buffer.ReadVint(wire)
				require.NotZero(t, vintSize)
				require.Equal(t, vintSize, buffer.VintEncodedSize(uint64(headSize)))

				wireHead := &protocol.MessageHead{}
				require.NoError(t, proto.Unmarshal(wire[vintSize:vintSize+int(headSize)], wireHead))
				assert.Equal(t, algorithm, wireHead.GetCrypto().GetAlgorithm())
				assert.Equal(t, aad, wireHead.GetCrypto().GetAad())
				require.Len(t, wireHead.GetCrypto().GetIv(), cryptoAlgorithmIVSize(algorithm))
				assert.Equal(t, m.GetHead().GetCrypto().GetIv(), wireHead.GetCrypto().GetIv())

				bodyBytes, err := proto.Marshal(m.GetBody())
				require.NoError(t, err)
				wantBody, err := ctx.writeCrypto.EncryptWithIVAndAAD(bodyBytes, wireHead.GetCrypto().GetIv(), wireHead.GetCrypto().GetAad())
				require.NoError(t, err)
				assert.Equal(t, wantBody, wire[vintSize+int(headSize):])

				got := types.NewMessage()
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.UnpackMessage(got, wire, packTestMaxBodySize))
				assert.True(t, proto.Equal(m.GetBody(), got.GetBody()))
			})
		}
	}
}

// TestConnectionContextPackCompressedAndEncryptedRoundTrip packs and unpacks compressible
// payloads under every compression algorithm, with and without an AEAD cipher.
func TestConnectionContextPackCompressedAndEncryptedRoundTrip(t *testing.T) {
	ciphers := append([]protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{
		protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE,
	}, packTestAEAD[:2]...)
	for _, algorithm := range []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{
		protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZSTD,
		protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_LZ4,
		protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_SNAPPY,
		protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZLIB,
	} {
		for _, cipher := range ciphers {
			t.Run(fmt.Sprintf("%s/%s", compressionAlgorithmString(algorithm), cryptoAlgorithmString(cipher)), func(t *testing.T) {
				ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
				if cipher != protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE {
					require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.SetupCryptoWithKey(cipher,
						packTestBytes(cryptoAlgorithmKeySize(cipher)), packTestBytes(cryptoAlgorithmIVSize(cipher))))
				}
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.UpdateCompressionAlgorithm([]protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{algorithm}))

				for _, size := range []int{512, 1024, 70000} {
					m := packTestMessage(size)
					buf, code := ctx.PackMessage(m, 5, packTestMaxBodySize)
					require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)

					got := types.NewMessage()
					require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.UnpackMessage(got, buf.UsedSpan(), packTestMaxBodySize))
					assert.True(t, proto.Equal(m.GetBody(), got.GetBody()), "payload of %d bytes", size)
					// Bodies below 1024 bytes are sent as they are, see allowCompress.
					if size >= 1024 {
						require.NotNil(t, got.GetHead().GetCompression(), "payload of %d bytes", size)
						assert.Equal(t, algorithm, got.GetHead().GetCompression().GetType())
					} else {
						assert.Nil(t, got.GetHead().GetCompression(), "payload of %d bytes", size)
					}
				}
			})
		}
	}
}
