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

// shardClusters are the clusters runShard started for the process's runs, none where it started
// none: the first holds an account for each run, and each later one for each run of a test that
// runs that many at once (topLevel.clusters).
var shardClusters []*cluster

// binaryBegan is when the test binary's package began, before TestMain: runShard reports how long
// after it the clusters' start began.
var binaryBegan = time.Now()

// clusterOfShard is the first of shardClusters, on which t's run takes an account of its own.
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

// runShard starts the process's clusters before run, the process's tests, and stops them after
// them, so no test case waits for a cluster's start or its first meta leader. A test makes its runs
// one at a time on the first cluster, but the first hub's pair with and without the added settings,
// which runs its two at once, each on a cluster of its own (topLevel.clusters): runs on one cluster
// never overlap, since calloutd's queue group lets one run's calloutd place another run's process.
// So the first cluster holds a run account for each run the top-level tests of topLevels that
// -test.run and -test.skip select make, each run of the -test.count, and the second one for each
// such pair; each run takes its own (cluster.account), and the clusters start together. Each target
// runs one test (BUILD.bazel), so its process holds the accounts of that test's runs alone. It
// starts none under -test.list, which runs no test, or where -test.run and -test.skip leave no such
// test to run, as in the targets of the tests that make no run. harness is the Main the tests also
// need (storetest.Run), which does its own setup before run, Dispatch's database template among it:
// the clusters start beside that setup, and run waits for them; where no test the process runs
// starts Dispatch's program, runShard leaves the database out (databaseLeftOut), so harness makes no
// template. A start that fails ends the process with no test run, its log on stderr; one that
// succeeds writes to stderr, for each cluster, when it was ready, how long after the binary began
// its start began, and how long its start and its election took, which the test's log keeps where
// the test passes too.
func runShard(harness func(run func() int) int, run func() int) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	if flag.Lookup("test.list").Value.String() != "" {
		return harness(run)
	}
	main := newMainTB()
	var tests []topLevel
	main.do(func() { tests = selected(topLevels(main, register(main))) })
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
	began := time.Now()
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
			fmt.Fprintf(os.Stderr, "storeaudit: the cluster %s with %d run accounts was ready by %s, %s after the clusters' start began, which began %s after the test binary did; its members elected their meta leader %s after they were ready%s\n",
				c.name, accounts[i], time.Now().UTC().Format(time.RFC3339Nano), time.Since(began).Round(time.Millisecond), began.Sub(binaryBegan).Round(time.Millisecond), c.Elected.Round(time.Millisecond), fresh)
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

// databaseLeftOut is whether runShard left Dispatch's test database out of the process, as no test
// it runs starts Dispatch's program (topLevel.dispatch): storetest.Run then makes no template, which
// takes seconds on the target's Postgres server.
var databaseLeftOut bool

// alarmSpare is how long before the test binary's alarm each wait of a run gives up (late), and the
// cluster's monitor reads with them (mainTB.Deadline), in place of testwait's margin, a quarter of
// the binary's timeout, 13 s of a target's 60 s: a run's windows end that close to the alarm, and
// its stop, drain, reads and judgments come after them. Once one gives up, what is left is its
// failure's log, so the test still ends before the alarm, which would end it with a stack dump in
// place of the wait it names.
const alarmSpare = 5 * time.Second

// late is a test whose waits give up alarmSpare before the test binary's alarm, rather than
// testwait's margin before it. Each scenario's helper takes its test as one once, and a subtest's
// run takes its subtest as one, so no wait gives up later than that.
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

// countFlag is -test.count: how many times go test runs each test.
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

// selected are those of tests that -test.run and -test.skip leave to run, as go test matches a
// top-level test's name: by the part of each pattern before its first slash outside brackets and
// parentheses. A pattern that does not compile selects every test, and go test reports it.
func selected(tests []topLevel) []topLevel {
	run := regexp.MustCompile("")
	if pattern := topLevelPart(flag.Lookup("test.run").Value.String()); pattern != "" {
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return tests
		}
		run = compiled
	}
	var skip *regexp.Regexp
	if pattern := flag.Lookup("test.skip").Value.String(); pattern != "" && topLevelPart(pattern) == pattern {
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return tests
		}
		skip = compiled
	}
	return slices.DeleteFunc(tests, func(test topLevel) bool {
		name := "Test" + test.name
		return !run.MatchString(name) || (skip != nil && skip.MatchString(name))
	})
}

// topLevelPart is pattern up to its first slash outside brackets and parentheses, the part go test
// matches a top-level test's name against.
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

// mainTB stands in for a test while TestMain starts the process's cluster (runShard) and stops it
// after the tests: the hub's helpers take a test, and none runs then. Its cleanups run once the
// tests have ended (finish), a Fatal ends the goroutine that called it (do), its failure fails the
// process, and its log reaches stderr at the end, where it failed: a test that fails logs the
// members' output of its own run (cluster.account), and the members' whole output, which the hub
// logs as it stops, would print each run's again. The testing.TB it embeds is nil, there only to
// make mainTB one: mainTB has each method of the interface itself.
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

// do runs f on a goroutine of its own, which a Fatal of m ends, and returns once f has returned or
// ended.
func (m *mainTB) do(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	<-done
}

// finish ends m's context and runs its cleanups, the last registered first, each through do, then
// writes the log m held where it failed.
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

// mainOutput is m's log as an io.Writer.
type mainOutput struct{ m *mainTB }

func (o mainOutput) Write(p []byte) (int, error) {
	o.m.write(string(p))
	return len(p), nil
}
