package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---- csvlog: the RaceBox data as a CSV file next to the recording, while
// prudynt records to the SD card. The columns up to "charging" are the ones
// of esp32-racebox's SD log (and what circuit-log-viewer reads); the values
// of the car (lapcam-dongle's "obd" datagrams) follow as car_* columns.
//
// One row per RaceBox datagram of the udp source, as it arrives: a datagram
// lost on the Wi-Fi is a missing row (the ESP32's own SD log has none of
// those). One file per recording, next to prudynt's first MP4 of it and
// under the same name (recordings/%Y/%m/%d/%H-%M-%S.csv). t_ms counts from
// the moment prudynt said it records.

// defaultCarKeys - the car_* columns when the config does not name them
var defaultCarKeys = []string{
	"rpm", "speed_kmh", "pedal_pct", "throttle_pct", "load_pct", "boost_kpa", "map_kpa",
	"coolant_c", "oil_c", "intake_c", "lambda", "maf_gps", "fuel_lph", "fuel_l", "batt_v",
	// the dongle's gear ("1", "2", ... or "N": a string). Last, so that the
	// columns before it stay where readers of older logs expect them
	"gear",
}

const (
	csvLogHead = "t_ms,utc,fix,sats,lat,lon,alt_m,speed_kmh,heading_deg,hacc_m,acc_x,acc_y,acc_z,gyro_x,gyro_y,gyro_z,batt,charging"
	// the recording counts as stopped when its flag has been away this long:
	// short enough that two recordings do not become one file
	csvLogGap = 2 * time.Second
	// car values older than this are left empty (the dongle drops a value
	// the car stopped sending after 0.5 to 1.5 s itself)
	csvLogCarStale = 1500 * time.Millisecond
	csvLogQueue    = 256 // rows waiting for the card: 10 s at 25 a second
)

type csvLog struct {
	dir     string   // the recordings folder
	flags   string   // glob: prudynt's "recording now" files
	carKeys []string // keys of the car source, in column order
	poll    time.Duration

	recording atomic.Bool // read by the taps: nothing is parsed for us otherwise
	// the start of this recording. It carries Go's monotonic reading (made
	// from time.Now, never from a file time), so that t_ms is elapsed time:
	// the camera's clock is set after boot, often while it already records
	start atomic.Pointer[time.Time]

	// t_ms follows the GPS time of the rows (see tMs). Only the udp reader
	// (feed) touches these.
	gpsFor *time.Time // the recording (its start) gpsOff and lastMs belong to
	gpsOff int64      // t_ms minus the GPS time (ms), set by the first row that has one
	gpsSet bool
	lastMs int64

	carMu sync.Mutex
	car   Values
	carAt time.Time

	rows    chan csvRow
	dropped atomic.Int64
}

// csvRow - a formatted row and when its datagram arrived
type csvRow struct {
	at time.Time
	b  []byte
}

func newCSVLog(c *CSVLogConfig, configDir string) *csvLog {
	l := &csvLog{
		dir:     c.Dir,
		flags:   "/run/prudynt/mp4ctl-ch*.active",
		carKeys: c.CarKeys,
		poll:    100 * time.Millisecond,
		rows:    make(chan csvRow, csvLogQueue),
	}
	if l.dir == "" {
		l.dir = filepath.Join(configDir, "recordings")
	}
	if l.carKeys == nil {
		l.carKeys = defaultCarKeys
	}
	return l
}

// wanted - is a recording running (the udp source skips parsing for us
// otherwise)
func (l *csvLog) wanted() bool { return l.recording.Load() }

// feedCar - a datagram of the car: only the newest is kept
func (l *csvLog) feedCar(v Values, at time.Time) {
	l.carMu.Lock()
	l.car, l.carAt = v, at
	l.carMu.Unlock()
}

// feed - a RaceBox datagram: one row. Called from the udp reader, so it only
// formats the row; the file is the writer's (run), and a card that is slow
// for longer than the queue loses rows rather than holding up the reader.
func (l *csvLog) feed(v Values, at time.Time) {
	if !l.recording.Load() {
		return
	}
	row := l.row(v, at)
	select {
	case l.rows <- csvRow{at, row}:
	default:
		l.dropped.Add(1)
	}
}

// num - a number as the sender wrote it ("" when it is not there)
func num(v any) string {
	switch n := v.(type) {
	case json.Number:
		return string(n)
	case string:
		// a string in a CSV cell must not bring a separator with it
		if strings.ContainsAny(n, ",\"\r\n") {
			return ""
		}
		return n
	}
	return ""
}

// csvLogReanchor - a row whose GPS time is this far (or more) from when it arrived
// starts a new anchor (the receiver corrected its time, the sender restarted)
const csvLogReanchor = 2 * time.Second

// tMs - t_ms of a row: ms since the recording started.
//
// Rows are spaced by the GPS time in them, not by when they arrived: Wi-Fi
// delivers the 25 datagrams a second in bursts (several within a few ms, then
// nothing for 80-90 ms), and a viewer that takes the change of the speed over
// t_ms gets nonsense from arrival times. The first row with a GPS time ties
// the two clocks together (so t_ms is off against the video by how late that
// one datagram was: 0.1 s typically, up to about 0.3 s measured); from there
// t_ms advances exactly as the GPS time does. Rows without a GPS time (no fix
// yet) keep their arrival time. t_ms never goes back.
func (l *csvLog) tMs(v Values, at time.Time) int64 {
	t0 := l.start.Load()
	if t0 == nil {
		return 0
	}
	if l.gpsFor != t0 {
		l.gpsFor, l.gpsSet, l.lastMs = t0, false, 0
	}
	ms := at.Sub(*t0).Milliseconds()
	if valid, _ := v["time_valid"].(bool); valid {
		if g, err := time.Parse(time.RFC3339Nano, num(v["time"])); err == nil {
			gps := g.UnixMilli()
			if d := ms - (gps + l.gpsOff); !l.gpsSet || d >= csvLogReanchor.Milliseconds() || d <= -csvLogReanchor.Milliseconds() {
				l.gpsOff, l.gpsSet = ms-gps, true
			}
			ms = gps + l.gpsOff
		}
	}
	if ms < l.lastMs {
		ms = l.lastMs
	}
	l.lastMs = ms
	return ms
}

func (l *csvLog) row(v Values, at time.Time) []byte {
	b := make([]byte, 0, 256)
	b = strconv.AppendInt(b, l.tMs(v, at), 10)
	cell := func(s string) { b = append(append(b, ','), s...) }
	utc := ""
	if valid, _ := v["time_valid"].(bool); valid {
		utc = msUTC(num(v["time"]))
	}
	cell(utc)
	cell(num(v["fix"]))
	cell(num(v["sats"]))
	cell(num(v["lat"]))
	cell(num(v["lon"]))
	cell(num(v["alt_msl_m"]))
	if mps, ok := toFloat(v["speed_mps"]); ok {
		cell(strconv.FormatFloat(mps*3.6, 'f', 2, 64))
	} else {
		cell("")
	}
	cell(num(v["heading_deg"]))
	cell(num(v["h_acc_m"]))
	for _, k := range [...]string{"g_x", "g_y", "g_z", "gyro_dps_x", "gyro_dps_y", "gyro_dps_z"} {
		cell(num(v[k]))
	}
	// RaceBox Mini: percent and charging; RaceBox Micro: the input voltage
	if pct := num(v["battery_percent"]); pct != "" {
		cell(pct)
		if c, _ := v["battery_charging"].(bool); c {
			cell("1")
		} else {
			cell("0")
		}
	} else {
		cell(num(v["battery_input_voltage"]))
		cell("0")
	}
	l.carMu.Lock()
	car, fresh := l.car, at.Sub(l.carAt) <= csvLogCarStale
	l.carMu.Unlock()
	for _, k := range l.carKeys {
		if fresh {
			cell(num(car[k]))
		} else {
			cell("")
		}
	}
	return append(b, '\n')
}

// msUTC - "2026-12-31T09:37:38.400299759Z" as esp32-racebox's log has it,
// with milliseconds: "2026-12-31T09:37:38.400Z". Anything else stays.
func msUTC(s string) string {
	dot := strings.IndexByte(s, '.')
	if dot < 0 || !strings.HasSuffix(s, "Z") || len(s)-dot-2 <= 3 {
		return s
	}
	return s[:dot+4] + "Z"
}

func (l *csvLog) header() string {
	var b strings.Builder
	b.WriteString("# lapcam log (osd-feed). One row per RaceBox data message received over UDP while the camera records, t_ms = ms since the recording started (spaced by the GPS time of the rows)\n")
	b.WriteString("# lat/lon: deg, alt: m (MSL), speed: km/h, heading: deg, hacc: m, acc: G (RaceBox axes), gyro: deg/s, batt: % (RaceBox Mini) or V (RaceBox Micro)\n")
	if len(l.carKeys) > 0 {
		b.WriteString("# car_*: the car's values (lapcam-dongle), the newest at that moment; empty while the car sends none\n")
	}
	b.WriteString(csvLogHead)
	for _, k := range l.carKeys {
		b.WriteString(",car_" + k)
	}
	b.WriteString("\n")
	return b.String()
}

// recordingSince - when the oldest of prudynt's flag files was made (zero:
// no recording), and the MP4 it names ("path=<file>" in it; "" when it does
// not say)
func (l *csvLog) recordingSince() (since time.Time, mp4 string) {
	names, _ := filepath.Glob(l.flags)
	for _, n := range names {
		fi, err := os.Stat(n)
		if err != nil || !(since.IsZero() || fi.ModTime().Before(since)) {
			continue
		}
		since, mp4 = fi.ModTime(), ""
		if b, err := os.ReadFile(n); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if p, ok := strings.CutPrefix(strings.TrimSpace(line), "path="); ok && strings.HasSuffix(p, ".mp4") && filepath.IsAbs(p) {
					mp4 = p
				}
			}
		}
	}
	return since, mp4
}

// run - watches for a recording and writes the rows; returns when stop closes
func (l *csvLog) run(stop <-chan struct{}) {
	tick := time.NewTicker(l.poll)
	defer tick.Stop()
	var (
		f        *os.File
		w        *bufio.Writer
		path     string
		failed   bool // this recording gets no (more) rows
		lastSeen time.Time
		flushed  time.Time
		n        int
		// rows wait here until the flag was seen again after them: what
		// arrives between the end of the recording and our noticing it
		// (csvLogGap) is not part of it
		pending []csvRow
	)
	closeFile := func() {
		if f == nil {
			return
		}
		err := w.Flush()
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			log.Printf("csvlog: %s: %v", path, err)
		} else {
			log.Printf("csvlog: %s: %d rows", path, n)
		}
		f, w = nil, nil
	}
	end := func() {
		l.recording.Store(false)
		for len(l.rows) > 0 { // rows formatted just before the end
			<-l.rows
		}
		pending = pending[:0]
		closeFile()
		if d := l.dropped.Swap(0); d > 0 {
			log.Printf("csvlog: %d rows were not written (the card was too slow)", d)
		}
		failed = false
	}
	defer end()
	prune := func() {
		go func() {
			if n := pruneLogs(l.dir); n > 0 {
				log.Printf("csvlog: removed %d logs of days without a video left", n)
			}
		}()
	}
	prune()
	for {
		select {
		case <-stop:
			return
		case now := <-tick.C:
			since, mp4 := l.recordingSince()
			switch {
			case !since.IsZero() && !l.recording.Load():
				// how long it has been recording already: the age of the flag.
				// A clock set between the flag and now makes that age
				// meaningless (negative or huge): t_ms counts from now then
				age := now.Sub(since)
				if age < 0 || age > time.Minute {
					age, since = 0, now
				}
				// now minus the age, not the flag's time: only a time made
				// from now has the monotonic reading (see start)
				t0 := now.Add(-age)
				l.start.Store(&t0)
				// next to the first MP4 of this recording, under its name;
				// prudynt's own naming when the flag does not say
				path = filepath.Join(l.dir, since.Format("2006/01/02/15-04-05.csv"))
				if mp4 != "" {
					path = strings.TrimSuffix(mp4, ".mp4") + ".csv"
				}
				n, lastSeen = 0, now
				l.recording.Store(true)
			case !since.IsZero():
				lastSeen = now
			case l.recording.Load() && now.Sub(lastSeen) > csvLogGap:
				end()
				prune()
			}
			// the recording was on just now: everything up to now is in it
			if !since.IsZero() && !failed {
				i := 0
				for ; i < len(pending) && !pending[i].at.After(now); i++ {
					if f == nil {
						// made with the first row: a recording without a
						// RaceBox leaves no empty file
						var err error
						if f, err = createCSV(path); err != nil {
							log.Printf("csvlog: %v (no rows for this recording)", err)
							failed, f = true, nil
							break
						}
						path = f.Name() // -2, -3 when the name was taken
						w = bufio.NewWriterSize(f, 8192)
						w.WriteString(l.header())
						flushed = now
						log.Printf("csvlog: writing %s", path)
					}
					if _, err := w.Write(pending[i].b); err != nil {
						log.Printf("csvlog: %s: %v (no more rows for this recording)", path, err)
						failed = true
						f.Close()
						f, w = nil, nil
						break
					}
					n++
				}
				pending = append(pending[:0], pending[i:]...)
				if failed {
					pending = pending[:0]
				}
			}
			if f != nil && now.Sub(flushed) >= time.Second {
				flushed = now
				// Flush and sync: the camera loses power with the ignition,
				// and what the card does not have then is gone
				err := w.Flush()
				if err == nil {
					err = f.Sync()
				}
				if err != nil {
					log.Printf("csvlog: %s: %v (no more rows for this recording)", path, err)
					failed = true
					f.Close()
					f, w = nil, nil
				}
			}
		case row := <-l.rows:
			if !failed && l.recording.Load() {
				pending = append(pending, row)
			}
		}
	}
}

// pruneLogs - remove the logs of days that have no video left. Thingino's
// recordmgr deletes the oldest videos when the card fills up and knows
// nothing of the logs: they would stay for ever, in folders that never get
// empty. Only folders named like the recorder's (%Y/%m/%d) are looked at, and
// in them only .csv files; a day with any video keeps its logs.
func pruneLogs(root string) (removed int) {
	days, _ := filepath.Glob(filepath.Join(root, "[0-9][0-9][0-9][0-9]", "[0-9][0-9]", "[0-9][0-9]"))
	for _, day := range days {
		entries, err := os.ReadDir(day)
		if err != nil {
			continue
		}
		var logs []string
		video := false
		for _, e := range entries {
			switch strings.ToLower(filepath.Ext(e.Name())) {
			case ".mp4", ".ts", ".mkv":
				video = true
			case ".csv":
				if e.Type().IsRegular() {
					logs = append(logs, filepath.Join(day, e.Name()))
				}
			}
		}
		if video || len(logs) == 0 {
			continue
		}
		for _, p := range logs {
			if os.Remove(p) == nil {
				removed++
			}
		}
		// the day, month and year folders when they are empty now
		for d := day; d != root && len(d) > len(root); d = filepath.Dir(d) {
			if os.Remove(d) != nil {
				break
			}
		}
	}
	return removed
}

// createCSV - a new file, never over one that is there (a clock that went
// back): the name gets -2, -3, ... then
func createCSV(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(path, ".csv")
	for i := 1; i < 100; i++ {
		p := path
		if i > 1 {
			p = fmt.Sprintf("%s-%d.csv", base, i)
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil || !os.IsExist(err) {
			return f, err
		}
	}
	return nil, fmt.Errorf("%s: too many files with this name", path)
}
