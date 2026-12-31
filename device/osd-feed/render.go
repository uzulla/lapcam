package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"text/template"
)

// Template functions available in a slot template, besides text/template's
// own (printf, if, range, ...):
//
//	{{bar 30 .tick.pct}}        [#########---------------------]  (width 30, 0..100 %)
//	{{lpad 8 .mem.free_mb}}     right-aligned in 8 columns
//	{{rpad 8 .clock.hms}}       left-aligned in 8 columns
//	{{trunc 10 .car.name}}      at most 10 characters
//	{{mul .rb.speed_mps 3.6}}   a product (m/s to km/h); print with printf "%.0f"
//	{{if .car.ok}}...{{else}}?{{end}}   the source's last poll worked
var funcs = template.FuncMap{
	"bar": func(width int, pct any) string {
		p := toInt(pct)
		if p < 0 {
			p = 0
		}
		if p > 100 {
			p = 100
		}
		if width < 2 {
			width = 2
		}
		inner := width - 2
		fill := inner * p / 100
		return "[" + strings.Repeat("#", fill) + strings.Repeat("-", inner-fill) + "]"
	},
	"mul": func(a, b any) float64 {
		x, _ := toFloat(a)
		y, _ := toFloat(b)
		return x * y
	},
	"lpad": func(n int, v any) string { return fmt.Sprintf("%*s", n, str(v)) },
	"rpad": func(n int, v any) string { return fmt.Sprintf("%-*s", n, str(v)) },
	"trunc": func(n int, v any) string {
		// by rune, not byte: a cut inside a multi-byte character would
		// leave invalid UTF-8 and show as two '?' instead of one
		r := []rune(str(v))
		if n >= 0 && len(r) > n {
			return string(r[:n])
		}
		return string(r)
	},
}

// str - a value as text; a key the source has not produced yet reaches a
// function as nil, which must print as nothing (fmt.Sprint would say "<nil>")
func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// toInt - template arguments come as int (our sources), float64 (JSON from
// http) or strings; the bar wants a plain integer
func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		f, _ := toFloat(x)
		return int(f)
	case string:
		var n int
		fmt.Sscanf(x, "%d", &n)
		return n
	}
	return 0
}

// toFloat - a template argument or source value as a number: JSON numbers
// are float64, our own sources' are int or int64; anything else (missing, text) is not
func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64: // laptimer's milliseconds
		return float64(x), true
	case json.Number: // udp source: the number's text, converted on use
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// Slot is one text overlay: where prudynt reads it and how big it is.
type Slot struct {
	Name string
	Path string
	Cols int
	Rows int
	tmpl *template.Template
}

func newSlot(name string, cfg SlotConfig, geo SlotGeometry) (*Slot, error) {
	t, err := template.New(name).Funcs(funcs).Option("missingkey=zero").Parse(cfg.Template)
	if err != nil {
		return nil, fmt.Errorf("slot %s: template: %w", name, err)
	}
	s := &Slot{Name: name, Path: geo.Path, Cols: geo.Cols, Rows: geo.Rows, tmpl: t}
	// The config may pin values when prudynt could not be asked (or on purpose)
	if cfg.Path != "" {
		s.Path = cfg.Path
	}
	if cfg.Cols > 0 {
		s.Cols = cfg.Cols
	}
	if cfg.Rows > 0 {
		s.Rows = cfg.Rows
	}
	return s, nil
}

// follow - take over prudynt's current geometry, except for values the
// config pins. Reports whether anything changed.
func (s *Slot) follow(geo SlotGeometry, cfg SlotConfig) bool {
	n := *s
	if cfg.Path == "" && geo.Path != "" {
		n.Path = geo.Path
	}
	if cfg.Cols <= 0 && geo.Cols > 0 {
		n.Cols = geo.Cols
	}
	if cfg.Rows <= 0 && geo.Rows > 0 {
		n.Rows = geo.Rows
	}
	changed := n.Path != s.Path || n.Cols != s.Cols || n.Rows != s.Rows
	*s = n
	return changed
}

// render - the text for this slot from a snapshot, cut to rows x cols and
// reduced to what prudynt's 8x8 font can show (printable ASCII). Ends with a
// newline like the shell examples; prudynt does not care either way.
func (s *Slot) render(data map[string]any) (string, error) {
	var b strings.Builder
	if err := s.tmpl.Execute(&b, data); err != nil {
		return "", err
	}
	// A key the source has not produced (yet) prints as text/template's
	// "<no value>"; on an overlay a blank is what one wants
	out := strings.ReplaceAll(b.String(), "<no value>", "")
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if s.Rows > 0 && len(lines) > s.Rows {
		lines = lines[:s.Rows]
	}
	for i, line := range lines {
		lines[i] = asciiCut(line, s.Cols)
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// asciiCut - tabs become a space, anything outside printable ASCII a '?'
// (multi-byte UTF-8 sequences count as one '?'), then cut to cols
func asciiCut(line string, cols int) string {
	var b strings.Builder
	n := 0
	for _, r := range line {
		if cols > 0 && n >= cols {
			break
		}
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r > 0x7e:
			b.WriteByte('?')
		default:
			b.WriteRune(r)
		}
		n++
	}
	return b.String()
}
