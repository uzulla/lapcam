//go:build !linux

package main

import (
	"errors"
	"time"
)

// setSystemClock - only the camera's clock is ever set (clockset_linux.go)
func setSystemClock(time.Time) error {
	return errors.New("setting the clock is only done on Linux (the camera)")
}
