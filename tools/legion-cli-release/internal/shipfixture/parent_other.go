//go:build !linux && !darwin

package main

import (
	"errors"
	"runtime"
)

func parentCommand() (string, error) {
	return "", errors.New("the fixture reads no parent process on " + runtime.GOOS)
}
