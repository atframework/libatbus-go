// Copyright 2026 atframework
//
// Static SVG line charts for the report, without a chart library: a single chart, or a grid
// of small charts that share a legend. GitHub renders the files as they are.

package main

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// svgSeries is one line of a chart. x holds the values of the horizontal axis and y the
// points; a NaN in y leaves a gap.
type svgSeries struct {
	name   string
	x      []float64
	y      []float64
	color  string
	dash   string // stroke-dasharray, empty for a solid line
	marker string // "", "triangle", "square" or "diamond"
}

// svgChart is one chart. The horizontal axis has a tick at every value of xTicks, laid out
// at equal distances whatever the values are; the vertical axis is logarithmic with yLog.
type svgChart struct {
	title   string
	xLabel  string
	xTicks  []float64
	xLabels []string
	yLabel  string
	yFormat func(float64) string
	yLog    bool
	series  []svgSeries
	// noLegend leaves the legend of the cell out, for a grid that shows one legend for all of
	// its cells, see writeSVGGridLegend.
	noLegend bool
}

// Chart palette: one color per compression algorithm, one line style per cipher.
var (
	compressionColors = map[string]string{
		compressionNone: "#5470c6",
		"lz4":           "#91cc75",
		"zstd":          "#ee6666",
		"snappy":        "#e5a000",
		"zlib":          "#73c0de",
	}
	cipherStyles = map[string]struct{ dash, marker string }{
		cryptoNone:                {"", ""},
		"aes-128-gcm":             {"8 4", "triangle"},
		"aes-192-gcm":             {"8 4 2 4", "square"},
		"aes-256-gcm":             {"2 3", "diamond"},
		"chacha20":                {"10 4 2 4", ""},
		"chacha20-poly1305-ietf":  {"1 3", ""},
		"xchacha20-poly1305-ietf": {"6 3 2 3", ""},
	}
	// sizeColors colors the payload sizes of the multi-node charts.
	sizeColors = []string{"#5470c6", "#91cc75", "#fac858", "#ee6666", "#73c0de", "#9a60b4", "#3ba272"}
)

func seriesOf(c combo) (color string, dash, marker string) {
	return compressionColors[c.Compression], cipherStyles[c.Crypto].dash, cipherStyles[c.Crypto].marker
}

// writeSVGChart writes one chart of the given size in pixels as a complete SVG document, with
// its title and legend.
func writeSVGChart(w io.Writer, chart svgChart, width, height int) error {
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="Helvetica,Arial,sans-serif" font-size="12">
<rect width="100%%" height="100%%" fill="#ffffff"/>
`, width, height, width, height)
	if err := writeSVGCell(w, chart, 0, 0, width, height); err != nil {
		return err
	}
	fmt.Fprintln(w, `</svg>`)
	return nil
}

// writeSVGGrid writes charts side by side in a grid; every cell carries the title of its
// chart and the legend of its own lines.
func writeSVGGrid(w io.Writer, title string, charts []svgChart, cols, cellWidth, cellHeight int) error {
	if len(charts) == 0 {
		return fmt.Errorf("no charts to draw")
	}
	cols = min(max(cols, 1), len(charts))
	rows := (len(charts) + cols - 1) / cols
	const head = 46
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="Helvetica,Arial,sans-serif" font-size="12">
<rect width="100%%" height="100%%" fill="#ffffff"/>
<text x="%d" y="27" text-anchor="middle" font-size="17" font-weight="bold">%s</text>
`, cols*cellWidth, head+rows*cellHeight, cols*cellWidth, head+rows*cellHeight, cols*cellWidth/2, xmlEscape(title))
	for i, chart := range charts {
		fmt.Fprintf(w, `<g transform="translate(%d,%d)">`+"\n", (i%cols)*cellWidth, head+(i/cols)*cellHeight)
		if err := writeSVGCell(w, chart, 0, 0, cellWidth, cellHeight); err != nil {
			return err
		}
		fmt.Fprintln(w, `</g>`)
	}
	fmt.Fprintln(w, `</svg>`)
	return nil
}

// writeSVGGridLegend writes charts side by side in a grid under one title, followed by one
// legend for all of them. It suits a grid whose cells show the same lines, such as a panel per
// payload size; the cells then carry no legend of their own.
func writeSVGGridLegend(w io.Writer, title string, charts []svgChart, cols, cellWidth, cellHeight int, legend []svgSeries) error {
	if len(charts) == 0 {
		return fmt.Errorf("no charts to draw")
	}
	const (
		head         = 46
		legendHead   = 24
		legendColumn = 250
	)
	cols = min(max(cols, 1), len(charts))
	rows := (len(charts) + cols - 1) / cols
	width, plotWidth := cols*cellWidth, cols*cellWidth-96-22
	legendRows := (len(legend) + max(plotWidth/legendColumn, 1) - 1) / max(plotWidth/legendColumn, 1)
	height := head + rows*cellHeight + legendHead + legendRows*17 + 8
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="Helvetica,Arial,sans-serif" font-size="12">
<rect width="100%%" height="100%%" fill="#ffffff"/>
<text x="%d" y="27" text-anchor="middle" font-size="17" font-weight="bold">%s</text>
`, width, height, width, height, width/2, xmlEscape(title))
	for i, chart := range charts {
		fmt.Fprintf(w, `<g transform="translate(%d,%d)">`+"\n", (i%cols)*cellWidth, head+(i/cols)*cellHeight)
		if err := writeSVGCell(w, chart, 0, 0, cellWidth, cellHeight); err != nil {
			return err
		}
		fmt.Fprintln(w, `</g>`)
	}
	writeSVGLegend(w, legend, 96, float64(head+rows*cellHeight+legendHead), plotWidth, legendColumn)
	fmt.Fprintln(w, `</svg>`)
	return nil
}

// writeSVGCell draws one chart into a cell at (left, top) of the given size: title on top,
// the plot in the middle, the ticks of the horizontal axis and the legend below.
func writeSVGCell(w io.Writer, chart svgChart, left, top, width, height int) error {
	if len(chart.xTicks) == 0 || len(chart.series) == 0 {
		return fmt.Errorf("chart %q has no ticks or no series", chart.title)
	}
	const (
		marginLeft   = 96 // room for labels such as "953.7 MB/s"
		marginRight  = 22
		marginTop    = 34
		tickRow      = 20 // the labels of the horizontal axis
		legendRow    = 17 // one row of the legend
		legendColumn = 132
	)
	legendRows := 0
	for _, s := range chart.series {
		if s.name != "" && !chart.noLegend {
			legendRows++
		}
	}
	legendRows = (legendRows + max((width-marginLeft-marginRight)/legendColumn, 1) - 1) / max((width-marginLeft-marginRight)/legendColumn, 1)
	plotW := width - marginLeft - marginRight
	plotH := height - marginTop - tickRow - legendRows*legendRow - 12
	if plotW <= 0 || plotH <= 0 {
		return fmt.Errorf("cell of %dx%d is too small for a chart", width, height)
	}

	lo, hi := valueRange(chart.series, chart.yLog)
	if chart.yLog && lo > 0 {
		lo, hi = logRange(lo, hi)
	} else {
		lo, hi = linearRange(lo, hi)
	}
	ticks := axisTicks(lo, hi, chart.yLog)
	logLo, logHi := math.Log10(lo), math.Log10(hi)
	plotLeft, plotTop := float64(left+marginLeft), float64(top+marginTop)
	pos := func(i int, y float64) (float64, float64) {
		px := plotLeft + plotX(i, len(chart.xTicks), plotW)
		var share float64 // the place of the value between the floor and the top of the axis
		if chart.yLog {
			share = (math.Log10(y) - logLo) / (logHi - logLo)
		} else {
			share = (y - lo) / (hi - lo)
		}
		return px, plotTop + float64(plotH)*(1-share)
	}

	fmt.Fprintf(w, `<text x="%d" y="%d" text-anchor="middle" font-size="14" font-weight="bold">%s</text>`+"\n",
		left+width/2, top+21, xmlEscape(chart.title))
	// grid and vertical axis
	for _, t := range ticks {
		_, py := pos(0, t)
		fmt.Fprintf(w, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#e0e0e0"/>`+"\n",
			plotLeft, py, float64(left+width-marginRight), py)
		fmt.Fprintf(w, `<text x="%.1f" y="%.1f" text-anchor="end" dominant-baseline="middle" fill="#555">%s</text>`+"\n",
			plotLeft-7, py, xmlEscape(chart.yFormat(t)))
	}
	fmt.Fprintf(w, `<text x="%d" y="%.1f" text-anchor="middle" fill="#555" transform="rotate(-90 %d %.1f)">%s</text>`+"\n",
		left+15, plotTop+float64(plotH)/2, left+15, plotTop+float64(plotH)/2, xmlEscape(chart.yLabel))
	// horizontal axis
	_, baseline := pos(0, lo)
	fmt.Fprintf(w, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#999"/>`+"\n",
		plotLeft, baseline, float64(left+width-marginRight), baseline)
	for i, xt := range chart.xTicks {
		px, _ := pos(i, lo)
		label := strconv.FormatFloat(xt, 'f', -1, 64)
		if i < len(chart.xLabels) {
			label = chart.xLabels[i]
		}
		fmt.Fprintf(w, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="#555">%s</text>`+"\n",
			px, baseline+15, xmlEscape(label))
	}
	// the name of the horizontal axis sits at the right end of its tick row
	fmt.Fprintf(w, `<text x="%.1f" y="%.1f" text-anchor="end" fill="#888" font-size="11">%s</text>`+"\n",
		float64(left+width-marginRight), baseline+29, xmlEscape(chart.xLabel))

	// series
	for _, s := range chart.series {
		var path strings.Builder
		pen := false
		for i := range s.x {
			if i >= len(s.y) || math.IsNaN(s.y[i]) || i >= len(chart.xTicks) {
				pen = false
				continue
			}
			px, py := pos(i, s.y[i])
			if pen {
				fmt.Fprintf(&path, " L%.1f,%.1f", px, py)
			} else {
				fmt.Fprintf(&path, "M%.1f,%.1f", px, py)
			}
			pen = true
		}
		dash := ""
		if s.dash != "" {
			dash = ` stroke-dasharray="` + s.dash + `"`
		}
		fmt.Fprintf(w, `<path d="%s" fill="none" stroke="%s" stroke-width="2"%s/>`+"\n", path.String(), s.color, dash)
		for i := range s.x {
			if s.marker == "" || i >= len(s.y) || math.IsNaN(s.y[i]) || i >= len(chart.xTicks) {
				continue
			}
			px, py := pos(i, s.y[i])
			drawMarker(w, px, py, s.marker, s.color)
		}
	}
	if !chart.noLegend {
		writeSVGLegend(w, chart.series, left+marginLeft, baseline+45, plotW, legendColumn)
	}
	return nil
}

// writeSVGLegend writes the names of the series with a piece of their line, wrapping at the
// given column width.
func writeSVGLegend(w io.Writer, series []svgSeries, left int, top float64, width, column int) {
	perRow := max(width/column, 1)
	row := 0
	for i, s := range series {
		if s.name == "" {
			continue
		}
		x := left + (i%perRow)*column
		y := top + float64(row)*17
		if i%perRow == 0 && i > 0 {
			row++
			y = top + float64(row)*17
		}
		dash := ""
		if s.dash != "" {
			dash = ` stroke-dasharray="` + s.dash + `"`
		}
		fmt.Fprintf(w, `<line x1="%d" y1="%.1f" x2="%d" y2="%.1f" stroke="%s" stroke-width="2"%s/>`+"\n", x, y-4, x+24, y-4, s.color, dash)
		drawMarker(w, float64(x+12), y-4, s.marker, s.color)
		fmt.Fprintf(w, `<text x="%d" y="%.1f" fill="#333">%s</text>`+"\n", x+29, y, xmlEscape(s.name))
	}
}

func drawMarker(w io.Writer, x, y float64, shape, color string) {
	const r = 4.0
	switch shape {
	case "triangle":
		fmt.Fprintf(w, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s"/>`+"\n", x, y-r, x-r, y+r, x+r, y+r, color)
	case "square":
		fmt.Fprintf(w, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="%s"/>`+"\n", x-r, y-r, 2*r, 2*r, color)
	case "diamond":
		fmt.Fprintf(w, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s"/>`+"\n", x, y-r, x+r, y, x, y+r, x-r, y, color)
	}
}

// plotX maps the i-th of n ticks to its horizontal place: the ticks are equally spaced and
// the first and last keep a small distance from the frame.
func plotX(i, n, width int) float64 {
	if n < 2 {
		return float64(width) / 2
	}
	const inset = 0.06
	return float64(width) * (inset + (1-2*inset)*float64(i)/float64(n-1))
}

func valueRange(series []svgSeries, logScale bool) (lo, hi float64) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, s := range series {
		for _, y := range s.y {
			if math.IsNaN(y) || (logScale && y <= 0) {
				continue
			}
			lo, hi = min(lo, y), max(hi, y)
		}
	}
	if math.IsInf(lo, 1) {
		lo, hi = 1, 10
	}
	return lo, hi
}

// logRange expands a range to whole decades.
func logRange(lo, hi float64) (float64, float64) {
	const factor = 1.25 // keeps the lines off the frame of the plot
	return niceLog(lo/factor, -1), niceLog(hi*factor, +1)
}

// niceLog is the 1-2-5 value at or below v (dir < 0) or at or above v (dir > 0).
func niceLog(v float64, dir int) float64 {
	scale := math.Pow(10, math.Floor(math.Log10(v)))
	m := v / scale
	if dir < 0 {
		switch {
		case m >= 5-1e-9:
			return 5 * scale
		case m >= 2-1e-9:
			return 2 * scale
		}
		return scale
	}
	switch {
	case m <= 1+1e-9:
		return scale
	case m <= 2+1e-9:
		return 2 * scale
	case m <= 5+1e-9:
		return 5 * scale
	}
	return 10 * scale
}

func linearRange(lo, hi float64) (float64, float64) {
	if hi <= lo {
		hi = lo + 1
	}
	// Leave the lines away from the frame: 15% below, 8% above; the floor stays at zero.
	return max(lo-0.15*(hi-lo), 0), hi + 0.08*(hi-lo)
}

// axisTicks returns the 1-2-5 ticks inside a range, for a logarithmic or a linear axis. A
// logarithmic axis with more than four decades only labels the decades in between.
func axisTicks(lo, hi float64, logScale bool) []float64 {
	var ticks []float64
	if logScale {
		first := int(math.Floor(math.Log10(lo)))
		last := int(math.Ceil(math.Log10(hi)))
		mantissas := []float64{1, 2, 5}
		if last-first > 4 {
			mantissas = []float64{1}
		}
		for decade := first; decade <= last; decade++ {
			for _, m := range mantissas {
				t := m * math.Pow(10, float64(decade))
				if t >= lo*0.999 && t <= hi*1.001 {
					ticks = append(ticks, t)
				}
			}
		}
		return ticks
	}
	step := niceStep((hi - lo) / 5)
	for t := math.Ceil(lo/step) * step; t <= hi+step*1e-6; t += step {
		ticks = append(ticks, t)
	}
	return ticks
}

func niceStep(raw float64) float64 {
	if raw <= 0 {
		return 1
	}
	pow := math.Pow(10, math.Floor(math.Log10(raw)))
	switch fraction := raw / pow; {
	case fraction <= 1:
		return pow
	case fraction <= 2:
		return 2 * pow
	case fraction <= 5:
		return 5 * pow
	default:
		return 10 * pow
	}
}

func xmlEscape(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(text)
}
