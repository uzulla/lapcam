package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// one datagram as lapcam-dongle / esp32-racebox send it
const csvRaceboxJSON = `{"type":"racebox","seq":7,"device":"RaceBox Mini 123","itow":123456,"time":"2026-12-31T07:14:12.120Z","time_valid":true,"time_confirmed":true,"time_acc_ns":50,"fix":3,"fix_ok":true,"sats":14,"lat":35.3722789,"lon":138.9269493,"latlon_valid":true,"alt_wgs_m":620.123,"alt_msl_m":580.456,"h_acc_m":0.512,"v_acc_m":0.9,"speed_mps":27.778,"speed_acc_mps":0.1,"heading_deg":51.12345,"heading_acc_deg":0.5,"heading_valid":true,"pdop":1.2,"battery":{"percent":90,"charging":true},"g":{"x":0.012,"y":-0.345,"z":1.001},"gyro_dps":{"x":0.12,"y":-3.45,"z":6.78}}`

func flat(t *testing.T, s string) Values {
	t.Helper()
	v := Values{}
	if err := flatJSON([]byte(s), v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCSVLogRow(t *testing.T) {
	l := newCSVLog(&CSVLogConfig{Source: "racebox", Car: "obd", CarKeys: []string{"rpm", "speed_kmh", "oil_c"}}, t.TempDir())
	t0 := time.Unix(1_800_000_000, 0)
	l.start.Store(&t0)
	head := l.header()
	if want := csvLogHead + ",car_rpm,car_speed_kmh,car_oil_c\n"; !strings.HasSuffix(head, want) {
		t.Errorf("header ends %q", head[len(head)-80:])
	}
	// esp32-racebox's own columns come first, unchanged (circuit-log-viewer)
	if !strings.HasPrefix(csvLogHead, "t_ms,utc,fix,sats,lat,lon,alt_m,speed_kmh,heading_deg,hacc_m,acc_x,acc_y,acc_z,gyro_x,gyro_y,gyro_z,batt,charging") {
		t.Error("the columns of esp32-racebox's log changed")
	}

	at := t0.Add(1234 * time.Millisecond)
	l.feedCar(flat(t, `{"type":"obd","rpm":3250,"speed_kmh":99.5,"pedal_pct":45.5}`), at.Add(-200*time.Millisecond))
	got := string(l.row(flat(t, csvRaceboxJSON), at))
	want := "1234,2026-12-31T07:14:12.120Z,3,14,35.3722789,138.9269493,580.456,100.00,51.12345,0.512,0.012,-0.345,1.001,0.12,-3.45,6.78,90,1,3250,99.5,\n"
	if got != want {
		t.Errorf("row\n got %q\nwant %q", got, want)
	}
	if n, h := strings.Count(got, ","), strings.Count(head[strings.LastIndex(strings.TrimSuffix(head, "\n"), "\n")+1:], ","); n != h {
		t.Errorf("%d cells in the row, %d in the header", n+1, h+1)
	}

	// the car went quiet: its cells are empty, the row stays
	got = string(l.row(flat(t, csvRaceboxJSON), at.Add(2*time.Second)))
	if !strings.HasSuffix(got, ",90,1,,,\n") || !strings.HasPrefix(got, "3234,") {
		t.Errorf("stale car values: %q", got)
	}

	// no time yet, a RaceBox Micro (voltage instead of percent), numbers missing
	got = string(l.row(flat(t, `{"type":"racebox","time":null,"time_valid":false,"fix":0,"sats":0,"lat":0.0000000,"lon":0.0000000,"battery":{"input_voltage":12.3}}`), at.Add(2*time.Second)))
	if want := "3234,,0,0,0.0000000,0.0000000,,,,,,,,,,,12.3,0,,,\n"; got != want {
		t.Errorf("sparse row\n got %q\nwant %q", got, want)
	}
	// the bridge sends nanoseconds; the log has milliseconds like esp32-racebox's
	for in, want := range map[string]string{
		"2026-12-31T09:37:38.400299759Z": "2026-12-31T09:37:38.400Z",
		"2026-12-31T09:37:38.400Z":       "2026-12-31T09:37:38.400Z",
		"2026-12-31T09:37:38Z":           "2026-12-31T09:37:38Z",
		"":                               "",
	} {
		if got := msUTC(in); got != want {
			t.Errorf("msUTC(%q) = %q", in, got)
		}
	}
	// a string with a separator must not shift the columns
	got = string(l.row(flat(t, `{"type":"racebox","time":"a,b","time_valid":true,"fix":3}`), at))
	if !strings.HasPrefix(got, "1234,,3,") {
		t.Errorf("a comma in a value: %q", got)
	}
}

// waitUntil - poll for up to 3 s
func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestCSVLogFollowsTheRecording(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	rec := filepath.Join(dir, "recordings")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	l := newCSVLog(&CSVLogConfig{Source: "racebox", CarKeys: []string{}}, dir)
	l.flags = filepath.Join(run, "mp4ctl-ch*.active")
	l.poll = 5 * time.Millisecond
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { l.run(stop); close(done) }()
	v := flat(t, csvRaceboxJSON)

	// not recording: nothing is wanted, nothing is written
	if l.wanted() {
		t.Fatal("wanted without a recording")
	}
	l.feed(v, time.Now())

	// prudynt starts: the flag names the first MP4
	mp4 := filepath.Join(rec, "2026/12/31/16-14-12.mp4")
	flag := filepath.Join(run, "mp4ctl-ch0.active")
	// prudynt's own file is there (a day without a video loses its logs)
	if err := os.MkdirAll(filepath.Dir(mp4), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mp4, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, []byte("path="+mp4+"\nduration=60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the recording to be noticed", l.wanted)
	csv := filepath.Join(rec, "2026/12/31/16-14-12.csv")
	if _, err := os.Stat(csv); err == nil {
		t.Fatal("the file must wait for the first row")
	}
	for i := 0; i < 3; i++ {
		l.feed(v, time.Now())
	}
	// the next minute's file: the flag is rewritten, the log goes on
	if err := os.WriteFile(flag, []byte("path="+filepath.Join(rec, "2026/12/31/16-15-12.mp4")+"\nduration=60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	l.feed(v, time.Now())
	time.Sleep(30 * time.Millisecond)
	// stop: what arrives after it is not in the log, and after the gap the
	// file is closed
	os.Remove(flag)
	time.Sleep(30 * time.Millisecond)
	for i := 0; i < 5; i++ {
		l.feed(v, time.Now())
	}
	waitUntil(t, "the recording to end", func() bool { return !l.wanted() })
	b, err := os.ReadFile(csv)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	var rows []string
	for _, ln := range lines {
		if !strings.HasPrefix(ln, "#") {
			rows = append(rows, ln)
		}
	}
	if len(rows) != 5 || rows[0] != csvLogHead {
		t.Fatalf("header + 4 rows expected:\n%s", b)
	}
	for _, r := range rows[1:] {
		if ms := strings.SplitN(r, ",", 2)[0]; len(ms) == 0 || len(ms) > 4 || ms[0] == '-' {
			t.Errorf("t_ms counts from the start of the recording: %q", r)
		}
	}
	// t_ms is elapsed time, not the difference of two clock readings: the
	// camera's clock is set after boot, while it already records (a log of
	// 2027-01-01 jumped by 32 days in its 19th row)
	if t0 := l.start.Load(); t0 == nil || !strings.Contains(t0.String(), " m=") {
		t.Errorf("the start of the recording has no monotonic reading: %v", t0)
	}
	if m, _ := filepath.Glob(filepath.Join(rec, "2026/12/31/*.csv")); len(m) != 1 {
		t.Errorf("one log per recording: %v", m)
	}

	// a second recording under the same name (the clock went back) does not
	// overwrite the first
	if err := os.WriteFile(flag, []byte("path="+mp4+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the second recording", l.wanted)
	l.feed(v, time.Now())
	time.Sleep(30 * time.Millisecond)
	close(stop)
	<-done
	if after, _ := os.ReadFile(csv); string(after) != string(b) {
		t.Error("the first log was changed")
	}
	if b2, err := os.ReadFile(filepath.Join(rec, "2026/12/31/16-14-12-2.csv")); err != nil || strings.Count(string(b2), "\n") != 4 {
		t.Errorf("the second log: %v\n%s", err, b2)
	}
}

func TestCSVLogConfig(t *testing.T) {
	base := `"sources":{"racebox":{"type":"udp","listen":":0"},"obd":{"type":"udp","listen":":0"},"mem":{"type":"meminfo"}},"slots":{"textfile":{"template":"x"}}`
	for _, c := range []struct{ log, want string }{
		{`{"source":"racebox"}`, ""},
		{`{"source":"racebox","car":"obd"}`, ""},
		{`{"source":"racebox","car":"obd","car_keys":["rpm","oil_c"]}`, ""},
		{`{}`, "udp source"},
		{`{"source":"mem"}`, "udp source"},
		{`{"source":"racebox","car":"nope"}`, "another udp source"},
		{`{"source":"racebox","car":"racebox"}`, "another udp source"},
		{`{"source":"racebox","car_keys":["rpm"]}`, "needs \"car\""},
		{`{"source":"racebox","car":"obd","car_keys":["rpm","rpm"]}`, "named once"},
		{`{"source":"racebox","car":"obd","car_keys":["a,b"]}`, "letters, digits"},
	} {
		p := filepath.Join(t.TempDir(), "osd-feed.json")
		if err := os.WriteFile(p, []byte(`{`+base+`,"log":`+c.log+`}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(p)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.log, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: error %v, want one with %q", c.log, err, c.want)
		case c.want == "" && cfg.Log.Car == "" && len(newCSVLog(cfg.Log, "x").carKeys) != 0:
			t.Errorf("%s: car columns without a car source", c.log)
		case c.want == "" && cfg.Log.Car != "" && len(newCSVLog(cfg.Log, "x").carKeys) == 0:
			t.Errorf("%s: no car columns", c.log)
		}
	}
}

// a tap that is idle costs no parsing
func TestUDPTapsWanted(t *testing.T) {
	on := false
	u := &udpSource{taps: []udpTap{{fn: func(Values, time.Time) {}, wanted: func() bool { return on }}}}
	if u.tapsWanted() {
		t.Error("an idle tap must not make the reader parse")
	}
	on = true
	if !u.tapsWanted() {
		t.Error("a tap that wants the datagrams")
	}
	u.taps = append(u.taps, udpTap{fn: func(Values, time.Time) {}})
	on = false
	if !u.tapsWanted() {
		t.Error("a tap without wanted always wants them")
	}
}

func TestPruneLogs(t *testing.T) {
	root := t.TempDir()
	put := func(rel string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func(rel string) bool { _, err := os.Stat(filepath.Join(root, rel)); return err == nil }
	put("2026/11/20/10-00-00.csv") // its videos are gone: goes, with the folders
	put("2026/12/30/10-00-00.csv") // one video of the day is left: stays
	put("2026/12/30/10-05-00.mp4")
	put("2026/12/31/09-00-00.csv") // something else is in the folder: the log goes, the folder stays
	put("2026/12/31/notes.txt")
	put("other/keep.csv") // not a day folder
	put("2026/keep.csv")
	if n := pruneLogs(root); n != 2 {
		t.Errorf("%d logs removed, want 2", n)
	}
	for rel, want := range map[string]bool{
		"2026/11/20/10-00-00.csv": false, "2026/11": false,
		"2026/12/30/10-00-00.csv": true, "2026/12/30/10-05-00.mp4": true,
		"2026/12/31/09-00-00.csv": false, "2026/12/31/notes.txt": true,
		"other/keep.csv": true, "2026/keep.csv": true,
	} {
		if has(rel) != want {
			t.Errorf("%s: there = %v, want %v", rel, has(rel), want)
		}
	}
}
