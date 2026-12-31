package main

// Tests of the pure checks that stand between the phone and the camera's
// files and commands: paths, input limits, the key redaction, /proc parsing.

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSafeRel(t *testing.T) {
	root := "/mnt/sd/cam"
	ok := []struct{ in, want string }{
		{"2026/11/09/14-42-31.mp4", root + "/2026/11/09/14-42-31.mp4"},
		{"/2026/11/09/a.mp4", root + "/2026/11/09/a.mp4"}, // a leading slash is dropped
		{"a/../b.mp4", root + "/b.mp4"},                   // normalized inside the root
		{"../../etc/x.mp4", root + "/etc/x.mp4"},          // cannot climb above the root
		{"A.MP4", root + "/A.MP4"},                        // extension check ignores case
	}
	for _, c := range ok {
		got, err := safeRel(root, c.in)
		if err != nil || got != c.want {
			t.Errorf("safeRel(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	bad := []string{"", "a.mp4/../b", "x.jpg", "notes.txt", "../../etc/passwd", "a.mp4\x00.txt"}
	for _, in := range bad {
		if got, err := safeRel(root, in); err == nil {
			t.Errorf("safeRel(%q) accepted as %q", in, got)
		}
	}
}

func TestSortedKeys(t *testing.T) {
	got := sortedKeys(map[string]string{"stream0.width": "1", "recorder.limit": "2", "a": "3"})
	if strings.Join(got, ",") != "a,recorder.limit,stream0.width" {
		t.Fatalf("order %v", got)
	}
}

func TestRedactKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Starting ffmpeg -> rtmp://a.rtmp.youtube.com/live2/abcd-1234-efgh (config: x)", "Starting ffmpeg -> rtmp://a.rtmp.youtube.com/live2/<key> (config: x)"},
		{"rtmps://a.rtmps.youtube.com:443/live2/k3y", "rtmps://a.rtmps.youtube.com:443/live2/<key>"},
		{"no url here", "no url here"},
		{"two rtmp://h/app/k1 and rtmp://h/app/k2", "two rtmp://h/app/<key> and rtmp://h/app/<key>"},
	}
	for _, c := range cases {
		if got := redactKey(c.in); got != c.want {
			t.Errorf("redactKey(%q) = %q; want %q", c.in, got, c.want)
		}
	}
}

func TestOSDValidate(t *testing.T) {
	i := func(v int) *int { return &v }
	b := func(v bool) *bool { return &v }
	w, h := 1280, 720
	good := []struct {
		name string
		e    osdElem
	}{
		{"burnin", osdElem{Enabled: b(true), Scale: i(0)}},
		{"textfile", osdElem{PosX: i(-8), PosY: i(40), Cols: i(27), Rows: i(2), Scale: i(1)}},
		{"textfile3", osdElem{PosX: i(-1280), PosY: i(720)}},
		{"imagefile", osdElem{Width: i(128), Height: i(128)}},
		{"imagefile3", osdElem{Width: i(16), Height: i(720)}},
	}
	for _, c := range good {
		if err := osdValidate(c.name, c.e, w, h); err != nil {
			t.Errorf("%s %+v rejected: %v", c.name, c.e, err)
		}
	}
	bad := []struct {
		name string
		e    osdElem
	}{
		{"nope", osdElem{Enabled: b(true)}},
		{"burnin", osdElem{PosX: i(5)}},                     // the timestamp has no position
		{"imagefile", osdElem{Scale: i(2)}},                 // images have no scale
		{"textfile", osdElem{Width: i(100)}},                // text boxes have no width
		{"imagefile", osdElem{Width: i(127), Height: i(2)}}, // odd
		{"imagefile", osdElem{Width: i(1282)}},              // wider than the stream
		{"textfile", osdElem{Cols: i(0)}},
		{"textfile", osdElem{Rows: i(33)}},
		{"textfile", osdElem{Scale: i(11)}},
		{"textfile", osdElem{PosX: i(-1281)}},
	}
	for _, c := range bad {
		if err := osdValidate(c.name, c.e, w, h); err == nil {
			t.Errorf("%s %+v accepted", c.name, c.e)
		}
	}
}

func TestQualityValidate(t *testing.T) {
	l := sensorLimits{Width: 1920, Height: 1080, MinFPS: 5, MaxFPS: 30}
	if err := (quality{1280, 720, 10, 1024, "CBR"}).validate(l); err != nil {
		t.Fatalf("the current setting rejected: %v", err)
	}
	bad := []quality{
		{1000, 700, 10, 1024, "CBR"},  // not a listed size
		{1280, 720, 4, 1024, "CBR"},   // below the sensor's minimum
		{1280, 720, 31, 1024, "CBR"},  // above its maximum
		{1280, 720, 10, 100, "CBR"},   // bitrate too low
		{1280, 720, 10, 9000, "CBR"},  // too high
		{1280, 720, 10, 1024, "ABR"},  // unknown mode
		{1920, 1080, 10, 1024, "VBR"}, // fine size, but a small sensor refuses it below
	}
	small := sensorLimits{Width: 1280, Height: 720, MinFPS: 5, MaxFPS: 30}
	for i, q := range bad {
		lim := l
		if i == len(bad)-1 {
			lim = small
		}
		if err := q.validate(lim); err == nil {
			t.Errorf("%+v accepted", q)
		}
	}
}

func TestParseStat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stat")
	// a command name with spaces and parentheses, as /proc allows
	line := "1234 (ffmpeg (relay) x) S 1317 1234 1234 0 -1 4194560 100 0 0 0 5 3 0 0 20 0 1 0 216802 2703360 657 4294967295 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0\n"
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	ppid, start, ok := parseStat(path)
	if !ok || ppid != 1317 || start != 216802 {
		t.Fatalf("parseStat = %d, %d, %v", ppid, start, ok)
	}
	if err := os.WriteFile(path, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := parseStat(path); ok {
		t.Fatal("garbage accepted")
	}
	if _, _, ok := parseStat(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing file accepted")
	}
}

func TestListRecordingsNewestFirstAndTruncated(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// two days, one older year, a stray non-mp4 and a file too deep
	for i := 0; i < recordingsMax+5; i++ {
		mk(filepath.Join("2026", "11", "09", strings.ReplaceAll(strings.Repeat("0", 0)+time2(i), ":", "-")+".mp4"))
	}
	mk("2026/11/10/00-00-00.mp4")
	mk("2025/12/31/23-59-00.mp4")
	mk("2026/11/10/notes.txt")
	mk("2026/11/10/deep/er/00-00-01.mp4")
	files, truncated, err := listRecordings(root)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(files) != recordingsMax {
		t.Fatalf("%d files, truncated=%v", len(files), truncated)
	}
	if files[0].Path != "2026/11/10/00-00-00.mp4" {
		t.Fatalf("newest first, got %s", files[0].Path)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Path, "2025/") || strings.Contains(f.Path, "deep") || strings.HasSuffix(f.Path, ".txt") {
			t.Fatalf("unexpected entry %s", f.Path)
		}
	}
	// a small tree is complete and not truncated; a missing root is empty, not an error
	files, truncated, err = listRecordings(filepath.Join(root, "2025"))
	if err != nil || truncated || len(files) != 1 {
		t.Fatalf("small tree: %d %v %v", len(files), truncated, err)
	}
	files, truncated, err = listRecordings(filepath.Join(root, "nothing"))
	if err != nil || truncated || len(files) != 0 {
		t.Fatalf("missing root: %v %v %v", files, truncated, err)
	}
}

// time2 - "HH-MM-SS" for the i-th minute of a day
func time2(i int) string {
	return fmtTime(i/60, i%60)
}

func fmtTime(h, m int) string {
	return strings.Join([]string{pad2(h), pad2(m), "00"}, ":")
}

func pad2(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func TestWifiSaveNeedsOnePSKNetwork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wpa.conf")
	if err := os.WriteFile(path, []byte("ctrl_interface=/run/wpa_supplicant\nupdate_config=1\n\nnetwork={\n\tssid=\"Home\"\n\tpsk=\"home-pass\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// a start-up script without the access point mark, whatever this machine has
	init := filepath.Join(t.TempDir(), "S38wpa_supplicant")
	if err := os.WriteFile(init, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old, oldInit, oldLock := wpaConf, wifiInit, wifiAPLock
	wpaConf, wifiInit, wifiAPLock = path, init, filepath.Join(t.TempDir(), "wifi-ap.flock")
	t.Cleanup(func() { wpaConf, wifiInit, wifiAPLock = old, oldInit, oldLock })
	s := &server{sd: t.TempDir(), relay: newRelay(t.TempDir())}
	if _, err := s.wifiSave([]wifiNet{{SSID: "Cafe", Open: true}}); err == nil || !strings.Contains(err.Error(), "WPA2 password") {
		t.Fatalf("open-only list accepted: %v", err)
	}
	if _, err := s.wifiSave([]wifiNet{{SSID: "Home"}, {SSID: "Bad\nName", PSK: "12345678"}}); err == nil {
		t.Fatal("line break in a name accepted")
	}
	if _, err := s.wifiSave([]wifiNet{{SSID: "New", PSK: "short"}}); err == nil {
		t.Fatal("7-character password accepted")
	}
	if _, err := s.wifiSave(nil); err == nil || !strings.Contains(err.Error(), "at least one network must stay") {
		t.Fatalf("empty list accepted on a firmware without the access point start-up: %v", err)
	}
	// the file was not touched by the refused saves
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `psk="home-pass"`) || strings.Contains(string(b), "Cafe") {
		t.Fatalf("file changed by a refused save:\n%s", b)
	}
}

// an empty list is saved on a firmware whose Wi-Fi start-up turns "no saved
// network" into the access point; nothing in the file may look like a network
func TestWifiSaveEmptyList(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wpa.conf")
	if err := os.WriteFile(path, []byte("# ssid= and psk= of home\nctrl_interface=/run/wpa_supplicant\nupdate_config=1\n\nnetwork={\n\tssid=\"Home\"\n\tpsk=\"home-pass\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	init := filepath.Join(dir, "S38wpa_supplicant")
	if err := os.WriteFile(init, []byte("#!/bin/sh\n# "+noWifiAPMark+": ...\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldConf, oldInit, oldLock := wpaConf, wifiInit, wifiAPLock
	wpaConf, wifiInit, wifiAPLock = path, init, filepath.Join(dir, "wifi-ap.flock")
	t.Cleanup(func() { wpaConf, wifiInit, wifiAPLock = oldConf, oldInit, oldLock })
	s := &server{sd: t.TempDir(), relay: newRelay(t.TempDir())}
	applied, err := s.wifiSave(nil)
	if err != nil || applied {
		t.Fatalf("empty list: applied=%v err=%v", applied, err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "ssid=") || strings.Contains(string(b), "psk=") || !strings.Contains(string(b), "ctrl_interface=/run/wpa_supplicant") {
		t.Fatalf("file after an empty save:\n%s", b)
	}
	// open-only is still refused: it would never be joined at boot
	if _, err := s.wifiSave([]wifiNet{{SSID: "Cafe", Open: true}}); err == nil {
		t.Fatal("open-only list accepted")
	}
}

// no save while wifi-ap switches (it holds the flock): its swap of the config
// file would undo it. And a save holds the same lock, so a switch cannot
// start in the middle of one.
func TestWifiSaveRefusedWhileSwitching(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wpa.conf")
	conf := "ctrl_interface=/run/wpa_supplicant\n\nnetwork={\n\tssid=\"Home\"\n\tpsk=\"home-pass\"\n}\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "wifi-ap.lock")
	oldConf, oldLock := wpaConf, wifiAPLock
	wpaConf, wifiAPLock = path, lock
	t.Cleanup(func() { wpaConf, wifiAPLock = oldConf, oldLock })
	s := &server{sd: t.TempDir(), relay: newRelay(t.TempDir())}
	nets := []wifiNet{{SSID: "Home"}, {SSID: "Track", PSK: "track-pass"}}

	// "wifi-ap": another open of the file holding the lock
	held, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	tryLock := func() bool { return syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil }
	if !tryLock() {
		t.Fatal("could not take the lock")
	}
	if _, err := s.wifiSave(nets); err == nil || !strings.Contains(err.Error(), "switching") {
		t.Fatalf("saved during a switch: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != conf {
		t.Fatalf("file changed by the refused save:\n%s", b)
	}
	_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)

	// a save in progress keeps a switch out, and lets it in when done
	unlock, err := lockWifi()
	if err != nil {
		t.Fatalf("lock not free after the switch: %v", err)
	}
	if tryLock() {
		t.Fatal("a switch could start during a save")
	}
	unlock()
	if !tryLock() {
		t.Fatal("lock still held after the save")
	}
	_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
	// released: the save goes through to the file (here there is no
	// wpa_supplicant to reload, which is a different error)
	if _, err := s.wifiSave(nets); err != nil && strings.Contains(err.Error(), "switching") {
		t.Fatalf("refused without a switch: %v", err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "Track") {
		t.Fatalf("file not written:\n%s", b)
	}

	// a lock that cannot be taken at all (here: a directory in its place)
	// refuses the save too, instead of saving unprotected
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	wifiAPLock = filepath.Join(dir, "lockdir")
	if err := os.Mkdir(wifiAPLock, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.wifiSave(nets); err == nil || !strings.Contains(err.Error(), "lock cannot be taken") {
		t.Fatalf("saved without the lock: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != conf {
		t.Fatalf("file changed by the refused save:\n%s", b)
	}
}

// the log of a recording sits next to its first clip, under its name
func TestLogOf(t *testing.T) {
	for in, want := range map[string]string{
		"/mnt/sd/recordings/2026/12/31/16-14-12.mp4": "/mnt/sd/recordings/2026/12/31/16-14-12.csv",
		"2026/12/31/16-14-12.MP4":                    "2026/12/31/16-14-12.csv",
		"a.b/16-14-12.mp4":                           "a.b/16-14-12.csv",
	} {
		if got := logOf(in); got != want {
			t.Errorf("logOf(%q) = %q, want %q", in, got, want)
		}
	}
}
