//go:build linux

package testnats_test

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func held(dir string) bool {
	at, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer at.Close()
	return syscall.Flock(int(at.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
}

func TestALaterStartTakesTheKilledOwnersDirectoryAlone(t *testing.T) {
	defer func() { _ = os.WriteFile("/dev/shm/control8440-done", []byte("done"), 0o600) }()
	var dead []byte
	for len(dead) == 0 || held(string(dead)) {
		time.Sleep(100 * time.Millisecond)
		dead, _ = os.ReadFile("/dev/shm/control8440-dead")
	}
	live, err := os.ReadFile("/dev/shm/control8440-live")
	if err != nil {
		t.Fatal(err)
	}
	here, _ := os.Getwd()
	println("LATER pid", os.Getpid(), here)
	if _, err := os.Stat(string(dead)); err != nil {
		t.Fatalf("before this start the killed owner's directory %s: %v; want it still there", dead, err)
	}
	t.Logf("before: the killed owner's %s is there and unlocked; the running owner's %s is locked: %t", dead, live, held(string(live)))
	testnats.StartCluster(t, 3)
	if _, err := os.Stat(string(dead)); !os.IsNotExist(err) {
		t.Errorf("after this start the killed owner's directory %s is still there (%v)", dead, err)
	}
	if _, err := os.Stat(string(live)); err != nil {
		t.Errorf("after this start the running owner's directory %s: %v; want it left alone", live, err)
	}
}
