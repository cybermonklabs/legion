//go:build conforacle

package natslayout_test

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"unsafe"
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

func TestConfOracleScratchPathDescriptor(t *testing.T) {
	descriptor, err := syscall.Open("/", 0x200000, 0)
	if err != nil {
		t.Fatal(err)
	}
	entry := struct {
		fd              int32
		events, revents int16
	}{fd: int32(descriptor)}
	_, _, poll := syscall.Syscall(syscall.SYS_POLL, uintptr(unsafe.Pointer(&entry)), 1, 0)
	_, _, fcntl := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(descriptor), syscall.F_GETFD, 0)
	t.Logf("O_PATH descriptor: poll errno=%d revents=%#x (POLLNVAL=0x20), fcntl errno=%d", poll, entry.revents, fcntl)
}
