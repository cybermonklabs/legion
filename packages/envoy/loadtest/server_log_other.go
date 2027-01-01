//go:build !linux

package main

import (
	"os"
	"syscall"
)

func serverLogProcess() *syscall.SysProcAttr { return nil }

func growServerLogPipe(*os.File) {}
