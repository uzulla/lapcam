package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A made-up circuit for the tests: the line runs north-south, 20 m long,
// around 36 N 140 E, and is crossed eastwards. (Not a real place.)
const testLat, testLon = 36.0, 140.0

func testCircuit(t *testing.T, heading bool) *Circuit {
	t.Helper()
	dLat := 10 / 111319.5
	c := &Circuit{Name: "TEST", Line: [][]float64{{testLat - dLat, testLon}, {testLat + dLat, testLon}}}
	if heading {
		h := 90.0
		c.HeadingDeg = &h
	}
	if err := c.prepare(); err != nil {
		t.Fatal(err)
	}
	return c
}

func testTimer(circuits ...*Circuit) *lapTimer {
	return &lapTimer{circuits: circuits, minLapMs: 20000, maxDistM: 10000, stopMs: defaultStopS * 1000, showLast: 5 * time.Second, now: time.Now}
}

// at - metres east and north of the test line's middle, as degrees
func at(x, y float64) (lat, lon float64) {
	return testLat + y/111319.5, testLon + x/(111319.5*math.Cos(testLat*math.Pi/180))
}

// drive - a car on a circle of 200 m radius that passes the middle of the
// line eastwards, one lap in each of the given times (ms), sampled every
// 40 ms like a RaceBox. It starts 3 s before the line; the samples do not
// fall on the line. Returns the GPS time of the last sample.
func drive(l *lapTimer, itow int64, wall time.Time, laps ...float64) (int64, time.Time) {
	const r = 200.0
	pos := func(turns float64) (float64, float64) {
		a := turns * 2 * math.Pi
		return r * math.Sin(a), -r + r*math.Cos(a)
	}
	// time since the start -> turns since the first crossing
	lead := 3000.0
	turnsAt := func(ms float64) float64 {
		ms -= lead
		if ms < 0 {
			return ms / laps[0]
		}
		for i, lap := range laps {
			if ms < lap {
				return float64(i) + ms/lap
			}
			ms -= lap
		}
		return float64(len(laps)) + ms/laps[len(laps)-1]
	}
	total := lead + 1000
	for _, lap := range laps {
		total += lap
	}
	var ms float64
	for ms = 13; ms < total; ms += 40 {
		lat, lon := at(pos(turnsAt(ms)))
		l.sample(lat, lon, (itow+int64(ms))%gpsWeekMs, wall.Add(time.Duration(ms)*time.Millisecond))
	}
	ms -= 40
	return itow + int64(ms), wall.Add(time.Duration(ms) * time.Millisecond)
}

func TestLapTimerTimesLaps(t *testing.T) {
	l := testTimer(testCircuit(t, true))
	wall := time.Now()
	_, end := drive(l, 118286240, wall, 62000, 60517, 61003)
	l.now = func() time.Time { return end }
	v, err := l.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v["status"] != "timing" || v["circuit"] != "TEST" || v["laps"] != 3 || v["lap"] != 4 {
		t.Errorf("got %v", v)
	}
	// 25 positions a second, 20 m/s: the crossing is interpolated to a few ms
	if d := v["last_ms"].(int64) - 61003; d < -5 || d > 5 {
		t.Errorf("last lap %v ms, want 61003", v["last_ms"])
	}
	if d := v["best_ms"].(int64) - 60517; d < -5 || d > 5 {
		t.Errorf("best lap %v ms, want 60517", v["best_ms"])
	}
	if v["last"] != "1:01.00" || v["best"] != "1:00.52" || v["delta"] != "+0.48" {
		t.Errorf("last %v best %v delta %v", v["last"], v["best"], v["delta"])
	}
	// 1 s after the line: the lap just finished is the time to show
	if v["flash"] != true || v["time"] != "1:01.00" || !strings.HasPrefix(v["current"].(string), "0:00.9") {
		t.Errorf("flash %v time %v current %v", v["flash"], v["time"], v["current"])
	}
	// the running clock goes on by our own clock; the flash ends
	l.now = func() time.Time { return end.Add(9 * time.Second) }
	v, _ = l.Poll(context.Background())
	if v["flash"] != false || !strings.HasPrefix(v["current"].(string), "0:09.9") || v["time"] != v["current"] {
		t.Errorf("9 s later: flash %v time %v current %v", v["flash"], v["time"], v["current"])
	}
}

func TestLapTimerFasterLapIsBestWithNegativeDelta(t *testing.T) {
	l := testTimer(testCircuit(t, false))
	_, end := drive(l, 1000, time.Now(), 61000, 60000)
	l.now = func() time.Time { return end }
	v, _ := l.Poll(context.Background())
	if v["last"] != "1:00.00" || v["best"] != "1:00.00" || v["delta"] != "-1.00" {
		t.Errorf("last %v best %v delta %v", v["last"], v["best"], v["delta"])
	}
}

func TestLapTimerGPSWeekTurnsOver(t *testing.T) {
	l := testTimer(testCircuit(t, true))
	drive(l, gpsWeekMs-30000, time.Now(), 61000, 61000)
	if l.laps != 2 || l.lastMs < 60995 || l.lastMs > 61005 {
		t.Errorf("laps %d, last %d ms", l.laps, l.lastMs)
	}
}

func TestLapTimerBeforeTheFirstCrossing(t *testing.T) {
	l := testTimer(testCircuit(t, true))
	v, _ := l.Poll(context.Background())
	if v["status"] != "nofix" || v["circuit"] != "" || v["current"] != "OUTLAP" || v["time"] != "OUTLAP" {
		t.Errorf("no position yet: %v", v)
	}
	lat, lon := at(-300, 50)
	l.sample(lat, lon, 1000, time.Now())
	v, _ = l.Poll(context.Background())
	// the out lap: a line is near, which circuit it is shows at the line
	if v["status"] != "ready" || v["active"] != true || v["circuit"] != "" || v["lap"] != 0 || v["last"] != "-:--.--" || v["delta"] != "" {
		t.Errorf("in the paddock: %v", v)
	}
}

// step - straight moves between the given points (metres), 40 ms apart
func step(l *lapTimer, itow *int64, pts ...[2]float64) {
	for _, p := range pts {
		lat, lon := at(p[0], p[1])
		l.sample(lat, lon, *itow, time.Now())
		*itow += 40
	}
}

func TestLapTimerIgnoresWhatIsNotALap(t *testing.T) {
	// the wrong way across a line with a heading
	l := testTimer(testCircuit(t, true))
	itow := int64(5000)
	step(l, &itow, [2]float64{1, 0}, [2]float64{-1, 0})
	if l.started {
		t.Error("a crossing against heading_deg must not count")
	}
	step(l, &itow, [2]float64{1, 0})
	if !l.started {
		t.Error("a crossing along heading_deg must count")
	}
	// past the ends of the line
	l = testTimer(testCircuit(t, false))
	step(l, &itow, [2]float64{-1, 11}, [2]float64{1, 11}, [2]float64{1, -11}, [2]float64{-1, -11})
	if l.started {
		t.Error("passing beside the line must not count")
	}
	// back over the line sooner than min_lap_s: no lap, the first one runs on
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	start := l.startT
	itow += 5000 - 40
	step(l, &itow, [2]float64{1, 0})
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	if l.laps != 0 || l.startT != start {
		t.Errorf("a 5 s lap was counted: laps %d", l.laps)
	}
	// a circuit's own min_lap_s
	l.cur.MinLapS = 4
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	if l.laps != 1 {
		t.Errorf("with min_lap_s 4 the lap counts: laps %d", l.laps)
	}
	// a gap in the positions: the straight piece across it is not the car's path
	l = testTimer(testCircuit(t, false))
	step(l, &itow, [2]float64{-1, 0})
	itow += 3000
	step(l, &itow, [2]float64{1, 0})
	if l.started {
		t.Error("a crossing must not be found across a 3 s gap")
	}
	// the same datagram twice, or an older one, changes nothing
	l = testTimer(testCircuit(t, false))
	step(l, &itow, [2]float64{-1, 0})
	itow -= 80
	step(l, &itow, [2]float64{1, 0})
	if l.started {
		t.Error("an out-of-order position must be dropped")
	}
	// the receiver's clock starting again drops the running lap
	itow += 80
	step(l, &itow, [2]float64{1, 0})
	if !l.started {
		t.Fatal("must be timing now")
	}
	itow = 100
	step(l, &itow, [2]float64{2, 0})
	if l.started {
		t.Error("a lap cannot run across a clock that went back")
	}
}

// Two courses in one place: the line that is crossed says which one it is
func TestLapTimerTakesTheCircuitWhoseLineIsCrossed(t *testing.T) {
	main := testCircuit(t, true)
	// 600 m north of the test line, the same shape
	dLat := 10 / 111319.5
	short := &Circuit{Name: "SHORT", Line: [][]float64{{testLat + 60*dLat - dLat, testLon}, {testLat + 60*dLat + dLat, testLon}}}
	far := &Circuit{Name: "FAR", Line: [][]float64{{testLat + 3, testLon}, {testLat + 3.0001, testLon}}}
	for _, c := range []*Circuit{short, far} {
		if err := c.prepare(); err != nil {
			t.Fatal(err)
		}
	}
	l := testTimer(far, short, main)
	itow := int64(1000)
	// in the paddock, nearer to the short course's line: nothing is chosen
	step(l, &itow, [2]float64{-50, 400}, [2]float64{-49, 400})
	if l.cur != nil || len(l.near) != 2 {
		t.Fatalf("before any line: cur %v, %d near", l.cur, len(l.near))
	}
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	if l.cur != main || !l.started {
		t.Fatalf("after the main course's line: %v", l.cur)
	}
	// a lap there, then over to the short course: its line takes over, and
	// the laps of the other course are not its laps
	itow += 30000
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	if l.laps != 1 {
		t.Fatalf("laps %d", l.laps)
	}
	itow += 30000
	step(l, &itow, [2]float64{-1, 600}, [2]float64{1, 600})
	if l.cur != short || l.laps != 0 || l.bestMs != 0 || !l.started {
		t.Errorf("after the short course's line: %v, laps %d", l.cur, l.laps)
	}
	// away from both (330 km): no circuit, and "far" until there is one near
	for i := 0; i <= circuitSearchEvery; i++ {
		l.sample(testLat+2.99, testLon+0.00001*float64(i), itow, time.Now())
		itow += 40
	}
	if l.cur != nil || len(l.near) != 1 || l.near[0] != far {
		t.Errorf("after moving away: cur %v, %d near", l.cur, len(l.near))
	}
	l = testTimer(far)
	lat, lon := at(500, 500)
	l.sample(lat, lon, 1000, time.Now())
	if v, _ := l.Poll(context.Background()); v["status"] != "far" || v["active"] != false {
		t.Errorf("got %v", v)
	}
}

// The in lap ends in the pit: the car stands, the lap is given up, and the
// way back to the line is an out lap again
func TestLapTimerStandingEndsTheLap(t *testing.T) {
	l := testTimer(testCircuit(t, true))
	itow := int64(1000)
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	itow += 30000
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	if l.laps != 1 || !l.started {
		t.Fatalf("laps %d started %v", l.laps, l.started)
	}
	// 110 s standing (a spin) is not the end of the lap ...
	stand := func(seconds int, v Values) {
		lat, lon := at(50, 30)
		for i := 0; i < seconds*25; i++ {
			v["lat"], v["lon"], v["itow"] = lat, lon+1e-9*float64(i), float64(itow)
			l.feed(v, time.Now())
			itow += 40
		}
	}
	step(l, &itow, [2]float64{50, 30})
	stand(110, Values{"speed_mps": 0.3})
	if !l.started {
		t.Fatal("110 s standing ended the lap")
	}
	// ... 2 minutes is; the speed is the sender's, or worked out from the positions
	step(l, &itow, [2]float64{60, 30}, [2]float64{50, 30})
	stand(121, Values{})
	if l.started || l.laps != 1 {
		t.Fatalf("after 121 s standing: started %v laps %d", l.started, l.laps)
	}
	v, _ := l.Poll(context.Background())
	if v["status"] != "ready" || v["lap"] != 1 || v["current"] != "OUTLAP" || v["best"] != "0:30.08" {
		t.Errorf("in the pit: %v", v)
	}
	// minutes later: the line starts a lap, it does not end a long one
	itow += 300000
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	if !l.started || l.laps != 1 {
		t.Errorf("out lap: started %v laps %d", l.started, l.laps)
	}
	// stop_s 0: never
	l = testTimer(testCircuit(t, true))
	l.stopMs = 0
	step(l, &itow, [2]float64{-1, 0}, [2]float64{1, 0})
	stand(300, Values{"speed_mps": 0})
	if !l.started {
		t.Error("stop_s 0 must not end the lap")
	}
}

func TestLoadCircuits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "circuits.json")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"circuits":[{"name":"A","line":[[36.0,140.0],[36.0001,140.0]],"heading_deg":90,"min_lap_s":30},
		{"name":"B","line":[[35.0,139.0],[35.0,139.0002]]}]}`)
	cs, err := loadCircuits(path)
	if err != nil || len(cs) != 2 || cs[0].Name != "A" || cs[1].HeadingDeg != nil {
		t.Fatalf("%v %v", cs, err)
	}
	for bad, want := range map[string]string{
		`{"circuits":[{"line":[[36,140],[36.0001,140]]}]}`:                            "name",
		`{"circuits":[{"name":"A","line":[[36,140]]}]}`:                               "two ends",
		`{"circuits":[{"name":"A","line":[[140,36],[140.0001,36]]}]}`:                 "latitude",
		`{"circuits":[{"name":"A","line":[[36,140],[36,140]]}]}`:                      "0.0 m long",
		`{"circuits":[{"name":"A","line":[[36,140],[36.1,140]]}]}`:                    "m long",
		`{"circuits":[{"name":"A","line":[[36,140],[36.0001,140]],"heading_deg":0}]}`: "along the line",
		`{"circuits":[{"name":"A","line":[[36,140],[36.0001,140]],"heading":90}]}`:    "unknown field",
		`{"circuits":[]} {}`: "after the JSON",
	} {
		write(bad)
		if _, err := loadCircuits(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (want %q)", bad, err, want)
		}
	}
}

func TestLapTimerSourceWithoutCircuits(t *testing.T) {
	dir := t.TempDir()
	// no file, and a file without circuits: the source works, says why not
	for _, content := range []string{"", `{"circuits":[]}`, `{"circuits":[{"name":"A"}]}`} {
		path := filepath.Join(dir, "circuits.json")
		os.Remove(path)
		if content != "" {
			os.WriteFile(path, []byte(content), 0o644)
		}
		src, err := newLapTimerSource(SourceConfig{Circuits: path})
		if err != nil {
			t.Fatal(err)
		}
		src.(*lapTimer).feed(Values{"lat": json.Number("36"), "lon": json.Number("140"), "itow": json.Number("1")}, time.Now())
		if v, err := src.Poll(context.Background()); err != nil || v["status"] != "nocircuits" || v["current"] != "OUTLAP" {
			t.Errorf("%q: %v %v", content, v, err)
		}
	}
}

// Every datagram of the udp source reaches the lap timer, parsed, without a
// poll in between (a poll only sees the newest)
func TestUDPSourceFeedsTheLapTimer(t *testing.T) {
	src, _ := newUDPSource(SourceConfig{Listen: "127.0.0.1:0", Match: map[string]string{"type": "racebox"}})
	u := src.(*udpSource)
	l := testTimer(testCircuit(t, true))
	u.taps = append(u.taps, udpTap{fn: l.feed})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := u.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("udp4", u.conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	send := func(x float64, itow int, valid bool) {
		lat, lon := at(x, 0)
		fmt.Fprintf(c, `{"type":"racebox","itow":%d,"lat":%.7f,"lon":%.7f,"latlon_valid":%v,"g":{"x":0}}`, itow, lat, lon, valid)
	}
	c.Write([]byte(`{"type":"status","lat":36,"lon":140}`)) // not a racebox message
	send(-3, 1000, true)
	send(-1, 1040, true)
	send(0.5, 1060, false) // no fix: not a position
	send(1, 1080, true)
	send(3, 1120, true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		done := l.pItow == 1120
		l.mu.Unlock()
		if done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// the line is half way between the positions at 1040 and 1080
	if !l.started || math.Abs(l.startT-1060) > 0.01 {
		t.Errorf("started %v at %v, want 1060", l.started, l.startT)
	}
}

func TestConfigLapTimer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "osd-feed.json")
	load := func(sources string) (*Config, error) {
		os.WriteFile(path, []byte(`{"sources":{`+sources+`},"slots":{"textfile":{"template":"x"}}}`), 0o644)
		return loadConfig(path)
	}
	c, err := load(`"rb":{"type":"udp","listen":":5005"},"lap":{"type":"laptimer","source":"rb"}`)
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Sources["lap"]; s.Circuits != filepath.Join(dir, "circuits.json") || s.IntervalMs != 100 {
		t.Errorf("defaults: %+v", s)
	}
	for _, bad := range []string{
		`"lap":{"type":"laptimer"}`,
		`"lap":{"type":"laptimer","source":"rb"}`,
		`"rb":{"type":"clock"},"lap":{"type":"laptimer","source":"rb"}`,
		`"rb":{"type":"udp","listen":":5005"},"lap":{"type":"laptimer","source":"rb","min_lap_s":-1}`,
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("%s: must fail", bad)
		}
	}
}

func TestLapFormats(t *testing.T) {
	for ms, want := range map[int64]string{0: "0:00.00", 83454: "1:23.45", 83455: "1:23.46", 59995: "1:00.00", 754321: "12:34.32"} {
		if got := fmtLap(ms); got != want {
			t.Errorf("fmtLap(%d) = %s, want %s", ms, got, want)
		}
	}
	for ms, want := range map[int64]string{0: "0:00.0", 83499: "1:23.4", 59999: "0:59.9", 600000: "10:00.0"} {
		if got := fmtRunning(ms); got != want {
			t.Errorf("fmtRunning(%d) = %s, want %s", ms, got, want)
		}
	}
	for cs, want := range map[int64]string{53: "+0.53", -53: "-0.53", 0: "+0.00", -1234: "-12.34"} {
		if got := fmtDelta(cs); got != want {
			t.Errorf("fmtDelta(%d) = %s, want %s", cs, got, want)
		}
	}
}

// The circuits.json that goes onto the SD card must load (a typo there would
// only show at the circuit), and its lines must be where they were measured
func TestShippedCircuits(t *testing.T) {
	cs, err := loadCircuits("../../firmware/sdcard/circuits.json")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*Circuit{}
	for _, c := range cs {
		byName[c.Name] = c
	}
	// Fuji: the main course's line passes AiM's timing point, travelling
	// north-east; the short course is 1 km east of it
	fuji, short := byName["FUJI"], byName["FUJI SHORT"]
	if fuji == nil || short == nil {
		t.Fatalf("got %v", byName)
	}
	px, py := fuji.local(35.3721878-0.00005, 138.9270390-0.00007)
	qx, qy := fuji.local(35.3721878+0.00005, 138.9270390+0.00007)
	if _, ok := fuji.crossing(px, py, qx, qy); !ok {
		t.Error("FUJI: a car passing AiM's timing point north-eastwards must cross the line")
	}
	if _, ok := fuji.crossing(qx, qy, px, py); ok {
		t.Error("FUJI: the other way must not count")
	}
	if x, y := fuji.local(short.lat0, short.lon0); math.Hypot(x, y) < 500 || math.Hypot(x, y) > 2000 {
		t.Errorf("FUJI SHORT is %.0f m from FUJI", math.Hypot(x, y))
	}
}

func TestLapTimerHistory(t *testing.T) {
	l := testTimer(testCircuit(t, true))
	if v, _ := l.Poll(context.Background()); v["history"] != "" {
		t.Errorf("no laps yet: %q", v["history"])
	}
	// the laps as they are timed: the best is marked, the others show how
	// far they are from it
	at := time.Unix(1_800_000_000, 0)
	var tm float64
	c := l.circuits[0]
	l.crossed(c, tm, at) // the out lap ends: timing starts
	for _, ms := range []float64{85770, 83020, 84100} {
		tm += ms
		l.crossed(c, tm, at)
	}
	v, _ := l.Poll(context.Background())
	if want := "#03 1:24.10 +1.08\n#02 1:23.02 BEST\n#01 1:25.77 +2.75"; v["history"] != want {
		t.Errorf("history %q, want %q", v["history"], want)
	}
	// a lap as fast as the best: the first one stays the best
	for _, ms := range []float64{83020, 82980, 83450, 84000, 85000, 83000} {
		tm += ms
		l.crossed(c, tm, at)
	}
	v, _ = l.Poll(context.Background())
	if want := "#09 1:23.00 +0.02\n#08 1:25.00 +2.02\n#07 1:24.00 +1.02\n#06 1:23.45 +0.47\n#05 1:22.98 BEST"; v["history"] != want {
		t.Errorf("history %q, want %q", v["history"], want)
	}
	// the best is older than the five laps shown: it stays, below them
	// (and the times line up under the two-digit lap)
	tm += 90000
	l.crossed(c, tm, at)
	v, _ = l.Poll(context.Background())
	if want := "#10 1:30.00 +7.02\n#09 1:23.00 +0.02\n#08 1:25.00 +2.02\n#07 1:24.00 +1.02\n#06 1:23.45 +0.47\n#05 1:22.98 BEST"; v["history"] != want {
		t.Errorf("history %q, want %q", v["history"], want)
	}
	l.choose(nil)
	if v, _ := l.Poll(context.Background()); v["history"] != "" {
		t.Errorf("another circuit: %q", v["history"])
	}
}

// A datagram of the week before that arrives after the week turned over is
// out of order, not a week of driving.
func TestLapTimerLateDatagramAcrossTheWeek(t *testing.T) {
	l := testTimer(testCircuit(t, true))
	now := time.Now()
	l.now = func() time.Time { return now }
	xs := []float64{-1, 1, 0, 2}
	for i, itow := range []int64{gpsWeekMs - 20, 20, gpsWeekMs - 20, 60} {
		lat, lon := at(xs[i], 0)
		l.sample(lat, lon, itow, now)
	}
	if !l.started {
		t.Fatal("the line was crossed: a lap must be running")
	}
	v, _ := l.Poll(context.Background())
	if ms, _ := v["current_ms"].(int64); ms < 0 || ms > 100 {
		t.Errorf("current_ms %v, want well under a second", v["current_ms"])
	}
}

func TestLapMillisecondsInTemplates(t *testing.T) {
	if f, ok := toFloat(int64(60000)); !ok || f != 60000 {
		t.Errorf("toFloat(int64) = %v, %v", f, ok)
	}
	mul := funcs["mul"].(func(a, b any) float64)
	if got := mul(int64(60000), 0.001); got != 60.0 {
		t.Errorf("mul(int64 60000, 0.001) = %v", got)
	}
}
