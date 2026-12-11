---
name: protocol-crypto
description: "ECDH and ML-KEM key exchange, encryption/compression algorithms, message framing, and access token authentication in libatbus-go. Use when: working with ConnectionContext, handshake flow, cipher negotiation, pack/unpack, cross-language crypto vectors, access_data signatures."
---

# Protocol & Crypto — libatbus-go

## Protocol Wire Format

Protobuf v3 definition: `protocol/libatbus_protocol.proto`

### Message Structure

- **message_head** — version, type, sequence, source_bus_id, crypto metadata, compression metadata, body_size
- **message_body** — oneof: `custom_command_req/rsp`, `data_transform_req/rsp`, `node_register_req/rsp`, `node_ping_req`, `node_pong_rsp`, `handshake_confirm`
- **register_data** — bus_id, pid, hostname, channels (`channel_data` with `match_scope`, `match_hosts`, `match_namespaces`, `match_labels`), supported schemas/compression, access_key, crypto_handshake, scope, namespace_name, labels
- **forward_data** — from, to, router path, content, flags (REQUIRE_RSP)
- **ping_data** — time_point, crypto_handshake (carries the public key of the key exchange)
- **crypto_handshake_data** — sequence, key exchange type, KDF types, cipher algorithms, public_key (ECDH point or ML-KEM KeyShareEntry), iv_size, tag_size

Protocol version: `ATBUS_PROTOCOL_VERSION = 6`, minimum: `ATBUS_PROTOCOL_MINIMAL_VERSION = 6`.

### Frame Encoding

Message payload: `[vint(header_len)][protobuf_header][body][padding]`

The stream frame adds a four-byte little-endian checksum and a libatbus vint for the payload length. The v6 checksum is the low 32 bits of unseeded XXH3-64 over the entire message payload. Stream framing verifies it before decoding the protocol version.

**Pack order**: serialize body → compress (if size ≥ threshold) → encrypt (random IV) → serialize header → prepend varint length.

**Unpack order**: read varint → parse header → decrypt → decompress → parse body.

Control messages (register, ping/pong, handshake_confirm) are **never** encrypted or compressed.

## Key Exchange Flow (ECDH & ML-KEM)

Implementation: `impl/atbus_connection_context.go`; the ML-KEM groups and their wire layout are in `impl/atbus_kem.go`.

1. **Client** generates its key material, sends the public key + supported algorithms in `ping_data.crypto_handshake`
2. **Server** computes the shared secret, selects best mutual algorithm, responds in `pong` with its public key
3. **Both** derive symmetric key + IV via HKDF-SHA256 from the shared secret
4. **Client** sends `handshake_confirm` to signal cipher switch
5. **Server** switches `receive_cipher` upon confirm receipt

The responder selects the first common cipher in its configured order and sends the selection in the register or pong response. Clients apply their own offer order when reading a legacy C++ responder's full allowlist. The default order matches libatbus and starts with AES-256-GCM, followed by the other AES suites before the ChaCha20 family. XXTEA requires explicit configuration.

When forwarding, pack using the outbound connection's crypto and compression state. The received hop's metadata does not describe the outbound frame.

### ML-KEM Groups

For ML-KEM and hybrid ML-KEM groups, `crypto_handshake_data.public_key` is used in the style of a TLS 1.3 `KeyShareEntry`, without wire-format changes: the initiator sends its raw encapsulation key `ek`, the responder answers with the raw ciphertext `ct` of `Encap(ek)`, and the initiator runs `Decap(dk, ct)`. Neither carries the TLS ECPoint length prefix of the ECDH point.

| Group              | Enum | ek   | ct   | Shared secret | Layout of ek, ct and shared secret                                     |
| ------------------ | ---- | ---- | ---- | ------------- | ---------------------------------------------------------------------- |
| ML-KEM-768         | 12   | 1184 | 1088 | 32            | ML-KEM                                                                 |
| ML-KEM-1024        | 13   | 1568 | 1568 | 32            | ML-KEM                                                                 |
| X25519MLKEM768     | 21   | 1216 | 1120 | 64            | ML-KEM first: `ek768 \| x25519`, `ct768 \| x25519`, `ss768 \| ss25519` |
| SecP256r1MLKEM768  | 22   | 1249 | 1153 | 64            | Classical first: SEC 1 uncompressed point (65 bytes) `\| ML-KEM`       |
| SecP384r1MLKEM1024 | 23   | 1665 | 1665 | 80            | Classical first: SEC 1 uncompressed point (97 bytes) `\| ML-KEM`       |

The classical key pair of a hybrid responder is ephemeral; only its public half travels with the ciphertext. The `access_data` signature covers `public_key`, so it authenticates the `ek` of a request and the `ct` of a response.

ML-KEM-512 (enum 11) is a key exchange type of the protocol that this build cannot run: `crypto/mlkem` has no parameter set for it. `NewConnectionContext` falls back to `ATBUS_CRYPTO_KEY_EXCHANGE_NONE`, and `Node.ReloadCrypto` keeps the current type, as a C++ backend without the group does.

Failure behavior of `HandshakeReadPeerKey` with a ML-KEM group:

- An `ek` or `ct` of the wrong size returns `EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_SECRET`. A responder that failed has no value to write, so `HandshakeWriteSelfPublicKey` returns `EN_ATBUS_ERR_CRYPTO_HANDSHAKE_MAKE_KEY_PAIR`.
- A valid-size ML-KEM ciphertext that was altered does not fail the handshake: FIPS 203 implicit rejection derives a secret the responder does not share, and the first AEAD decryption fails with `EN_ATBUS_ERR_CRYPTO_DECRYPT`.

### Key Refresh

Default interval: 3 hours (`CryptoKeyRefreshInterval`). Periodic re-handshake via ping/pong cycle.

## Supported Algorithms

### Key Exchange

| Algorithm          | Go Support                                         |
| ------------------ | -------------------------------------------------- |
| X25519             | `crypto/ecdh`                                      |
| SECP256R1 (P-256)  | `crypto/ecdh`                                      |
| SECP384R1 (P-384)  | `crypto/ecdh`                                      |
| SECP521R1 (P-521)  | `crypto/ecdh`                                      |
| ML-KEM-512         | Not available: `crypto/mlkem` has no parameter set |
| ML-KEM-768         | `crypto/mlkem`                                     |
| ML-KEM-1024        | `crypto/mlkem`                                     |
| X25519MLKEM768     | `crypto/mlkem` + `crypto/ecdh` (X25519)            |
| SecP256r1MLKEM768  | `crypto/mlkem` + `crypto/ecdh` (P-256)             |
| SecP384r1MLKEM1024 | `crypto/mlkem` + `crypto/ecdh` (P-384)             |

### Symmetric Ciphers

| Algorithm               | Mode           | Go Package                             |
| ----------------------- | -------------- | -------------------------------------- |
| XXTEA                   | Block          | `golang.org/x/crypto` (custom impl)    |
| AES-128/192/256-CBC     | CBC            | `crypto/aes` + `crypto/cipher`         |
| AES-128/192/256-GCM     | AEAD           | `crypto/aes` + `crypto/cipher`         |
| ChaCha20                | Stream (pure)  | `golang.org/x/crypto/chacha20`         |
| ChaCha20-Poly1305-IETF  | AEAD           | `golang.org/x/crypto/chacha20poly1305` |
| XChaCha20-Poly1305-IETF | AEAD           | `golang.org/x/crypto/chacha20poly1305` |

AES-CBC pads to the next block boundary with the padding count, and a body of a whole number of blocks gets no padding block, as XXTEA and C++ `pack_message`. `UnpackMessage` cuts the padding off with `body_size` of the head. `CryptoSession.DecryptWithIV` returns the plaintext with its padding, the caller cuts it off with the size it knows.

### Compression

| Algorithm | Go Package                           |
| --------- | ------------------------------------ |
| Zstd      | `github.com/klauspost/compress/zstd` |
| LZ4       | `github.com/pierrec/lz4/v4`          |
| Snappy    | `github.com/golang/snappy`           |

Compression levels: STORAGE, FAST, LOW_CPU, BALANCED, HIGH_RATIO, MAX_RATIO.

## Access Token Authentication

Implementation: `message_handle/atbus_message_handler.go`

### Signature Format

**Without crypto**:

```
"{timestamp}:{nonce1}-{nonce2}:{bus_id}"
```

**With crypto**:

```
"{timestamp}:{nonce1}-{nonce2}:{bus_id}:{key_exchange_type}:{hex(sha256(pubkey))}"
```

- Algorithm: HMAC-SHA256
- Multiple access tokens supported (up to `AccessTokenMaxNumber = 5`) for zero-downtime key rotation
- Timestamp tolerance: ±300 seconds

### Test Vectors

Binary test vectors in `message_handle/testdata/`:

- `signature_simple_token.bytes` / `.json` — Simple token signature verification
- `signature_binary_token.bytes` / `.json` — Binary token signature verification

## Cross-Language Parity

Crypto and compression test vectors in `impl/testdata/` ensure Go output matches C++ `libatbus` byte-for-byte.
The `tools/testdata_sync_custom_cmd/` tool syncs vectors from the C++ implementation.

Key parity areas:

- ECDH shared secret derivation
- ML-KEM and hybrid groups against OpenSSL 3.5.9, one ML-KEM backend of C++ `libatbus` (`impl/atbus_kem_openssl_vectors_test.go`), and against a C++ node (`TestCrossLang_KeyExchange` in `sample/sample_usage_01`)
- HKDF-SHA256 key expansion
- XXTEA block encryption (8-byte block alignment padding; exact multiples of 8 add 0 bytes)
- AES-CBC block padding (16-byte block boundary; exact multiples of 16 add 0 bytes), against a C++ node in `TestCrossLang_CBCPadding`
- Pure ChaCha20 stream cipher (no AEAD)
- All AEAD ciphers (nonce + ciphertext + tag format)
- All compression algorithms (dictionary-less mode)
