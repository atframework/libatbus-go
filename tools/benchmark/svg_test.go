// Copyright 2026 atframework

package main

import (
	"bytes"
	"encoding/xml"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteSVGChartIsACompleteDocument(t *testing.T) {
	// A chart on its own is a whole SVG document; a cell of a grid is not.
	chart := svgChart{
		title: "各平台<配置>", xLabel: "包长", xTicks: []float64{200, 1024}, xLabels: []string{"200B", "1KB"},
		yLabel: "QPS", yFormat: fmtQps, yLog: true,
		series: []svgSeries{{name: "linux", x: []float64{200, 1024}, y: []float64{919200, 597400}, color: "#5470c6"}},
	}
	var out bytes.Buffer
	require.NoError(t, writeSVGChart(&out, chart, chartWidth, chartHeight))

	var doc struct {
		XMLName xml.Name
	}
	require.NoError(t, xml.Unmarshal(out.Bytes(), &doc), "well-formed XML")
	assert.Equal(t, "svg", doc.XMLName.Local, "the root element is <svg>")
	assert.Contains(t, out.String(), "&lt;配置&gt;", "the title is escaped")
	assert.Contains(t, out.String(), `<path d="M`)
}

func TestLogRangeSnapsToNiceTicks(t *testing.T) {
	// The 1-2-5 ticks around the data with a quarter of room on either side, not whole decades.
	lo, hi := logRange(7100, 1.41e6)
	assert.InDelta(t, 5000.0, lo, 1e-6)
	assert.InDelta(t, 2e6, hi, 1e-6)
	lo, hi = logRange(95.4, 2200)
	assert.InDelta(t, 50.0, lo, 1e-6)
	assert.InDelta(t, 5000.0, hi, 1e-6)
	assert.InDelta(t, 1000.0, niceLog(1000, -1), 1e-6)
	assert.InDelta(t, 1000.0, niceLog(1000, +1), 1e-6)
	assert.Equal(t, []string{"2", "10", "1000"}, intLabels([]int{2, 10, 1000}))
}
