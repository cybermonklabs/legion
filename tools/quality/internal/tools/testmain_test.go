package tools

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

var row154Hogs = flag.Int("row154.hogs", 0, "busy-loop processes that share this binary's CPUs while its tests run")

var row154Trace = flag.Bool("row154.trace", false, "write the measurement lines")

func TestMain(m *testing.M) {
	flag.Parse()
	process.Row154On = *row154Trace
	process.Row154Line("main-start", row154Now(), "process-start:"+row154ProcessStart(), row154Loadavg())
	if archive := os.Getenv("QUALITY_NPM_CACHE"); archive != "" {
		if err := installTestNpmCache(archive); err != nil {
			fmt.Fprintln(os.Stderr, "prepare quality npm cache:", err)
			os.Exit(1)
		}
	}
	process.Row154Line("npm-cache-ready", row154Now())
	if err := testgit.Guard(); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	stop := row154Load(*row154Hogs)
	code := testwait.Run(m)
	stop()
	process.Row154Line("main-end", row154Now(), row154Loadavg())
	os.Exit(code)
}

func row154Now() string {
	return fmt.Sprintf("%.6f", float64(time.Now().UnixMicro())/1e6)
}

// row154ProcessStart is this process's start in epoch seconds, from the boot time in /proc/stat
// and the start in clock ticks (100 a second) in /proc/self/stat.
func row154ProcessStart() string {
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return err.Error()
	}
	var boot float64
	for _, line := range strings.Split(string(stat), "\n") {
		if strings.HasPrefix(line, "btime ") {
			fmt.Sscan(strings.TrimPrefix(line, "btime "), &boot)
		}
	}
	self, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return err.Error()
	}
	fields := strings.Fields(string(self)[strings.LastIndexByte(string(self), ')')+1:])
	if len(fields) < 20 {
		return "short /proc/self/stat"
	}
	var ticks float64
	fmt.Sscan(fields[19], &ticks)
	return fmt.Sprintf("%.2f", boot+ticks/100)
}

func row154Loadavg() string {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "loadavg:" + err.Error()
	}
	return strings.TrimSpace(string(data))
}

// row154Load starts hogs busy loops on this binary's CPUs, each ended by its parent's exit, and
// samples /proc/loadavg every 5 s; the function it returns kills the loops and ends the samples.
func row154Load(hogs int) func() {
	affinity, _ := os.ReadFile("/proc/self/status")
	allowed := ""
	for _, line := range strings.Split(string(affinity), "\n") {
		if strings.HasPrefix(line, "Cpus_allowed_list:") {
			allowed = strings.TrimSpace(strings.TrimPrefix(line, "Cpus_allowed_list:"))
		}
	}
	var started []*exec.Cmd
	for range hogs {
		cmd := exec.Command("sh", "-c", `while kill -0 "$PPID" 2>/dev/null; do :; done`)
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			process.Row154Line("hog-error", err.Error())
			continue
		}
		started = append(started, cmd)
	}
	process.Row154Line("load", fmt.Sprintf("%.6f", float64(time.Now().UnixMicro())/1e6), fmt.Sprint(len(started)), "cpus:"+allowed, row154Loadavg())
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-tick.C:
				process.Row154Line("loadavg", fmt.Sprintf("%.6f", float64(now.UnixMicro())/1e6), row154Loadavg())
			}
		}
	}()
	return func() {
		close(done)
		for _, cmd := range started {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
}

func row154Mark(t *testing.T) {
	process.Row154Line("test-start", fmt.Sprintf("%.6f", float64(time.Now().UnixMicro())/1e6), t.Name(), row154Loadavg())
	t.Cleanup(func() {
		process.Row154Line("test-end", fmt.Sprintf("%.6f", float64(time.Now().UnixMicro())/1e6), t.Name(), row154Loadavg())
	})
}

func installTestNpmCache(key string) error {
	archive := filepath.Join(os.Getenv("TEST_SRCDIR"), key)
	cache, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "quality-npm-")
	if err != nil {
		return err
	}
	if output, err := exec.Command("tar", "-xf", archive, "-C", cache).CombinedOutput(); err != nil {
		return fmt.Errorf("extract %s: %w: %s", archive, err, output)
	}
	if err := os.Unsetenv("QUALITY_NPM_CACHE"); err != nil {
		return err
	}
	return os.Setenv("BUN_INSTALL_CACHE_DIR", cache)
}
