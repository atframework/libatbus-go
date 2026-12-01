// Copyright 2026 atframework

package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPairRunnerRateWritesFactsWhenNoMessagesArrive(t *testing.T) {
	// The sender counted messages but the receiver report contains no traffic.
	dir := t.TempDir()
	send := benchReport{Totals: totalsInfo{Msgs: 10}}
	require.NoError(t, writeJSONFile(filepath.Join(dir, "send.json"), send))
	require.NoError(t, writeJSONFile(filepath.Join(dir, "recv.json"), benchReport{}))

	facts, err := (&pairRunner{}).rate(dir, pairFacts{}, nil, nil)

	require.ErrorContains(t, err, "the receiver has no steady samples")
	require.NoError(t, writeJSONFile(filepath.Join(dir, "facts.json"), facts))
	assert.Equal(t, send.Totals.Msgs, facts.SentMsgs)
	assert.Zero(t, facts.RecvMsgs)
	assert.Zero(t, facts.SentOverRecv)
}
