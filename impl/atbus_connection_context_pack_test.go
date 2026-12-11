// Copyright 2026 atframework
//
// The wire format of PackMessage. The pack path writes the head, the body and the AEAD
// ciphertext straight into the output block; these tests pin the bytes it produces to the
// plain serialization of the message.

package libatbus_impl

import (
	"bytes"
	"fmt"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"

	buffer "github.com/atframework/libatbus-go/buffer"
	io_stream "github.com/atframework/libatbus-go/channel/io_stream"
	error_code "github.com/atframework/libatbus-go/error_code"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const packTestMaxBodySize = 2 * 1024 * 1024

func TestPackPlainDataTransformMatchesProto(t *testing.T) {
	const version = int32(protocol.ATBUS_PROTOCOL_CONST_ATBUS_PROTOCOL_VERSION)
	const requireResponse = uint32(protocol.ATBUS_FORWARD_DATA_FLAG_TYPE_FORWARD_DATA_FLAG_REQUIRE_RSP)
	for _, tc := range []struct {
		name string
		req  dataTransformRequest
	}{
		{"default fields", dataTransformRequest{}},
		{"distinct fields", dataTransformRequest{
			version: version, appType: 10001, sequence: 16384, from: 127, to: 128,
			flags: requireResponse, content: []byte{0x00, 0x80, 0xff},
		}},
		{"zero source and packed router", dataTransformRequest{
			version: version, appType: -1, sequence: 127, to: 16383, content: []byte{},
		}},
		{"zero destination and sequence", dataTransformRequest{
			version: version, appType: math.MinInt32, from: 128, flags: 128, content: []byte{0x00},
		}},
		{"wide fields", dataTransformRequest{
			version: version, appType: math.MaxInt32, sequence: math.MaxUint64, from: 1 << 63,
			to: math.MaxUint64 - 1, flags: math.MaxUint32, content: []byte{0xff},
		}},
		{"wide version", dataTransformRequest{
			version: math.MinInt32, sequence: 128, from: 16383, to: 16384, flags: 127,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlainDataTransformWire(t, tc.req)
		})
	}
	// With only router and content set, these lengths cross varint boundaries
	// in the content, ForwardData wrapper, and MessageHead.body_size.
	for _, size := range []int{
		0, 1, 120, 121, 122, 123, 127, 128, 200, 1023, 1024,
		16374, 16375, 16377, 16378, 16383, 16384, 307200, packTestMaxBodySize,
	} {
		t.Run(fmt.Sprintf("payload=%d", size), func(t *testing.T) {
			checkPlainDataTransformWire(t, dataTransformRequest{version: version, content: packTestBytes(size)})
		})
	}
}

func FuzzPackPlainDataTransformMatchesProto(f *testing.F) {
	f.Add(int32(0), int32(0), uint64(0), uint64(0), uint64(0), uint32(0), []byte{})
	f.Add(int32(protocol.ATBUS_PROTOCOL_CONST_ATBUS_PROTOCOL_VERSION), int32(-10001),
		uint64(math.MaxUint64), uint64(128), uint64(16383), uint32(math.MaxUint32), packTestBytes(128))
	f.Fuzz(func(t *testing.T, version, appType int32, sequence, from, to uint64, flags uint32, content []byte) {
		if len(content) > 64*1024 {
			t.Skip("large payloads are covered by the deterministic cases")
		}
		checkPlainDataTransformWire(t, dataTransformRequest{
			version: version, appType: appType, sequence: sequence, from: from, to: to,
			flags: flags, content: content,
		})
	})
}

func checkPlainDataTransformWire(t *testing.T, r dataTransformRequest) {
	t.Helper()
	ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
	conn := &Connection{connectionContext: ctx, ioStreamConnection: &io_stream.IoStreamConnection{}, status: types.ConnectionState_Connected}

	// Build the reference from generated types independently of the optimized sender.
	wantBody := &protocol.MessageBody{MessageType: &protocol.MessageBody_DataTransformReq{
		DataTransformReq: &protocol.ForwardData{
			From: r.from, To: r.to, Router: []uint64{r.from}, Content: r.content, Flags: r.flags,
		},
	}}
	bodyBytes, err := proto.Marshal(wantBody)
	require.NoError(t, err)
	wantHead := &protocol.MessageHead{
		Version: r.version, Type: r.appType, Sequence: r.sequence, SourceBusId: r.from, BodySize: uint64(len(bodyBytes)),
	}
	headBytes, err := proto.Marshal(wantHead)
	require.NoError(t, err)
	headPrefixSize := buffer.VintEncodedSize(uint64(len(headBytes)))
	wantWire := make([]byte, headPrefixSize, headPrefixSize+len(headBytes)+len(bodyBytes))
	require.Equal(t, headPrefixSize, buffer.WriteVint(uint64(len(headBytes)), wantWire))
	wantWire = append(wantWire, headBytes...)
	wantWire = append(wantWire, bodyBytes...)

	limit := len(r.content)
	generic, code := ctx.PackMessage(r.message(), r.version, limit)
	require.Zero(t, code)
	require.True(t, bytes.Equal(wantWire, generic.UsedSpan()), "generic pack differs from the Protobuf reference")
	specialized := conn.tryPackPlainDataTransform(&r, limit)
	require.NotNil(t, specialized)
	require.NotNil(t, specialized.UsedSpanWithPrefix(io_stream.MaxFrameHeaderSize))
	require.True(t, bytes.Equal(wantWire, specialized.UsedSpan()), "specialized pack differs from the Protobuf reference")

	decoded := types.NewMessage()
	require.Zero(t, ctx.UnpackMessage(decoded, specialized.UsedSpan(), limit))
	require.True(t, proto.Equal(wantHead, decoded.GetHead()), "decoded header differs from the Protobuf reference")
	require.True(t, proto.Equal(wantBody, decoded.GetBody()), "decoded body differs from the Protobuf reference")
}

func TestPackPlainDataTransformFallback(t *testing.T) {
	ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
	conn := &Connection{connectionContext: ctx, ioStreamConnection: &io_stream.IoStreamConnection{}, status: types.ConnectionState_Connected}
	r := dataTransformRequest{version: 6, appType: 10001, sequence: 1, from: 1, to: 2, content: packTestBytes(1024)}
	require.Nil(t, conn.tryPackPlainDataTransform(&r, len(r.content)-1))

	require.NoError(t, ctx.GetCompression().SetAlgorithm(protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZSTD))
	// The compression threshold is the size of the encoded body, including the oneof wrapper.
	for len(r.content) > 0 && proto.Size(r.message().GetBody()) > 1024 {
		r.content = r.content[:len(r.content)-1]
	}
	require.Equal(t, 1024, proto.Size(r.message().GetBody()))
	require.Nil(t, conn.tryPackPlainDataTransform(&r, packTestMaxBodySize))
	r.content = r.content[:len(r.content)-1]
	require.NotNil(t, conn.tryPackPlainDataTransform(&r, packTestMaxBodySize))

	algo := protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_GCM
	require.NoError(t, ctx.GetWriteCrypto().SetKey(make([]byte, 16), make([]byte, 12), algo))
	require.Nil(t, conn.tryPackPlainDataTransform(&r, packTestMaxBodySize))
}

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
