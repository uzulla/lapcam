package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- laptimer: lap times from GPS positions crossing a timing line.
//
// The timing lines are in their own file, circuits.json (next to
// osd-feed.json): one line per circuit, given by its two ends. The lines of
// every circuit within max_distance_km of the car are watched, and the one
// that is crossed first says which circuit this is (so the main course and
// the short course of one place can both be in the file). The way from the
// pit to the line is the out lap: it is not timed. A car that stands for
// stop_s is not on a lap any more (the in lap), and timing starts again at
// the line. There is no map of the course: only the line.
//
// The positions come from a udp source (esp32-racebox's datagrams), every one
// of them (25 a second), not only the one a redraw happens to see: a lap time
// is the time between two crossings, and a crossing is found on the straight
// piece between two consecutive positions, its time interpolated between
// their GPS times ("itow", milliseconds). The arrival time of a datagram is
// not used for that (Wi-Fi jitter); it only keeps the running clock going
// between datagrams.

const (
	defaultMinLapS       = 20.0
	defaultMaxDistanceKm = 10.0
	defaultShowLastS     = 5.0
	defaultStopS         = 120.0
	stopSpeedMps         = 2.0         // slower than this is standing (GPS speed is never quite 0)
	lapGapMs             = 2000        // no crossing is looked for across a gap this long
	gpsWeekMs            = 604800000   // itow starts again every week
	lapHistory           = 5           // laps in "history"
	circuitSearchEvery   = 25          // positions between two searches for a circuit
	minLineM, maxLineM   = 1.0, 1000.0 // a timing line's length
)

// Circuit is one entry of circuits.json.
type Circuit struct {
	Name string `json:"name"`
	// the two ends of the timing line, [[lat, lon], [lat, lon]] in degrees:
	// one on each side of the track
	Line [][]float64 `json:"line"`
	// the direction of travel across the line (degrees, 0 = north, 90 = east;
	// roughly is enough). Left out: a crossing in either direction counts.
	HeadingDeg *float64 `json:"heading_deg"`
	// a second crossing sooner than this after the last one is not a lap
	// (default: the laptimer source's min_lap_s)
	MinLapS float64 `json:"min_lap_s"`

	// worked out by prepare: a flat map in metres around the line's middle
	lat0, lon0, cosLat float64
	ax, ay, bx, by     float64
	hx, hy             float64 // unit vector of heading_deg
}

type circuitsFile struct {
	Circuits []*Circuit `json:"circuits"`
}

// loadCircuits - circuits.json, checked: a wrong line must be said at
// start-up, not found out after a session without lap times
func loadCircuits(path string) ([]*Circuit, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f circuitsFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, fmt.Errorf("%s: unexpected content after the JSON object", path)
	}
	for i, c := range f.Circuits {
		if c == nil {
			return nil, fmt.Errorf("%s: circuit %d is null", path, i+1)
		}
		if err := c.prepare(); err != nil {
			what := c.Name
			if what == "" {
				what = fmt.Sprintf("circuit %d", i+1)
			}
			return nil, fmt.Errorf("%s: %s: %v", path, what, err)
		}
	}
	return f.Circuits, nil
}

func (c *Circuit) prepare() error {
	if c.Name == "" {
		return fmt.Errorf("needs \"name\"")
	}
	if len(c.Line) != 2 || len(c.Line[0]) != 2 || len(c.Line[1]) != 2 {
		return fmt.Errorf("\"line\" must be [[lat, lon], [lat, lon]]: the two ends of the timing line")
	}
	for _, p := range c.Line {
		if !(p[0] >= -90 && p[0] <= 90 && p[1] >= -180 && p[1] <= 180) || (p[0] == 0 && p[1] == 0) {
			return fmt.Errorf("line: %v, %v is not a latitude, longitude in degrees", p[0], p[1])
		}
	}
	if h := c.HeadingDeg; h != nil {
		if !(*h >= 0 && *h <= 360) {
			return fmt.Errorf("heading_deg must be 0..360")
		}
		c.hx, c.hy = math.Sin(*h*math.Pi/180), math.Cos(*h*math.Pi/180)
	}
	if !(c.MinLapS >= 0) {
		return fmt.Errorf("min_lap_s must be >= 0")
	}
	c.lat0, c.lon0 = (c.Line[0][0]+c.Line[1][0])/2, (c.Line[0][1]+c.Line[1][1])/2
	c.cosLat = math.Max(0.01, math.Cos(c.lat0*math.Pi/180))
	c.ax, c.ay = c.local(c.Line[0][0], c.Line[0][1])
	c.bx, c.by = c.local(c.Line[1][0], c.Line[1][1])
	if l := math.Hypot(c.bx-c.ax, c.by-c.ay); l < minLineM || l > maxLineM {
		return fmt.Errorf("the line is %.1f m long (must be %g..%g m): check its two ends", l, minLineM, maxLineM)
	}
	if c.HeadingDeg != nil {
		// a heading along the line can never be crossed in: a typo (the
		// line's own bearing instead of the direction of travel)
		lx, ly := c.bx-c.ax, c.by-c.ay
		if l := math.Hypot(lx, ly); math.Abs(lx*c.hy-ly*c.hx)/l < 0.17 { // within 10 degrees
			return fmt.Errorf("heading_deg runs along the line: it is the direction of travel across it")
		}
	}
	return nil
}

// local - a position in metres east and north of the line's middle (flat
// earth: fine for the few km around a circuit)
func (c *Circuit) local(lat, lon float64) (x, y float64) {
	const mPerDeg = 111319.5
	return (lon - c.lon0) * c.cosLat * mPerDeg, (lat - c.lat0) * mPerDeg
}

// crossing - does the move p -> q cross the line, and at which fraction of
// the move (0 < f <= 1: a position exactly on the line belongs to the move
// that ends there, so it is counted once)
func (c *Circuit) crossing(px, py, qx, qy float64) (f float64, ok bool) {
	rx, ry := qx-px, qy-py
	sx, sy := c.bx-c.ax, c.by-c.ay
	den := rx*sy - ry*sx
	if den == 0 {
		return 0, false // not moving, or along the line
	}
	f = ((c.ax-px)*sy - (c.ay-py)*sx) / den
	u := ((c.ax-px)*ry - (c.ay-py)*rx) / den
	if !(f > 0 && f <= 1 && u >= 0 && u <= 1) {
		return 0, false
	}
	if c.HeadingDeg != nil && rx*c.hx+ry*c.hy <= 0 {
		return 0, false // the wrong way
	}
	return f, true
}

type lapTimer struct {
	circuits []*Circuit
	minLapMs float64
	maxDistM float64
	stopMs   float64 // standing still this long ends the running lap (0: never)
	showLast time.Duration
	problem  bool             // circuits.json could not be used
	now      func() time.Time // tests

	mu     sync.Mutex
	fix    bool       // a valid position has been seen
	near   []*Circuit // the circuits within max_distance_km: their lines are watched
	search int        // positions until near is worked out again
	cur    *Circuit   // the one whose line was crossed (nil: none yet)

	at         time.Time // arrival of the latest position
	base       time.Time // for senders without itow: time since this
	hasPrev    bool
	pLat, pLon float64 // the previous position
	pItow      int64
	t          float64 // GPS time of the previous position, ms, not wrapping
	stillMs    float64 // how long the car has been standing

	started    bool    // a lap is running (false: waiting for the line, the out lap)
	startT     float64 // when the running lap began (the same clock as t)
	laps       int     // laps timed
	lastMs     int64
	bestMs     int64
	bestLap    int   // which lap the best was (the first one, when laps tie)
	deltaCs    int64 // last lap against the best before it, 1/100 s
	hasDelta   bool
	flashUntil time.Time
	hist       []int64 // the latest lapHistory lap times (ms), oldest first
}

func newLapTimerSource(c SourceConfig) (Source, error) {
	l := &lapTimer{
		minLapMs: defaultMinLapS * 1000,
		maxDistM: defaultMaxDistanceKm * 1000,
		stopMs:   defaultStopS * 1000,
		showLast: time.Duration(defaultShowLastS * float64(time.Second)),
		now:      time.Now,
	}
	if c.MinLapS > 0 {
		l.minLapMs = c.MinLapS * 1000
	}
	if c.MaxDistanceKm > 0 {
		l.maxDistM = c.MaxDistanceKm * 1000
	}
	if c.StopS != nil {
		l.stopMs = *c.StopS * 1000
	}
	if c.ShowLastS != nil {
		l.showLast = time.Duration(*c.ShowLastS * float64(time.Second))
	}
	// A missing or broken circuits.json must not take the whole overlay down
	// at the circuit: say it in the log, show status "nocircuits"
	circuits, err := loadCircuits(c.Circuits)
	switch {
	case err != nil:
		log.Printf("laptimer: no lap times: %v", err)
		l.problem = true
	case len(circuits) == 0:
		log.Printf("laptimer: no lap times: %s has no circuits", c.Circuits)
		l.problem = true
	default:
		l.circuits = circuits
		log.Printf("laptimer: %d circuits from %s", len(circuits), c.Circuits)
	}
	return l, nil
}

// feed - one datagram of the udp source (called for every one, from its
// reader)
func (l *lapTimer) feed(v Values, at time.Time) {
	if len(l.circuits) == 0 {
		return
	}
	if valid, has := v["latlon_valid"]; has {
		if b, _ := valid.(bool); !b {
			return
		}
	}
	lat, ok1 := toFloat(v["lat"])
	lon, ok2 := toFloat(v["lon"])
	if !ok1 || !ok2 || lat < -90 || lat > 90 || lon < -180 || lon > 180 || (lat == 0 && lon == 0) {
		return
	}
	speed, ok := toFloat(v["speed_mps"])
	if !ok {
		speed = -1
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var itow int64
	if f, ok := toFloat(v["itow"]); ok {
		itow = int64(f)
	} else {
		// a sender without GPS time: the arrival time is all there is
		if l.base.IsZero() {
			l.base = at
		}
		itow = at.Sub(l.base).Milliseconds() % gpsWeekMs
	}
	l.move(lat, lon, speed, itow, at)
}

// sample - a position without a speed of its own (worked out from the move)
func (l *lapTimer) sample(lat, lon float64, itow int64, at time.Time) {
	l.move(lat, lon, -1, itow, at)
}

// findNear - the circuits whose lines are worth watching from here
func (l *lapTimer) findNear(lat, lon float64) {
	l.near = l.near[:0]
	curNear := false
	for _, c := range l.circuits {
		if x, y := c.local(lat, lon); math.Hypot(x, y) <= l.maxDistM {
			l.near = append(l.near, c)
			curNear = curNear || c == l.cur
		}
	}
	if l.cur != nil && !curNear {
		log.Printf("laptimer: left %s", l.cur.Name)
		l.choose(nil)
	}
}

// choose - another circuit (or none): its laps start from nothing
func (l *lapTimer) choose(c *Circuit) {
	l.cur = c
	l.started, l.laps, l.lastMs, l.bestMs, l.bestLap, l.hasDelta, l.flashUntil = false, 0, 0, 0, 0, false, time.Time{}
	l.hist = nil
}

// move - the next position (speed in m/s, below 0: not known)
func (l *lapTimer) move(lat, lon, speed float64, itow int64, at time.Time) {
	l.fix = true
	if l.search--; l.search <= 0 {
		l.search = circuitSearchEvery
		l.findNear(lat, lon)
	}
	if !l.hasPrev {
		l.hasPrev, l.pLat, l.pLon, l.pItow, l.t, l.at = true, lat, lon, itow, float64(itow), at
		return
	}
	dt := itow - l.pItow
	if dt < -gpsWeekMs/2 {
		dt += gpsWeekMs // the week turned over
	} else if dt > gpsWeekMs/2 {
		dt -= gpsWeekMs // a late datagram of the week before, after the turn
	}
	switch {
	case dt <= 0 && dt > -lapGapMs:
		return // the same position again, or datagrams out of order
	case dt <= 0:
		// The clock went back (the receiver started again): the running lap
		// began on a clock that is gone
		if l.started {
			log.Printf("laptimer: the GPS time went back, the running lap is not timed")
		}
		l.started, l.stillMs = false, 0
		l.pLat, l.pLon, l.pItow, l.t, l.at = lat, lon, itow, float64(itow), at
		return
	}
	// Across a gap (the sender out of range) the straight piece between the
	// two positions cuts across the circuit and may cross a line where the
	// car never did: no crossing is looked for, the lap goes on
	if dt <= lapGapMs {
		// Every line near here is watched: the one that is crossed says
		// which circuit this is (a course and a short course in one place)
		var hit *Circuit
		hitF := 2.0
		for _, c := range l.near {
			px, py := c.local(l.pLat, l.pLon)
			x, y := c.local(lat, lon)
			if f, ok := c.crossing(px, py, x, y); ok && f < hitF {
				hit, hitF = c, f
			}
		}
		if hit != nil {
			l.crossed(hit, l.t+hitF*float64(dt), at)
		}
		l.standing(lat, lon, speed, float64(dt))
	} else {
		l.stillMs = 0
	}
	l.pLat, l.pLon, l.pItow, l.at = lat, lon, itow, at
	l.t += float64(dt)
}

// standing - a car that stands (in the pit, or off the track) is not on a
// lap any more: what follows is an out lap, timing starts again at the line.
// Without this the in lap, the stop and the out lap would be one long lap.
func (l *lapTimer) standing(lat, lon, speed, dt float64) {
	if speed < 0 {
		const mPerDeg = 111319.5
		dy := (lat - l.pLat) * mPerDeg
		dx := (lon - l.pLon) * mPerDeg * math.Cos(lat*math.Pi/180)
		speed = math.Hypot(dx, dy) / dt * 1000
	}
	if speed >= stopSpeedMps {
		l.stillMs = 0
		return
	}
	l.stillMs += dt
	if l.started && l.stopMs > 0 && l.stillMs >= l.stopMs {
		l.started = false
		log.Printf("laptimer: %s: stopped, the running lap is not timed (timing starts again at the line)", l.cur.Name)
	}
}

func (l *lapTimer) crossed(c *Circuit, t float64, at time.Time) {
	if c != l.cur {
		log.Printf("laptimer: circuit %s", c.Name)
		l.choose(c)
	}
	if !l.started {
		l.started, l.startT = true, t
		log.Printf("laptimer: %s: timing started", c.Name)
		return
	}
	lap := t - l.startT
	minLap := l.minLapMs
	if c.MinLapS > 0 {
		minLap = c.MinLapS * 1000
	}
	if lap < minLap {
		return
	}
	l.laps++
	l.lastMs = int64(math.Round(lap))
	if l.hist = append(l.hist, l.lastMs); len(l.hist) > lapHistory {
		l.hist = l.hist[len(l.hist)-lapHistory:]
	}
	l.hasDelta = l.bestMs > 0
	if l.hasDelta {
		l.deltaCs = centis(l.lastMs) - centis(l.bestMs)
	}
	if l.bestMs == 0 || l.lastMs < l.bestMs {
		l.bestMs, l.bestLap = l.lastMs, l.laps
	}
	l.startT = t
	l.flashUntil = at.Add(l.showLast)
	log.Printf("laptimer: %s: lap %d %s (best %s)", c.Name, l.laps, fmtLap(l.lastMs), fmtLap(l.bestMs))
}

// Poll - what the templates see (docs/osd-feed.md). It never fails: what is
// missing is told by "status" and the blank values.
func (l *lapTimer) Poll(context.Context) (Values, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v := Values{
		"history": "",
		"circuit": "", "active": false, "lap": l.laps, "laps": l.laps, "flash": false,
		"current": "OUTLAP", "current_ms": 0, // not on a lap: the way to the line
		"last": "-:--.--", "last_ms": l.lastMs,
		"best": "-:--.--", "best_ms": l.bestMs,
		"delta": "", "delta_ms": 0,
	}
	switch {
	case l.problem:
		v["status"] = "nocircuits"
	case !l.fix:
		v["status"] = "nofix"
	case len(l.near) == 0:
		v["status"] = "far"
	case !l.started:
		v["status"] = "ready" // the out lap: waiting for a line
		v["active"] = true
	default:
		v["status"] = "timing"
		v["active"] = true
	}
	if l.cur != nil {
		v["circuit"] = l.cur.Name
	}
	now := l.now()
	if l.cur != nil && l.started {
		// the GPS time of the latest position, carried on by our own clock
		// (also while the sender is away: the lap goes on)
		ms := int64(l.t-l.startT) + now.Sub(l.at).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		v["lap"] = l.laps + 1
		v["current_ms"] = ms
		v["current"] = fmtRunning(ms)
	}
	if l.laps > 0 {
		v["last"] = fmtLap(l.lastMs)
		v["best"] = fmtLap(l.bestMs)
		if l.hasDelta {
			v["delta_ms"] = l.deltaCs * 10
			v["delta"] = fmtDelta(l.deltaCs)
		}
		v["flash"] = now.Before(l.flashUntil)
	}
	// "history": the latest laps, newest first, one a line, each against the
	// best: "#12 1:23.45 +0.47", the best itself "#09 1:22.98 BEST". The best
	// stays: once it is older than these laps it is the line below them.
	var h strings.Builder
	line := func(lap int, ms int64) {
		if h.Len() > 0 {
			h.WriteByte('\n')
		}
		// the lap numbers zero-padded to the widest (two digits at least), so
		// that the times line up: "#03"
		fmt.Fprintf(&h, "#%0*d %s ", max(2, len(strconv.Itoa(l.laps))), lap, fmtLap(ms))
		if lap == l.bestLap {
			h.WriteString("BEST")
		} else {
			h.WriteString(fmtDelta(centis(ms) - centis(l.bestMs)))
		}
	}
	oldest := l.laps - len(l.hist) + 1
	for i := len(l.hist) - 1; i >= 0; i-- {
		line(oldest+i, l.hist[i])
	}
	if len(l.hist) > 0 && l.bestLap > 0 && l.bestLap < oldest {
		line(l.bestLap, l.bestMs)
	}
	v["history"] = h.String()
	// "time": the one to show big - the lap just finished for a few seconds
	// after the line, the running clock otherwise
	if v["flash"] == true {
		v["time"] = v["last"]
	} else {
		v["time"] = v["current"]
	}
	return v, nil
}

// centis - a time in 1/100 s, rounded (what fmtLap shows)
func centis(ms int64) int64 { return (ms + 5) / 10 }

// fmtLap - m:ss.cc
func fmtLap(ms int64) string {
	c := centis(ms)
	return fmt.Sprintf("%d:%02d.%02d", c/6000, c/100%60, c%100)
}

// fmtRunning - m:ss.d, cut rather than rounded: a running clock does not
// show a time that has not been reached
func fmtRunning(ms int64) string {
	d := ms / 100
	return fmt.Sprintf("%d:%02d.%d", d/600, d/10%60, d%10)
}

// fmtDelta - +s.cc / -s.cc
func fmtDelta(cs int64) string {
	sign := byte('+')
	if cs < 0 {
		sign, cs = '-', -cs
	}
	return fmt.Sprintf("%c%d.%02d", sign, cs/100, cs%100)
}
