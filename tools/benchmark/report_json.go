// Copyright 2026 atframework
//
// The JSON report both roles write at exit. The top level objects and most field names are the
// ones of the C++ benchmark_node_stream_send/recv reports, so either can be summarized by the
// same rules; "runtime", "per_conn" and the GC columns of the samples are additions.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// toolVersion is the schema version of the reports; buildRevision is stamped at build time.
var (
	toolVersion   = "1.0"
	buildRevision = "dev"
)

type toolInfo struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
}

type negotiatedInfo struct {
	Crypto      string `json:"crypto"`
	Compression string `json:"compression"`
}

type totalsInfo struct {
	Msgs         uint64  `json:"msgs"`
	PayloadBytes uint64  `json:"payload_bytes"`
	Backpressure uint64  `json:"backpressure"` // BUFF_LIMIT retries (sender only)
	Errors       uint64  `json:"errors"`
	SeqGaps      uint64  `json:"seq_gaps"`    // missing sequence numbers (receiver only)
	SizeErrors   uint64  `json:"size_errors"` // messages of an unexpected length (receiver only)
	ElapsedSec   float64 `json:"elapsed_sec"`
}

type cpuInfo struct {
	UserSec    float64 `json:"user_sec"`
	SystemSec  float64 `json:"system_sec"`
	TotalSec   float64 `json:"total_sec"`
	PercentAvg float64 `json:"percent_avg"` // total_sec / elapsed_sec, percent of one core
}

type compressionInfo struct {
	PayloadSize    int     `json:"payload_size"`
	CompressedSize int     `json:"compressed_size"`
	Ratio          float64 `json:"ratio"` // compressed / original
	Level          string  `json:"level"` // the level the data path used for the measurement
}

// connStat is the traffic of one connection, recorded when the receiver runs with --per-conn.
type connStat struct {
	Address string `json:"address"`
	Msgs    uint64 `json:"msgs"`
	Bytes   uint64 `json:"bytes"`
}

type benchReport struct {
	Tool        toolInfo         `json:"tool"`
	Role        string           `json:"role"` // "send" or "recv"
	Address     string           `json:"address"`
	Listen      string           `json:"listen,omitempty"`
	BusID       uint64           `json:"bus_id"`
	TargetID    uint64           `json:"target_id,omitempty"`
	Config      runConfig        `json:"config"`
	Negotiated  *negotiatedInfo  `json:"negotiated,omitempty"`
	Totals      totalsInfo       `json:"totals"`
	CPU         cpuInfo          `json:"cpu"`
	PeakRSSKB   int64            `json:"peak_rss_kb"`
	RSSKB       int64            `json:"rss_kb"`
	Compression *compressionInfo `json:"compression,omitempty"`
	Runtime     runtimeInfo      `json:"runtime"`
	PerConn     []connStat       `json:"per_conn,omitempty"`
	Samples     []sample         `json:"samples"`
}

func newReport(role, address string, nodeOpts nodeOptions, pinnedCPUs string) *benchReport {
	return &benchReport{
		Tool: toolInfo{
			Name:     "benchmark_node_stream",
			Version:  toolVersion,
			Revision: buildRevision,
		},
		Role:    role,
		Address: address,
		Config:  newRunConfig(nodeOpts, pinnedCPUs),
		Samples: []sample{},
	}
}

// writeReport writes the report to path as indented JSON, or to stdout when path is empty.
func (r *benchReport) write(path string) error {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r); err != nil {
		return err
	}
	if path == "" {
		_, err := os.Stdout.Write(buf.Bytes())
		return err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write report %s: %w", path, err)
	}
	return nil
}
