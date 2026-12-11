// Copyright 2026 atframework
//
// Both roles in one process, over the loopback: what the runner does in two processes.

package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func freeLoopbackAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return "ipv4://" + address
}

// runPairInProcess runs the receiver in a goroutine and the sender in the calling one, and
// returns both reports.
func runPairInProcess(t *testing.T, opts nodeOptions, size int, duration time.Duration) (*benchReport, *benchReport) {
	t.Helper()
	receiverAddr, senderAddr := freeLoopbackAddress(t), freeLoopbackAddress(t)
	const recvID, sendID = 200000001, 200000002
	// The receiver announces that it listens the way it does for a runner.
	readyFile := filepath.Join(t.TempDir(), "ready")

	recvOpts := recvOptions{
		nodeOptions: opts,
		listen:      []string{receiverAddr},
		busID:       recvID,
		payloadSize: size,
		quiet:       true,
		readyFile:   readyFile,
		idleExit:    3 * time.Second,
		maxRuntime:  30 * time.Second,
		stop:        &stopFlag{},
	}
	sendOpts := sendOptions{
		nodeOptions: opts,
		connectAddr: receiverAddr,
		listenAddr:  senderAddr,
		busID:       sendID,
		targetID:    recvID,
		payloadSize: size,
		duration:    duration,
		quiet:       true,
		maxRuntime:  30 * time.Second,
		stop:        &stopFlag{},
	}

	var (
		mutex      sync.Mutex
		recvDone   = make(chan struct{})
		recvReport *benchReport
		recvErr    error
	)
	go func() {
		defer close(recvDone)
		report, err := recvMain(recvOpts)
		mutex.Lock()
		recvReport, recvErr = report, err
		mutex.Unlock()
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(readyFile); return err == nil }, 10*time.Second, 5*time.Millisecond,
		"the receiver did not start listening")

	sendReport, sendErr := sendMain(sendOpts)
	require.NoError(t, sendErr)
	select {
	case <-recvDone:
	case <-time.After(15 * time.Second):
		t.Fatal("the receiver did not exit after the sender disconnected")
	}
	mutex.Lock()
	defer mutex.Unlock()
	require.NoError(t, recvErr)
	require.NotNil(t, recvReport)
	return sendReport, recvReport
}

func TestRolesMoveEveryMessageOnce(t *testing.T) {
	cases := []struct {
		name        string
		opts        nodeOptions
		negotiated  negotiatedInfo
		compression bool
	}{
		{"plaintext", nodeOptions{crypto: cryptoNone, compression: compressionNone}, negotiatedInfo{cryptoNone, compressionNone}, false},
		{"aes-128-gcm", nodeOptions{crypto: "aes-128-gcm", compression: compressionNone}, negotiatedInfo{"aes-128-gcm", compressionNone}, false},
		{"chacha20-poly1305-ietf", nodeOptions{crypto: "chacha20-poly1305-ietf", compression: compressionNone}, negotiatedInfo{"chacha20-poly1305-ietf", compressionNone}, false},
		{"aes-256-gcm+zstd", nodeOptions{crypto: "aes-256-gcm", compression: "zstd"}, negotiatedInfo{"aes-256-gcm", "zstd"}, true},
	}
	// 1024 bytes stay below the small-frame limit of the channel, 40000 bytes need a large frame.
	for _, tc := range cases {
		for _, size := range []int{1024, 40000} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, size), func(t *testing.T) {
				send, recv := runPairInProcess(t, tc.opts, size, 1500*time.Millisecond)

				require.Greater(t, send.Totals.Msgs, uint64(100), "the sender flooded")
				assert.Equal(t, send.Totals.Msgs, recv.Totals.Msgs, "the receiver got every message")
				assert.Equal(t, send.Totals.Msgs*uint64(size), recv.Totals.PayloadBytes)
				assert.Equal(t, send.Totals.Msgs, send.Totals.PayloadBytes/uint64(size))
				assert.Zero(t, send.Totals.Errors)
				assert.Zero(t, recv.Totals.Errors, "no duplicated or out-of-order message")
				assert.Zero(t, recv.Totals.SeqGaps, "the sequence has no gap")
				assert.Zero(t, recv.Totals.SizeErrors)

				assert.Equal(t, &tc.negotiated, recv.Negotiated)
				assert.Equal(t, size, send.Config.PayloadSize)
				if tc.compression {
					require.NotNil(t, send.Compression)
					assert.Equal(t, "balanced", send.Compression.Level)
					assert.InDelta(t, measureRatio(t, tc.opts.compression, size), send.Compression.Ratio, 1e-9)
				} else {
					assert.Nil(t, send.Compression)
				}

				assert.Equal(t, "recv", recv.Role)
				assert.Equal(t, "send", send.Role)
			})
		}
	}
}

// TestRolesRateASteadyState runs long enough for the warm-up and a plateau, and checks the
// rating a report is built from.
func TestRolesRateASteadyState(t *testing.T) {
	send, recv := runPairInProcess(t, nodeOptions{crypto: cryptoNone, compression: compressionNone}, 1024, 4500*time.Millisecond)

	state := steady(recv.Samples)
	require.NotNil(t, state)
	// Two one-second ticks can span slightly less than two wall-clock seconds.
	assert.GreaterOrEqual(t, state.Samples, 2)
	assert.Positive(t, state.QPS)
	assert.InDelta(t, float64(1024), state.BytesPerSec/state.QPS, 51, "one kilobyte per message")
	assert.Positive(t, state.CPUPercent)
	assert.Equal(t, send.Totals.Msgs, recv.Totals.Msgs)
	// A sample that overlaps the sender disconnect is the tail; none may be flagged after an unflagged one.
	for i := 1; i < len(recv.Samples); i++ {
		if recv.Samples[i-1].Tail {
			assert.True(t, recv.Samples[i].Tail)
		}
	}
}

func measureRatio(t *testing.T, algorithm string, size int) float64 {
	t.Helper()
	payload := buildPayload(size)
	compressed, ok := measureCompressionRatio(algorithm, payload, compressionLevels["balanced"])
	require.True(t, ok)
	return float64(compressed) / float64(len(payload)-seqSize)
}

func TestSenderRefusesToRunWithoutPeer(t *testing.T) {
	address := freeLoopbackAddress(t) // nothing listens here
	_, err := sendMain(sendOptions{
		nodeOptions: nodeOptions{crypto: cryptoNone, compression: compressionNone},
		connectAddr: address,
		busID:       200000002,
		targetID:    200000001,
		payloadSize: 1024,
		duration:    time.Second,
		quiet:       true,
		maxRuntime:  10 * time.Second,
		stop:        &stopFlag{},
	})
	require.Error(t, err)
}
