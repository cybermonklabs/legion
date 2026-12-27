package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// row451Spinners is row found-rows-2-md 451's load forcing: -row451.spinners=K starts K busy
// shells beside the test binary, on the CPUs it may use. The same bytes run at the base and the
// head; nothing the product decides reads it.
var row451Spinners = flag.Int("row451.spinners", 0, "busy shells beside the test (row 451 forcing)")

func init() {
	// Bazel's test binary runs itself as a child for its XML, and both run this init: only the
	// child, which runs the tests, starts shells.
	_, report := os.LookupEnv("XML_OUTPUT_FILE")
	if wrap, set := os.LookupEnv("GO_TEST_WRAP"); wrap != "0" && (set || report) {
		return
	}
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
	// Each shell waits for the end of one shared pipe, so that starting the later ones does not
	// compete with the earlier ones and take the test's own time: they all start to spin at once.
	began := time.Now()
	held, release, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ROW451 FORCING: %v\n", err)
		os.Exit(2)
	}
	for i := range k {
		cmd := exec.Command("/bin/sh", "-c", "read -r _; while :; do :; done")
		cmd.Stdin = held
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "ROW451 FORCING: spinner %d: %v\n", i, err)
			os.Exit(2)
		}
	}
	_, _ = held.Close(), release.Close()
	fmt.Fprintf(os.Stderr, "ROW451 FORCING: %d spinners started beside pid %d, %.2f s after the first\n", k, os.Getpid(), time.Since(began).Seconds())
}
