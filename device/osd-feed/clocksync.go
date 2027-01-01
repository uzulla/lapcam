package main

import (
	"log"
	"time"
)

// The camera has no clock of its own that keeps running: after a power cycle
// it starts from an old time and waits for NTP. At a circuit there is no
// network, but the RaceBox knows the time from GPS. clockSync sets the
// camera's clock from it.
//
// It only acts when the clock is off by minDiff or more, so it does nothing
// while NTP works (the clock is right then), and it does not need to know
// whether there is a network. The time set is as good as the Wi-Fi delivers
// the datagram: 0.1-0.3 s late. Enough for the date on the picture and the
// names of the recordings; nothing in osd-feed measures with this clock (the
// lap timer uses the GPS times, the CSV log elapsed time).

const (
	clockSyncAgree   = 5                      // datagrams in a row that must tell the same difference
	clockSyncSpread  = 500 * time.Millisecond // "the same": within this of the first of the row
	clockSyncRetry   = time.Minute            // after setting (or failing to): not again before this
	clockSyncMinYear = 2025                   // a GPS time before this is not one
)

type clockSync struct {
	minDiff time.Duration
	now     func() time.Time              // the camera's clock
	set     func(time.Time) error         // sets it
	since   func(time.Time) time.Duration // how long ago a datagram arrived (monotonic)

	n     int           // datagrams in a row that were off by minDiff or more
	first time.Duration // the difference the first of them told
	hold  time.Time     // no attempt before this (arrival time)
}

func newClockSync(c *ClockConfig) *clockSync {
	s := &clockSync{minDiff: 2 * time.Second, now: time.Now, set: setSystemClock, since: time.Since}
	if c.MinDiffS > 0 {
		s.minDiff = time.Duration(c.MinDiffS * float64(time.Second))
	}
	return s
}

// gpsTime - the UTC time in a RaceBox datagram, when the receiver says it is
// a real one: "time_valid", and "time_confirmed" where the sender has it
// (false until the receiver has checked the time against the satellites)
func gpsTime(v Values) (time.Time, bool) {
	if valid, _ := v["time_valid"].(bool); !valid {
		return time.Time{}, false
	}
	if c, has := v["time_confirmed"]; has {
		if ok, _ := c.(bool); !ok {
			return time.Time{}, false
		}
	}
	t, err := time.Parse(time.RFC3339Nano, num(v["time"]))
	if err != nil || t.Year() < clockSyncMinYear {
		return time.Time{}, false
	}
	return t, true
}

// feed - a RaceBox datagram (from the udp reader) and when it arrived
func (s *clockSync) feed(v Values, at time.Time) {
	if at.Before(s.hold) {
		return
	}
	gps, ok := gpsTime(v)
	if !ok {
		s.n = 0
		return
	}
	// Round(0) drops Go's monotonic reading: the difference of the two
	// clocks' readings is what is asked here
	diff := gps.Sub(s.now().Round(0))
	if diff > -s.minDiff && diff < s.minDiff {
		s.n = 0
		return
	}
	// one datagram is not believed: a late or a broken one must not move the
	// clock
	if d := diff - s.first; s.n == 0 || d > clockSyncSpread || d < -clockSyncSpread {
		s.n, s.first = 1, diff
		return
	}
	if s.n++; s.n < clockSyncAgree {
		return
	}
	s.n, s.hold = 0, at.Add(clockSyncRetry)
	// The GPS time of this datagram plus how long ago it arrived (by the
	// monotonic clock), not the camera's clock plus the difference: if NTP
	// sets the clock between our two readings of it, that sum is wrong by
	// NTP's whole step, and the pause above keeps us from noticing
	was := s.now().Round(0)
	to := gps.Add(s.since(at))
	if err := s.set(to); err != nil {
		log.Printf("clock: cannot set the camera's clock from GPS: %v", err)
		return
	}
	log.Printf("clock: set from GPS: %s (was %s, %+.1f s)", to.UTC().Format("2006-01-02 15:04:05Z"), was.UTC().Format("2006-01-02 15:04:05Z"), to.Sub(was).Seconds())
}
