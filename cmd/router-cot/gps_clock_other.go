//go:build !linux

package main

import (
	"errors"
	"time"
)

func setSystemClock(time.Time) error {
	return errors.New("setting GPS time is only supported on Linux")
}
