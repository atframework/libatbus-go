// Copyright 2026 atframework

package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecvMainMaxRuntimeWithoutAClose(t *testing.T) {
	// Let the receiver collect samples and reach its deadline without a connection closing.
	opts := recvOptions{
		nodeOptions: nodeOptions{crypto: cryptoNone, compression: compressionNone},
		listen:      []string{freeLoopbackAddress(t)},
		busID:       200000001,
		quiet:       true,
		stayOpen:    true,
		idleExit:    500 * time.Millisecond,
		maxRuntime:  2 * time.Second,
		stop:        &stopFlag{},
	}

	report, err := recvMain(opts)

	require.NoError(t, err)
	assert.GreaterOrEqual(t, report.Totals.ElapsedSec, opts.maxRuntime.Seconds(), "wait for the first sender")
	require.NotEmpty(t, report.Samples)
	for _, current := range report.Samples {
		assert.False(t, current.Tail, "sample %d", current.Sec)
	}
}

func TestRecvStayOpenIdleAfterEmptyRound(t *testing.T) {
	addr := freeLoopbackAddress(t)
	ready := filepath.Join(t.TempDir(), "ready")
	opts := recvOptions{
		nodeOptions: nodeOptions{crypto: cryptoNone, compression: compressionNone},
		listen:      []string{addr},
		busID:       200000001,
		quiet:       true,
		stayOpen:    true,
		idleExit:    500 * time.Millisecond,
		maxRuntime:  5 * time.Second,
		readyFile:   ready,
		stop:        &stopFlag{},
	}
	done := make(chan struct{})
	var report *benchReport
	var err error
	go func() {
		defer close(done)
		report, err = recvMain(opts)
	}()
	defer func() {
		opts.stop.stop()
		<-done
	}()
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(ready)
		return statErr == nil
	}, 3*time.Second, 5*time.Millisecond)

	// A sender can disconnect before registration, without sending a single frame.
	conn, dialErr := net.DialTimeout("tcp4", strings.TrimPrefix(addr, "ipv4://"), time.Second)
	require.NoError(t, dialErr)
	disconnected := time.Now()
	require.NoError(t, conn.Close())
	select {
	case <-done:
		require.NoError(t, err)
		require.NotNil(t, report)
		assert.Zero(t, report.Totals.Msgs)
		assert.GreaterOrEqual(t, time.Since(disconnected), opts.idleExit)
	case <-time.After(3 * time.Second):
		t.Fatal("empty round did not trigger -idle-exit")
	}
}

func TestRecvEmptyRoundDeadlineResetsOnReconnect(t *testing.T) {
	st := recvState{
		opts: recvOptions{stayOpen: true, idleExit: time.Second},
		live: make(map[types.Connection]struct{}),
	}
	st.onNewConnection(nil, nil)
	st.onCloseConnection(nil, nil, nil)
	require.False(t, st.emptyRoundDeadline.IsZero())
	assert.False(t, st.done.Load())

	st.onNewConnection(nil, nil)
	assert.True(t, st.emptyRoundDeadline.IsZero())
	st.onMessage(nil, nil, nil, nil, nil)
	st.onCloseConnection(nil, nil, nil)
	assert.True(t, st.emptyRoundDeadline.IsZero(), "the sampler handles a nonempty round")
	assert.False(t, st.done.Load())
}
