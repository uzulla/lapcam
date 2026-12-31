package main

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWPAParseRender(t *testing.T) {
	src := "ctrl_interface=/run/wpa_supplicant\nupdate_config=1\ndik=ABC\n\nnetwork={\n\tssid=\"Home\"\n\tscan_ssid=1\n\tpsk=\"home-pass\"\n\tpriority=10\n}\nnetwork={\n\tssid=\"Pocket\"\n\tpsk=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n\tbssid=00:11:22:33:44:55\n}\nnetwork={\n\tssid=\"Cafe\"\n\tkey_mgmt=NONE\n}\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "wpa.conf")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := parseWPA(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.nets) != 3 || w.nets[0].SSID != "Home" || w.nets[0].Priority != 10 || !w.nets[0].HasPSK ||
		w.nets[1].extra[0] != "bssid=00:11:22:33:44:55" || !w.nets[2].Open || w.nets[2].HasPSK {
		t.Fatalf("parsed %+v", w.nets)
	}
	if len(w.header) != 3 || w.header[2] != "dik=ABC" {
		t.Fatalf("header %q", w.header)
	}
	psks := readPSKs(path)
	if psks["Home"] != `"home-pass"` || !strings.HasPrefix(psks["Pocket"], "0123") {
		t.Fatalf("psks %v", psks)
	}
	// reorder, drop one, keep passwords
	w.nets = []wifiNet{{SSID: "Pocket", Priority: 5}, {SSID: "Home"}}
	out, err := w.render(psks)
	if err != nil {
		t.Fatal(err)
	}
	want := "ctrl_interface=/run/wpa_supplicant\nupdate_config=1\ndik=ABC\n\nnetwork={\n\tssid=\"Pocket\"\n\tscan_ssid=1\n\tpsk=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n\tpriority=5\n}\n\nnetwork={\n\tssid=\"Home\"\n\tscan_ssid=1\n\tpsk=\"home-pass\"\n}\n"
	if out != want {
		t.Fatalf("rendered:\n%s\nwant:\n%s", out, want)
	}
	// a network without a stored password cannot be written
	w.nets = []wifiNet{{SSID: "New"}}
	if _, err := w.render(psks); err == nil {
		t.Fatal("rendered a network without a password")
	}
	if quotable(`a"b`) || quotable(`a\b`) || quotable("日本") || !quotable("Home-2G") {
		t.Fatal("quotable: wrong verdicts")
	}
}

func TestWPAHexSSID(t *testing.T) {
	src := "ctrl_interface=/run/wpa_supplicant\n\nnetwork={\n\tssid=486f6d65\n\tpsk=\"p\"\n}\nnetwork={\n\tssid=ff00ff\n\tpsk=\"q\"\n}\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "wpa.conf")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := parseWPA(path)
	if err != nil {
		t.Fatal(err)
	}
	if w.nets[0].SSID != "Home" || !w.nets[0].hexSSID || w.nets[0].rawSSID {
		t.Fatalf("hex ssid parsed as %+v", w.nets[0])
	}
	if w.nets[1].SSID != "ff00ff" || !w.nets[1].rawSSID {
		t.Fatalf("non-utf8 hex ssid parsed as %+v", w.nets[1])
	}
	psks := readPSKs(path)
	if psks["Home"] != `"p"` || psks["ff00ff"] != `"q"` {
		t.Fatalf("psks keyed wrongly: %v", psks)
	}
	out, err := w.render(psks)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\tssid=486f6d65\n") || !strings.Contains(out, "\tssid=ff00ff\n") {
		t.Fatalf("hex ssids not written back as hex:\n%s", out)
	}
}

func TestWPAKeepsOtherKeyMgmt(t *testing.T) {
	src := "ctrl_interface=/run/wpa_supplicant\n\nnetwork={\n\tssid=\"Sae\"\n\tkey_mgmt=SAE\n\tsae_password=\"secret\"\n\tscan_ssid=0\n}\n"
	path := filepath.Join(t.TempDir(), "wpa.conf")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := parseWPA(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := w.render(readPSKs(path))
	if err != nil {
		t.Fatalf("a SAE network without psk must still render: %v", err)
	}
	for _, want := range []string{"\tkey_mgmt=SAE\n", "\tsae_password=\"secret\"\n", "\tscan_ssid=0\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "scan_ssid=") != 1 {
		t.Fatalf("scan_ssid written twice:\n%s", out)
	}
	// a name that cannot be quoted goes out as hex
	w.nets = []wifiNet{{SSID: `say "hi"`, Open: true}}
	out, _ = w.render(nil)
	if !strings.Contains(out, "\tssid="+hex.EncodeToString([]byte(`say "hi"`))+"\n") {
		t.Fatalf("quote in ssid not written as hex:\n%s", out)
	}
	if got := unescapeWPA(`\xe3\x81\x82b\\c\"`); got != "あb\\c\"" {
		t.Fatalf("unescape: %q", got)
	}
}

func TestParseScanResults(t *testing.T) {
	out := "bssid / frequency / signal level / flags / ssid\n" +
		"84:e8:cb:03:eb:e8\t2412\t-33\t[WPA2-PSK-CCMP][ESS]\tBuffalo-2G\n" +
		"84:e8:cb:03:eb:e9\t2437\t-60\t[WPA2-PSK-CCMP][ESS]\tBuffalo-2G\n" + // weaker twin: dropped
		"30:f7:72:d1:e3:fc\t2437\t-79\t[ESS]\tOpenCafe\n" +
		"aa:bb:cc:dd:ee:ff\t2462\t-50\t[RSN-SAE-CCMP][ESS]\tWPA3only\n" +
		"11:22:33:44:55:66\t2412\t-45\t[WPA2-PSK-CCMP][ESS]\t\\xe3\\x81\\x82\\xe3\\x81\\x84\n" + // あい
		"00:00:00:00:00:00\t2412\t-40\t[ESS]\t\n" + // hidden: no name
		"short line\n"
	got := parseScanResults(out)
	if len(got) != 4 {
		t.Fatalf("%d networks: %+v", len(got), got)
	}
	if got[0].SSID != "Buffalo-2G" || got[0].Signal != -33 || !got[0].Secure {
		t.Errorf("best first: %+v", got[0])
	}
	byName := map[string]scanNet{}
	for _, n := range got {
		byName[n.SSID] = n
	}
	if byName["OpenCafe"].Secure {
		t.Error("an [ESS]-only network is open")
	}
	if !byName["WPA3only"].Secure {
		t.Error("a SAE network needs a password")
	}
	if n, ok := byName["あい"]; !ok || n.Freq != 2412 {
		t.Errorf("escaped Japanese SSID not decoded: %+v", got)
	}
	if list := parseScanResults(""); list == nil || len(list) != 0 {
		t.Errorf("empty output must give an empty list, got %v", list)
	}
}

func TestDecodeSSID(t *testing.T) {
	cases := []struct {
		in, name     string
		isHex, isRaw bool
	}{
		{`"Home"`, "Home", false, false},
		{`"say \"hi\""`, `say \"hi\"`, false, false}, // verbatim: no escape processing
		{"486f6d65", "Home", true, false},
		{"e38182", "あ", true, false},
		{"ff00ff", "ff00ff", true, true}, // not UTF-8: kept as the hex itself
		{"abc", "abc", true, true},       // odd length: not hex, kept raw
	}
	for _, c := range cases {
		name, isHex, isRaw := decodeSSID(c.in)
		if name != c.name || isHex != c.isHex || isRaw != c.isRaw {
			t.Errorf("decodeSSID(%q) = %q %v %v; want %q %v %v", c.in, name, isHex, isRaw, c.name, c.isHex, c.isRaw)
		}
	}
}

func TestParseListNetworks(t *testing.T) {
	out := "network id / ssid / bssid / flags\n" +
		"0\tHome\tany\t[CURRENT]\n" +
		"1\tPit Wi-Fi\tany\t\n" +
		"2\t\\xe3\\x81\\x82\\xe3\\x81\\x84\tany\t[DISABLED]\n"
	for ssid, want := range map[string]string{"Home": "0", "Pit Wi-Fi": "1", "あい": "2"} {
		if id, ok := parseListNetworks(out, ssid); !ok || id != want {
			t.Errorf("%s: id %q ok %v, want %s", ssid, id, ok, want)
		}
	}
	if _, ok := parseListNetworks(out, "network id / ssid / bssid / flags"); ok {
		t.Error("the header is not a network")
	}
	if _, ok := parseListNetworks(out, "Other"); ok {
		t.Error("an unknown name was found")
	}
}

// fakeWPA - a wpa_supplicant that knows two networks; joined is what a
// select_network leads to ("" = it never connects)
type fakeWPA struct {
	mu     sync.Mutex
	ssid   string // connected to
	joined map[string]string
	calls  []string
}

func (f *fakeWPA) cli(args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	switch args[0] {
	case "list_networks":
		return "network id / ssid / bssid / flags\n0\tHome\tany\t[CURRENT]\n1\tPit\tany\t\n", nil
	case "status":
		if f.ssid == "" {
			return "wpa_state=SCANNING\n", nil
		}
		return "ssid=" + f.ssid + "\nwpa_state=COMPLETED\n", nil
	case "select_network":
		f.ssid = f.joined[args[1]]
		return "OK\n", nil
	}
	return "OK\n", nil
}

func (f *fakeWPA) called(what string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == what {
			return true
		}
	}
	return false
}

func connectFixture(t *testing.T, f *fakeWPA) *server {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wpa.conf")
	conf := "ctrl_interface=/run/wpa_supplicant\n\nnetwork={\n\tssid=\"Home\"\n\tpsk=\"home-pass\"\n\tpriority=1\n}\n\nnetwork={\n\tssid=\"Pit\"\n\tpsk=\"pit-pass1\"\n}\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	oldConf, oldLock, oldCli, oldWait, oldDelay, oldRenew := wpaConf, wifiAPLock, wpaCli, connectWait, connectDelay, dhcpRenew
	wpaConf, wifiAPLock, wpaCli = path, filepath.Join(t.TempDir(), "wifi-ap.flock"), f.cli
	connectWait, connectDelay = 300*time.Millisecond, time.Millisecond
	dhcpRenew = func() { _, _ = f.cli("(dhcp renew)") }
	t.Cleanup(func() {
		wpaConf, wifiAPLock, wpaCli, connectWait, connectDelay, dhcpRenew = oldConf, oldLock, oldCli, oldWait, oldDelay, oldRenew
	})
	return &server{sd: t.TempDir(), relay: newRelay(t.TempDir())}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func TestWifiConnectJoinsTheChosenNetwork(t *testing.T) {
	f := &fakeWPA{ssid: "Home", joined: map[string]string{"1": "Pit"}}
	s := connectFixture(t, f)
	before, _ := os.ReadFile(wpaConf)
	if already, err := s.wifiConnect("Home"); err != nil || !already {
		t.Fatalf("the network it is on: already=%v err=%v", already, err)
	}
	if _, err := s.wifiConnect("Nowhere"); err == nil || !strings.Contains(err.Error(), "not a saved network") {
		t.Fatalf("an unsaved name: %v", err)
	}
	if f.called("select_network 0") || f.called("select_network 1") {
		t.Fatal("nothing must be selected yet")
	}
	already, err := s.wifiConnect("Pit")
	if err != nil || already {
		t.Fatalf("Pit: already=%v err=%v", already, err)
	}
	// once it is connected the other networks are on again
	waitFor(t, "enable_network all", func() bool { return f.called("select_network 1") && f.called("enable_network all") })
	// and the address is asked for again: the old one is the other network's
	waitFor(t, "the DHCP renewal", func() bool { return f.called("(dhcp renew)") })
	if f.called("reassociate") || s.getWifiNote() != "" {
		t.Errorf("a switch that worked must not fall back: note %q", s.getWifiNote())
	}
	if after, _ := os.ReadFile(wpaConf); string(after) != string(before) {
		t.Error("the saved list must not change")
	}
}

func TestWifiConnectFallsBack(t *testing.T) {
	f := &fakeWPA{ssid: "Home", joined: map[string]string{}} // Pit is out of range
	s := connectFixture(t, f)
	if _, err := s.wifiConnect("Pit"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the fall back", func() bool { return f.called("reassociate") })
	if !f.called("enable_network all") {
		t.Error("every network must be on again")
	}
	waitFor(t, "the DHCP renewal", func() bool { return f.called("(dhcp renew)") })
	if note := s.getWifiNote(); !strings.Contains(note, "Could not connect to Pit") {
		t.Errorf("note %q", note)
	}
}
