//go:build unix

package testnats

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stalledServer = "0x2ac1528eb008"
	stalledStream = "0x2ac150a4af08"

	shuttingDown = `goroutine 16394 [sync.WaitGroup.Wait]:
sync.runtime_SemacquireWaitGroup(0x2d24560?, 0x8?)
	GOROOT/src/runtime/sema.go:114 +0x2e
sync.(*WaitGroup).Wait(0x2ac150a4b360)
	GOROOT/src/sync/waitgroup.go:206 +0x85
github.com/nats-io/nats-server/v2/server.(*stream).stopMonitoring(0x2ac150a4af08)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/stream.go:9830 +0x8c
github.com/nats-io/nats-server/v2/server.(*stream).stop(0x2ac150a4af08, 0x0, 0x0)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/stream.go:8910 +0x727
github.com/nats-io/nats-server/v2/server.(*jsAccount).delete(0x2ac153a88100)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream.go:2726 +0x298
github.com/nats-io/nats-server/v2/server.(*jetStream).disableJetStream(0x2ac1525802c0, 0x2ac153a88100)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream.go:2116 +0x7e
github.com/nats-io/nats-server/v2/server.(*Account).removeJetStream(0x2ac152a94908)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream.go:2103 +0x9b
github.com/nats-io/nats-server/v2/server.(*Server).shutdownJetStream(0x2ac1528eb008)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream.go:1120 +0x3df
github.com/nats-io/nats-server/v2/server.(*Server).Shutdown(0x2ac150bcdfd0?)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/server.go:3432 +0x505
github.com/sjawhar/envoy/internal/testnats.(*Server).stopBy.func1()
	packages/envoy/internal/testnats/nats.go:369 +0x4c
created by github.com/sjawhar/envoy/internal/testnats.(*Server).stopBy in goroutine 13421
	packages/envoy/internal/testnats/nats.go:367 +0x11d`

	signalling = `goroutine 14924 [select] {account: "$SYS", type: metaleader}:
github.com/nats-io/nats-server/v2/server.(*stream).signalConsumersLoop(0x2ac150a4af08)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/stream.go:8504 +0x12a
created by github.com/nats-io/nats-server/v2/server.(*Account).addStreamWithAssignmentAndMode in goroutine 13552
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/stream.go:1072 +0x1b5f`

	catchingUp = `goroutine 14929 [select] {account: STORE, stream: ENVOY_NOTIFICATIONS, type: stream}:
github.com/nats-io/nats-server/v2/server.(*stream).processSnapshot(0x2ac150a4af08, 0x2ac1507fecd0, 0x2)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream_cluster.go:14354 +0xd05
github.com/nats-io/nats-server/v2/server.(*jetStream).applyStreamEntries(0x2ac1525802c0, 0x2ac150a4af08, {0x222cf98, 0x2ac151b5fc08}, 0x2ac150858380, 0x0, 0x2ac153a19cd8)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream_cluster.go:6111 +0x525
github.com/nats-io/nats-server/v2/server.(*jetStream).monitorStream.func14()
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream_cluster.go:4724 +0x529
github.com/nats-io/nats-server/v2/server.(*jetStream).monitorStream(0x2ac1525802c0, 0x2ac150a4af08, 0x2ac1505de840, 0x0)
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream_cluster.go:4831 +0x1d9c
github.com/nats-io/nats-server/v2/server.(*jetStream).processClusterCreateStream.func1()
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/jetstream_cluster.go:7356 +0x25
github.com/nats-io/nats-server/v2/server.(*Server).startGoRoutine.func1()
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/server.go:4935 +0x32
created by github.com/nats-io/nats-server/v2/server.(*Server).startGoRoutine in goroutine 13552
	external/gazelle++go_deps+com_github_nats_io_nats_server_v2/server/server.go:4933 +0x139`
)

func rewritten(t *testing.T, stack, from, to string) string {
	t.Helper()
	if !strings.Contains(stack, from) {
		t.Fatalf("the stack holds no %q to rewrite:\n%s", from, stack)
	}
	return strings.ReplaceAll(stack, from, to)
}

func TestOnlyTheKnownStallOfTheStoppedServerIsExcused(t *testing.T) {
	t.Parallel()
	const frames = "github.com/nats-io/nats-server/v2/server."
	const otherServer, otherStream = "0x2ac1528ec008", "0x2ac150a4b808"
	apart := func(stack, caller string) string {
		return rewritten(t, stack, frames+caller+"(", "\ngoroutine 17000 [select]:\n"+frames+caller+"(")
	}
	_, callers, found := strings.Cut(shuttingDown, frames+"(*Server).shutdownJetStream(")
	if !found {
		t.Fatal("the real stack holds no shutdownJetStream frame")
	}
	shuttingDownElsewhere := "goroutine 16394 [select]:\n" + frames + "(*Server).shutdownJetStream(" + callers

	for _, row := range []struct {
		name    string
		atEnd   bool
		server  string
		stacks  []string
		excused bool
	}{
		{"the real stall at the end of a test", true, stalledServer, []string{shuttingDown, signalling, catchingUp}, true},
		{"the real stall with its two goroutines in the other order", true, stalledServer, []string{catchingUp, signalling, shuttingDown}, true},
		{"the real stall in the middle of a test", false, stalledServer, []string{shuttingDown, signalling, catchingUp}, false},
		{"the real stall in the stop function of StartUnbound", false, stalledServer, []string{shuttingDown, signalling, catchingUp}, false},
		{"the real stall of one server while another is stopped", true, otherServer, []string{shuttingDown, signalling, catchingUp}, false},
		{"a shutdown that waits elsewhere while the stream catches up", true, stalledServer, []string{shuttingDownElsewhere, signalling, catchingUp}, false},
		{"stopMonitoring with no processSnapshot", true, stalledServer, []string{shuttingDown, signalling}, false},
		{"processSnapshot with no shutdown", true, stalledServer, []string{signalling, catchingUp}, false},
		{"no stall", true, stalledServer, []string{signalling}, false},
		{"the two frames on different streams", true, stalledServer,
			[]string{shuttingDown, signalling, rewritten(t, catchingUp, stalledStream, otherStream)}, false},
		{"a stream address Go marks as possibly stale in both frames", true, stalledServer,
			[]string{rewritten(t, shuttingDown, stalledStream, stalledStream+"?"), rewritten(t, catchingUp, stalledStream, stalledStream+"?")}, false},
		{"a nil stream in both frames", true, stalledServer,
			[]string{rewritten(t, shuttingDown, stalledStream, "0x0"), rewritten(t, catchingUp, stalledStream, "0x0")}, false},
		{"elided arguments in both frames", true, stalledServer,
			[]string{
				rewritten(t, shuttingDown, "stopMonitoring("+stalledStream+")", "stopMonitoring(...)"),
				rewritten(t, catchingUp, "processSnapshot("+stalledStream+", 0x2ac1507fecd0, 0x2)", "processSnapshot(...)"),
			}, false},
		{"a server address Go marks as possibly stale", true, stalledServer,
			[]string{rewritten(t, shuttingDown, stalledServer, stalledServer+"?"), catchingUp}, false},
		{"stopMonitoring on another goroutine than shutdownJetStream", true, stalledServer,
			[]string{apart(shuttingDown, "(*Server).shutdownJetStream"), catchingUp}, false},
		{"processSnapshot on another goroutine than monitorStream", true, stalledServer,
			[]string{shuttingDown, apart(catchingUp, "(*jetStream).monitorStream")}, false},
		{"JetStream disabled on a server that is not shutting down", true, stalledServer,
			[]string{rewritten(t, shuttingDown, "(*Server).Shutdown(", "(*Server).disableJetStream("), catchingUp}, false},
	} {
		stacks := strings.Join(row.stacks, "\n\n") + "\n"
		if got := knownShutdownStall(row.atEnd, row.server, stacks); got != row.excused {
			t.Errorf("%s: excused %t, want %t", row.name, got, row.excused)
		}
	}
}

func TestOnlyAStopAtTheEndOfTestsExcusesTheKnownStall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		start   func(*testing.T, *shutdownDiagnosticTB) (server *Server, stop func() (failed bool))
		excused bool
	}{
		{"the cleanup of a test", func(t *testing.T, recorder *shutdownDiagnosticTB) (*Server, func() bool) {
			server := start(t, "", nil)
			return server, func() bool {
				server.cleanup(recorder)
				return recorder.failed
			}
		}, true},
		{"the end of the tests that share a server", func(_ *testing.T, recorder *shutdownDiagnosticTB) (*Server, func() bool) {
			shared := &sharedTB{TB: recorder, report: &recorder.output}
			server := start(shared, "", nil)
			return server, func() bool {
				shared.endOfTests = true
				shared.runAfterTests()
				return shared.failed
			}
		}, true},
		{"the stop function of StartUnbound", func(_ *testing.T, recorder *shutdownDiagnosticTB) (*Server, func() bool) {
			server, stop := StartUnbound(recorder)
			return server, func() bool { return stop() != nil }
		}, false},
		{"a stop in the middle of a test", func(t *testing.T, recorder *shutdownDiagnosticTB) (*Server, func() bool) {
			server := start(t, "", nil)
			return server, func() bool {
				server.Stop(recorder)
				return recorder.failed
			}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := &shutdownDiagnosticTB{sharedTB: &sharedTB{TB: t}}
			recorder.report = &recorder.output
			server, stop := row.start(t, recorder)
			srv := server.natsServer()
			address := fmt.Sprintf("%p", srv)
			log := &shutdownLogHold{Logger: srv.Logger(), entered: make(chan struct{}), release: make(chan struct{})}
			srv.SetLoggerV2(log, false, false, false)
			var logged strings.Builder
			server.stallLog = &logged
			stacks := rewritten(t, shuttingDown, stalledServer, address) + "\n\n" + catchingUp + "\n"
			server.stacks = func() string { return stacks }

			recorder.deadline = time.Now().Add(100 * time.Millisecond)
			failed := stop()
			close(log.release)
			down := make(chan struct{})
			go func() {
				defer close(down)
				srv.WaitForShutdown()
			}()
			testwait.Receive(t, "the held NATS shutdown to finish", down)

			if failed == row.excused {
				t.Errorf("the stop failed its test: %t, want %t", failed, !row.excused)
			}
			if !row.excused {
				if logged.Len() != 0 {
					t.Errorf("the stop logged %q as an excused stall, want nothing", logged.String())
				}
				return
			}
			if logged.String() != excusedStall+"\n" {
				t.Errorf("the stop logged %q, want the one line %q", logged.String(), excusedStall)
			}
			for _, want := range []string{server.StoreDir(), "shutdown diagnostics (nats-server " + address + ")"} {
				if !strings.Contains(recorder.output.String(), want) {
					t.Errorf("the output of the excused stall does not contain %q:\n%s", want, &recorder.output)
				}
			}
		})
	}
}

func parkUntil(parked *sync.WaitGroup, release <-chan struct{}) {
	parked.Done()
	<-release
}

func TestGoroutineStacksHoldEveryGoroutine(t *testing.T) {
	t.Parallel()
	const goroutines = 4000
	const firstBuffer = 1 << 20
	release := make(chan struct{})
	defer close(release)
	var parked sync.WaitGroup
	parked.Add(goroutines)
	for range goroutines {
		go parkUntil(&parked, release)
	}
	parked.Wait()
	stacks := goroutineStacks()
	if len(stacks) <= firstBuffer {
		t.Fatalf("the stacks take %d bytes, want more than the first buffer's %d: this test needs a dump that outgrows it", len(stacks), firstBuffer)
	}
	if got := strings.Count(stacks, "internal/testnats.parkUntil("); got != goroutines {
		t.Errorf("the stacks show %d parked goroutines, want %d", got, goroutines)
	}
}

func stallExceptionHolds(goMod []byte) error {
	const upstream = "github.com/nats-io/nats-server/v2"
	parsed, err := modfile.Parse("go.mod", goMod, nil)
	if err != nil {
		return err
	}
	var linked []module.Version
	for _, require := range parsed.Require {
		if require.Mod.Path == upstream {
			linked = append(linked, require.Mod)
		}
	}
	for _, replace := range parsed.Replace {
		if replace.Old.Path == upstream {
			linked = append(linked, replace.New)
		}
	}
	stock := module.Version{Path: upstream, Version: "v2.15.4"}
	firstCut := module.Version{Path: "github.com/sjawhar/nats-server/v2", Version: "v2.0.0-20261221025907-9e6ca93e0c1f"}
	if slices.Equal(linked, []module.Version{stock}) || slices.Equal(linked, []module.Version{stock, firstCut}) {
		return nil
	}
	return fmt.Errorf("go.mod links nats-server as %v, which is not known to have the shutdown stall that a cleanup excuses: delete knownShutdownStall, its use in stopBy and this file, or accept that version here only where it is shown to lack the fix, commit 747585396082 of github.com/sjawhar/nats-server", linked)
}

func TestTheLinkedServerHasTheStallACleanupExcuses(t *testing.T) {
	t.Parallel()
	goMod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if err := stallExceptionHolds(goMod); err != nil {
		t.Error(err)
	}
}

func TestTheStallExceptionHoldsForNoOtherServer(t *testing.T) {
	t.Parallel()
	const stock = "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\nrequire (\n\tgithub.com/nats-io/nats-server/v2 v2.15.4\n\tgithub.com/nats-io/nkeys v0.5.1\n)\n"
	const replace = "\nreplace github.com/nats-io/nats-server/v2 => "
	for _, row := range []struct {
		name  string
		goMod string
		holds bool
	}{
		{"stock v2.15.4", stock, true},
		{"the fork's first cut", stock + replace + "github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f\n", true},
		{"the fork's release with the fix", stock + replace + "github.com/sjawhar/nats-server/v2 v2.0.0-20261226185450-3bf5e0eaa86a\n", false},
		{"a cut of the fork nobody has read", stock + replace + "github.com/sjawhar/nats-server/v2 v2.0.0-20270102030405-0123456789ab\n", false},
		{"the first cut's version in another fork", stock + replace + "github.com/example/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f\n", false},
		{"a copy on disk", stock + replace + "../nats-server\n", false},
		{"a later stock release", strings.Replace(stock, "v2.15.4", "v2.15.5", 1), false},
		{"no nats-server", strings.Replace(stock, "\tgithub.com/nats-io/nats-server/v2 v2.15.4\n", "", 1), false},
		{"a go.mod that does not parse", stock + replace + "\n", false},
	} {
		if err := stallExceptionHolds([]byte(row.goMod)); (err == nil) != row.holds {
			t.Errorf("%s: the exception holds %t (%v), want %t", row.name, err == nil, err, row.holds)
		}
	}
}
