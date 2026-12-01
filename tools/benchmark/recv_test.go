// Copyright 2026 atframework

package main

import (
	"testing"
	"time"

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
		maxRuntime:  2 * time.Second,
		stop:        &stopFlag{},
	}

	report, err := recvMain(opts)

	require.NoError(t, err)
	require.NotEmpty(t, report.Samples)
	for _, current := range report.Samples {
		assert.False(t, current.Tail, "sample %d", current.Sec)
	}
}
