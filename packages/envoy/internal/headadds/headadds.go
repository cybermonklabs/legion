// Command headadds runs the check l-v-no-counters and its shutdown-state control.
// TestTheHeadAddsNoSeriesStateOrRequests compares what this pull request's head adds to the
// listener, Dispatch, the intake receiver and the daemon with its base. It runs by hand before a
// merge. The base is LEGION_BASE_SHA, or the merge base of HEAD and refs/remotes/origin/main.
//
// The command runs the test through testing.MainStart with testDeps, its own copy of the
// dependencies go test passes there, and testing.MainStart is outside the Go 1 compatibility
// promise: a Go release can change its signature or what testDeps must implement. The command
// takes a test binary's flags and fails as a test binary does when the test fails. Its
// -test.timeout is 75m unless its arguments set one. From the repository's root, all four
// programs, and the listener alone:
//
//	go -C packages/envoy run ./internal/headadds -test.v
//	go -C packages/envoy run ./internal/headadds -test.v -test.run '^TestTheHeadAddsNoSeriesStateOrRequests$/^listener$'
//
// -test.run '^TestTheHeadAddsNoSeriesStateOrRequests$/^<program>$' compares one program, where
// <program> is listener, dispatch, intake-receiver or daemon.
//
// The focused shutdown-state control runs without building any of those programs or their base.
// It needs no database; leave its test-server variables unset:
//
//	env -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_TEST_DATABASE_URL_FROM go -C packages/envoy run ./internal/headadds -test.v -test.run '^TestShutdownCensusStateIsRejected$' -test.timeout=2m
//
// For each program the test makes three runs, each on a NATS server of its own and each driving
// the same traffic, among it a send to a role that no session holds, which the listener and
// Dispatch make themselves and a companion listener makes in the intake receiver's and the
// daemon's runs: one at the base with ENVOY_ABSENCE_CENSUS=gke,envoy-hub, the setting that turns
// the absence census on there, one at the base with it unset, and one at the head with it set. The
// intake receiver refuses to start with a setting it does not read, so none of its runs is given
// it. The kept-lane sweep passes at a fixed phase of the wall clock's five-minute interval, so each
// listener run lasts 5m20s, which holds a pass however the run's start falls, and then until the
// listener has counted a pass on envoy_role_kept_sweep_passes_total, for at most another 5m20s: a
// listener that has counted none by then fails the run.
//
// The companion listener is test support, not a compared program. It is built once at the head for
// each program that runs it, as the daemon's Dispatch is, and runs with the same settings in each
// of the three runs, never the census setting. It connects to the run's server directly, not
// through the proxy that records the compared program's requests, and its log and status are its
// own. It starts, and the session that later claims the role gets its consumer, before the
// before-state snapshot. A run fails where that snapshot does not hold everything the companion
// made, or where its kept send, the claim of the role and the delivery of the kept message make a
// consumer, bucket or stream, since the comparison could not tell those from the program's. Its
// session's stand-in answers every frame at once, as the listener run's do, and a run in which the
// companion paused a relay or its stand-in got a probe fails.
//
// The daemon serves /metrics only on its GitHub quota exporter: its API answers /metrics 404, and
// a daemon run whose API answers otherwise fails. Each daemon run sets
// LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR=127.0.0.1:0, reads the address the daemon logs, a port
// apart from its API's, and waits there for a quota sample. The daemon's stand-in GitHub answers
// every request with the same quota headers in each run, so the exporter serves samples for the
// installation its token command names, and a daemon run whose /metrics holds no sample fails.
//
// Each run's process stops as a clean stop does, or the run fails: at the run's end the test sends
// it SIGTERM, and it exits within 30 seconds with status 0 or by that SIGTERM. The listener's
// ordered stop exits with status 1, as its exit on a fatal error does, so a listener run passes
// only with status 1 and the line that ordered stop logs, "received signal, shutting down".
//
// Resource and census-key snapshots are taken before the stop and after the process exits, on the
// same isolated server. They detect surviving writes, not a transient write later deleted.
//
// The head passes when:
//   - every run's /metrics answers 200, and the head's serves the first run's series names less
//     every envoy_absence_census_ name, with none added;
//   - before stop and after exit, it makes no consumer, bucket or stream the first run does not,
//     each made-up name replaced by its kind, and holds no envoy-stream-census consumer or
//     envoy_census bucket; it sends no JetStream API request the first run does not;
//   - it sends no direct get of the notification stream, and as many stored-message gets of it
//     that ask by sequence as the second run, by the sequence alone or with the next_by_subj that
//     every message matches (>), as Dispatch's reads of role expiry notices do;
//   - its standard error holds an envoy.mark line with its program's stamp;
//   - for the listener, neither snapshot holds a key under census. in envoy_known_sessions, the
//     absence producer's records, where the first run's pre-stop snapshot holds one, so the
//     comparison distinguishes a producer that writes; the first run also serves an
//     envoy_absence_census_ series, which shows the base's metrics list includes those names
//     (presence of those series alone does not distinguish producer-on from producer-off).
//
// The count of stored-message gets leaves out those that ask by any other subject (next_by_subj,
// last_by_subj), since the kept-lane sweep asks by subject and runs at fixed times of the wall
// clock. So a new reader that asks by such a subject passes that count.
//
// Its go build of each program at the head inherits the environment, so GOFLAGS=-overlay=<file>
// builds the head with the files that overlay replaces.
//
// The Dispatch and daemon runs each take a database of their own from the test server
// DISPATCH_TEST_DATABASE_URL names, and at most two of the command's processes hold connections
// there at once: the daemon's run starts a Dispatch beside it.
package main

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testwait"
)

const defaultTimeout = 75 * time.Minute

func main() {
	if len(os.Args) > 1 && os.Args[1] == shutdownWriterCommand {
		os.Exit(runShutdownCensusWriter(os.Args[2:]))
	}
	m := testing.MainStart(testDeps{}, []testing.InternalTest{
		{Name: "TestTheHeadAddsNoSeriesStateOrRequests", F: TestTheHeadAddsNoSeriesStateOrRequests},
		{Name: "TestShutdownCensusStateIsRejected", F: TestShutdownCensusStateIsRejected},
		{Name: "TestAReadOfEverySubjectAsksBySequence", F: TestAReadOfEverySubjectAsksBySequence},
	}, nil, nil, nil)
	if err := flag.Set("test.timeout", defaultTimeout.String()); err != nil {
		panic("headadds: set the default -test.timeout: " + err.Error())
	}
	os.Exit(storetest.RunProcesses(2, 1, func(int) int { return testwait.Run(m) }, false))
}

type program struct {
	name        string
	module, pkg string
	siblings    []string
	sessions    []string
	setup       func(t *testing.T, root string)
	closed      bool
	stopStatus  int
	stopLine    string
	provision   func(t *testing.T, r *run)
	drive       func(t *testing.T, r *run, binary string) (*process, string)
	check       func(t *testing.T, first, second, head observation)
}

func programs() []program {
	return []program{listenerProgram(), dispatchProgram(), receiverProgram(), daemonProgram()}
}

func TestTheHeadAddsNoSeriesStateOrRequests(t *testing.T) {
	root := checkoutRoot(t)
	base := baseCommit(t, root)
	t.Logf("the base is %s", base)
	builds := t.TempDir()
	source := baseSource(t, root, base, builds)
	for _, p := range programs() {
		t.Run(p.name, func(t *testing.T) {
			started := time.Now()
			defer func() { t.Logf("%s: the subtest took %s", p.name, time.Since(started).Round(time.Second)) }()
			baseBuilt := baseBinary(t, source, builds, p)
			headBuilt := headBinary(t, root, p)
			if p.setup != nil {
				p.setup(t, root)
			}
			var first, second, head observation
			for _, step := range []struct {
				kind   runKind
				binary string
				into   *observation
			}{{censusOn, baseBuilt, &first}, {censusOff, baseBuilt, &second}, {headRun, headBuilt, &head}} {
				if !t.Run(step.kind.label, func(t *testing.T) { *step.into = p.observe(t, step.kind, step.binary) }) {
					t.FailNow()
				}
			}
			compare(t, p.name, first, second, head)
			if p.check != nil {
				p.check(t, first, second, head)
			}
		})
	}
}

func (p program) observe(t *testing.T, kind runKind, binary string) observation {
	t.Helper()
	started := time.Now()
	if p.closed && kind.census {
		kind.census = false
		t.Logf("%s refuses to start with a setting it does not read, so this run does not give it %s", p.name, censusSetting)
	}
	r := newRun(t, kind, p.sessions...)
	p.provision(t, r)
	r.before = r.state(t)
	process, metrics := p.drive(t, r, binary)
	o := r.observe(t, p, process, metrics, started)
	t.Logf("%s, %s: %s; %d series; made %q; %d request subjects, %d stored-message gets of the stream by sequence alone, %d direct gets of it; census keys %q; %d marks; /metrics answered %d",
		p.name, kind.label, o.took.Round(time.Second), len(o.series), o.made, len(o.requests), o.sequenceGets, o.directGets, o.censusKeys, len(o.marks), o.status)
	t.Logf("%s, %s: after exit, made %q; held %q; census keys %q",
		p.name, kind.label, o.madeAfterExit, o.heldAfterExit, o.censusKeysAfterExit)
	t.Logf("%s, %s: the requests it sent:\n%s", p.name, kind.label, counted(o.requests))
	t.Logf("%s, %s: its %d stored-message gets, each with the fields its body names:\n%s", p.name, kind.label, len(o.gets), strings.Join(o.gets, "\n"))
	return o
}

func compare(t *testing.T, program string, first, second, head observation) {
	t.Helper()
	want := slices.DeleteFunc(slices.Clone(first.series), absenceSeries)
	if census := slices.DeleteFunc(slices.Clone(head.series), func(name string) bool { return !absenceSeries(name) }); len(census) > 0 {
		t.Errorf("%s: the head serves the absence census's series %q", program, census)
	}
	if added := notIn(head.series, want); len(added) > 0 {
		t.Errorf("%s: the head serves series that the first run's, less its absence census series, do not hold: %q", program, added)
	}
	if missing := notIn(want, head.series); len(missing) > 0 {
		t.Errorf("%s: the head does not serve series of the first run's, less its absence census series: %q", program, missing)
	}
	compareState(t, program, first.made, head.made, head.held)
	compareState(t, program+" after exit", first.madeAfterExit, head.madeAfterExit, head.heldAfterExit)
	var sent []string
	for subject := range head.requests {
		if first.requests[subject] == 0 {
			sent = append(sent, subject)
		}
	}
	if len(sent) > 0 {
		slices.Sort(sent)
		t.Errorf("%s: the head sends JetStream API requests the first run does not: %q\nthe first run's:\n%s", program, sent, counted(first.requests))
	}
	if head.directGets != 0 {
		t.Errorf("%s: the head sends %d direct gets of the notification stream, want none", program, head.directGets)
	}
	if head.sequenceGets != second.sequenceGets {
		t.Errorf("%s: the head sends %d stored-message gets of the notification stream that ask by sequence, the second run %d", program, head.sequenceGets, second.sequenceGets)
	}
	if len(head.marks) == 0 {
		t.Errorf("%s: the head's standard error holds no envoy.mark line with the %s stamp", program, program)
	} else {
		t.Logf("%s: the head's first mark: %s", program, head.marks[0])
	}
}

func compareState(t *testing.T, program string, firstMade, headMade, headHeld []string) {
	t.Helper()
	if added := notIn(headMade, firstMade); len(added) > 0 {
		t.Errorf("%s: the head makes what the first run does not: %q (the first run makes %q)", program, added, firstMade)
	}
	for _, held := range headHeld {
		if strings.HasPrefix(held, "consumer ") && strings.HasSuffix(held, " "+streamCensusConsumer) || held == "bucket "+streamCensusBucket {
			t.Errorf("%s: the head's server holds %s, the stream census's", program, held)
		}
	}
}

func absenceSeries(name string) bool { return strings.HasPrefix(name, "envoy_absence_census_") }
