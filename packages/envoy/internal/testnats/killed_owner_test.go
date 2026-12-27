//go:build linux

package testnats_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheOwnerThatIsKilled(t *testing.T) {
	for {
		if _, err := os.Stat("/dev/shm/control8440-live"); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cluster := testnats.StartCluster(t, 3)
	dir := filepath.Dir(filepath.Dir(cluster.Servers[0].StoreDir()))
	here, _ := os.Getwd()
	println("KILLED", dir, "pid", os.Getpid(), here)
	if err := os.WriteFile("/dev/shm/control8440-dead", []byte(dir), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
}
