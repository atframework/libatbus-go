// Copyright 2026 atframework

package main

import (
	"testing"

	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSinglePairCombosListTheMatrixOfTheCxxReport(t *testing.T) {
	combos := singlePairCombos()
	require.Len(t, combos, 22, "6 ciphers, 4 compression algorithms and their 12 combinations")
	seen := map[string]bool{}
	for _, c := range combos {
		assert.False(t, seen[c.key()], "%s is listed twice", c.key())
		seen[c.key()] = true
	}
	assert.Contains(t, seen, "none|none")
	for _, compression := range compressionNames {
		assert.Contains(t, seen, "none|"+compression)
		for _, cipher := range combinedCryptos {
			assert.Contains(t, seen, cipher+"|"+compression)
		}
	}
	// No compression level in the keys: the Go data path has only one.
	for key := range seen {
		assert.NotContains(t, key, "@")
	}
}

func TestMultinodeCombosListTwentyConfigurations(t *testing.T) {
	combos := multinodeCombos()
	require.Len(t, combos, 20, "the baseline, 4 compression algorithms, 3 ciphers and their 12 combinations")
	assert.Equal(t, combo{cryptoNone, compressionNone}, combos[0])
}

func TestSelectCombosFiltersByKey(t *testing.T) {
	all := singlePairCombos()

	selected, err := selectCombos("all", all)
	require.NoError(t, err)
	assert.Equal(t, all, selected)

	selected, err = selectCombos("aes-128-gcm|zstd, none|none", all)
	require.NoError(t, err)
	assert.Equal(t, []combo{{"aes-128-gcm", "zstd"}, {cryptoNone, compressionNone}}, selected)

	_, err = selectCombos("aes-128-gcm|zstd@high-ratio", all)
	assert.Error(t, err, "a level is not part of a key")
}

func TestComboNames(t *testing.T) {
	c := combo{"aes-128-gcm", "zstd"}
	assert.Equal(t, "aes-128-gcm|zstd", c.key())
	assert.Equal(t, "aes-128-gcm__zstd__1024", c.dirName(1024))
	assert.Equal(t, "zstd + aes-128-gcm", c.label())
	assert.Equal(t, "aes-128-gcm", combo{"aes-128-gcm", compressionNone}.label())
	assert.Equal(t, "lz4", combo{cryptoNone, "lz4"}.label())
	assert.Equal(t, "none", combo{cryptoNone, compressionNone}.label())
}

func TestPairPlanOrdersBySizeThenCombination(t *testing.T) {
	plan := pairPlan([]int{200, 1024}, []combo{{cryptoNone, compressionNone}, {"aes-128-gcm", "lz4"}})
	require.Len(t, plan, 4)
	assert.Equal(t, "none__none__200", plan[0].combo.dirName(plan[0].size))
	assert.Equal(t, "aes-128-gcm__lz4__200", plan[1].combo.dirName(plan[1].size))
	assert.Equal(t, "none__none__1024", plan[2].combo.dirName(plan[2].size))
}

func TestMultiPlanOrdersByNodesThenSizeThenCombination(t *testing.T) {
	plan := multiPlan([]int{2, 10}, []int{200, 1024}, multinodeCombos())
	require.Len(t, plan, 80)
	assert.Equal(t, "n2__none__none__200", plan[0].name())
	assert.Equal(t, "n2__chacha20-poly1305-ietf__zlib__200", plan[19].name())
	assert.Equal(t, "n2__none__none__1024", plan[20].name())
	assert.Equal(t, "n10__none__none__200", plan[40].name())
}

func TestInflightCapFollowsTheSendBufferBytes(t *testing.T) {
	const queue = 1024 // io_stream.DefaultWriteQueueSize
	assert.Equal(t, 0, inflightCap(0, 200), "no limit")
	assert.Equal(t, 0, inflightCap(defaultSendBufferBytes, 200), "the frame limit of the channel comes first")
	assert.Equal(t, 4, inflightCap(1<<20, 307200), "1 MB holds four 300 KB messages")
	assert.Equal(t, 28, inflightCap(defaultSendBufferBytes, 307200), "8 MB holds 28")
	assert.Equal(t, 128, inflightCap(defaultSendBufferBytes, 65536))
	assert.Equal(t, 1, inflightCap(1024, 307200), "never zero: one message always fits")
}

func TestParseIntList(t *testing.T) {
	values, err := parseIntList("200, 1024,307200")
	require.NoError(t, err)
	assert.Equal(t, []int{200, 1024, 307200}, values)
	_, err = parseIntList("200,a")
	assert.Error(t, err)
	_, err = parseIntList(" , ")
	assert.Error(t, err, "an empty list is an error")
}

func TestParseEnvSpec(t *testing.T) {
	env, err := parseEnvSpec("GOGC=800, GOMEMLIMIT=1GiB")
	require.NoError(t, err)
	assert.Equal(t, []string{"GOGC=800", "GOMEMLIMIT=1GiB"}, env)
	_, err = parseEnvSpec("GOGC")
	assert.Error(t, err)
}

func TestSenderListenAddressIsTheReceiverPortPlusOne(t *testing.T) {
	addr, err := senderListenAddress("ipv4://127.0.0.1:15000")
	require.NoError(t, err)
	assert.Equal(t, "ipv4://127.0.0.1:15001", addr)
	_, err = senderListenAddress("unix:///tmp/atbus.sock")
	assert.Error(t, err, "no port to add to")
}

func TestBuildNodeConfigureOffersExactlyTheSelectedAlgorithms(t *testing.T) {
	conf, err := buildNodeConfigure(nodeOptions{crypto: "aes-256-gcm", compression: "lz4", level: "fast", sendBuffer: 1 << 20, backlog: 2048})
	require.NoError(t, err)
	assert.Equal(t, protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519, conf.CryptoKeyExchangeType)
	assert.Equal(t, []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{types.ParseCryptoAlgorithmName("aes-256-gcm")}, conf.CryptoAllowAlgorithms)
	assert.Equal(t, []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{types.ParseCompressionAlgorithmName("lz4")}, conf.CompressionAllowAlgorithms)
	assert.Equal(t, protocol.ATBUS_COMPRESSION_LEVEL_ATBUS_COMPRESSION_LEVEL_FAST, conf.CompressionLevel)
	assert.Equal(t, uint64(1<<20), conf.SendBufferSize)
	assert.Equal(t, int32(2048), conf.BackLog)

	// The defaults offer every cipher and compression algorithm; the tools narrow that down.
	plain, err := buildNodeConfigure(nodeOptions{crypto: cryptoNone, compression: compressionNone})
	require.NoError(t, err)
	assert.Equal(t, protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE, plain.CryptoKeyExchangeType)
	assert.Empty(t, plain.CryptoAllowAlgorithms)
	assert.Empty(t, plain.CompressionAllowAlgorithms)

	_, err = buildNodeConfigure(nodeOptions{crypto: "rot13"})
	assert.Error(t, err)
	_, err = buildNodeConfigure(nodeOptions{crypto: cryptoNone, compression: "bzip2"})
	assert.Error(t, err)
	_, err = buildNodeConfigure(nodeOptions{crypto: cryptoNone, compression: compressionNone, level: "ultra"})
	assert.Error(t, err)
}

func TestParseCPUList(t *testing.T) {
	cpus, err := parseCPUList("0")
	require.NoError(t, err)
	assert.Equal(t, []int{0}, cpus)

	cpus, err = parseCPUList(" 4-7, 2,6 ")
	require.NoError(t, err)
	assert.Equal(t, []int{2, 4, 5, 6, 7}, cpus, "sorted and listed once")

	cpus, err = parseCPUList("")
	require.NoError(t, err)
	assert.Empty(t, cpus, "no pinning")

	for _, bad := range []string{"3-1", "x", "0-1024", "-1"} {
		_, err = parseCPUList(bad)
		assert.Error(t, err, "%q", bad)
	}
	assert.Equal(t, "0,1,2,3", formatCPUList([]int{0, 1, 2, 3}), "the order of the list is kept")
}
