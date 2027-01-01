package main

import (
	"errors"
	"testing"
	"time"
)

func TestClockSync(t *testing.T) {
	cam := time.Date(2026, 11, 29, 6, 12, 55, 0, time.UTC) // the camera after a power cycle
	gps0 := time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)
	var sets []time.Time
	s := newClockSync(&ClockConfig{Source: "racebox"})
	s.now = func() time.Time { return cam }
	s.set = func(to time.Time) error { sets = append(sets, to); cam = to; return nil }
	s.since = func(time.Time) time.Duration { return 0 }
	at := time.Now()
	// one datagram every 40 ms: both clocks and the arrival time move on
	step := func(v Values) {
		s.feed(v, at)
		at, cam, gps0 = at.Add(40*time.Millisecond), cam.Add(40*time.Millisecond), gps0.Add(40*time.Millisecond)
	}
	dg := func(valid, confirmed bool) Values {
		return Values{"time_valid": valid, "time_confirmed": confirmed, "time": gps0.Format("2006-01-02T15:04:05.000000000Z")}
	}

	// the receiver does not vouch for its time yet: nothing
	for i := 0; i < 10; i++ {
		step(dg(false, false))
		step(dg(true, false))
		step(Values{"time_valid": true, "time": nil})
	}
	if len(sets) != 0 {
		t.Fatalf("set from a time the receiver does not vouch for: %v", sets)
	}
	// four that agree, then one that tells another time: still nothing
	for i := 0; i < 4; i++ {
		step(dg(true, true))
	}
	odd := dg(true, true)
	odd["time"] = gps0.Add(time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	step(odd)
	if len(sets) != 0 {
		t.Fatalf("set although the datagrams did not agree: %v", sets)
	}
	// five in a row: set, to the GPS time of the fifth
	for i := 0; i < 5; i++ {
		step(dg(true, true))
	}
	if len(sets) != 1 {
		t.Fatalf("set %d times, want once", len(sets))
	}
	if d := sets[0].Sub(gps0.Add(-40 * time.Millisecond)); d != 0 {
		t.Errorf("set %v off the GPS time", d)
	}
	// the clock is right now: left alone, also after the pause
	at = at.Add(2 * clockSyncRetry)
	for i := 0; i < 50; i++ {
		step(dg(true, true))
	}
	if len(sets) != 1 {
		t.Errorf("set again although the clock was right: %v", sets)
	}
	// a sender without "time_confirmed" (another bridge): time_valid is enough
	cam = cam.Add(-time.Hour)
	for i := 0; i < 5; i++ {
		v := dg(true, true)
		delete(v, "time_confirmed")
		step(v)
	}
	if len(sets) != 2 {
		t.Fatalf("set %d times, want twice", len(sets))
	}
	// right after setting it is not set again, even when it is off
	cam = cam.Add(time.Hour)
	for i := 0; i < 50; i++ {
		step(dg(true, true))
	}
	if len(sets) != 2 {
		t.Errorf("set again within the pause: %v", sets)
	}
	// NTP keeps it within a second: never touched
	at, cam = at.Add(2*clockSyncRetry), gps0.Add(900*time.Millisecond)
	for i := 0; i < 50; i++ {
		step(dg(true, true))
	}
	if len(sets) != 2 {
		t.Errorf("set although the clock was within min_diff_s: %v", sets)
	}
	// a time from before the receiver knew the date
	at, cam = at.Add(2*clockSyncRetry), gps0
	for i := 0; i < 10; i++ {
		s.feed(Values{"time_valid": true, "time": "2015-01-01T00:00:00Z"}, at)
	}
	if len(sets) != 2 {
		t.Errorf("set from a time of 2015: %v", sets)
	}
}

// The time set is the GPS time plus how long ago the datagram arrived, not
// the camera's clock plus the difference seen a moment ago: NTP may set the
// clock between the two readings.
func TestClockSyncWhileNTPSetsTheClock(t *testing.T) {
	gps := time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)
	cam := gps.Add(-time.Hour)
	reads := 0
	var to time.Time
	s := newClockSync(&ClockConfig{Source: "racebox"})
	s.since = func(time.Time) time.Duration { return 30 * time.Millisecond }
	s.set = func(x time.Time) error { to = x; return nil }
	s.now = func() time.Time {
		// NTP steps the clock by a day right after the fifth datagram's
		// difference was taken
		if reads++; reads > clockSyncAgree {
			return cam.Add(24 * time.Hour)
		}
		return cam
	}
	at := time.Now()
	v := Values{"time_valid": true, "time": gps.Format("2006-01-02T15:04:05.000000000Z")}
	for i := 0; i < clockSyncAgree; i++ {
		s.feed(v, at)
	}
	if want := gps.Add(30 * time.Millisecond); !to.Equal(want) {
		t.Errorf("set to %v, want %v (the GPS time plus the datagram's age)", to, want)
	}
}

func TestClockSyncCannotSet(t *testing.T) {
	cam := time.Date(2026, 11, 29, 6, 12, 55, 0, time.UTC)
	tries := 0
	s := newClockSync(&ClockConfig{Source: "racebox", MinDiffS: 10})
	s.now = func() time.Time { return cam }
	s.set = func(time.Time) error { tries++; return errors.New("not root") }
	at := time.Now()
	v := Values{"time_valid": true, "time": "2027-01-01T03:00:00Z"}
	for i := 0; i < 100; i++ {
		s.feed(v, at.Add(time.Duration(i)*40*time.Millisecond))
	}
	if tries != 1 {
		t.Errorf("%d attempts in 4 s, want one (then a pause)", tries)
	}
	if s.minDiff != 10*time.Second {
		t.Errorf("min_diff_s: %v", s.minDiff)
	}
}
