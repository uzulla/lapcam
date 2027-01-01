package main

// Commands: beacon also listens on a UDP port (47475) for small JSON commands
// (tools/beacon-send sends them) and answers each one to its sender.
//
// Nothing checks who sent a command: anyone on the same LAN can send one.
// So only the fixed commands below exist (no shell), and the only thing they
// write is the two flips, into image.vflip / image.hflip of the SD card's
// prudynt-osd.json, so that a flip outlasts a restart of prudynt (osd-config
// sends that file's settings again then). The lapcam Web UI keeps its flip
// the same way.
//
//	{"type":"lapcam-command","v":1,"id":"5f2c...","cmd":"image","args":{"vflip":"toggle"}}
//	-> {"type":"lapcam-command-result","v":1,"id":"5f2c...","host":"ing-wyze-cam3-9793","cmd":"image","ok":true,"result":{"image":{"vflip":false},"saved":true}}
//
// "host" in a command limits it to the camera of that name (for a command
// sent as a broadcast); without it, every camera that gets it runs it.

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	cmdType    = "lapcam-command"
	resultType = "lapcam-command-result"
	cmdMaxSize = 4096
)

type Command struct {
	Type    string          `json:"type"`
	Version int             `json:"v"`
	ID      string          `json:"id"`             // chosen by the sender, sent back in the result
	Host    string          `json:"host,omitempty"` // only the camera of this name
	Cmd     string          `json:"cmd"`
	Args    json.RawMessage `json:"args,omitempty"`
}

type Result struct {
	Type    string `json:"type"`
	Version int    `json:"v"`
	ID      string `json:"id"`
	Host    string `json:"host"`
	Cmd     string `json:"cmd"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Result  any    `json:"result,omitempty"`
}

// commander - runs the commands. The fields are what the commands need, as
// values so that the tests can replace them.
type commander struct {
	host string
	// status - the beacon message for a sender at this address (for "ping")
	status func(from net.IP) Message
	// prudynt - sends a JSON request to prudynt, returns its answer
	prudynt func(ctx context.Context, body string) (string, error)
	// osdConfig - the SD card's prudynt-osd.json, where the image command
	// keeps the flips ("" = nowhere: they last until prudynt restarts)
	osdConfig string
	// etcConfig - prudynt's own settings file (/etc/prudynt.json), only
	// looked at (see seenEtc)
	etcConfig string
	// recent - the last few successful results, to answer a resent command.
	// No lock: only serveCommands' single goroutine calls handle. Running
	// commands concurrently would need one.
	recent []recentResult
}

type recentResult struct {
	key    string // sender address + id
	answer []byte
}

const recentMax = 32

// handle - the answer to one packet, or nil when there is none to give (not a
// command, or a command for another camera)
func (c *commander) handle(pkt []byte, from *net.UDPAddr) []byte {
	var cmd Command
	if json.Unmarshal(pkt, &cmd) != nil || cmd.Type != cmdType {
		return nil
	}
	if cmd.Host != "" && !strings.EqualFold(cmd.Host, c.host) {
		return nil
	}
	// UDP can lose the answer and the sender then sends the same command
	// again: answer it with the same result instead of running it twice (a
	// toggle would undo itself). Only successes are kept: a failed command
	// changed nothing (prudynt did not take it), so a resend after prudynt
	// is back runs it.
	key := from.IP.String() + " " + cmd.ID
	if cmd.ID != "" {
		for _, r := range c.recent {
			if r.key == key {
				return r.answer
			}
		}
	}
	res := Result{Type: resultType, Version: msgVersion, ID: cmd.ID, Host: c.host, Cmd: cmd.Cmd}
	out, err := c.run(cmd, from)
	if err != nil {
		res.Error = err.Error()
	} else {
		res.OK, res.Result = true, out
	}
	if cmd.Cmd != "ping" {
		what := strings.TrimSpace(cmd.Cmd + " " + string(cmd.Args))
		if err != nil {
			log.Printf("Command from %s: %s -> error: %v", from.IP, what, err)
		} else {
			log.Printf("Command from %s: %s -> ok", from.IP, what)
		}
	}
	answer, err := json.Marshal(res)
	if err != nil {
		// Not expected: the result holds only what prudynt's JSON decoded to
		log.Printf("cannot encode the result of %s: %v", cmd.Cmd, err)
		res.OK, res.Result, res.Error = false, nil, "cannot encode the result"
		answer, _ = json.Marshal(res)
		return answer
	}
	if res.OK && cmd.ID != "" {
		c.recent = append(c.recent, recentResult{key, answer})
		if len(c.recent) > recentMax {
			c.recent = c.recent[1:]
		}
	}
	return answer
}

func (c *commander) run(cmd Command, from *net.UDPAddr) (any, error) {
	if cmd.Version != 1 {
		return nil, fmt.Errorf("unsupported version %d (this beacon knows 1)", cmd.Version)
	}
	switch cmd.Cmd {
	case "ping":
		return c.status(from.IP), nil
	case "image":
		return c.image(cmd.Args)
	}
	return nil, fmt.Errorf("unknown command %q (known: ping, image)", cmd.Cmd)
}

// imageKeys - the settings of prudynt's "image" section the image command
// may change: the flips (the same ones prudynt-osd.json's "image" sets)
var imageKeys = map[string]bool{"vflip": true, "hflip": true}

// image - {"vflip": true | false | "toggle", "hflip": ...}. A toggle asks
// prudynt for the current value first. The result is prudynt's answer, plus
// "saved": whether the flips are now in prudynt-osd.json too (if not,
// "save_error" says why; the picture is flipped all the same, so the command
// still succeeded and a resend must not run it again).
func (c *commander) image(raw json.RawMessage) (any, error) {
	var args map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil || len(args) == 0 {
		return nil, errors.New(`args must be an object like {"vflip":"toggle"}`)
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	want := map[string]bool{}
	for _, k := range keys {
		if !imageKeys[k] {
			return nil, fmt.Errorf("image: %q cannot be changed (only vflip, hflip)", k)
		}
		switch v := args[k].(type) {
		case bool:
			want[k] = v
		case string:
			if v != "toggle" {
				return nil, fmt.Errorf("image.%s: %q (true, false or \"toggle\")", k, v)
			}
			cur, err := c.imageValue(ctx, k)
			if err != nil {
				return nil, err
			}
			want[k] = !cur
		default:
			return nil, fmt.Errorf("image.%s: true, false or \"toggle\"", k)
		}
	}
	body, _ := json.Marshal(map[string]any{"image": want})
	ans, err := c.prudynt(ctx, string(body))
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	// "{}" is prudynt's answer to a request it did not take
	if json.Unmarshal([]byte(ans), &parsed) != nil || len(parsed) == 0 {
		return nil, fmt.Errorf("prudynt did not accept %s (answer: %q)", body, strings.TrimSpace(ans))
	}
	if err := saveImage(c.osdConfig, c.etcConfig, want); err != nil {
		log.Printf("image: applied, but not saved: %v", err)
		parsed["saved"], parsed["save_error"] = false, err.Error()
	} else {
		parsed["saved"] = true
	}
	return parsed, nil
}

// osdNoteName - osd-config's note on the "image" section it last sent
const osdNoteName = ".osd-config-image"

// saveImage - puts the flips into the "image" section of prudynt-osd.json,
// leaving the rest of the file as it is (rewritten with sorted keys, as the
// lapcam Web UI writes it). Without a file there is nowhere to keep
// them: nothing on this card sends settings to prudynt, so none is made.
// The Web UI writes the same file; nothing keeps the two from writing at the
// same moment (each writes a whole file of its own, and the later one wins
// with what it read before).
func saveImage(path, etcConfig string, want map[string]bool) error {
	if path == "" {
		return errors.New("no settings file given (-sd)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil || cfg == nil {
		return fmt.Errorf("%s: not a JSON object", path)
	}
	img, _ := cfg["image"].(map[string]any)
	if img == nil {
		img = map[string]any{}
	}
	changed := false
	for k, v := range want {
		if cur, ok := img[k].(bool); !ok || cur != v {
			img[k], changed = v, true
		}
	}
	if !changed {
		return seenEtc(filepath.Join(filepath.Dir(path), osdNoteName), etcConfig)
	}
	cfg["image"] = img
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, append(out, '\n'))
}

// seenEtc - for a flip the file already holds. prudynt may have had another
// value all the same: something else set it since. If that was a save in
// Thingino's Web UI (which writes /etc/prudynt.json), osd-config takes the
// save for the later word and does not send the file's section after a
// restart. Its note next to the file (.osd-config-image: file=, etc=, host=,
// fw=) is how it tells: etc= is what /etc/prudynt.json looked like when the
// section was last sent (device/osd-config). This command is the later word
// now, so the note's etc= is moved to the file as it is at this moment: the
// section is sent after the next restart, and a save made after this still
// wins. No note: the section is sent anyway.
func seenEtc(note, etcConfig string) error {
	b, err := os.ReadFile(note)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	now := "etc=" + etcSum(etcConfig)
	lines := strings.Split(string(b), "\n")
	found, same := false, false
	for i, l := range lines {
		if strings.HasPrefix(l, "etc=") && !found {
			found, same = true, l == now
			lines[i] = now
		}
	}
	if !found || same {
		return nil
	}
	return replaceFile(note, []byte(strings.Join(lines, "\n")))
}

// etcSum - osd-config's etc_sum: the md5 of /etc/prudynt.json and its mtime
// in seconds ("-" when it cannot be read)
func etcSum(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "-"
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "-"
	}
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:]) + "-" + fmt.Sprint(fi.ModTime().Unix())
}

// replaceFile - the file's new content, through a temporary file next to it
// and a rename. The temporary file has a name of its own (the Web UI writes
// the same file through "<path>.new"; sharing that name would let the two
// write into each other's file). Flushed before the rename and after it: the
// exFAT card is not flushed on its own for a while, and a reset in that time
// has left an empty prudynt-osd.json before (see json-osd-text.cgi).
func replaceFile(path string, content []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".beacon-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(content)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	syscall.Sync()
	return nil
}

// imageValue - the current value of one flip, asked with a null (prudynt
// answers a null with the current value)
func (c *commander) imageValue(ctx context.Context, key string) (bool, error) {
	ans, err := c.prudynt(ctx, fmt.Sprintf(`{"image":{%q:null}}`, key))
	if err != nil {
		return false, err
	}
	var parsed struct {
		Image map[string]any `json:"image"`
	}
	if json.Unmarshal([]byte(ans), &parsed) == nil {
		if v, ok := parsed.Image[key].(bool); ok {
			return v, nil
		}
	}
	return false, fmt.Errorf("prudynt did not tell the current image.%s (answer: %q)", key, strings.TrimSpace(ans))
}

// prudyntctl - the request through prudynt's own client, as osd-config does
func prudyntctl(ctx context.Context, body string) (string, error) {
	out, err := exec.CommandContext(ctx, "prudyntctl", "json", body).Output()
	if err != nil {
		return "", fmt.Errorf("prudyntctl: %w (is prudynt running?)", err)
	}
	return string(out), nil
}

// limiter - at most perSecond packets in each second, for all senders
// together. Nothing checks who sends, and a UDP sender address is easy to
// fake, so a limit per sender would not hold against a flood; this one keeps
// a flood from running prudyntctl and filling the syslog ring without end.
type limiter struct {
	perSecond int
	second    int64 // the Unix second being counted
	count     int
	dropping  bool // logged that this second's excess is dropped
}

func (l *limiter) allow(now time.Time) bool {
	if s := now.Unix(); s != l.second {
		l.second, l.count, l.dropping = s, 0, false
	}
	l.count++
	if l.count <= l.perSecond {
		return true
	}
	if !l.dropping {
		log.Printf("More than %d command packets in a second - dropping the rest of this second", l.perSecond)
		l.dropping = true
	}
	return false
}

// serveCommands - answers the commands arriving on conn until it is closed.
// One at a time: they are rare and small.
func serveCommands(conn *net.UDPConn, c *commander) {
	buf := make([]byte, cmdMaxSize+1)
	lim := &limiter{perSecond: 10}
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if n > cmdMaxSize || !lim.allow(time.Now()) {
			continue // not one of ours, or too many
		}
		if answer := c.handle(buf[:n], from); answer != nil {
			conn.WriteToUDP(answer, from)
		}
	}
}

// statusFor - the beacon message as it would go out on the interface whose
// network the sender is on (else the first one)
func statusFor(host, build string, from net.IP) Message {
	m := collect(host, build, 0)
	targets := listTargets()
	for _, tg := range targets {
		if tg.network.Contains(from) {
			return m.on(tg)
		}
	}
	if len(targets) > 0 {
		return m.on(targets[0])
	}
	return m
}
