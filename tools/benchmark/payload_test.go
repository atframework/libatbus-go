// Copyright 2026 atframework

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildPayloadHasRequestedSizeAndLeavesRoomForSequence(t *testing.T) {
	for _, size := range append([]int{0, 1, 8, 9}, pairSizes...) {
		payload := buildPayload(size)
		want := max(size, seqSize)
		require.Len(t, payload, want, "size %d", size)
		assert.Equal(t, make([]byte, seqSize), payload[:seqSize], "size %d: the sequence goes first", size)
	}
}

func TestBuildPayloadIsDeterministic(t *testing.T) {
	for _, size := range pairSizes {
		assert.Equal(t, buildPayload(size), buildPayload(size), "size %d", size)
	}
	// Pins the generator itself: the body of the 1 KB payload, as a digest. The C++ tools
	// compress the same bytes, see TestMeasureCompressionRatioTracksCxxReport.
	sum := sha256.Sum256(buildPayload(1024)[seqSize:])
	assert.Equal(t, "75e9b25ed31256d01e0882d6ba5ca852610bd2eb5b2d4c32f11dd44244ccf19d", hex.EncodeToString(sum[:]),
		"the generator changed")
}

func TestBuildPayloadIsJSONLikeText(t *testing.T) {
	for _, size := range pairSizes {
		payload := buildPayload(size)
		text := string(payload[seqSize:])
		assert.True(t, strings.HasPrefix(text, `{"`), "size %d: records start right after the sequence", size)
		assert.Contains(t, text, `,"tag":"`)
		// The records go on until the payload is full; one that no longer fits is cut and
		// NUL-terminated, as snprintf does in the C++ tool. Nothing else is in the payload.
		terminated := 0
		for i, b := range payload[seqSize:] {
			if b == 0 {
				terminated++
				assert.Equal(t, len(payload)-1, i+seqSize, "size %d: only the cut last record ends in NUL", size)
				continue
			}
			assert.True(t, b >= 0x20 && b < 0x7f, "size %d: printable text at %d, got %q", size, i+seqSize, b)
		}
		assert.LessOrEqual(t, terminated, 1)
	}
}

func TestMeasureCompressionRatioTracksCxxReport(t *testing.T) {
	// Ratios the C++ report measured for the same generator (libatbus docs/Benchmark.md).
	cxx := map[string]map[int]float64{
		"lz4":  {200: 0.766, 1024: 0.555, 8192: 0.459, 65536: 0.436, 307200: 0.383},
		"zstd": {200: 0.661, 1024: 0.352, 8192: 0.242, 65536: 0.238, 307200: 0.234},
	}
	for _, algorithm := range []string{"lz4", "zstd"} {
		for _, size := range pairSizes {
			payload := buildPayload(size)
			compressed, ok := measureCompressionRatio(algorithm, payload, compressionLevels["balanced"])
			require.True(t, ok)
			ratio := float64(compressed) / float64(len(payload)-seqSize)
			t.Logf("%s %d bytes: %.3f (C++ %.3f)", algorithm, size, ratio, cxx[algorithm][size])
			// The libraries differ (pierrec/lz4 and klauspost/zstd against the C ones), so
			// the ratio is close to the C++ figure rather than equal to it.
			assert.InDelta(t, cxx[algorithm][size], ratio, 0.06, "%s at %d bytes", algorithm, size)
		}
	}
	_, ok := measureCompressionRatio("none", buildPayload(1024), compressionLevels["balanced"])
	assert.False(t, ok, "nothing to measure without compression")
}

func TestMeasureCompressionRatioWithoutPayloadBody(t *testing.T) {
	_, ok := measureCompressionRatio("zstd", buildPayload(seqSize), compressionLevels["balanced"])
	require.False(t, ok)
}
