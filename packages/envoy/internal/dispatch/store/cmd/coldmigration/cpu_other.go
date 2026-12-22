//go:build !linux

package main

import (
	"errors"
	"time"
)

// errNoProc is why the command measures nothing off Linux: it reads the server's CPU time from
// /proc.
var errNoProc = errors.New("measuring the server's CPU time reads /proc, which only Linux has")

func cpuSpent(int) (time.Duration, error) { return 0, errNoProc }

func parentOf(int) (int, error) { return 0, errNoProc }
