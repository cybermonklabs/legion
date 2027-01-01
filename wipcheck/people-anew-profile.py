"""people-anew-profile.py ROOT: after people-anew-cost.py, gives each side's program a CPU profile on SIGUSR2 and lets the driver take one in each known wave"""
import pathlib, sys
R = pathlib.Path(sys.argv[1]); C = R / 'packages/envoy/cmd/cipherd'
(C / 'zz_profile.go').write_text('''package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"syscall"
)

func init() {
	turns := make(chan os.Signal, 1)
	signal.Notify(turns, syscall.SIGUSR2)
	go func() {
		for n := 0; ; n++ {
			<-turns
			file, err := os.Create(fmt.Sprintf("/work/waves/prof/%s@%d-%d.pb.gz", filepath.Base(os.Args[0]), os.Getpid(), n))
			if err == nil {
				err = pprof.StartCPUProfile(file)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "profile:", err)
				return
			}
			<-turns
			pprof.StopCPUProfile()
			_ = file.Close()
		}
	}()
}
''')
(C / 'zz_waves_profile_test.go').write_text('''package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func (s *wavesSide) pids(t *testing.T) (pids []int) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if command, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline"); err == nil && strings.HasPrefix(string(command)+"\\x00", s.binary+"\\x00") {
			pids = append(pids, pid)
		}
	}
	if len(pids) != len(s.brokers) {
		t.Fatalf("%s runs as %v, want %d processes", s.name, pids, len(s.brokers))
	}
	return pids
}

func (s *wavesSide) profile(t *testing.T, kind string) {
	t.Helper()
	if kind != wavesKnown {
		return
	}
	for _, pid := range s.pids(t) {
		if err := syscall.Kill(pid, syscall.SIGUSR2); err != nil {
			t.Fatal(err)
		}
	}
}

var (
	wavesOwn    = regexp.MustCompile(`127\\.[0-9.]+:[0-9]+|broker_test_[0-9a-f]+|/[0-9]{3}/|[0-9]{6,}`)
	wavesHidden = regexp.MustCompile(`SEED|SECRET|PASSWORD|KEY|CREDENTIAL|TOKEN|DSN`)
)

func (s *wavesSide) told(t *testing.T, turn int) {
	t.Helper()
	environment, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", s.pids(t)[0]))
	if err != nil {
		t.Fatal(err)
	}
	settings := []string{}
	for _, one := range strings.Split(strings.TrimRight(string(environment), "\\x00"), "\\x00") {
		name, value, _ := strings.Cut(one, "=")
		if wavesHidden.MatchString(name) {
			value = "hidden"
		}
		settings = append(settings, name+"="+wavesOwn.ReplaceAllString(value, "OWN"))
	}
	slices.Sort(settings)
	wavesEmit(t, map[string]any{"kind": "settings", "side": s.name, "turn": turn, "settings": settings})
	for i, broker := range s.brokers {
		answer, err := http.Get("http://" + broker.MetricsAddr(t) + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(answer.Body)
		_ = answer.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fmt.Sprintf("/work/waves/prof/%s-%d-turn%d.metrics", s.name, i, turn), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
''')
def sub(p, *pairs):
    t = p.read_text()
    for old, new in pairs:
        assert t.count(old) == 1, (p.name, t.count(old), old[:70]); t = t.replace(old, new)
    p.write_text(t)
sub(R / 'scripts/e2e/lib/sign-in-waves-measure.go.txt',
    ('\tbrokers := s.brokersCPU(t)\n', '\tbrokers := s.brokersCPU(t)\n\ts.profile(t, kind)\n'),
    ('\trow["brokers_cpu_ms"] = s.brokersCPU(t) - brokers\n', '\ts.profile(t, kind)\n\trow["brokers_cpu_ms"] = s.brokersCPU(t) - brokers\n\ts.told(t, turn)\n'))
old = '  go -C "$work/$name/packages/envoy" build '
sub(R / 'scripts/e2e/sign-in-waves.sh', (old, '  cp "$root/packages/envoy/cmd/cipherd/zz_profile.go" "$work/$name/packages/envoy/cmd/cipherd/"\n' + old))
