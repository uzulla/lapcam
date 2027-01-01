package main

import (
	"syscall"
	"time"
)

// setSystemClock - settimeofday(2): needs root, which osd-feed is on the camera
func setSystemClock(t time.Time) error {
	tv := syscall.NsecToTimeval(t.UnixNano())
	return syscall.Settimeofday(&tv)
}
