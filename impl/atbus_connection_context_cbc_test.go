// Copyright 2026 atframework
//
// AES-CBC pads like C++ atbus::connection_context::pack_message: up to the next block
// boundary, with the padding count, and not at all for a plaintext of a whole number of
// blocks. The receiver cuts the padding off with the sizes of the message head.

package libatbus_impl

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	buffer "github.com/atframework/libatbus-go/buffer"
	error_code "github.com/atframework/libatbus-go/error_code"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/require"
)

const cbcTestBlockSize = 16

var cbcTestAlgorithms = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_CBC,
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_192_CBC,
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_256_CBC,
}

// cbcPaddedSize returns the size C++ pack_message pads a plaintext of the given size to.
func cbcPaddedSize(size int) int {
	return (size + cbcTestBlockSize - 1) / cbcTestBlockSize * cbcTestBlockSize
}

// cbcBoundaryPadded pads like C++ pack_message: up to the next block boundary, with the
// padding count in every padding byte.
func cbcBoundaryPadded(plaintext []byte) []byte {
	padded := slices.Clone(plaintext)
	for len(padded)%cbcTestBlockSize != 0 {
		padded = append(padded, byte(cbcPaddedSize(len(plaintext))-len(plaintext)))
	}
	return padded
}

// cbcContentSizes covers an empty content, every remainder of a block, and larger ones.
func cbcContentSizes() []int {
	sizes := make([]int, 0, 50)
	for size := 0; size < 48; size++ {
		sizes = append(sizes, size)
	}
	return append(sizes, 1024, 70000)
}

// TestCryptoSessionCBCEncryptWithIVPadsToBlockBoundary checks the ciphertext against the
// padding of C++: its size, the padding count behind the plaintext, and no padded copy of
// a plaintext of a whole number of blocks.
func TestCryptoSessionCBCEncryptWithIVPadsToBlockBoundary(t *testing.T) {
	iv := packTestBytes(cbcTestBlockSize)
	for _, algorithm := range cbcTestAlgorithms {
		t.Run(cryptoAlgorithmString(algorithm), func(t *testing.T) {
			key := packTestBytes(cryptoAlgorithmKeySize(algorithm))
			session := NewCryptoSession()
			require.NoError(t, session.SetKey(key, iv, algorithm))
			block, err := aes.NewCipher(key)
			require.NoError(t, err)

			for _, size := range cbcContentSizes() {
				plaintext := packTestBytes(size)
				ciphertext, err := session.EncryptWithIV(plaintext, iv)
				require.NoError(t, err)
				require.Len(t, ciphertext, cbcPaddedSize(size), "plaintext of %d bytes", size)

				// What the receiver sees before the sizes of the head cut the padding off.
				padded := make([]byte, len(ciphertext))
				cipher.NewCBCDecrypter(block, iv).CryptBlocks(padded, ciphertext)
				require.Equal(t, plaintext, padded[:size], "plaintext of %d bytes", size)
				for _, value := range padded[size:] {
					require.Equal(t, byte(cbcPaddedSize(size)-size), value, "plaintext of %d bytes", size)
				}

				// DecryptWithIV keeps the padding: the caller cuts it off with the size it knows.
				decrypted, err := session.DecryptWithIV(ciphertext, iv)
				require.NoError(t, err)
				require.Equal(t, padded, decrypted, "plaintext of %d bytes", size)
			}

			// A plaintext of a whole number of blocks is encrypted right from the input: it
			// costs one allocation less than a plaintext that has to be padded.
			aligned, unaligned := packTestBytes(1024), packTestBytes(1025)
			alignedAllocations := testing.AllocsPerRun(20, func() { _, _ = session.EncryptWithIV(aligned, iv) })
			unalignedAllocations := testing.AllocsPerRun(20, func() { _, _ = session.EncryptWithIV(unaligned, iv) })
			require.Equal(t, unalignedAllocations-1, alignedAllocations)
		})
	}
}

// TestConnectionContextCBCUnpacksPaddedBodies sends bodies of every remainder of a block
// through the wire. The body of libatbus-go has the size of C++, and the receiver decodes
// the frames of C++ and of an older libatbus-go, which padded a whole block behind a whole
// number of blocks. Every body ends with 0x01, the tail of a padding of one byte: only
// the sizes of the head tell it from the last byte of a plaintext.
func TestConnectionContextCBCUnpacksPaddedBodies(t *testing.T) {
	protocolVersion := int32(protocol.ATBUS_PROTOCOL_CONST_ATBUS_PROTOCOL_VERSION)
	iv := packTestBytes(cbcTestBlockSize)
	for _, algorithm := range cbcTestAlgorithms {
		t.Run(cryptoAlgorithmString(algorithm), func(t *testing.T) {
			key := packTestBytes(cryptoAlgorithmKeySize(algorithm))
			block, err := aes.NewCipher(key)
			require.NoError(t, err)
			sender := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
			receiver := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.SetupCryptoWithKey(algorithm, key, iv))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.SetupCryptoWithKey(algorithm, key, iv))

			for _, contentSize := range cbcContentSizes() {
				msg := packTestMessage(contentSize)
				// The content is the last field of the body, see forward_data.
				if contentSize > 0 {
					msg.MutableBody().MutableDataTransformReq().Content[contentSize-1] = 0x01
				}
				plaintext, err := proto.Marshal(msg.GetBody())
				require.NoError(t, err)
				if contentSize > 0 {
					require.Equal(t, byte(1), plaintext[len(plaintext)-1])
				}

				packed, code := sender.PackMessage(msg, protocolVersion, packTestMaxBodySize)
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)
				_, wireBody := parsePackedMessage(t, packed.UsedSpan())
				// No padding block behind a whole number of blocks, as C++ sends it.
				require.Len(t, wireBody, cbcPaddedSize(len(plaintext)), "body of %d bytes", len(plaintext))
				received := types.NewMessage()
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS,
					receiver.UnpackMessage(received, packed.UsedSpan(), packTestMaxBodySize))
				require.True(t, proto.Equal(msg.GetBody(), received.GetBody()), "body of %d bytes", len(plaintext))

				// The frames of the peers, encrypted with the CBC of the standard library.
				pkcs7Padding := cbcTestBlockSize - len(plaintext)%cbcTestBlockSize
				for _, peer := range []struct {
					name   string
					padded []byte
				}{
					{"Cpp", cbcBoundaryPadded(plaintext)},
					{"OlderGo", append(slices.Clone(plaintext), bytes.Repeat([]byte{byte(pkcs7Padding)}, pkcs7Padding)...)},
				} {
					ciphertext := make([]byte, len(peer.padded))
					cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, peer.padded)
					head, err := proto.Marshal(&protocol.MessageHead{
						Version:  protocolVersion,
						BodySize: uint64(len(plaintext)),
						Crypto:   &protocol.MessageHeadCrypto{Algorithm: algorithm, Iv: iv},
					})
					require.NoError(t, err)
					frame := make([]byte, buffer.VintEncodedSize(uint64(len(head))))
					require.Equal(t, len(frame), buffer.WriteVint(uint64(len(head)), frame))
					frame = append(frame, head...)
					frame = append(frame, ciphertext...)

					received = types.NewMessage()
					require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS,
						receiver.UnpackMessage(received, frame, packTestMaxBodySize), "%s frame, body of %d bytes", peer.name, len(plaintext))
					require.True(t, proto.Equal(msg.GetBody(), received.GetBody()), "%s frame, body of %d bytes", peer.name, len(plaintext))
				}
			}

			// A compressed body is cut to the size of the compressed data, then decompressed.
			compression := []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{
				protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZSTD,
			}
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.UpdateCompressionAlgorithm(compression))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.UpdateCompressionAlgorithm(compression))
			msg := packTestMessage(70000)
			packed, code := sender.PackMessage(msg, protocolVersion, packTestMaxBodySize)
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)
			head, wireBody := parsePackedMessage(t, packed.UsedSpan())
			require.NotNil(t, head.GetCompression())
			require.Len(t, wireBody, cbcPaddedSize(int(head.GetCompression().GetOriginalSize())))
			received := types.NewMessage()
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.UnpackMessage(received, packed.UsedSpan(), packTestMaxBodySize))
			require.True(t, proto.Equal(msg.GetBody(), received.GetBody()))
		})
	}
}
