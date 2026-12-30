package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	var b bytes.Buffer
	start := time.Now()
	if err := pprof.StartCPUProfile(&b); err != nil {
		panic(err)
	}
	rc := testwait.Run(m)
	pprof.StopCPUProfile()
	wall := time.Since(start)
	seconds := func(who int) (float64, float64) {
		var u syscall.Rusage
		if err := syscall.Getrusage(who, &u); err != nil {
			panic(err)
		}
		return float64(u.Utime.Nano()) / 1e9, float64(u.Stime.Nano()) / 1e9
	}
	user, sys := seconds(syscall.RUSAGE_SELF)
	kidsUser, kidsSys := seconds(syscall.RUSAGE_CHILDREN)
	fmt.Printf("DIAG rc=%d procs=%d wall=%.1f user=%.1f sys=%.1f kids_user=%.1f kids_sys=%.1f\n", rc, runtime.GOMAXPROCS(0), wall.Seconds(), user, sys, kidsUser, kidsSys)
	text := base64.StdEncoding.EncodeToString(b.Bytes())
	for i := 0; i < len(text); i += 3000 {
		fmt.Printf("DIAGPROF %s\n", text[i:min(i+3000, len(text))])
	}
	os.Exit(1)
}
