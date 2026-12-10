# libatbus-go

**libatbus-go** is the Go implementation of the [libatbus](https://github.com/atframework/libatbus) message bus abstraction layer.
It provides cross-language interoperability with the C++ `libatbus` for building tree-structured, encrypted, compressed service-to-service communication.

- **Module**: `github.com/atframework/libatbus-go`
- **License**: MIT
- **Language**: Go 1.27+
- **C++ reference**: `atsf4g-co/atframework/libatbus`

## Directory Structure

```
libatbus-go/
├── atbus_connection.go          # Root-level connection public API
├── atbus_endpoint.go            # Root-level endpoint public API
├── atbus_node.go                # Root-level node public API
├── libatbus_error.go            # Root-level error code mapping
├── libatbus_protocol.go         # Root-level protocol helpers
├── generate.go                  # go:generate marker (!windows: env GOWORK=off go tool -modfile tools.mod atbuild proto)
├── generate_windows.go          # go:generate marker (windows: cmd /c set GOWORK=off&& go tool -modfile tools.mod atbuild proto)
├── buffer/                      # Buffer management (varint, ring buffer, static block)
│   ├── buffer_algorithm.go
│   ├── buffer_block.go
│   ├── buffer_manager.go
│   └── static_buffer_block.go
├── channel/                     # Transport channels
│   ├── io_stream/               # TCP / Unix socket / named pipe I/O
│   │   ├── channel_io_stream.go # Channel lifecycle, accept, connect, callbacks
│   │   ├── frame_codec.go       # Frame encoding/decoding (varint length prefix)
│   │   ├── types.go             # Channel types and constants
│   │   ├── listen_unix.go       # Unix-specific listener
│   │   ├── listen_windows.go    # Windows-specific listener
│   │   ├── pipe_unix.go         # Unix pipe support
│   │   └── pipe_windows.go      # Windows named pipe support
│   └── utility/                 # Address parsing, priority calculation
│       └── channel_utility.go
├── error_code/                  # Error code enum (ATBUS_ERROR_TYPE)
│   └── libatbus_error.go
├── impl/                        # Core implementation
│   ├── atbus_node.go            # Node: init, routing, event loop, crypto, GC
│   ├── atbus_endpoint.go        # Endpoint: remote node, ctrl+data connections
│   ├── atbus_connection.go      # Connection: state machine, I/O dispatch
│   ├── atbus_connection_context.go      # ECDH/ML-KEM handshake, cipher, compression, pack/unpack
│   ├── atbus_kem.go                     # ML-KEM and hybrid ML-KEM groups, wire layout of C++
│   ├── atbus_connection_context_test.go # Cross-language encryption/compression vectors
│   ├── atbus_topology.go        # Topology: peer registry, relation queries
│   └── testdata/                # Binary test vectors (*.bytes + *.json)
├── message_handle/              # Message dispatch (register, ping/pong, forward, auth)
│   ├── atbus_message_handler.go
│   └── testdata/                # Signature test vectors
├── protocol/                    # Protobuf v3 wire format
│   ├── libatbus_protocol.proto  # Source of truth
│   ├── libatbus_protocol.pb.go  # Generated
│   └── libatbus_protocol_mutable.pb.go  # Generated (Mutable/Clone extensions)
├── types/                       # Public type definitions & interfaces
│   ├── atbus_node.go            # Node types, config, event callbacks
│   ├── atbus_endpoint.go        # Endpoint types, statistics
│   ├── atbus_connection.go      # Connection types, state enum
│   ├── atbus_connection_context.go  # Crypto context types
│   ├── atbus_message.go         # Message types
│   ├── atbus_topology.go        # Topology types, relation enum
│   ├── atbus_algorithm_parse.go # Algorithm name parsing helpers
│   ├── atbus_common_types.go    # Shared constants and types
│   └── channel_address.go       # Channel address types
├── tools/                       # Utilities
│   ├── benchmark/               # Throughput benchmark: send / recv / pair / multinode / report
│   ├── check_cpp_test_coverage.py  # Compare C++ cases, fixtures and Go test results
│   ├── cpp_test_cases.tsv          # C++ cases and their Go tests
│   └── testdata_sync_custom_cmd/   # Cross-language test vector sync tool
├── docs/                        # Benchmark report (Benchmark.md) and its archived data (benchmark/<date>/)
└── Plan.md                      # Functional completion plan (Chinese)
```

## Architecture

```
┌───────────────────────────────────────────────────────┐
│  Application (SendData / OnForwardRequest callback)   │
├───────────────────────────────────────────────────────┤
│  Node          — routing, event loop, crypto config   │
├───────────────────────────────────────────────────────┤
│  Topology      — peer registry, relation queries      │
├───────────────────────────────────────────────────────┤
│  Endpoint      — remote node, ctrl + data connections │
├───────────────────────────────────────────────────────┤
│  Message Handler — dispatch: register/ping/forward    │
├───────────────────────────────────────────────────────┤
│  Connection    — state machine, I/O read/write        │
├───────────────────────────────────────────────────────┤
│  ConnectionContext — ECDH/ML-KEM handshake, cipher    │
├───────────────────────────────────────────────────────┤
│  Channel       — transport (TCP, Unix, named pipe)    │
├───────────────────────────────────────────────────────┤
│  Protocol      — Protobuf v3 wire format              │
└───────────────────────────────────────────────────────┘
```

## C++ Parity & Design Boundaries

This module aims for feature parity with C++ `libatbus`, with the following **intentional exclusions**:

| Feature | Reason |
|---------|--------|
| `mem://` channel | In-process memory ring buffer (Go uses goroutines, not needed) |
| `shm://` channel | Cross-process shared memory (not applicable in Go deployment) |
| `ref_object()` / `unref_object()` | Go uses GC; no manual reference counting |
| `get_evloop()` | Go uses goroutines instead of libuv event loop |
| `get_crypto_key_exchange_context()` | Go `crypto/ecdh` and `crypto/mlkem` are stateless |
| ML-KEM-512 key exchange | `crypto/mlkem` has no parameter set for it; the node keeps its previous key exchange type, as a C++ backend without the group does |

### Supported Channel Types

| Channel | Scheme | Scope | Priority |
|---------|--------|-------|----------|
| Unix Socket | `unix://` | Same host | Medium-High (+0x16) |
| Named Pipe | `pipe://` | Same host (Windows) | Medium-High (+0x16) |
| TCP | `ipv4://`, `ipv6://`, `dns://` | Network | Base (+0x03) |

### Encryption & Compression

**Key Exchange**: X25519, SECP256R1, SECP384R1, SECP521R1 (`crypto/ecdh`); ML-KEM-768, ML-KEM-1024, X25519MLKEM768, SecP256r1MLKEM768, SecP384r1MLKEM1024 (`crypto/mlkem`). ML-KEM-512 is not available.

**Symmetric Ciphers**: XXTEA, AES-128/192/256-CBC, AES-128/192/256-GCM, ChaCha20, ChaCha20-Poly1305-IETF, XChaCha20-Poly1305-IETF

AES-CBC pads to the next block boundary with the padding count, and a body of a whole number of blocks gets no padding block, as in C++. The receiver cuts the padding off with `body_size` of the head.

**KDF**: HKDF-SHA256

**Compression**: Zstd, LZ4, Snappy

**Access Token Auth**: HMAC-SHA256 signatures with timestamp tolerance (±300s)

### Connection Lifecycle

```
[Created] → kConnecting → kHandshaking → kConnected ⇄ (key refresh) → kDisconnecting → [Destroyed]
```

## Concurrency Model

Go libatbus-go uses goroutines instead of a libuv event loop:

- **Node loop**: `Poll()` and `Proc()` dispatch queued connection and message events, including registration and topology updates. `Proc()` also advances timers. Call node state operations on this loop.
- **I/O goroutines**: Per-connection read/write loops in `channel/io_stream` enqueue events for the node loop.
- **Synchronization**: `sync.Mutex` is required on shared state:
  - `Endpoint` — protects `ctrlConn`, `dataConn`, `flags` (accessed from I/O goroutine disconnect callbacks and main loop GC)
  - `nodeEventTimer.pingList` — protects the LRU ping timer map (accessed from I/O goroutine disconnect callbacks and main loop `processPingTimers`)
- **Design rule**: Snapshot-and-release pattern — lock briefly to copy/clear state, then operate on the snapshot outside the lock to avoid deadlocks

## Build & Code Generation

```bash
# Generate protobuf code (cached via atbuild; GOWORK=off is required when a go.work is active)
GOWORK=off go tool -modfile tools.mod atbuild proto
# Windows PowerShell:
# $env:GOWORK='off'; go tool -modfile tools.mod atbuild proto

# Or via go generate (works in both standalone and go.work workspace modes)
go generate ./...

# Build (standalone check with GOWORK=off)
go build ./...

# Run all tests
go test ./...

# Run tests with verbose output
go test -v ./...

# Run specific test
go test -v -run "TestNodeRegParity" ./impl/
```

### Dependencies

| Dependency | Purpose |
|------------|---------|
| `github.com/atframework/atframe-utils-go` | Utility library (LRU map, algorithms) |
| `github.com/stretchr/testify` | Test assertions |
| `golang.org/x/crypto` | ChaCha20, XXTEA, extended crypto |
| `google.golang.org/protobuf` | Protobuf runtime |

## Unit Testing

### Test Framework

- Go native `testing` package + `github.com/stretchr/testify/assert`
- Time-driven testing via `Proc(now)` instead of wall-clock waits
- Cross-language binary test vectors for crypto/compression parity

### Test Organization

| Location | Count | Coverage |
|----------|-------|---------|
| `impl/atbus_node_*_test.go` | ~80+ tests | Node lifecycle, registration, messaging, routing, blacklist, fault tolerance, regression |
| `impl/atbus_connection_context_test.go` | ~37 tests | ECDH handshake, cipher, compression (cross-language vectors) |
| `impl/atbus_kem*_test.go` | 4 tests | ML-KEM groups: wire sizes, OpenSSL vectors, renegotiation, reload |
| `impl/atbus_connection_context_cbc_test.go` | 2 tests | AES-CBC padding on the wire |
| `impl/atbus_connection_test.go` | 7 tests | Connection lifecycle |
| `impl/atbus_endpoint_test.go` | 3 tests | Endpoint behavior |
| `impl/atbus_topology_test.go` | 9 tests | Peer CRUD, relation queries |
| `message_handle/*_test.go` | ~16 tests | Access data signatures, message dispatch |
| `buffer/*_test.go` | ~11 tests | Varint, buffer managers |
| `channel/io_stream/*_test.go` | ~13 tests | Frame codec, TCP/Unix/pipe I/O |
| `channel/utility/*_test.go` | Tests | Address parsing |
| `error_code/*_test.go` | 6 tests | Error code mapping |
| Root `*_test.go` | Tests | Public API parity |

### Test Naming Convention

```
Test[Component][Parity_][Scenario]
```

Examples: `TestNodeRegParity_BasicSingleNode`, `TestConnectionContextHandshake`, `TestBufferBlockBasic`.

### Running Tests

```bash
cd atframework/libatbus-go
go test ./...
```

## Coding Conventions

1. **Naming**: Follow Go standard — exported names `PascalCase`, unexported `camelCase`
2. **Error handling**: Return `error` values; use `error_code` package for bus-specific errors
3. **Testing**: AAA pattern (Arrange-Act-Assert); use `testify/assert`
4. **Proto generation**: `protoc-gen-go` + custom `protoc-gen-mutable` plugin
5. **Logging**: Use `github.com/atframework/atframe-utils-go/log`
6. **如非必要，勿增实体** (Do not add entities unless necessary)

## How-to Guides (Skills)

Detailed operational playbooks are in `.agents/skills/` (cross-client [Agent Skills](https://agentskills.io/) standard):

| Skill | Path | Description |
|-------|------|-------------|
| Build | `.agents/skills/build/SKILL.md` | Build, code generation, dependencies |
| Testing | `.agents/skills/testing/SKILL.md` | Run and write tests, cross-language vectors, concurrency testing |
| Protocol & Crypto | `.agents/skills/protocol-crypto/SKILL.md` | ECDH/ML-KEM handshake, encryption/compression, message framing, access token auth |
| Architecture | `.agents/skills/architecture/SKILL.md` | Module structure, concurrency model, C++ parity patterns |

## Performance

- Benchmark tool: `tools/benchmark/` — build, run and rating rules in [tools/benchmark/README.md](tools/benchmark/README.md); `go test ./tools/benchmark/` covers the tool itself.
- Results and analysis: [docs/Benchmark.md](docs/Benchmark.md), archived data under `docs/benchmark/<date>/`.
- Hot paths format a Debug entry only after `Node.IsDebugLogEnabled()` says it is written; the entry itself stays. Info, Warn and Error entries are not guarded: business loggers run at Info or above.
- A received callback is told by the `privDataOwned` parameter of `IoStreamCallbackFunc` whether it may keep `privData`: payloads above `io_stream.DataSmallSize` own their buffer, smaller ones are views into the reused read buffer and have to be copied by anyone who keeps them. The flag belongs to that one callback, it is not stored on the connection.
