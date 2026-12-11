// Copyright 2026 atframework
//
// Deterministic benchmark payload. The generator is a line by line port of
// benchmark_node_stream_send.cpp, so the C++ and the Go stack compress the very
// same bytes and the measured ratios of both reports can be compared.

package main

import (
	"fmt"

	compression "github.com/atframework/atframe-utils-go/algorithm/compression"
	protocol "github.com/atframework/libatbus-go/protocol"
)

// seqSize is the number of leading payload bytes that carry the per-message sequence number.
const seqSize = 8

var (
	payloadKeys    = [...]string{"player", "guild", "level", "score", "item", "quest", "zone", "match"}
	payloadFillers = [...]string{"aabbccdd", "00112233", "deadbeef", "01234567", "89abcdef"}
)

// buildPayload returns payloadSize bytes of JSON-like records. The first 8 bytes are left zero:
// the sender writes the sequence number of every message there before sending. Sizes below 8
// bytes are raised to 8.
func buildPayload(payloadSize int) []byte {
	if payloadSize < seqSize {
		payloadSize = seqSize
	}
	payload := make([]byte, payloadSize)
	pos := seqSize
	rng := uint32(0x12345678)
	for pos < payloadSize {
		rng = rng*1103515245 + 12345
		key := payloadKeys[(rng>>16)&7]
		rng = rng*1103515245 + 12345
		num := (rng >> 8) & 0xFFFF
		rng = rng*1103515245 + 12345
		filler := payloadFillers[(rng>>16)%uint32(len(payloadFillers))]
		record := fmt.Sprintf(`{"%s":%d,"tag":"%s%06d"}`, key, num, filler, num&0xFFFFFF)

		// snprintf writes at most size-1 bytes and NUL-terminates, but returns the full
		// length: a record that no longer fits is cut and ends the record loop.
		room := payloadSize - pos - 1
		copied := len(record)
		if copied > room {
			copied = room
		}
		copy(payload[pos:], record[:copied])
		pos += len(record)
	}
	for ; pos < payloadSize; pos++ {
		payload[pos] = byte('0' + (pos & 7)) // tail padding, still compressible
	}
	return payload
}

// measureCompressionRatio estimates the ratio from the benchmark payload alone,
// excluding the sequence number and protobuf envelope.
func measureCompressionRatio(algorithm string, payload []byte, level protocol.ATBUS_COMPRESSION_LEVEL) (int, bool) {
	if len(payload) <= seqSize {
		return 0, false
	}
	adapter, ok := compressionAdapterByName(algorithm)
	if !ok {
		return 0, false
	}
	mappedLevel := compression.Level(level)
	if mappedLevel == compression.LevelDefault {
		mappedLevel = compression.LevelBalanced
	}
	compressed, code := compression.Compress(adapter, payload[seqSize:], mappedLevel)
	if code != compression.ErrorCodeOk {
		return 0, false
	}
	return len(compressed), true
}
