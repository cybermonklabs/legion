//go:build headadds

// Package headadds holds TestTheHeadAddsNoSeriesStateOrRequests, which compares what this pull
// request's head adds to the listener, Dispatch, the intake receiver and the daemon with its base:
// three runs of each program, each on a NATS server of its own, one at the base with the absence
// census on, one at the base with it off and one at the head with the setting that turned it on.
// Each run drives the same traffic, and the test holds the head to the first two runs: no metric
// series, no consumer, bucket or stream and no JetStream API request the base did not have.
//
// Every file of the package builds only with the tag headadds, so a go test of the module's
// packages runs none of it: it runs by hand, with -tags headadds and LEGION_BASE_SHA naming the
// base.
package headadds

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testwait"
)

// The Dispatch and daemon runs each take a database of their own from the test server
// DISPATCH_TEST_DATABASE_URL names, and at most two of the test's processes hold connections there
// at once: the daemon's run starts a Dispatch beside it.
func TestMain(m *testing.M) {
	os.Exit(storetest.RunProcesses(2, 1, func(int) int { return testwait.Run(m) }, false))
}

// program is one of the programs the test runs, and how a run of it starts, provisions and drives
// it.
type program struct {
	// name is the program's name in its event lines' stamp, and its binary's unless binary names
	// the binary.
	name, binary string
	// module is the directory of its Go module in the checkout, and pkg its main package there.
	module, pkg string
	siblings    []string
	// sessions are the session ids its traffic registers, which its observations replace by
	// their kind.
	sessions []string
	// setup, where set, builds what every run of the program shares from the checkout at root,
	// once for the subtest.
	setup func(t *testing.T, root string)
	// closed says the program refuses to start with a setting it does not read, at the base and at
	// the head alike, so no run gives it censusSetting, which only the listener reads.
	closed bool
	// provision sets up the run's server as a deployment's is before the program starts.
	provision func(t *testing.T, r *run)
	// drive starts the program at binary on the run's server, through its proxy, drives the run's
	// traffic and answers the process and the URL of its /metrics, "" for a program that serves
	// none.
	drive func(t *testing.T, r *run, binary string) (*process, string)
	// check holds the three runs to what the check asks of this program alone, beside compare.
	check func(t *testing.T, first, second, head observation)
}

func (p program) file() string {
	if p.binary != "" {
		return p.binary
	}
	return p.name
}

// programs are the four programs the check runs.
func programs() []program {
	return []program{listenerProgram(), dispatchProgram(), receiverProgram(), daemonProgram()}
}

// The check l-v-no-counters: for each program, three runs, each on a NATS server of its own (one
// at the base with ENVOY_ABSENCE_CENSUS=gke,envoy-hub, one at the base with it unset, one at the
// head with it set), each driving the same traffic, a kept role send among it. The head passes
// when it serves the first run's series names, less every envoy_absence_census_ name and with none
// added; makes no consumer, bucket or stream and sends no JetStream API request the first run did
// not, each made-up name replaced by its kind; holds no envoy-stream-census consumer and no census
// bucket; sends no direct get of the notification stream and as many stored-message gets of it
// that ask by sequence alone as the second run; and writes one envoy.mark line with its program's
// stamp. The listener's subtest also holds the head, which starts with the setting, to no record
// of the absence producer.
func TestTheHeadAddsNoSeriesStateOrRequests(t *testing.T) {
	root := testcheckout.In(t, filepath.Join("..", "..", "..", ".."))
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

// observe makes one run of kind of p's binary: the run's server and proxy, its fixtures, the
// program and its traffic, and then what the run shows.
func (p program) observe(t *testing.T, kind runKind, binary string) observation {
	t.Helper()
	started := time.Now()
	if p.closed && kind.census {
		kind.census = false
		t.Logf("%s refuses to start with a setting it does not read, so this run does not give it %s", p.name, censusSetting)
	}
	r := newRun(t, kind, p.sessions...)
	p.provision(t, r)
	before := r.state(t)
	process, metrics := p.drive(t, r, binary)
	o := r.observe(t, p.name, process, metrics, before, started)
	t.Logf("%s, %s: %s; %d series; made %q; %d request subjects, %d stored-message gets of the stream by sequence alone, %d direct gets of it; census keys %q; %d marks",
		p.name, kind.label, o.took.Round(time.Second), len(o.series), o.made, len(o.requests), o.sequenceGets, o.directGets, o.censusKeys, len(o.marks))
	t.Logf("%s, %s: the requests it sent:\n%s", p.name, kind.label, counted(o.requests))
	return o
}

// compare holds the head's run of program to the base's two, as the check's pass says for every
// program.
func compare(t *testing.T, program string, first, second, head observation) {
	t.Helper()
	if head.served != first.served {
		t.Errorf("%s: the first run serves /metrics %t, the head %t", program, first.served, head.served)
	}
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
	if added := notIn(head.made, first.made); len(added) > 0 {
		t.Errorf("%s: the head makes what the first run does not: %q (the first run makes %q)", program, added, first.made)
	}
	for _, held := range head.held {
		if strings.HasPrefix(held, "consumer ") && strings.HasSuffix(held, " "+streamCensusConsumer) || held == "bucket "+streamCensusBucket {
			t.Errorf("%s: the head's server holds %s, the stream census's", program, held)
		}
	}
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
		t.Errorf("%s: the head sends %d stored-message gets of the notification stream that ask by sequence alone, the second run %d", program, head.sequenceGets, second.sequenceGets)
	}
	if len(head.marks) == 0 {
		t.Errorf("%s: the head's standard error holds no envoy.mark line with the %s stamp", program, program)
	} else {
		t.Logf("%s: the head's first mark: %s", program, head.marks[0])
	}
}

// absenceSeries reports whether name is one of the absence census's series.
func absenceSeries(name string) bool { return strings.HasPrefix(name, "envoy_absence_census_") }
