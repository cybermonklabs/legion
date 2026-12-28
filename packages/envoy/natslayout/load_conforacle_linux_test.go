//go:build conforacle

package natslayout_test

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
)

func init() {
	if os.Getenv("CONFORACLE_BURN") == "1" {
		runtime.GOMAXPROCS(1)
		for {
		}
	}
	factor, _ := strconv.Atoi(os.Getenv("CONFORACLE_LOAD"))
	if factor == 0 || os.Getenv("CONFORACLE_FD_CHILD") == "1" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	for range factor * runtime.NumCPU() {
		burner := exec.Command(self)
		burner.Env = []string{"CONFORACLE_BURN=1"}
		burner.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := burner.Start(); err != nil {
			panic(err)
		}
	}
	println("LOAD", factor, "x", runtime.NumCPU(), "CPUs")
}
