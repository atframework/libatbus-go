// Copyright 2026 atframework
//
// Shared run options: algorithm names, node configuration and the facts every report carries.

package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"time"

	compression "github.com/atframework/atframe-utils-go/algorithm/compression"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
)

const (
	cryptoNone      = "none"
	compressionNone = "none"

	// defaultSendBufferBytes is types.NodeConfigure.SendBufferSize after SetDefaultNodeConfigure.
	defaultSendBufferBytes = 8 * 1024 * 1024
)

// cryptoNames are the cipher names the tools accept, the first six in the order of the C++ report.
var cryptoNames = []string{
	cryptoNone,
	"aes-128-gcm",
	"aes-192-gcm",
	"aes-256-gcm",
	"chacha20",
	"chacha20-poly1305-ietf",
	"xchacha20-poly1305-ietf",
	"aes-128-cbc",
	"aes-192-cbc",
	"aes-256-cbc",
	"xxtea",
}

// compressionNames are the compression algorithms of the protocol that the Go build supports.
var compressionNames = []string{"lz4", "zstd", "snappy", "zlib"}

var compressionLevels = map[string]protocol.ATBUS_COMPRESSION_LEVEL{
	"default":    protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_DEFAULT,
	"fast":       protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_FAST,
	"low-cpu":    protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_LOW_CPU,
	"balanced":   protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_BALANCED,
	"high-ratio": protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_HIGH_RATIO,
	"max-ratio":  protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_MAX_RATIO,
}

// nodeOptions selects the algorithms and limits of one benchmark node. The names are the ones
// the C++ tools accept on their command line.
type nodeOptions struct {
	crypto      string // none or a cipher name such as aes-128-gcm
	compression string // none or an algorithm name such as lz4
	level       string // compression level; stored in the configuration, see buildNodeConfigure
	sendBuffer  uint64 // send buffer limit in bytes, 0 keeps the default of 8 MB
	backlog     int    // limit for connections that have not finished their handshake, 0 keeps the default
	verbose     bool   // libatbus-go debug log to stderr
}

// effectiveSendBufferBytes is the send buffer limit a sender emulates: its own, else the default.
func (o nodeOptions) effectiveSendBufferBytes() uint64 {
	if o.sendBuffer > 0 {
		return o.sendBuffer
	}
	return defaultSendBufferBytes
}

// buildNodeConfigure turns the algorithm names into a node configuration. A cipher is combined
// with an X25519 key exchange and offered as the only allowed algorithm, as the C++ tools do.
//
// The compression level is only stored: the data path of libatbus-go compresses with
// compression.LevelBalanced whatever NodeConfigure.CompressionLevel says.
func buildNodeConfigure(o nodeOptions) (*types.NodeConfigure, error) {
	if !containsName(cryptoNames, o.crypto) {
		return nil, fmt.Errorf("unsupported crypto %q (want one of %s)", o.crypto, strings.Join(cryptoNames, ", "))
	}
	if o.compression != compressionNone && !containsName(compressionNames, o.compression) {
		return nil, fmt.Errorf("unsupported compression %q (want %s or %s)", o.compression,
			strings.Join(compressionNames, ", "), compressionNone)
	}
	// An empty level is the default one.
	level, ok := compressionLevels[o.level]
	if o.level == "" {
		level, ok = compressionLevels["default"]
	}
	if !ok {
		return nil, fmt.Errorf("unsupported compression level %q", o.level)
	}

	conf := &types.NodeConfigure{}
	types.SetDefaultNodeConfigure(conf)

	conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE
	conf.CryptoAllowAlgorithms = nil
	if o.crypto != cryptoNone {
		conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519
		conf.CryptoAllowAlgorithms = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{types.ParseCryptoAlgorithmName(o.crypto)}
	}

	conf.CompressionAllowAlgorithms = nil
	conf.CompressionLevel = level
	if o.compression != compressionNone {
		algorithm := types.ParseCompressionAlgorithmName(o.compression)
		if !types.IsCompressionAlgorithmSupported(algorithm) {
			return nil, fmt.Errorf("compression %q is not supported by this build", o.compression)
		}
		conf.CompressionAllowAlgorithms = []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{algorithm}
	}

	if o.sendBuffer > 0 {
		conf.SendBufferSize = o.sendBuffer
	}
	if o.backlog > 0 {
		conf.BackLog = int32(o.backlog)
	}
	return conf, nil
}

func containsName(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}

// cryptoAlgorithmName is the inverse of types.ParseCryptoAlgorithmName for the known names.
func cryptoAlgorithmName(algorithm protocol.ATBUS_CRYPTO_ALGORITHM_TYPE) string {
	for _, name := range cryptoNames {
		if types.ParseCryptoAlgorithmName(name) == algorithm {
			return name
		}
	}
	return fmt.Sprintf("unknown(%d)", int32(algorithm))
}

// compressionAlgorithmName is the inverse of types.ParseCompressionAlgorithmName for the known names.
func compressionAlgorithmName(algorithm protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE) string {
	if algorithm == protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_NONE {
		return compressionNone
	}
	for _, name := range compressionNames {
		if types.ParseCompressionAlgorithmName(name) == algorithm {
			return name
		}
	}
	return fmt.Sprintf("unknown(%d)", int32(algorithm))
}

func compressionAdapterByName(name string) (compression.Algorithm, bool) {
	switch name {
	case "zstd":
		return compression.AlgorithmZstd, true
	case "lz4":
		return compression.AlgorithmLz4, true
	case "snappy":
		return compression.AlgorithmSnappy, true
	case "zlib":
		return compression.AlgorithmZlib, true
	default:
		return compression.AlgorithmNone, false
	}
}

// runConfig is the "config" object of a JSON report: the settings the run was started with.
type runConfig struct {
	Crypto          string  `json:"crypto"`
	KeyExchange     string  `json:"key_exchange"`
	Compression     string  `json:"compression"`
	Level           string  `json:"level"`
	PayloadSize     int     `json:"payload_size"`
	DurationSec     float64 `json:"duration_sec,omitempty"`
	SendBufferBytes uint64  `json:"send_buffer_bytes,omitempty"`
	Backlog         int32   `json:"backlog,omitempty"`
	PinnedCPUs      string  `json:"pinned_cpus,omitempty"` // the CPUs the process is pinned to, empty when it runs on every CPU
	GOMAXPROCS      int     `json:"gomaxprocs"`
}

func newRunConfig(o nodeOptions, pinnedCPUs string) runConfig {
	keyExchange := cryptoNone
	if o.crypto != cryptoNone {
		keyExchange = "x25519"
	}
	return runConfig{
		Crypto:      o.crypto,
		KeyExchange: keyExchange,
		Compression: o.compression,
		Level:       o.level,
		PinnedCPUs:  pinnedCPUs,
		GOMAXPROCS:  runtime.GOMAXPROCS(0),
	}
}

// runtimeInfo is the "runtime" object of a JSON report: the Go runtime the process ran on.
type runtimeInfo struct {
	Go              string  `json:"go"`
	GOOS            string  `json:"os"`
	GOARCH          string  `json:"arch"`
	GOMAXPROCS      int     `json:"gomaxprocs"`
	GOGC            string  `json:"gogc,omitempty"`
	GOMEMLIMIT      string  `json:"gomemlimit,omitempty"`
	NumGC           int64   `json:"numgc"`
	GCPauseTotalMS  float64 `json:"gc_pause_ms_total"`
	TotalAllocBytes uint64  `json:"total_alloc_bytes"`
	HeapInuseBytes  uint64  `json:"heap_inuse_bytes"`
	HeapSysBytes    uint64  `json:"heap_sys_bytes"`
	GCCPUSeconds    float64 `json:"gc_cpu_seconds"` // CPU seconds the GC used, including background workers and assists
	Goroutines      int     `json:"goroutines"`
}

// readRuntimeInfo samples the GC and heap counters of the calling process.
func readRuntimeInfo() runtimeInfo {
	var gc debug.GCStats
	debug.ReadGCStats(&gc)
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	return runtimeInfo{
		Go:              runtime.Version(),
		GOOS:            runtime.GOOS,
		GOARCH:          runtime.GOARCH,
		GOMAXPROCS:      runtime.GOMAXPROCS(0),
		GOGC:            os.Getenv("GOGC"),
		GOMEMLIMIT:      os.Getenv("GOMEMLIMIT"),
		NumGC:           gc.NumGC,
		GCPauseTotalMS:  float64(gc.PauseTotal) / float64(time.Millisecond),
		TotalAllocBytes: mem.TotalAlloc,
		HeapInuseBytes:  mem.HeapInuse,
		HeapSysBytes:    mem.HeapSys,
		Goroutines:      runtime.NumGoroutine(),
		GCCPUSeconds:    gcCPUSeconds(),
	}
}

// parseIntList parses a comma separated list of integers, as accepted by -sizes and -nodes.
func parseIntList(spec string) ([]int, error) {
	var values []int
	for _, field := range strings.Split(spec, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		value, err := strconv.Atoi(field)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer: %w", field, err)
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("empty list")
	}
	return values, nil
}

// gcCPUSeconds returns the CPU seconds the garbage collector has used so far, see the
// /cpu/classes/gc/total:cpu-seconds metric of runtime/metrics.
func gcCPUSeconds() float64 {
	samples := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}}
	metrics.Read(samples)
	if samples[0].Value.Kind() != metrics.KindFloat64 {
		return 0
	}
	return samples[0].Value.Float64()
}
