package storeaudit_test

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var shardClusters []*cluster

var binaryBegan = time.Now()

func clusterOfShard(t testing.TB) *cluster {
	t.Helper()
	return clusterOfShardAt(t, 0)
}

func clusterOfShardAt(t testing.TB, i int) *cluster {
	t.Helper()
	if i >= len(shardClusters) {
		t.Fatalf("TestMain started %d clusters, and the run needs cluster %d: its command line selected no top-level test that makes such a run (runShard)", len(shardClusters), i+1)
	}
	return shardClusters[i]
}

func runShard(harness func(run func() int) int, run func() int) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	if flag.Lookup("test.list").Value.String() != "" {
		return harness(run)
	}
	main := newMainTB()
	var tests []topLevel
	selects := selection()
	main.do(func() {
		tests = slices.DeleteFunc(topLevels(main, register(main)), func(test topLevel) bool { return !selects("Test" + test.name) })
		if pattern := flag.Lookup("test.run").Value.String(); pattern != "" && len(tests) == 0 && !slices.ContainsFunc(runlessTests(main), selects) {
			main.Errorf("-test.run %s selects no test of the binary, so a target that runs it would pass with nothing run", pattern)
		}
	})
	if !main.Failed() && !slices.ContainsFunc(tests, func(test topLevel) bool { return test.dispatch }) {
		databaseLeftOut = true
		if err := os.Unsetenv(storetest.DatabaseURLEnv); err != nil {
			fmt.Fprintf(os.Stderr, "storeaudit: unset %s: %v\n", storetest.DatabaseURLEnv, err)
			return 1
		}
	}
	if main.Failed() || len(tests) == 0 {
		main.finish()
		if main.Failed() {
			return 1
		}
		return harness(run)
	}
	count, err := countFlag()
	if err != nil {
		fmt.Fprintf(os.Stderr, "storeaudit: %v\n", err)
		return 1
	}
	var accounts []int
	for _, test := range tests {
		for i := range test.clusters {
			if i == len(accounts) {
				accounts = append(accounts, 0)
			}
			accounts[i] += count
		}
	}
	shardClusters = make([]*cluster, len(accounts))
	started := make(chan struct{})
	go func() {
		defer close(started)
		var starting sync.WaitGroup
		for i, n := range accounts {
			starting.Go(func() {
				main.do(func() { shardClusters[i] = startCluster(main, fmt.Sprintf("storeaudit-%d", i+1), n) })
			})
		}
		starting.Wait()
	}()
	code := harness(func() int {
		<-started
		if main.Failed() {
			fmt.Fprintln(os.Stderr, "storeaudit: a cluster of the process did not start, so no test ran")
			return 1
		}
		for i, c := range shardClusters {
			fresh := ""
			if c.Fresh {
				fresh = ", after a fresh start"
			}
			fmt.Fprintf(os.Stderr, "storeaudit: the cluster %s with %d run accounts began its start %s after the test binary did and was ready at %s, %s after its start began; its members elected their meta leader %s after they were ready%s\n",
				c.name, accounts[i], c.began.Sub(binaryBegan).Round(time.Millisecond), c.ready.UTC().Format(time.RFC3339Nano), c.ready.Sub(c.began).Round(time.Millisecond), c.Elected.Round(time.Millisecond), fresh)
		}
		return run()
	})
	<-started
	main.finish()
	if main.Failed() && code == 0 {
		code = 1
	}
	return code
}

var databaseLeftOut bool

const alarmSpare = 5 * time.Second

type late struct{ testing.TB }

// Deadline is the test's deadline less alarmSpare, plus testwait's margin, which a wait under l
// takes off again (testwait.GiveUpAt).
func (l late) Deadline() (time.Time, bool) {
	deadline, ok := l.TB.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return time.Time{}, false
	}
	end, bounded := deadline.Deadline()
	if !bounded {
		return end, false
	}
	return end.Add(testwait.Margin() - alarmSpare), true
}

func countFlag() (int, error) {
	getter, ok := flag.Lookup("test.count").Value.(flag.Getter)
	if !ok {
		return 0, fmt.Errorf("-test.count is not a flag.Getter")
	}
	count, ok := getter.Get().(uint)
	if !ok {
		return 0, fmt.Errorf("-test.count holds %T, not a uint", getter.Get())
	}
	return max(int(count), 1), nil
}

func selection() func(name string) bool {
	every := func(string) bool { return true }
	run := regexp.MustCompile("")
	if pattern := topLevelPart(flag.Lookup("test.run").Value.String()); pattern != "" {
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return every
		}
		run = compiled
	}
	var skip *regexp.Regexp
	if pattern := flag.Lookup("test.skip").Value.String(); pattern != "" && topLevelPart(pattern) == pattern {
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return every
		}
		skip = compiled
	}
	return func(name string) bool { return run.MatchString(name) && (skip == nil || !skip.MatchString(name)) }
}

func topLevelPart(pattern string) string {
	depth := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '[', '(':
			depth++
		case ']', ')':
			depth = max(depth-1, 0)
		case '/':
			if depth == 0 {
				return pattern[:i]
			}
		}
	}
	return pattern
}

type mainTB struct {
	testing.TB
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	cleanups []func()
	failed   bool
	held     strings.Builder
}

func newMainTB() *mainTB {
	ctx, cancel := context.WithCancel(context.Background())
	return &mainTB{ctx: ctx, cancel: cancel}
}

func (m *mainTB) do(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	<-done
}

func (m *mainTB) finish() {
	m.cancel()
	for {
		m.mu.Lock()
		if len(m.cleanups) == 0 {
			m.mu.Unlock()
			break
		}
		cleanup := m.cleanups[len(m.cleanups)-1]
		m.cleanups = m.cleanups[:len(m.cleanups)-1]
		m.mu.Unlock()
		m.do(cleanup)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failed {
		fmt.Fprint(os.Stderr, m.held.String())
	}
}

func (m *mainTB) write(text string) {
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.held.WriteString("TestMain: " + text)
}

func (m *mainTB) ArtifactDir() string { return m.TempDir() }

func (m *mainTB) Attr(key, value string) { m.Logf("attribute %s: %s", key, value) }

func (m *mainTB) Cleanup(cleanup func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanups = append(m.cleanups, cleanup)
}

func (m *mainTB) Error(args ...any) {
	m.Log(args...)
	m.Fail()
}

func (m *mainTB) Errorf(format string, args ...any) {
	m.Logf(format, args...)
	m.Fail()
}

func (m *mainTB) Fail() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failed = true
}

func (m *mainTB) FailNow() {
	m.Fail()
	runtime.Goexit()
}

func (m *mainTB) Failed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failed
}

func (m *mainTB) Fatal(args ...any) {
	m.Log(args...)
	m.FailNow()
}

func (m *mainTB) Fatalf(format string, args ...any) {
	m.Logf(format, args...)
	m.FailNow()
}

func (m *mainTB) Helper() {}

func (m *mainTB) Log(args ...any) { m.write(fmt.Sprintln(args...)) }

func (m *mainTB) Logf(format string, args ...any) { m.write(fmt.Sprintf(format, args...)) }

func (m *mainTB) Name() string { return "TestMain" }

func (m *mainTB) Setenv(key, value string) {
	previous, had := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		m.Fatalf("set %s: %v", key, err)
	}
	m.Cleanup(func() {
		if had {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func (m *mainTB) Chdir(dir string) {
	previous, err := os.Getwd()
	if err != nil {
		m.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		m.Fatal(err)
	}
	m.Cleanup(func() { _ = os.Chdir(previous) })
}

func (m *mainTB) Skip(args ...any) { m.Fatal(append([]any{"TestMain cannot skip:"}, args...)...) }

func (m *mainTB) SkipNow() { m.Fatal("TestMain cannot skip") }

func (m *mainTB) Skipf(format string, args ...any) {
	m.Fatalf("TestMain cannot skip: "+format, args...)
}

func (m *mainTB) Skipped() bool { return false }

func (m *mainTB) TempDir() string {
	dir, err := os.MkdirTemp("", "storeaudit-main-")
	if err != nil {
		m.Fatal(err)
	}
	m.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			m.Errorf("remove TestMain's directory %s: %v", dir, err)
		}
	})
	return dir
}

func (m *mainTB) Context() context.Context { return m.ctx }

// Deadline is the test binary's deadline (testwait.MainDeadline) less alarmSpare, plus testwait's
// margin, which a wait under m takes off again: the cluster's start gives up alarmSpare before the
// alarm, and so does the hub's context (testwait.Context), and with it each run's monitor reads.
func (m *mainTB) Deadline() (time.Time, bool) {
	end, bounded := testwait.MainDeadline()
	if !bounded {
		return end, false
	}
	return end.Add(testwait.Margin() - alarmSpare), true
}

func (m *mainTB) Output() io.Writer { return mainOutput{m} }

type mainOutput struct{ m *mainTB }

func (o mainOutput) Write(p []byte) (int, error) {
	o.m.write(string(p))
	return len(p), nil
}
