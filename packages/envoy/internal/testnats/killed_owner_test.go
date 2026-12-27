//go:build linux

package testnats_test

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheOwnerThatBazelKills(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	namespace, _ := os.Readlink("/proc/self/ns/pid")
	here, _ := os.Getwd()
	println("OWNER", filepath.Dir(filepath.Dir(cluster.Servers[0].StoreDir())), "pid", os.Getpid(), namespace, here)
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT)
	time.Sleep(time.Hour)
}
