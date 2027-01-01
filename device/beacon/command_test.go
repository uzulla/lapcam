package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePrudynt - answers like prudynt: a null asks for the current value, a
// value sets it (and is echoed back)
type fakePrudynt struct {
	image map[string]bool
	sent  []string
	down  bool
}

func (f *fakePrudynt) call(_ context.Context, body string) (string, error) {
	if f.down {
		return "", errors.New("prudyntctl: exit status 1 (is prudynt running?)")
	}
	f.sent = append(f.sent, body)
	var req struct {
		Image map[string]any `json:"image"`
	}
	if json.Unmarshal([]byte(body), &req) != nil || req.Image == nil {
		return "{}", nil
	}
	out := map[string]any{}
	for k, v := range req.Image {
		if b, ok := v.(bool); ok {
			f.image[k] = b
		}
		out[k] = f.image[k]
	}
	b, _ := json.Marshal(map[string]any{"image": out})
	return string(b), nil
}

func newTestCommander() (*commander, *fakePrudynt) {
	f := &fakePrudynt{image: map[string]bool{"vflip": true, "hflip": true}}
	return &commander{
		host:    "ing-wyze-cam3-9793",
		status:  func(net.IP) Message { return Message{Type: msgType, Host: "ing-wyze-cam3-9793", IP: "192.168.11.29"} },
		prudynt: f.call,
	}, f
}

var pc = &net.UDPAddr{IP: net.IPv4(192, 168, 11, 5), Port: 50000}

func answer(t *testing.T, c *commander, pkt string) (Result, bool) {
	t.Helper()
	b := c.handle([]byte(pkt), pc)
	if b == nil {
		return Result{}, false
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("answer is not JSON: %s", b)
	}
	return r, true
}

func TestImageCommand(t *testing.T) {
	c, f := newTestCommander()
	r, _ := answer(t, c, `{"type":"lapcam-command","v":1,"id":"a","cmd":"image","args":{"vflip":"toggle"}}`)
	if !r.OK || r.ID != "a" || r.Host != "ing-wyze-cam3-9793" || r.Cmd != "image" {
		t.Fatalf("toggle: %+v", r)
	}
	if f.image["vflip"] != false || f.image["hflip"] != true {
		t.Errorf("after toggle: %v", f.image)
	}
	if got := f.sent; len(got) != 2 || got[0] != `{"image":{"vflip":null}}` || got[1] != `{"image":{"vflip":false}}` {
		t.Errorf("sent %q", got)
	}

	r, _ = answer(t, c, `{"type":"lapcam-command","v":1,"id":"b","cmd":"image","args":{"vflip":true,"hflip":false}}`)
	if !r.OK || f.image["vflip"] != true || f.image["hflip"] != false {
		t.Errorf("set: %+v, %v", r, f.image)
	}
}

// The flips go into prudynt-osd.json's "image" too, and nothing else in the
// file changes.
func TestImageCommandSaves(t *testing.T) {
	c, _ := newTestCommander()
	path := filepath.Join(t.TempDir(), "prudynt-osd.json")
	c.osdConfig = path
	read := func() map[string]any {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("not JSON: %s", b)
		}
		return m
	}
	result := func(r Result) map[string]any {
		t.Helper()
		m, _ := r.Result.(map[string]any)
		if !r.OK || m == nil {
			t.Fatalf("%+v", r)
		}
		return m
	}

	// No file: applied, not saved, and no file is made
	r, _ := answer(t, c, `{"type":"lapcam-command","v":1,"id":"a","cmd":"image","args":{"vflip":"toggle"}}`)
	if m := result(r); m["saved"] != false || m["save_error"] == nil {
		t.Errorf("no file: %v", m)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a settings file was made")
	}

	os.WriteFile(path, []byte(`{"osd":{"enabled":true,"text":"a \"b\""},"image":{"vflip":true,"brightness":120}}`), 0o644)
	r, _ = answer(t, c, `{"type":"lapcam-command","v":1,"id":"b","cmd":"image","args":{"vflip":"toggle","hflip":true}}`)
	if m := result(r); m["saved"] != true || m["save_error"] != nil {
		t.Errorf("saved: %v", m)
	}
	m := read()
	img, _ := m["image"].(map[string]any)
	// vflip was false after the first toggle, so this one makes it true
	if img["vflip"] != true || img["hflip"] != true || img["brightness"] != float64(120) {
		t.Errorf("image: %v", img)
	}
	if osd, _ := m["osd"].(map[string]any); osd["enabled"] != true || osd["text"] != `a "b"` {
		t.Errorf("osd: %v", m["osd"])
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Errorf("temporary files left behind: %v", left)
	}

	// A file without "image" gets one
	os.WriteFile(path, []byte(`{"osd":{"enabled":true}}`), 0o644)
	r, _ = answer(t, c, `{"type":"lapcam-command","v":1,"id":"c","cmd":"image","args":{"hflip":false}}`)
	result(r)
	if img, _ := read()["image"].(map[string]any); len(img) != 1 || img["hflip"] != false {
		t.Errorf("image: %v", img)
	}

	// The same value again: the file is not rewritten, and osd-config's note
	// is brought up to /etc/prudynt.json as it is now (so that a save made
	// there before this command does not keep the section from being sent
	// after the next restart, while one made after it still does)
	note := filepath.Join(filepath.Dir(path), ".osd-config-image")
	etc := filepath.Join(t.TempDir(), "prudynt.json")
	os.WriteFile(etc, []byte("{}\n"), 0o644)
	os.Chtimes(etc, time.Unix(1700000000, 0), time.Unix(1700000000, 0))
	c.etcConfig = etc
	os.WriteFile(note, []byte("file=/sd/prudynt-osd.json|abc\netc=old-1\nhost=02:00\nfw=ciao\n"), 0o644)
	before, _ := os.Stat(path)
	os.Chtimes(path, before.ModTime().Add(-time.Hour), before.ModTime().Add(-time.Hour))
	before, _ = os.Stat(path)
	r, _ = answer(t, c, `{"type":"lapcam-command","v":1,"id":"d","cmd":"image","args":{"hflip":false}}`)
	if m := result(r); m["saved"] != true {
		t.Errorf("same value: %v", m)
	}
	if after, _ := os.Stat(path); !after.ModTime().Equal(before.ModTime()) {
		t.Error("the file was rewritten for the same value")
	}
	// md5 of "{}\n" and the mtime, as osd-config's etc_sum writes it
	if b, _ := os.ReadFile(note); string(b) != "file=/sd/prudynt-osd.json|abc\netc=8a80554c91d9fca8acb82f023de02f11-1700000000\nhost=02:00\nfw=ciao\n" {
		t.Errorf("note: %q", b)
	}
	// No note: none is made
	os.Remove(note)
	answer(t, c, `{"type":"lapcam-command","v":1,"id":"d2","cmd":"image","args":{"hflip":false}}`)
	if _, err := os.Stat(note); err == nil {
		t.Error("a note was made")
	}

	// A file that is not JSON is left alone; the flip still happens
	os.WriteFile(path, []byte(`{"osd":`), 0o644)
	r, _ = answer(t, c, `{"type":"lapcam-command","v":1,"id":"e","cmd":"image","args":{"hflip":true}}`)
	if m := result(r); m["saved"] != false || m["save_error"] == nil {
		t.Errorf("broken file: %v", m)
	}
	if b, _ := os.ReadFile(path); string(b) != `{"osd":` {
		t.Errorf("broken file changed: %s", b)
	}

	// prudynt refusing: nothing is written
	os.WriteFile(path, []byte(`{"image":{"vflip":false}}`), 0o644)
	c2, f2 := newTestCommander()
	c2.osdConfig = path
	f2.down = true
	r, _ = answer(t, c2, `{"type":"lapcam-command","v":1,"id":"f","cmd":"image","args":{"vflip":true}}`)
	if r.OK {
		t.Errorf("prudynt down: %+v", r)
	}
	if b, _ := os.ReadFile(path); string(b) != `{"image":{"vflip":false}}` {
		t.Errorf("written though prudynt was down: %s", b)
	}
}

func TestResentCommandRunsOnce(t *testing.T) {
	c, f := newTestCommander()
	cmd := `{"type":"lapcam-command","v":1,"id":"same","cmd":"image","args":{"vflip":"toggle"}}`
	first := c.handle([]byte(cmd), pc)
	again := c.handle([]byte(cmd), pc)
	if string(first) != string(again) {
		t.Errorf("different answers:\n%s\n%s", first, again)
	}
	if f.image["vflip"] != false || len(f.sent) != 2 {
		t.Errorf("toggled twice? %v, sent %q", f.image, f.sent)
	}
	// the same id from another sender is another command
	other := &net.UDPAddr{IP: net.IPv4(192, 168, 11, 6), Port: 50000}
	c.handle([]byte(cmd), other)
	if f.image["vflip"] != true {
		t.Errorf("other sender's command not run: %v", f.image)
	}
}

func TestCommandErrors(t *testing.T) {
	cases := map[string]string{
		`{"type":"lapcam-command","v":1,"cmd":"reboot"}`:                                    "unknown command",
		`{"type":"lapcam-command","v":2,"cmd":"ping"}`:                                      "unsupported version",
		`{"type":"lapcam-command","v":1,"cmd":"image"}`:                                     "args must be",
		`{"type":"lapcam-command","v":1,"cmd":"image","args":{"brightness":10}}`:            "cannot be changed",
		`{"type":"lapcam-command","v":1,"cmd":"image","args":{"vflip":"yes"}}`:              "toggle",
		`{"type":"lapcam-command","v":1,"cmd":"image","args":{"vflip":1}}`:                  "toggle",
		`{"type":"lapcam-command","v":1,"cmd":"image","args":{"vflip":true,"rm -rf":true}}`: "cannot be changed",
	}
	for pkt, want := range cases {
		c, f := newTestCommander()
		r, ok := answer(t, c, pkt)
		if !ok || r.OK || !strings.Contains(r.Error, want) {
			t.Errorf("%s: %+v, want an error with %q", pkt, r, want)
		}
		if len(f.sent) != 0 {
			t.Errorf("%s: sent %q to prudynt", pkt, f.sent)
		}
	}

	c, f := newTestCommander()
	f.down = true
	r, _ := answer(t, c, `{"type":"lapcam-command","v":1,"cmd":"image","args":{"vflip":true}}`)
	if r.OK || !strings.Contains(r.Error, "prudynt") {
		t.Errorf("prudynt down: %+v", r)
	}
}

func TestNotForUs(t *testing.T) {
	c, _ := newTestCommander()
	for _, pkt := range []string{
		``, `hello`, `{"type":"lapcam-beacon","v":1}`,
		`{"type":"lapcam-command","v":1,"host":"other-cam","cmd":"ping"}`,
	} {
		if _, ok := answer(t, c, pkt); ok {
			t.Errorf("%q answered", pkt)
		}
	}
	// the name is matched without case
	r, ok := answer(t, c, `{"type":"lapcam-command","v":1,"host":"ING-WYZE-CAM3-9793","cmd":"ping"}`)
	if !ok || !r.OK {
		t.Errorf("ping with host: %+v", r)
	}
	if m, _ := r.Result.(map[string]any); m["ip"] != "192.168.11.29" {
		t.Errorf("ping result: %v", r.Result)
	}
}

func TestFailedCommandRunsAgain(t *testing.T) {
	c, f := newTestCommander()
	cmd := `{"type":"lapcam-command","v":1,"id":"retry","cmd":"image","args":{"vflip":"toggle"}}`
	f.down = true
	if r, _ := answer(t, c, cmd); r.OK {
		t.Fatalf("prudynt down, but ok: %+v", r)
	}
	// prudynt is back: the resend runs (the failure changed nothing)
	f.down = false
	if r, _ := answer(t, c, cmd); !r.OK || f.image["vflip"] != false {
		t.Fatalf("after recovery: %+v, %v", r, f.image)
	}
	// and once it succeeded, a further resend is answered without running it
	if r, _ := answer(t, c, cmd); !r.OK || f.image["vflip"] != false {
		t.Errorf("resend after success: %+v, %v", r, f.image)
	}
}

func TestLimiter(t *testing.T) {
	l := &limiter{perSecond: 3}
	t0 := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		if !l.allow(t0.Add(time.Duration(i) * 100 * time.Millisecond)) {
			t.Fatalf("packet %d dropped", i)
		}
	}
	if l.allow(t0.Add(500 * time.Millisecond)) {
		t.Error("4th packet in the same second allowed")
	}
	if !l.allow(t0.Add(time.Second)) {
		t.Error("next second still dropping")
	}
}
