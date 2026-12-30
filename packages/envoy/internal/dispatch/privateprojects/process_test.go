//go:build unix

package privateprojects

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	lostLine   = "dispatch: a private project's entry was lost from the private-projects bucket"
	firstQuiet = 2 * natsgrant.PrivateProjectsCopiesEvery
)

type dispatchProcess struct {
	*Writer
	logs *logtest.Buffer
}

func newLiveRig(t *testing.T) *countRig {
	t.Helper()
	r := newCountRig(t)
	r.rig = newPublicRig(t)
	return r
}

func (r *countRig) startProcess(t *testing.T, name string) *dispatchProcess {
	t.Helper()
	logs := &logtest.Buffer{}
	t.Cleanup(func() { t.Logf("the process %q logged:\n%s", name, logs.String()) })
	p := &dispatchProcess{Writer: r.process(t, logs), logs: logs}
	p.Bucket = r.connect(t, name)
	p.Logger = slog.New(logging.NewCloudHandler(logs))
	config := r.config
	config.DB, config.Bucket, config.Logger = r.database.Pool, p.Bucket, p.Logger
	p.Count = NewCount(config)
	p.Count.lockWait = time.Minute
	p.Count.copies = func(context.Context) (envoybus.PrivateProjectsCopies, error) { return r.answer(r.at()) }
	return p
}

func (p *dispatchProcess) logged(line string) int { return strings.Count(p.logs.String(), line) }

func (p *dispatchProcess) reads(r *rig) { p.DB, p.Count.config.DB = r.database.Pool, r.database.Pool }

func (r *countRig) counting(t *testing.T, processes ...*dispatchProcess) (began time.Duration) {
	t.Helper()
	r.setVisibility(t, "ONE", model.ProjectPrivate)
	r.report(t)
	for _, p := range processes {
		p.pass(t.Context())
	}
	return r.at() + firstQuiet
}

func (r *countRig) live(t *testing.T, until time.Duration, processes ...*dispatchProcess) {
	t.Helper()
	const passEvery, lastPasses = 30 * time.Second, 10 * time.Second
	for r.at() < until {
		r.clock.Advance(natsgrant.PrivateProjectsCopiesEvery)
		for _, p := range processes {
			p.Count.askServers(t.Context())
		}
		if r.at()%passEvery != 0 && until-r.at() > lastPasses {
			continue
		}
		for _, p := range processes {
			p.pass(t.Context())
		}
		require.Equal(t, "private", r.visibility(t, "ONE"), "an outsider sees the project at %s", r.at())
	}
	require.Equal(t, until, r.at(), "control: the questions' steps do not meet the time asked for")
}

func (r *countRig) requirePrivateFirstAt(t *testing.T, ends time.Duration, processes ...*dispatchProcess) {
	t.Helper()
	r.live(t, ends-natsgrant.PrivateProjectsCopiesEvery, processes...)
	r.requireGoingPrivate(t)
	r.live(t, ends, processes...)
	require.Contains(t, r.newestRow(t, "ONE"), " committed")
}

func TestALostEntryBeginsTheWholeWaitAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		lost    time.Duration
		private bool
	}{
		{"it is lost at minute 29", 29 * time.Minute, false},
		{"it is lost after private", 31 * time.Minute, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t)
			p := r.startProcess(t, "writer")
			r.live(t, r.counting(t, p)+row.lost, p)
			require.Zero(t, p.logged(lostLine), "a fresh click writes the line of a lost entry")
			before, ends := r.newestRow(t, "ONE"), r.at()+envoyWait
			r.loseEntry(t, "ONE")
			p.pass(t.Context())
			if row.private {
				require.Contains(t, before, " committed", "control: the project was private")
				require.NotEqual(t, before, r.newestRow(t, "ONE"))
				r.report(t)
				ends += firstQuiet
			} else {
				require.Equal(t, before, r.newestRow(t, "ONE"))
			}
			r.requirePrivateFirstAt(t, ends, p)
			require.Equal(t, 1, p.logged(lostLine))
		})
	}
}

func TestAnEntryThatOneProcessWritesAgainBeginsEachProcesssCountAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends int
	}{
		{"the process that found it written ends the switch", 0},
		{"the process that wrote it ends the switch", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t)
			processes := []*dispatchProcess{r.startProcess(t, "first"), r.startProcess(t, "second")}
			first, second := processes[0], processes[1]
			r.live(t, r.counting(t, processes...)+29*time.Minute, processes...)
			r.loseEntry(t, "ONE")
			second.pass(t.Context())
			first.pass(t.Context())
			for _, p := range processes {
				require.Equal(t, []string{"its entry is on Envoy's list", "its entry was written again"}, beginningsIn(t, p.logs))
			}
			require.Equal(t, 1, second.logged(lostLine))
			require.Zero(t, first.logged(lostLine))
			r.requirePrivateFirstAt(t, r.at()+envoyWait, processes[row.ends])
		})
	}
}

func TestAStartWithoutEnvoysStoreTakesNoRestoredProjectForPrivate(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t)
	first := r.startProcess(t, "first")
	r.live(t, r.counting(t, first)+envoyWait+time.Minute, first)
	private := r.newestRow(t, "ONE")
	require.Contains(t, private, " committed")
	require.Contains(t, r.value(t, "ONE"), " committed")

	restarted := r.startProcess(t, "restarted beside the store")
	require.False(t, restarted.Count.Compared())
	restarted.pass(t.Context())
	require.True(t, restarted.Count.Compared())
	require.Equal(t, private, r.newestRow(t, "ONE"), "an ordinary restart begins the switch again")
	require.Zero(t, restarted.logged(lostLine))

	backup := r.backup(t)
	restarted.reads(r.rig)
	r.setVisibility(t, "ONE", model.ProjectPublic)
	restarted.pass(t.Context())
	r.requireKeys(t)
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	r.restore(t, backup)
	p := r.startProcess(t, "restored without the store")
	proxy.Freeze()
	proxy.Cut()
	testwait.Eventually(t, "Envoy's store to be away", func() bool { return !p.Bucket.Connected() })
	ctx := t.Context()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		p.pass(ctx)
	}()
	logtest.AwaitLogged(t, p.logs, "the first pass without the store", "waits for NATS to connect")
	require.Equal(t, "private", r.visibility(t, "ONE"))
	require.Equal(t, private, r.newestRow(t, "ONE"), "control: the newest row alone says private")
	require.False(t, p.Count.Compared())
	require.Equal(t, []string{missingEnvoy}, p.Count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))

	proxy.Restore()
	testwait.Receive(t, "the first pass once the store is back", passed)
	testwait.Eventually(t, "a pass that compared the list", func() bool {
		if !p.Count.Compared() {
			p.pass(ctx)
		}
		return p.Count.Compared()
	})
	require.NotEqual(t, private, r.newestRow(t, "ONE"))
	r.requireGoingPrivate(t)
	r.requireCurrentEntry(t, "ONE")
	require.Equal(t, 1, p.logged(lostLine))
	r.report(t)
	r.requirePrivateFirstAt(t, r.at()+firstQuiet+envoyWait, p)
}

func TestARestoredDatabaseWaitsTheWholeTimeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		copiedBefore, private bool
	}{
		{"copied before the click, restored during the wait", true, false},
		{"copied before the click, restored 31 minutes after private", true, true},
		{"copied during the wait, restored 31 minutes after private", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t)
			var backup string
			if row.copiedBefore {
				backup = r.backup(t)
			}
			p := r.startProcess(t, "writer")
			began := r.counting(t, p)
			r.live(t, began+15*time.Minute, p)
			if !row.copiedBefore {
				backup = r.backup(t)
				p.reads(r.rig)
			}
			waits := envoyWait
			if row.private {
				r.requirePrivateFirstAt(t, began+envoyWait, p)
				r.live(t, began+envoyWait+31*time.Minute, p)
				waits += firstQuiet
			}
			r.restore(t, backup)
			p.reads(r.rig)
			if row.copiedBefore {
				require.Equal(t, "public", r.visibility(t, "ONE"), "control: the copy is from before the click")
			}
			p.pass(t.Context())
			r.requireGoingPrivate(t)
			repaired := r.newestRow(t, "ONE")
			for range 10 {
				p.pass(t.Context())
			}
			require.Equal(t, repaired, r.newestRow(t, "ONE"))
			require.Equal(t, 1, p.logged(restoredLine))
			r.report(t)
			r.requirePrivateFirstAt(t, r.at()+waits, p)
		})
	}
}

func TestAStoreThatReportedBeforeARestoreReportsAgain(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t)
	p := r.startProcess(t, "writer")
	r.live(t, r.counting(t, p)+15*time.Minute, p)
	copied := r.newestRow(t, "ONE")
	backup := r.backup(t)
	p.reads(r.rig)
	r.setVisibility(t, "ONE", model.ProjectPublic)
	p.pass(t.Context())
	r.requireKeys(t)
	r.restore(t, backup)
	p.reads(r.rig)
	require.Equal(t, copied, r.newestRow(t, "ONE"), "control: the copy holds the switch that the store reported")
	p.pass(t.Context())
	r.requireGoingPrivate(t)
	require.NotEqual(t, copied, r.newestRow(t, "ONE"))
	r.requireCurrentEntry(t, "ONE")
	r.live(t, r.at()+firstQuiet+envoyWait+time.Minute, p)
	r.requireGoingPrivate(t)
	require.Equal(t, []string{"sessions"}, p.Count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))
	r.report(t)
	p.pass(t.Context())
	require.Contains(t, r.newestRow(t, "ONE"), " committed")
}

func TestAPreparationThatFailsHoldsUpNoOtherProjectsSwitch(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t)
	p := r.startProcess(t, "writer")
	r.finishedPrivate(t, p.Writer, "PUB")
	began := r.counting(t, p)
	r.live(t, began+29*time.Minute, p)
	r.loseEntry(t, "PUB")
	r.refusePreparationsOf(t, "PUB")
	r.requirePrivateFirstAt(t, began+envoyWait, p)
	require.Contains(t, p.logs.String(), "refused preparation", "control: the database refused the other project's new preparation")
	r.requireKeys(t, "ONE")
}

func TestNoSwitchEndsOnAListThatAnotherProjectsPreparationLeavesUnmarked(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t)
	p := r.startProcess(t, "writer")
	r.finishedPrivate(t, p.Writer, "PUB")
	require.NoError(t, r.admin.DeleteKeyValue(topology.PrivateProjectsBucket))
	r.provision(t)
	allow := r.refusePreparationsOf(t, "PUB")
	r.live(t, r.counting(t, p)+envoyWait+time.Minute, p)
	r.requireKeys(t, "ONE")
	r.requireGoingPrivate(t)
	require.Equal(t, []string{missingEnvoy}, p.Count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))
	allow()
	p.pass(t.Context())
	r.requireKeys(t, "ONE", "PUB")
	r.requirePrivateFirstAt(t, r.at()+envoyWait, p)
}

func TestARepairThatCannotEndHoldsUpNoOtherProjectsSwitch(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t)
	p := r.startProcess(t, "writer")
	began := r.counting(t, p)
	r.live(t, began+29*time.Minute, p)
	p.lockWait = 20 * time.Millisecond
	held := r.holdProject(t, "PUB")
	r.putByHand(t, "PUB")
	r.requirePrivateFirstAt(t, began+envoyWait, p)
	require.Equal(t, "public", r.visibility(t, "PUB"), "control: the other project's repair waits")
	held.release(t)
	p.pass(t.Context())
	require.Equal(t, "private", r.visibility(t, "PUB"))
}
