//go:build linux

package testnats_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var abandoned string

func TestMain(m *testing.M) {
	namespace, _ := os.Readlink("/proc/self/ns/pid")
	here, _ := os.Getwd()
	println("LATER pid", os.Getpid(), namespace, here)
	held := false
	for began := time.Now(); time.Since(began) < 4*time.Minute; time.Sleep(200 * time.Millisecond) {
		found, _ := filepath.Glob("/dev/shm/testnats-owned-*")
		if len(found) == 0 {
			continue
		}
		dir, err := os.Open(found[0])
		if err != nil {
			continue
		}
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		dir.Close()
		if err != nil {
			if !held {
				println("LATER sees", found[0], "locked:", err.Error())
			}
			held = true
			continue
		}
		abandoned = found[0]
		println("LATER sees", abandoned, "free after", time.Since(began).String(), "seen locked before:", held)
		break
	}
	os.Exit(testwait.Run(m))
}

func TestALaterStartRemovesWhatAKilledOwnerLeft(t *testing.T) {
	if abandoned == "" {
		t.Fatal("no directory of a killed owner was seen")
	}
	testnats.StartCluster(t, 3)
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", abandoned, err)
	}
	t.Logf("%s is gone", abandoned)
}
