package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// row451Spinners is row found-rows-2-md 451's load forcing: -row451.spinners=K starts K busy
// shells beside the test binary, on the CPUs it may use. The same bytes run at the base and the
// head; nothing the product decides reads it.
var row451Spinners = flag.Int("row451.spinners", 0, "busy shells beside the test (row 451 forcing)")

func init() {
	k := 0
	for _, arg := range os.Args[1:] {
		value, ok := strings.CutPrefix(strings.TrimLeft(arg, "-"), "row451.spinners=")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			fmt.Fprintf(os.Stderr, "ROW451 FORCING: bad %q\n", arg)
			os.Exit(2)
		}
		k = n
	}
	// Package initialization runs on the main thread, so each shell's parent-death signal is tied
	// to the thread that lives as long as the test binary.
	for i := range k {
		cmd := exec.Command("/bin/sh", "-c", "while :; do :; done")
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "ROW451 FORCING: spinner %d: %v\n", i, err)
			os.Exit(2)
		}
	}
	fmt.Fprintf(os.Stderr, "ROW451 FORCING: %d spinners started beside pid %d\n", k, os.Getpid())
}
