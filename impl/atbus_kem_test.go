package libatbus_impl

import (
	"crypto/mlkem"
	"encoding/hex"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	error_code "github.com/atframework/libatbus-go/error_code"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
)

// kemGroups are the ML-KEM groups of the protocol with the sizes of the C++
// kem_algorithm_info_t table: the ek the initiator sends, the ct the responder answers,
// and the shared secret.
var kemGroups = []struct {
	name        string
	keyExchange protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE
	ekSize      int
	ctSize      int
	ssSize      int
	// supported is false for a group crypto/mlkem has no parameter set for.
	supported bool
}{
	{"ML-KEM-512", protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_512, 800, 768, 32, false},
	{"ML-KEM-768", protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_768, 1184, 1088, 32, true},
	{"ML-KEM-1024", protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_1024, 1568, 1568, 32, true},
	{"X25519MLKEM768", protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519_ML_KEM_768, 1216, 1120, 64, true},
	{"SECP256R1MLKEM768", protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_SECP256R1_ML_KEM_768, 1249, 1153, 64, true},
	{"SECP384R1MLKEM1024", protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_SECP384R1_ML_KEM_1024, 1665, 1665, 80, true},
}

var kemTestAlgorithms = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{
	protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_256_GCM,
}

func unhex(t *testing.T, value string) []byte {
	t.Helper()
	decoded, err := hex.DecodeString(value)
	require.NoError(t, err)
	return decoded
}

func kemHandshakeData(sequence uint64, keyExchange protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE, publicKey []byte) *protocol.CryptoHandshakeData {
	return &protocol.CryptoHandshakeData{
		Sequence:   sequence,
		Type:       keyExchange,
		KdfType:    []protocol.ATBUS_CRYPTO_KDF_TYPE{protocol.ATBUS_CRYPTO_KDF_TYPE_ATBUS_CRYPTO_KDF_HKDF_SHA256},
		Algorithms: kemTestAlgorithms,
		PublicKey:  publicKey,
	}
}

// kemExchangeKeys runs the handshake of ConnectionContext up to the reply of the
// responder, which the initiator has not read yet.
func kemExchangeKeys(t *testing.T, initiator, responder *ConnectionContext) (offer, reply *protocol.CryptoHandshakeData) {
	t.Helper()
	offer, reply = &protocol.CryptoHandshakeData{}, &protocol.CryptoHandshakeData{}
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, initiator.HandshakeGenerateSelfKey(0))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, initiator.HandshakeWriteSelfPublicKey(offer, kemTestAlgorithms))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, responder.HandshakeGenerateSelfKey(offer.GetSequence()))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, responder.HandshakeReadPeerKey(offer, kemTestAlgorithms, true))
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, responder.HandshakeWriteSelfPublicKey(reply, kemTestAlgorithms))
	return offer, reply
}

// kemHandshake completes the handshake: the initiator reads the reply, then the
// responder applies the receive cipher the initiator confirmed.
func kemHandshake(t *testing.T, initiator, responder *ConnectionContext) (offer, reply *protocol.CryptoHandshakeData) {
	t.Helper()
	offer, reply = kemExchangeKeys(t, initiator, responder)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, initiator.HandshakeReadPeerKey(reply, kemTestAlgorithms, false))
	responder.ConfirmHandshake(reply.GetSequence())
	return offer, reply
}

// kemDeliver packs a request that carries content for the peer of tx and unpacks it
// on rx. It returns the code of the unpack and the content that arrived.
func kemDeliver(t *testing.T, tx, rx *ConnectionContext, content []byte) (error_code.ErrorType, []byte) {
	t.Helper()

	msg := types.NewMessage()
	msg.MutableBody().MutableDataTransformReq().Content = content
	packed, code := tx.PackMessage(msg, int32(protocol.ATBUS_PROTOCOL_CONST_ATBUS_PROTOCOL_VERSION), 1024*1024)
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)
	received := types.NewMessage()
	code = rx.UnpackMessage(received, packed.UsedSpan(), 1024*1024)
	return code, received.GetBody().GetDataTransformReq().GetContent()
}

// TestKemHandshakeWireFormat checks the ML-KEM groups against the wire layout of C++:
// the initiator sends its raw ek, the responder answers with the raw ct, and neither
// carries the TLS ECPoint length prefix of ECDH. A group without an implementation
// falls back to NONE, as on a C++ backend that lacks it.
func TestKemHandshakeWireFormat(t *testing.T) {
	for _, group := range kemGroups {
		t.Run(group.name, func(t *testing.T) {
			assert.True(t, isKemKeyExchange(group.keyExchange))
			assert.Equal(t, group.supported, keyExchangeSupported(group.keyExchange))

			expected := group.keyExchange
			if !group.supported {
				expected = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE
			}
			assert.Equal(t, expected, NewConnectionContext(group.keyExchange).GetCryptoKeyExchangeAlgorithm())
			if !group.supported {
				return
			}

			initiator, responder := NewConnectionContext(group.keyExchange), NewConnectionContext(group.keyExchange)
			// The responder has nothing to send before it has read the ek of the initiator.
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, responder.HandshakeGenerateSelfKey(1))
			require.Equal(t, error_code.EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_KEY_PAIR,
				responder.HandshakeWriteSelfPublicKey(&protocol.CryptoHandshakeData{}, kemTestAlgorithms))

			offer, reply := kemHandshake(t, initiator, responder)
			assert.Len(t, offer.GetPublicKey(), group.ekSize)
			assert.Len(t, reply.GetPublicKey(), group.ctSize)
			assert.Equal(t, offer.GetSequence(), reply.GetSequence())
			assert.Equal(t, group.keyExchange, reply.GetType())
			// The responder reports the cipher it selected and nothing else.
			assert.Equal(t, kemTestAlgorithms, reply.GetAlgorithms())
		})
	}
}

// kemInitiatorFromSecrets rebuilds the key pair of a ML-KEM initiator from fixed
// secrets: the "d || z" seed of the decapsulation key and the private key of the
// classical half of a hybrid group. It returns the exchange and its encapsulation key.
func kemInitiatorFromSecrets(t *testing.T, vector opensslKemVector) (*kemExchange, string) {
	t.Helper()

	exchange, err := newKemExchange(vector.keyExchange, true)
	require.NoError(t, err)
	seed := unhex(t, vector.mlkemSeed)
	if exchange.params.kem.ciphertextSize == mlkem.CiphertextSize768 {
		exchange.kem, err = mlkem.NewDecapsulationKey768(seed)
	} else {
		exchange.kem, err = mlkem.NewDecapsulationKey1024(seed)
	}
	require.NoError(t, err)

	var classicalPublicKey []byte
	if exchange.params.classical != nil {
		exchange.classical, err = exchange.params.classical.NewPrivateKey(unhex(t, vector.classicalKey))
		require.NoError(t, err)
		classicalPublicKey = exchange.classical.PublicKey().Bytes()
	}
	return exchange, hex.EncodeToString(exchange.params.join(exchange.kem.Encapsulator().Bytes(), classicalPublicKey))
}

// TestKemOpenSslVectors replays handshakes recorded with OpenSSL 3.5.9, which runs the
// five groups through the EVP KEM API that the OpenSSL backend of the C++
// implementation calls. OpenSSL imported the ek libatbus-go derived from the secrets of
// a vector and encapsulated to it: libatbus-go has to derive the same ek again, and to
// decapsulate that ct to the ss of OpenSSL.
func TestKemOpenSslVectors(t *testing.T) {
	for _, group := range kemGroups {
		if !group.supported {
			continue
		}
		t.Run(group.name, func(t *testing.T) {
			index := slices.IndexFunc(opensslKemVectors, func(v opensslKemVector) bool { return v.keyExchange == group.keyExchange })
			require.NotEqual(t, -1, index, "no OpenSSL vector recorded for this group")
			vector := opensslKemVectors[index]

			initiator, encapsulationKey := kemInitiatorFromSecrets(t, vector)
			require.Equal(t, vector.encapsulationKey, encapsulationKey)

			sharedSecret, err := initiator.decapsulate(unhex(t, vector.ciphertext))
			require.NoError(t, err)
			require.Equal(t, group.ssSize, len(sharedSecret))
			require.Equal(t, vector.sharedSecret, hex.EncodeToString(sharedSecret))
		})
	}
}

// TestConnectionContextKemHandshakeRenegotiationAndErrors mirrors C++
// atbus_connection_context::kem_handshake_renegotiation_and_errors: every group runs
// an initial handshake, a renegotiation round, and three error boundaries.
func TestConnectionContextKemHandshakeRenegotiationAndErrors(t *testing.T) {
	for _, group := range kemGroups {
		if !group.supported {
			continue
		}
		t.Run(group.name, func(t *testing.T) {
			client, server := NewConnectionContext(group.keyExchange), NewConnectionContext(group.keyExchange)
			for round := 0; round < 2; round++ {
				content := []byte(fmt.Sprintf("kem-round-%d", round))
				kemHandshake(t, client, server)
				code, received := kemDeliver(t, client, server, content)
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, code)
				require.Equal(t, content, received)
			}

			// A truncated ek fails the encapsulation and leaves the responder nothing to send.
			truncatedServer := NewConnectionContext(group.keyExchange)
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, truncatedServer.HandshakeGenerateSelfKey(9901))
			require.Equal(t, error_code.EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_SECRET,
				truncatedServer.HandshakeReadPeerKey(kemHandshakeData(9901, group.keyExchange, []byte("too short")), kemTestAlgorithms, true))
			require.False(t, truncatedServer.GetWriteCrypto().IsInitialized())
			require.Equal(t, error_code.EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_KEY_PAIR,
				truncatedServer.HandshakeWriteSelfPublicKey(&protocol.CryptoHandshakeData{}, kemTestAlgorithms))

			// A truncated ct fails the decapsulation.
			truncatedClient := NewConnectionContext(group.keyExchange)
			_, reply := kemExchangeKeys(t, truncatedClient, NewConnectionContext(group.keyExchange))
			reply.PublicKey = []byte("too short")
			require.Equal(t, error_code.EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_SECRET,
				truncatedClient.HandshakeReadPeerKey(reply, kemTestAlgorithms, false))
			require.False(t, truncatedClient.IsHandshakeDone())

			// The first byte of a valid ct is flipped. In the NIST curve groups it
			// belongs to the classical point, which is rejected up front. Elsewhere
			// FIPS 203 implicit rejection derives a secret the responder does not
			// share: the handshake succeeds and the first AEAD decryption fails.
			tamperedClient, honestServer := NewConnectionContext(group.keyExchange), NewConnectionContext(group.keyExchange)
			_, serverHello := kemExchangeKeys(t, tamperedClient, honestServer)
			serverHello.PublicKey[0] ^= 0xFF
			errCode := tamperedClient.HandshakeReadPeerKey(serverHello, kemTestAlgorithms, false)
			if kemParamsByType[group.keyExchange].classicalFirst {
				require.Equal(t, error_code.EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_SECRET, errCode)
				return
			}
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, errCode)
			code, _ := kemDeliver(t, honestServer, tamperedClient, []byte("secret payload"))
			require.Equal(t, error_code.EN_ATBUS_ERR_CRYPTO_DECRYPT, code)
		})
	}
}

// TestNodeReloadCryptoKemKeyExchange mirrors C++ node::reload_crypto for the ML-KEM
// groups: a supported group is applied, one the crypto library lacks keeps the current
// type, an unknown value disables the key exchange.
func TestNodeReloadCryptoKemKeyExchange(t *testing.T) {
	var n Node
	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, n.Init(0x12345678, nil))
	t.Cleanup(func() { n.Reset() })

	expected := n.GetCryptoKeyExchangeType()
	for _, group := range kemGroups {
		require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, n.ReloadCrypto(group.keyExchange, 0, kemTestAlgorithms))
		if group.supported {
			expected = group.keyExchange
		}
		assert.Equal(t, expected, n.GetCryptoKeyExchangeType(), group.name)
		assert.Equal(t, expected, n.GetConfigure().CryptoKeyExchangeType, group.name)
	}

	require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS,
		n.ReloadCrypto(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE(999), 0, kemTestAlgorithms))
	assert.Equal(t, protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE, n.GetCryptoKeyExchangeType())
}
