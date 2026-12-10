package libatbus_impl

import (
	"crypto"
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"fmt"
	"slices"

	protocol "github.com/atframework/libatbus-go/protocol"
)

// The handshake reuses crypto_handshake_data.public_key as a TLS 1.3 KeyShareEntry
// for the ML-KEM groups: the initiator sends its raw encapsulation key (ek), the
// responder answers with the raw ciphertext (ct), and neither carries the length
// prefix of the ECDH point. Sizes and the order of the hybrid components follow
// the C++ implementation (atframe_utils crypto_dh.cpp, supported_kem_algorithms).

// Sizes of the classical public value of the hybrid groups: an X25519 public value,
// and a SEC 1 uncompressed point (0x04 || X || Y) for the NIST curves.
const (
	x25519PublicKeySize    = 32
	secp256r1PublicKeySize = 65
	secp384r1PublicKeySize = 97
)

// mlkemParams is one FIPS 203 parameter set of the crypto/mlkem package.
type mlkemParams struct {
	publicKeySize  int
	ciphertextSize int
	generateKey    func() (crypto.Decapsulator, error)
	newPublicKey   func(encapsulationKey []byte) (crypto.Encapsulator, error)
}

var (
	mlkem768 = mlkemParams{
		publicKeySize:  mlkem.EncapsulationKeySize768,
		ciphertextSize: mlkem.CiphertextSize768,
		generateKey: func() (crypto.Decapsulator, error) {
			return mlkem.GenerateKey768()
		},
		newPublicKey: func(encapsulationKey []byte) (crypto.Encapsulator, error) {
			return mlkem.NewEncapsulationKey768(encapsulationKey)
		},
	}
	mlkem1024 = mlkemParams{
		publicKeySize:  mlkem.EncapsulationKeySize1024,
		ciphertextSize: mlkem.CiphertextSize1024,
		generateKey: func() (crypto.Decapsulator, error) {
			return mlkem.GenerateKey1024()
		},
		newPublicKey: func(encapsulationKey []byte) (crypto.Encapsulator, error) {
			return mlkem.NewEncapsulationKey1024(encapsulationKey)
		},
	}
)

// kemParams is the wire layout of one ML-KEM or hybrid ML-KEM key exchange type.
type kemParams struct {
	kem mlkemParams
	// classical is nil for the pure ML-KEM groups.
	classical              ecdh.Curve
	classicalPublicKeySize int
	// classicalFirst puts the classical component ahead of the ML-KEM one, as the
	// NIST curve groups do. X25519MLKEM768 sends its ML-KEM component first.
	classicalFirst bool
}

func (p kemParams) encapsulationKeySize() int {
	return p.kem.publicKeySize + p.classicalPublicKeySize
}

func (p kemParams) ciphertextSize() int {
	return p.kem.ciphertextSize + p.classicalPublicKeySize
}

// split separates the ML-KEM and the classical parts of a peer buffer.
func (p kemParams) split(buffer []byte, kemSize int) (kem, classical []byte) {
	if p.classical == nil {
		return buffer, nil
	}
	if p.classicalFirst {
		return buffer[p.classicalPublicKeySize:], buffer[:p.classicalPublicKeySize]
	}
	return buffer[:kemSize], buffer[kemSize:]
}

// join places the ML-KEM and the classical parts in the wire order of the group.
func (p kemParams) join(kem, classical []byte) []byte {
	if p.classical == nil {
		return kem
	}
	if p.classicalFirst {
		return slices.Concat(classical, kem)
	}
	return slices.Concat(kem, classical)
}

// kemParamsByType lists the ML-KEM groups of ATBUS_CRYPTO_KEY_EXCHANGE_TYPE that
// this build can run. crypto/mlkem has no ML-KEM-512, so that group stays
// unsupported here like on a C++ backend without it.
var kemParamsByType = map[protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE]kemParams{
	protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_768:  {kem: mlkem768},
	protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_1024: {kem: mlkem1024},
	protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519_ML_KEM_768: {
		kem:                    mlkem768,
		classical:              ecdh.X25519(),
		classicalPublicKeySize: x25519PublicKeySize,
	},
	protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_SECP256R1_ML_KEM_768: {
		kem:                    mlkem768,
		classical:              ecdh.P256(),
		classicalPublicKeySize: secp256r1PublicKeySize,
		classicalFirst:         true,
	},
	protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_SECP384R1_ML_KEM_1024: {
		kem:                    mlkem1024,
		classical:              ecdh.P384(),
		classicalPublicKeySize: secp384r1PublicKeySize,
		classicalFirst:         true,
	},
}

// isKemKeyExchange reports whether a key exchange type is one of the ML-KEM groups.
func isKemKeyExchange(keyExchange protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE) bool {
	switch keyExchange {
	case protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_512,
		protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_768,
		protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_ML_KEM_1024,
		protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519_ML_KEM_768,
		protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_SECP256R1_ML_KEM_768,
		protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_SECP384R1_ML_KEM_1024:
		return true
	default:
		return false
	}
}

// keyExchangeSupported reports whether this build can run a key exchange type.
func keyExchangeSupported(keyExchange protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE) bool {
	if keyExchangeCurve(keyExchange) != nil {
		return true
	}
	_, ok := kemParamsByType[keyExchange]
	return ok
}

// kemExchange is the secret key material of one side of a ML-KEM handshake. It is
// dropped once the shared secret exists; the public value to send is kept by the
// crypto session.
type kemExchange struct {
	keyExchange protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE
	params      kemParams
	// An initiator owns a key pair and decapsulates. A responder encapsulates
	// against the ek of the peer and has no key pair before that.
	initiator bool
	kem       crypto.Decapsulator
	classical *ecdh.PrivateKey
}

func newKemExchange(keyExchange protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE, initiator bool) (*kemExchange, error) {
	params, ok := kemParamsByType[keyExchange]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrCryptoAlgorithmNotSupported, keyExchangeString(keyExchange))
	}
	return &kemExchange{
		keyExchange: keyExchange,
		params:      params,
		initiator:   initiator,
	}, nil
}

// generateKeyPair creates the key pair of the side that starts the handshake and
// returns its encapsulation key.
func (k *kemExchange) generateKeyPair() ([]byte, error) {
	var err error
	if k.kem, err = k.params.kem.generateKey(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCryptoHandshakeFailed, err)
	}

	kemPublicKey := k.kem.Encapsulator().Bytes()
	var classicalPublicKey []byte
	if k.params.classical != nil {
		if k.classical, err = k.params.classical.GenerateKey(rand.Reader); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCryptoHandshakeFailed, err)
		}
		classicalPublicKey = k.classical.PublicKey().Bytes()
	}

	return k.params.join(kemPublicKey, classicalPublicKey), nil
}

// encapsulate runs the responder side against the ek of the initiator. It returns
// the shared secret and the ciphertext to send back.
func (k *kemExchange) encapsulate(peerEncapsulationKey []byte) (sharedKey, ciphertext []byte, err error) {
	if len(peerEncapsulationKey) != k.params.encapsulationKeySize() {
		return nil, nil, fmt.Errorf("%w: %s wants %d bytes, got %d", ErrCryptoInvalidKeySize,
			keyExchangeString(k.keyExchange), k.params.encapsulationKeySize(), len(peerEncapsulationKey))
	}

	kemPublicKey, classicalPublicKey := k.params.split(peerEncapsulationKey, k.params.kem.publicKeySize)
	encapsulator, err := k.params.kem.newPublicKey(kemPublicKey)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrCryptoKeyExchangeFailed, err)
	}
	kemSharedKey, kemCiphertext := encapsulator.Encapsulate()

	sharedKey, ciphertext = kemSharedKey, kemCiphertext
	if k.params.classical != nil {
		// The classical key pair of the responder is ephemeral: only its public
		// half travels with the ciphertext.
		privateKey, err := k.params.classical.GenerateKey(rand.Reader)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrCryptoHandshakeFailed, err)
		}
		classicalSharedKey, err := classicalSharedSecret(privateKey, classicalPublicKey, k.params.classical)
		if err != nil {
			return nil, nil, err
		}
		sharedKey = k.params.join(kemSharedKey, classicalSharedKey)
		ciphertext = k.params.join(kemCiphertext, privateKey.PublicKey().Bytes())
	}

	return sharedKey, ciphertext, nil
}

// decapsulate runs the initiator side against the ct of the responder. A
// ciphertext of the right size that was tampered with does not fail: FIPS 203
// implicit rejection derives a secret the peer does not share.
func (k *kemExchange) decapsulate(peerCiphertext []byte) ([]byte, error) {
	if len(peerCiphertext) != k.params.ciphertextSize() {
		return nil, fmt.Errorf("%w: %s wants %d bytes, got %d", ErrCryptoInvalidKeySize,
			keyExchangeString(k.keyExchange), k.params.ciphertextSize(), len(peerCiphertext))
	}

	kemCiphertext, classicalPublicKey := k.params.split(peerCiphertext, k.params.kem.ciphertextSize)
	kemSharedKey, err := k.kem.Decapsulate(kemCiphertext)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCryptoKeyExchangeFailed, err)
	}
	if k.params.classical == nil {
		return kemSharedKey, nil
	}

	classicalSharedKey, err := classicalSharedSecret(k.classical, classicalPublicKey, k.params.classical)
	if err != nil {
		return nil, err
	}
	return k.params.join(kemSharedKey, classicalSharedKey), nil
}

// classicalSharedSecret derives the ECDH half of a hybrid group. crypto/ecdh
// rejects a point that is not on the curve and an all-zero X25519 result.
func classicalSharedSecret(privateKey *ecdh.PrivateKey, peerPublicKey []byte, curve ecdh.Curve) ([]byte, error) {
	publicKey, err := curve.NewPublicKey(peerPublicKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCryptoKeyExchangeFailed, err)
	}
	sharedKey, err := privateKey.ECDH(publicKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCryptoKeyExchangeFailed, err)
	}
	return sharedKey, nil
}
