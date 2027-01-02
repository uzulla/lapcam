package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- clips laid out like prudynt's recorder writes them ---

func box(typ string, payload ...[]byte) []byte {
	b := make([]byte, 8)
	copy(b[4:], typ)
	for _, p := range payload {
		b = append(b, p...)
	}
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

func u32(v ...uint32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], x)
	}
	return b
}

// testHead - ftyp + moov: track 1 video at 90 kHz, track 2 audio at 16 kHz.
// tag stands for the codec settings (a different one = another moov).
func testHead(tag byte) []byte {
	trak := func(id, scale uint32, kind string) []byte {
		return box("trak",
			box("tkhd", u32(0, 0, 0, id), make([]byte, 64)),
			box("mdia",
				box("mdhd", u32(0, 0, 0, scale, 0, 0)),
				box("hdlr", u32(0, 0), []byte(kind), make([]byte, 13)),
				box("minf", []byte{tag})))
	}
	return append(box("ftyp", []byte("isom")), box("moov", box("mvhd", make([]byte, 100)), trak(1, 90000, "vide"), trak(2, 16000, "soun"), box("mvex"))...)
}

type testSample struct {
	track, time, dur uint32
	data             string
}

func testMoof(seq uint32, s testSample) []byte {
	return box("moof",
		box("mfhd", u32(0, seq)),
		box("traf",
			box("tfhd", u32(0x020000, s.track)),
			box("tfdt", u32(0, s.time)),
			box("trun", u32(0x000701, 1, 104, s.dur, uint32(len(s.data)), 0))))
}

func testClip(tag byte, samples ...testSample) []byte {
	b := testHead(tag)
	for i, s := range samples {
		b = append(b, testMoof(uint32(i+1), s)...)
		b = append(b, box("mdat", []byte(s.data))...)
	}
	return b
}

// readJoined - the fragments of a joined file, in order, after its head
func readJoined(t *testing.T, b []byte) (head []byte, seqs []uint32, out []testSample) {
	t.Helper()
	off := 0
	for off < len(b) {
		sz := int(binary.BigEndian.Uint32(b[off:]))
		if sz < 8 || off+sz > len(b) {
			t.Fatalf("a box of %d bytes at %d of %d", sz, off, len(b))
		}
		switch string(b[off+4 : off+8]) {
		case "moof":
			if head == nil {
				head = b[:off]
			}
			id, tm, dur, ok := parseMoof(b[off : off+sz])
			if !ok {
				t.Fatalf("the moof at %d is not the recorder's", off)
			}
			seqs = append(seqs, binary.BigEndian.Uint32(b[off+20:]))
			out = append(out, testSample{track: id, time: tm, dur: dur})
		case "mdat":
			out[len(out)-1].data = string(b[off+8 : off+sz])
		}
		off += sz
	}
	return head, seqs, out
}

func writeClips(t *testing.T, root string, clips map[string][]byte) {
	t.Helper()
	for rel, b := range clips {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJoinRebasesEachTrackOnTheAudioLength(t *testing.T) {
	root := t.TempDir()
	// clip 1: video begins at 179.8 s while audio begins at 0 (as prudynt
	// does); its audio is 3072 samples long, its video a little shorter
	c1 := testClip('a',
		testSample{2, 0, 1024, "a1"},
		testSample{1, 16182000, 9000, "v1-key"},
		testSample{2, 1024, 1024, "a2"},
		testSample{1, 16191000, 8000, "v2"},
		testSample{2, 2048, 1024, "a3"})
	// clip 2: other bases again
	c2 := testClip('a',
		testSample{1, 500, 9000, "V1"},
		testSample{2, 777, 1024, "A1"},
		testSample{1, 9500, 9000, "V2"})
	// a clip cut off while its header was written adds nothing
	writeClips(t, root, map[string][]byte{"2027/01/02/10-00-00.mp4": c1, "2027/01/02/10-01-00.mp4": testHead('a'), "2027/01/02/10-02-00.mp4": c2})
	p, err := planJoin(root, []string{"2027/01/02/10-00-00.mp4", "2027/01/02/10-01-00.mp4", "2027/01/02/10-02-00.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if p.ref != 2 {
		t.Fatalf("the reference track is %d, want the audio track", p.ref)
	}
	var out bytes.Buffer
	if err := p.write(&out); err != nil {
		t.Fatal(err)
	}
	if int64(out.Len()) != p.total || p.total != int64(len(c1)+len(c2)-len(testHead('a'))) {
		t.Fatalf("%d bytes written, %d promised, clips %d + %d", out.Len(), p.total, len(c1), len(c2))
	}
	head, seqs, got := readJoined(t, out.Bytes())
	if !bytes.Equal(head, testHead('a')) {
		t.Error("the head is not the first clip's ftyp + moov, once")
	}
	for i, s := range seqs {
		if s != uint32(i+1) {
			t.Fatalf("sequence numbers %v", seqs)
		}
	}
	// clip 2 begins at 3072 audio samples = 17280 video ticks
	want := []testSample{
		{2, 0, 1024, "a1"}, {1, 0, 9000, "v1-key"}, {2, 1024, 1024, "a2"}, {1, 9000, 8000, "v2"}, {2, 2048, 1024, "a3"},
		{1, 17280, 9000, "V1"}, {2, 3072, 1024, "A1"}, {1, 26280, 9000, "V2"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d samples, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sample %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// the power went while a clip was written: the download keeps the length it
// promised, every box in it is whole, and a fragment whose sample is not
// whole is not sent (it would point into the next clip)
func TestJoinKeepsItsLengthWhenAClipIsCutOff(t *testing.T) {
	whole := testClip('a', testSample{2, 0, 1024, "a1"}, testSample{1, 0, 9000, "v1"})
	pair := len(testMoof(1, testSample{})) + len(box("mdat", []byte("v1")))
	next := testClip('a', testSample{2, 0, 1024, "A1"}, testSample{1, 0, 9000, "V1"})
	for _, c := range []struct {
		what string
		cut  int      // bytes taken off the end of the first clip
		want []string // the samples of the joined file
	}{
		{"nothing", 0, []string{"a1", "v1", "A1", "V1"}},
		{"the last byte of a sample", 1, []string{"a1", "A1", "V1"}},
		{"all of a sample but its header", 2, []string{"a1", "A1", "V1"}},
		{"in the header of a sample", 5, []string{"a1", "A1", "V1"}},
		{"a sample, its fragment whole", 10, []string{"a1", "A1", "V1"}},
		{"in a fragment", 50, []string{"a1", "A1", "V1"}},
		{"all of a fragment but 3 bytes", pair - 3, []string{"a1", "A1", "V1"}},
		{"all of a fragment but its header", pair - 8, []string{"a1", "A1", "V1"}},
	} {
		root := t.TempDir()
		writeClips(t, root, map[string][]byte{"a.mp4": whole[:len(whole)-c.cut], "b.mp4": next})
		p, err := planJoin(root, []string{"a.mp4", "b.mp4"})
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		var out bytes.Buffer
		err = p.write(&out)
		p.close()
		if err != nil {
			t.Errorf("cut off %s: %v", c.what, err)
			continue
		}
		if int64(out.Len()) != p.total {
			t.Errorf("cut off %s: %d bytes written, %d promised", c.what, out.Len(), p.total)
		}
		_, _, got := readJoined(t, out.Bytes()) // fails on a box that is not whole
		var data []string
		for _, s := range got {
			// stray bytes of a cut-off header ride at the end of the
			// mdat before them (zeros here), where no sample points
			data = append(data, strings.TrimRight(s.data, "\x00"))
		}
		if strings.Join(data, " ") != strings.Join(c.want, " ") {
			t.Errorf("cut off %s: samples %v, want %v", c.what, data, c.want)
		}
		// the next clip begins where the audio that was sent ended
		if a1 := got[len(got)-2]; a1.data != "A1" || a1.time != 1024 {
			t.Errorf("cut off %s: the next clip's audio at %d", c.what, a1.time)
		}
	}
}

func TestJoinRefusesBeforeSending(t *testing.T) {
	root := t.TempDir()
	good := testClip('a', testSample{2, 0, 1024, "a"})
	other := testClip('b', testSample{2, 0, 1024, "a"}) // other codec settings
	odd := append(testHead('a'), box("moof", make([]byte, 88))...)
	writeClips(t, root, map[string][]byte{"good.mp4": good, "other.mp4": other, "odd.mp4": odd, "empty.mp4": nil})
	for _, c := range []struct {
		paths []string
		want  string
	}{
		{[]string{"good.mp4", "other.mp4"}, "other settings"},
		{[]string{"good.mp4", "odd.mp4"}, "not laid out"},
		{[]string{"good.mp4", "missing.mp4"}, "is gone"},
		{[]string{"empty.mp4"}, "no finished clip"},
		{[]string{"../good.txt"}, "not a recording"},
	} {
		p, err := planJoin(root, c.paths)
		if err == nil {
			p.close()
			t.Errorf("%v: joined", c.paths)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.paths, err)
		}
	}
	// longer than tfdt can say: the download is cut, not wrapped around
	long := testClip('a', testSample{2, 0, 4_000_000_000, "a"})
	writeClips(t, root, map[string][]byte{"l1.mp4": long, "l2.mp4": long, "l3.mp4": long})
	p, err := planJoin(root, []string{"l1.mp4", "l2.mp4", "l3.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if err := p.write(&bytes.Buffer{}); err != errJoinTooLong {
		t.Errorf("a recording too long: %v", err)
	}
}

// the clips of 2027-01-02 on the camera this was written for: it booted
// three times at 2026-11-29 15:12 and its clock was set during the recording
// twice, so the old date's folder holds the first clips of two recordings
func TestJoinSessionsFollowTheClockWhenItIsSet(t *testing.T) {
	jst := 9 * 3600
	at := func(s string) int64 {
		tm, err := time.Parse("2006-01-02 15:04:05 -0700", s+" +0900")
		if err != nil {
			t.Fatal(err)
		}
		return tm.Unix()
	}
	files := []recFile{ // newest first, as listRecordings gives them
		{Path: "2027/01/02/15-22-41.mp4", Size: 1, Recording: true, MTime: at("2027-01-02 15:23:05")},
		{Path: "2027/01/02/15-21-41.mp4", Size: 1, MTime: at("2027-01-02 15:22:41")},
		{Path: "2027/01/02/13-09-31.mp4", Size: 1, MTime: at("2027-01-02 13:10:30")},
		{Path: "2027/01/02/13-08-30.mp4", Size: 1, MTime: at("2027-01-02 13:09:30")},
		{Path: "2027/01/02/02-21-44.mp4", Size: 1, MTime: at("2027-01-02 02:22:44")},
		{Path: "2027/01/02/02-20-44.mp4", Size: 1, MTime: at("2027-01-02 02:21:44")},
		{Path: "2027/01/02/00-29-39.mp4", Size: 1, MTime: at("2027-01-02 00:30:38")},
		{Path: "2027/01/02/00-28-39.mp4", Size: 1, MTime: at("2027-01-02 00:29:38")},
		{Path: "2026/11/29/15-14-09.mp4", Size: 1, MTime: at("2027-01-02 13:08:30")},
		{Path: "2026/11/29/15-13-09.mp4", Size: 1, MTime: at("2026-11-29 15:14:08")},
		{Path: "2026/11/29/15-13-07.mp4", Size: 1, MTime: at("2026-11-29 15:13:08")},
		{Path: "2026/11/29/15-12-55.mp4", Size: 1, MTime: at("2027-01-02 02:20:44")},
	}
	root := t.TempDir()
	writeClips(t, root, map[string][]byte{"2026/11/29/15-13-07.csv": []byte("log")})
	got := joinSessions(root, files, jst)
	type want struct {
		name      string
		clips     string
		log, live bool
	}
	wants := []want{
		{"rec-2027-01-02_15-21-41.mp4", "2027/01/02/15-21-41.mp4", false, true},
		{"rec-2026-11-29_15-13-07.mp4", "2026/11/29/15-13-07.mp4 2026/11/29/15-13-09.mp4 2026/11/29/15-14-09.mp4 2027/01/02/13-08-30.mp4 2027/01/02/13-09-31.mp4", true, false},
		{"rec-2026-11-29_15-12-55.mp4", "2026/11/29/15-12-55.mp4 2027/01/02/02-20-44.mp4 2027/01/02/02-21-44.mp4", false, false},
		{"rec-2027-01-02_00-28-39.mp4", "2027/01/02/00-28-39.mp4 2027/01/02/00-29-39.mp4", false, false},
	}
	if len(got) != len(wants) {
		t.Fatalf("%d recordings, want %d: %+v", len(got), len(wants), got)
	}
	for i, w := range wants {
		g := got[i]
		if g.Name != w.name || strings.Join(g.paths, " ") != w.clips || g.Log != w.log || g.Recording != w.live || g.Clips != len(g.paths) || g.ID != g.paths[0] {
			t.Errorf("recording %d: %+v %v\nwant %+v", i, g, g.paths, w)
		}
	}
	// a clip with its own log begins a recording, also when it began the
	// moment the clip before it was closed (Stop, then Record at once): each
	// log stays with its recording
	writeClips(t, root, map[string][]byte{"2027/01/02/00-29-39.csv": []byte("log")})
	split := joinSessions(root, files, jst)
	if len(split) != len(wants)+1 || split[3].Name != "rec-2027-01-02_00-29-39.mp4" || !split[3].Log || split[3].Clips != 1 || split[4].Name != "rec-2027-01-02_00-28-39.mp4" || split[4].Log || split[4].Clips != 1 {
		t.Errorf("a log in the middle of a recording: %+v", split)
	}
	os.Remove(filepath.Join(root, "2027/01/02/00-29-39.csv"))
	// a selection is joined in the order it was recorded, not by name: the
	// clip under the old date comes right before the clips it continued into;
	// the clip being written is left out, one the list does not show is first
	sel := map[string]bool{"2027/01/02/13-09-31.mp4": true, "2026/11/29/15-14-09.mp4": true, "2027/01/02/00-28-39.mp4": true, "2027/01/02/15-22-41.mp4": true, "2025/01/01/00-00-00.mp4": true}
	if got := strings.Join(orderSelected(got, files, sel), " "); got != "2025/01/01/00-00-00.mp4 2027/01/02/00-28-39.mp4 2026/11/29/15-14-09.mp4 2027/01/02/13-09-31.mp4" {
		t.Errorf("selection in the order %s", got)
	}
	// with the wrong time zone nothing is joined (and nothing wrongly)
	if n := len(joinSessions(root, files, 0)); n != len(files) {
		t.Errorf("time zone off by 9 h: %d recordings of %d clips", n, len(files))
	}
}
