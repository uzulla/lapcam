package main

// One recording as one download. prudynt's recorder cuts a recording into
// clips (one per minute); here the clips that belong to one recording are
// found (joinSessions) and sent as a single MP4, joined while it is sent
// (joinPlan): nothing is written to the card and nothing is re-encoded.
//
// The clips are fragmented MP4: ftyp + moov (no samples, mvex), then one
// moof (96 bytes) + mdat per sample. Joined = the first clip's ftyp + moov,
// then every clip's moof/mdat pairs with two fields of each moof rewritten
// in place: the sequence number (counted on) and the decode time (tfdt).
// The sizes do not change, so the length is known before the first byte.
//
// The times: prudynt does not keep the two tracks of a clip on one base
// (video may begin at 179.8 s while audio begins at 0), so each track of each
// clip is moved to begin at 0, and each clip begins where the audio of the
// clips before it ended (the video clock runs a few seconds an hour slow
// against the audio clock, so audio is the reference). This is what
// tools/concat-recordings.sh does on a PC (docs/recording.md); its output is
// a plain MP4, this one stays fragmented like the clips.
//
// tfdt is 32 bits in these files: at 90 kHz that is 13.2 hours. A longer
// recording is cut off there (the download ends early, with a log line).

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// a clip continues the clip that was closed when it began: its start
	// (its name) is this close to that clip's modification time. The names
	// are whole seconds and FAT keeps 2 s steps.
	joinGapMin = -2
	joinGapMax = 3
	moofSize   = 96
	joinHdrMax = 1 << 20 // ftyp + moov of a clip is about 1 KB
)

type joinSession struct {
	ID        string `json:"id"`        // the first clip's path
	Name      string `json:"name"`      // file name of the download
	Clips     int    `json:"clips"`     // finished clips (the download)
	Size      int64  `json:"size"`      // their bytes (the download is a little smaller)
	End       int64  `json:"end"`       // unix seconds: when the last finished clip was closed
	Log       bool   `json:"log"`       // osd-feed's CSV of this recording exists
	Recording bool   `json:"recording"` // still running: the clip being written is not in the download
	paths     []string
}

var clipPathRe = regexp.MustCompile(`^(\d{4})/(\d{2})/(\d{2})/(\d{2})-(\d{2})-(\d{2})\.mp4$`)

// clipStart - when the clip began by the camera's clock: its folders and
// name, which prudynt writes in local time. tz = seconds east of UTC.
func clipStart(rel string, tz int) (int64, bool) {
	m := clipPathRe.FindStringSubmatch(rel)
	if m == nil {
		return 0, false
	}
	n := make([]int, 6)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return time.Date(n[0], time.Month(n[1]), n[2], n[3], n[4], n[5], 0, time.UTC).Unix() - int64(tz), true
}

// joinName - rec-2027-01-02_15-21-41 for 2027/01/02/15-21-41.mp4 (the name
// tools/concat-recordings.sh gives its output)
func joinName(rel string) string {
	base := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
	base = strings.Map(func(r rune) rune { // it goes into a header
		if r < ' ' || r == '"' || r == '\\' || r == 0x7f {
			return '_'
		}
		return r
	}, base)
	if clipPathRe.MatchString(rel) {
		return "rec-" + strings.ReplaceAll(filepath.Dir(rel), "/", "-") + "_" + base
	}
	return "rec-" + base
}

// localOffset - the camera's time zone as seconds east of UTC. Thingino
// keeps it as a POSIX string in /etc/TZ, which Go does not read (its local
// time is UTC here), so busybox's date is asked.
var localOffset = func() int {
	out, err := runCmd("date", "+%z")
	out = strings.TrimSpace(out)
	if err != nil || len(out) != 5 {
		return 0
	}
	h, err1 := strconv.Atoi(out[1:3])
	m, err2 := strconv.Atoi(out[3:5])
	if err1 != nil || err2 != nil {
		return 0
	}
	s := h*3600 + m*60
	if out[0] == '-' {
		s = -s
	}
	return s
}

// joinSessions - the listed clips as recordings, newest first. A clip
// continues the clip whose modification time (the camera's clock when it was
// closed) is the time in its own name (the clock when it began): both are
// the same clock at the same moment, so a recording stays whole when the
// clock is set while it runs. The camera has no battery-backed clock: it
// boots at an old date and jumps to the real one (NTP, GPS) a little later,
// so the first clip of a recording begun at boot sits in the old date's
// folder, next to the first clips of other recordings.
// The clip being written belongs to its recording but not to the download.
func joinSessions(root string, files []recFile, tz int) []joinSession {
	n := len(files)
	start := make([]int64, n)
	named := make([]bool, n)
	for i, f := range files {
		start[i], named[i] = clipStart(f.Path, tz)
	}
	// a clip with its own log began a recording: osd-feed starts a log with
	// the first clip of each. Nothing is joined in front of it, also when it
	// began within the gap after the clip before (Stop, then Record at once),
	// so that every log belongs to one recording and can be had with it.
	begins := make([]bool, n)
	for i, f := range files {
		fi, err := os.Stat(logOf(filepath.Join(root, f.Path)))
		begins[i] = err == nil && fi.Mode().IsRegular()
	}
	succ := make([]int, n)
	pred := make([]int, n)
	for i := range succ {
		succ[i], pred[i] = -1, -1
	}
	// oldest name first, so that of two candidates the earlier clip claims
	// its follower first (files come newest first)
	for i := n - 1; i >= 0; i-- {
		if files[i].Recording {
			continue // not closed yet: nothing follows it
		}
		best, bestD := -1, int64(0)
		for j := 0; j < n; j++ {
			if j == i || pred[j] >= 0 || !named[j] || begins[j] {
				continue
			}
			d := start[j] - files[i].MTime
			if d >= joinGapMin && d <= joinGapMax && (best < 0 || d < bestD) {
				best, bestD = j, d
			}
		}
		if best >= 0 {
			succ[i], pred[best] = best, i
		}
	}
	sessions := []joinSession{}
	used := make([]bool, n)
	add := func(head int) {
		s := joinSession{ID: files[head].Path, Name: joinName(files[head].Path) + ".mp4"}
		for k := head; k >= 0 && !used[k]; k = succ[k] {
			used[k] = true
			if files[k].Recording {
				s.Recording = true
				continue
			}
			s.paths = append(s.paths, files[k].Path)
			s.Size += files[k].Size
			s.End = files[k].MTime
		}
		s.Clips = len(s.paths)
		s.Log = begins[head]
		sessions = append(sessions, s)
	}
	for i := n - 1; i >= 0; i-- {
		if pred[i] < 0 {
			add(i)
		}
	}
	for i := n - 1; i >= 0; i-- { // what a loop left over
		if !used[i] {
			add(i)
		}
	}
	// newest first: by when each ended (the real clock, once it was set),
	// a recording still running first
	sort.SliceStable(sessions, func(a, b int) bool {
		if sessions[a].Recording != sessions[b].Recording {
			return sessions[a].Recording
		}
		return sessions[a].End > sessions[b].End
	})
	return sessions
}

// --- the joined stream ---

type joinTrack struct {
	timescale uint32
	audio     bool
}

type joinClip struct {
	f    *os.File
	name string
	skip int64 // its ftyp + moov: the bytes before the first moof
	size int64
}

type joinPlan struct {
	head   []byte // the first clip's ftyp + moov
	tracks map[uint32]joinTrack
	ref    uint32 // the track whose length places the next clip: audio
	clips  []joinClip
	total  int64
}

func (p *joinPlan) close() {
	for _, c := range p.clips {
		c.f.Close()
	}
}

// boxes - the boxes directly inside b as (type, payload)
func boxes(b []byte, each func(typ string, payload []byte)) {
	for len(b) >= 8 {
		sz := int(binary.BigEndian.Uint32(b))
		if sz < 8 || sz > len(b) {
			return
		}
		each(string(b[4:8]), b[8:sz])
		b = b[sz:]
	}
}

// moovTracks - track id -> timescale and kind, from a moov's payload
func moovTracks(moov []byte) map[uint32]joinTrack {
	out := map[uint32]joinTrack{}
	boxes(moov, func(typ string, trak []byte) {
		if typ != "trak" {
			return
		}
		var id uint32
		var t joinTrack
		// a full box: version (1) + flags (3), then two times of 4 bytes
		// each (8 each in version 1), then the field wanted here
		field := func(b []byte) uint32 {
			at := 12
			if len(b) > 0 && b[0] == 1 {
				at = 20
			}
			if len(b) < at+4 {
				return 0
			}
			return binary.BigEndian.Uint32(b[at:])
		}
		boxes(trak, func(typ string, b []byte) {
			switch typ {
			case "tkhd":
				id = field(b)
			case "mdia":
				boxes(b, func(typ string, b []byte) {
					switch typ {
					case "mdhd":
						t.timescale = field(b)
					case "hdlr":
						t.audio = len(b) >= 12 && string(b[8:12]) == "soun"
					}
				})
			}
		})
		if id != 0 && t.timescale != 0 {
			out[id] = t
		}
	})
	return out
}

// parseMoof - the fields of one of prudynt's movie fragments: exactly one
// sample of one track, in the fixed layout its muxer writes
// (mfhd, traf: tfhd with the track id only, tfdt version 0, trun with one
// sample and its duration). Anything else is not joined.
func parseMoof(b []byte) (track, time, dur uint32, ok bool) {
	be := binary.BigEndian.Uint32
	if len(b) != moofSize ||
		be(b[0:]) != moofSize || string(b[4:8]) != "moof" ||
		be(b[8:]) != 16 || string(b[12:16]) != "mfhd" ||
		be(b[24:]) != 72 || string(b[28:32]) != "traf" ||
		be(b[32:]) != 16 || string(b[36:40]) != "tfhd" ||
		be(b[48:]) != 16 || string(b[52:56]) != "tfdt" || b[56] != 0 ||
		be(b[64:]) != 32 || string(b[68:72]) != "trun" ||
		be(b[72:])&0xffffff != 0x000701 || be(b[76:]) != 1 {
		return 0, 0, 0, false
	}
	return be(b[44:]), be(b[60:]), be(b[84:]), true
}

// clipHead - a clip's bytes before its first moof, and that moof.
// ok is false for a clip without samples (cut off while its header was
// written, or empty): it adds nothing to the download.
func clipHead(f *os.File, size int64) (head, moof []byte, ok bool, err error) {
	var off int64
	hdr := make([]byte, 8)
	for off+8 <= size && off < joinHdrMax {
		if _, err := f.ReadAt(hdr, off); err != nil {
			return nil, nil, false, err
		}
		sz := int64(binary.BigEndian.Uint32(hdr))
		if string(hdr[4:8]) == "moof" {
			if off == 0 || sz != moofSize || off+sz > size {
				return nil, nil, false, nil
			}
			head = make([]byte, off)
			if _, err := f.ReadAt(head, 0); err != nil {
				return nil, nil, false, err
			}
			moof = make([]byte, moofSize)
			if _, err := f.ReadAt(moof, off); err != nil {
				return nil, nil, false, err
			}
			return head, moof, true, nil
		}
		if sz < 8 {
			return nil, nil, false, nil
		}
		off += sz
	}
	return nil, nil, false, nil
}

// planJoin - opens the clips and checks, before a byte is sent, that they
// can be joined: the same tracks and codec settings in all of them (the same
// moov) and the layout parseMoof knows. The caller closes the plan.
func planJoin(root string, paths []string) (*joinPlan, error) {
	p := &joinPlan{}
	var moov []byte
	for _, rel := range paths {
		full, err := safeRel(root, rel)
		if err != nil {
			p.close()
			return nil, err
		}
		f, err := os.Open(full)
		if err != nil {
			p.close()
			return nil, fmt.Errorf("%s is gone", rel)
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			p.close()
			return nil, err
		}
		head, moof, ok, err := clipHead(f, fi.Size())
		if err != nil {
			f.Close()
			p.close()
			return nil, fmt.Errorf("%s: %v", rel, err)
		}
		if !ok {
			f.Close() // no samples in it
			continue
		}
		var m []byte
		boxes(head, func(typ string, b []byte) {
			if typ == "moov" {
				m = b
			}
		})
		if _, _, _, ok := parseMoof(moof); !ok || m == nil {
			f.Close()
			p.close()
			return nil, fmt.Errorf("%s is not laid out like the recorder's clips", rel)
		}
		if moov == nil {
			moov = m
			p.head = head
			p.tracks = moovTracks(m)
			ids := make([]uint32, 0, len(p.tracks))
			for id := range p.tracks {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
			for _, id := range ids {
				if p.ref == 0 || (p.tracks[id].audio && !p.tracks[p.ref].audio) {
					p.ref = id
				}
			}
			if p.ref == 0 {
				f.Close()
				return nil, fmt.Errorf("%s has no tracks", rel)
			}
			p.total = int64(len(head))
		} else if !bytes.Equal(m, moov) {
			f.Close()
			p.close()
			return nil, fmt.Errorf("%s was recorded with other settings than the clips before it (they cannot be joined; download them one by one or as a zip)", rel)
		}
		p.clips = append(p.clips, joinClip{f: f, name: rel, skip: int64(len(head)), size: fi.Size()})
		p.total += fi.Size() - int64(len(head))
	}
	if len(p.clips) == 0 {
		return nil, errors.New("no finished clip with video in this recording")
	}
	return p, nil
}

// wholeSample - whether the fragment just read is followed by its sample: a
// whole mdat within the rest bytes that are left of the clip after it
func wholeSample(br *bufio.Reader, rest int64) bool {
	if rest < 8 {
		return false
	}
	// the fragment's own 88 bytes are still in front of the mdat's header
	b, err := br.Peek(moofSize - 8 + 8)
	if err != nil {
		return false
	}
	b = b[moofSize-8:]
	return string(b[4:8]) == "mdat" && int64(binary.BigEndian.Uint32(b)) >= 8 && int64(binary.BigEndian.Uint32(b)) <= rest
}

var errJoinTooLong = errors.New("the recording is longer than the 13 hours one joined file can hold")

// write - the joined file, exactly p.total bytes, or an error (the caller
// then cuts the connection: a short file must not look complete)
func (p *joinPlan) write(w io.Writer) error {
	bw := bufio.NewWriterSize(w, 64<<10)
	if _, err := bw.Write(p.head); err != nil {
		return err
	}
	be := binary.BigEndian
	refScale := uint64(p.tracks[p.ref].timescale)
	var seq uint32
	var at uint64 // where the next clip begins, in the reference track's units
	buf := make([]byte, moofSize)
	for _, c := range p.clips {
		left := c.size - c.skip
		br := bufio.NewReaderSize(io.NewSectionReader(c.f, c.skip, left), 64<<10)
		first := map[uint32]uint32{}
		span := map[uint32]uint64{} // per track: the end of its last sample
		for left > 0 {
			if left < 8 {
				return fmt.Errorf("%s: %d stray bytes at its end", c.name, left) // not reached: see the mdat below
			}
			if _, err := io.ReadFull(br, buf[:8]); err != nil {
				return fmt.Errorf("%s: %v", c.name, err)
			}
			sz := int64(be.Uint32(buf))
			typ := string(buf[4:8])
			body := sz - 8
			switch {
			case sz < 8 || sz > left || (typ == "moof" && sz == moofSize && !wholeSample(br, left-sz)):
				// cut off in the middle of a box, or of a sample (the power
				// went): the rest becomes padding, so that the length stays
				// as promised. A fragment goes with its sample: sent without
				// it, it would point into whatever comes next.
				if left > math.MaxUint32 {
					return fmt.Errorf("%s: %d bytes after its last whole sample", c.name, left)
				}
				be.PutUint32(buf, uint32(left))
				copy(buf[4:8], "free")
				sz, body = left, left-8
			case typ == "moof":
				if sz != moofSize {
					return fmt.Errorf("%s: a movie fragment of %d bytes", c.name, sz)
				}
				if _, err := io.ReadFull(br, buf[8:]); err != nil {
					return fmt.Errorf("%s: %v", c.name, err)
				}
				id, t, dur, ok := parseMoof(buf)
				tr, known := p.tracks[id]
				if !ok || !known {
					return fmt.Errorf("%s: a movie fragment the recorder does not write", c.name)
				}
				t0, seen := first[id]
				if !seen {
					first[id], t0 = t, t
				}
				var rel uint64
				if t > t0 {
					rel = uint64(t - t0)
				}
				if end := rel + uint64(dur); end > span[id] {
					span[id] = end
				}
				nt := at*uint64(tr.timescale)/refScale + rel
				if nt > math.MaxUint32 {
					return errJoinTooLong
				}
				seq++
				be.PutUint32(buf[20:], seq)
				be.PutUint32(buf[60:], uint32(nt))
				if _, err := bw.Write(buf); err != nil {
					return err
				}
				left -= sz
				continue
			case typ != "mdat":
				copy(buf[4:8], "free") // nothing else belongs between the fragments
			default:
				// fewer bytes than a box header after this sample (cut off
				// in the next header): they ride along at the end of this
				// mdat, where nothing points at them
				if rest := left - sz; rest > 0 && rest < 8 {
					sz, body = left, left-8
					be.PutUint32(buf, uint32(sz))
				}
			}
			if _, err := bw.Write(buf[:8]); err != nil {
				return err
			}
			if _, err := io.CopyN(bw, br, body); err != nil {
				return fmt.Errorf("%s: %v", c.name, err)
			}
			left -= sz
		}
		// the next clip begins where this one's audio ended (a clip without
		// audio samples: where its longest track ended)
		step := span[p.ref]
		if step == 0 {
			for id, e := range span {
				if v := e * refScale / uint64(p.tracks[id].timescale); v > step {
					step = v
				}
			}
		}
		at += step
	}
	return bw.Flush()
}

// --- HTTP ---

// sessionByID - the recording that begins with the clip p
func sessionByID(p string) (root string, s joinSession, err error) {
	root, err = recordingsRoot()
	if err != nil {
		return "", s, err
	}
	files, _, err := listRecordings(root)
	if err != nil {
		return "", s, err
	}
	markRecording(root, files)
	for _, c := range joinSessions(root, files, localOffset()) {
		if c.ID == p {
			return root, c, nil
		}
	}
	return "", s, errors.New("no such recording (the list may have changed: reload it)")
}

// markRecording - which of the files is being written right now
func markRecording(root string, files []recFile) {
	if cur, _, active := activeFile(); active {
		for i := range files {
			files[i].Recording = filepath.Clean(cur) == filepath.Join(root, files[i].Path)
		}
	}
}

// handleRecordingJoined - GET /api/recordings/joined?p=<first clip>: the
// whole recording as one MP4, joined while it is sent. No Range requests
// (a broken download starts over).
func (s *server) handleRecordingJoined(w http.ResponseWriter, r *http.Request) {
	root, sess, err := sessionByID(r.URL.Query().Get("p"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	plan, err := planJoin(root, sess.paths)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer plan.close()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Length", strconv.FormatInt(plan.total, 10))
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Content-Disposition", `attachment; filename="`+sess.Name+`"`)
	if r.Method == http.MethodHead {
		return
	}
	if err := plan.write(w); err != nil {
		log.Printf("recordings: joined download of %s stopped: %v", sess.ID, err)
		panic(http.ErrAbortHandler)
	}
}

// --- selected clips as one file ---
// Two steps like the zip (recordings.go): POST the selection, GET the file
// by the id that comes back, as a normal download.

// orderSelected - the selected clips in the order they were recorded: by
// recording (oldest first) and by their place in it, not by name (the first
// clip of a recording may sit under an older date than the rest). Clips the
// list does not show (older than it reaches) come first, by name; the clip
// being written is left out.
func orderSelected(sessions []joinSession, files []recFile, selected map[string]bool) []string {
	listed := map[string]bool{}
	for _, f := range files {
		listed[f.Path] = true
	}
	var out []string
	for p := range selected {
		if !listed[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	for i := len(sessions) - 1; i >= 0; i-- { // joinSessions gives the newest first
		for _, p := range sessions[i].paths {
			if selected[p] {
				out = append(out, p)
			}
		}
	}
	return out
}

func (s *server) handleJoinedPrepare(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths []string `json:"paths"`
	}
	if err := readJSON(r, &body, 256<<10); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	root, err := recordingsRoot()
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	selected := map[string]bool{}
	for _, p := range body.Paths {
		full, err := safeRel(root, p)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(full); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		rel, _ := filepath.Rel(root, full) // the cleaned name, never the client's spelling
		selected[filepath.ToSlash(rel)] = true
	}
	files, _, err := listRecordings(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	markRecording(root, files)
	paths := orderSelected(joinSessions(root, files, localOffset()), files, selected)
	if len(paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "nothing selected"})
		return
	}
	// whether they can be joined is said now, not by a download that fails
	plan, err := planJoin(root, paths)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	total := plan.total
	plan.close()
	id := newZipJob(paths)
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "files": len(paths), "bytes": total})
}

func (s *server) handleJoinedGet(w http.ResponseWriter, r *http.Request) {
	zipMu.Lock()
	job, ok := zipJobs[r.PathValue("id")]
	zipMu.Unlock()
	if !ok {
		http.Error(w, "this download link has expired; select the files again", http.StatusNotFound)
		return
	}
	root, err := recordingsRoot()
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	plan, err := planJoin(root, job.paths)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer plan.close()
	// named after its first clip; the count tells it from the whole recording
	name := fmt.Sprintf("%s-%dclips.mp4", joinName(job.paths[0]), len(job.paths))
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Length", strconv.FormatInt(plan.total, 10))
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if r.Method == http.MethodHead {
		return
	}
	if err := plan.write(w); err != nil {
		log.Printf("recordings: joined download of %d selected clips stopped: %v", len(job.paths), err)
		panic(http.ErrAbortHandler)
	}
}

// handleRecordingLog - GET /api/recordings/log?p=<first clip>: osd-feed's
// CSV of the recording, under the joined file's name
func (s *server) handleRecordingLog(w http.ResponseWriter, r *http.Request) {
	root, err := recordingsRoot()
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	full, err := safeRel(root, r.URL.Query().Get("p"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rel, _ := filepath.Rel(root, full)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+joinName(filepath.ToSlash(rel))+`.csv"`)
	http.ServeFile(w, r, logOf(full))
}
