package storeaudit_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/processhub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const mergeWindow = 10 * time.Second

func (c *cluster) judge(t testing.TB, p process, r run) outcome {
	t.Helper()
	got := c.execute(t, p, r)
	o := outcome{Hub: r.hub, Lacks: r.lacks, Unset: r.unset, Window: span(r.window), Grant: r.grant, GrantSource: grantSource(p), Problems: p.problems(r, got), Unnamed: p.unnamed(r, got), record: got}
	o.Reduced = !slices.Equal(r.grant.Publish, grantOf(t, p).Publish)
	for _, problem := range o.Problems {
		t.Errorf("%s, %s: %s", p.name, o.label(), problem)
	}
	return o
}

type late struct{ testing.TB }

const reportSpare = 5 * time.Second

func (l late) Deadline() (time.Time, bool) {
	end, bounded := l.TB.(*testing.T).Deadline()
	return end.Add(testwait.Margin() - reportSpare), bounded
}

func onAHubOfItsOwn(t *testing.T, name string, runs int, body func(t testing.TB, accounts []*cluster)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		waits := late{t}
		body(waits, startHub(waits, processhub.FindBinaries(waits, moduleRoot), runs))
	})
}

func (c *cluster) fullRun(t testing.TB, p process) outcome {
	t.Helper()
	c.fillFull(t, p)
	return c.judge(t, p, run{hub: hubFull, grant: grantOf(t, p), starts: 1, window: mergeWindow})
}

func startHubRuns(t testing.TB, p process, accounts []*cluster) {
	t.Helper()
	whole := grantOf(t, p)
	var outcomes []outcome
	for i, grant := range []natsgrant.Permissions{whole, less(whole, reducedGrantStores)} {
		accounts[i].fillStart(t)
		outcomes = append(outcomes, accounts[i].judge(t, p, run{hub: hubStart, grant: grant, starts: 1, window: mergeWindow}))
	}
	printOutcomes(t, p, outcomes)
}

func makesNoStore(t *testing.T, name string) {
	p := processNamed(t, name)
	onAHubOfItsOwn(t, "full", 1, func(t testing.TB, accounts []*cluster) {
		printOutcomes(t, p, []outcome{accounts[0].fullRun(t, p)})
	})
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) { startHubRuns(t, p, accounts) })
}

func TestTheWebhookListenerMakesNoStore(t *testing.T) {
	p := processNamed(t, webhookListener)
	onAHubOfItsOwn(t, "full", 2, func(t testing.TB, accounts []*cluster) {
		full, without := accounts[0].fullRun(t, p), accounts[1]
		without.fillFull(t, p)
		without.remove(t, "ENVOY_CI_EVENTS")
		printOutcomes(t, p, []outcome{full, without.judge(t, p, run{hub: hubMissing, lacks: "ENVOY_CI_EVENTS", grant: grantOf(t, p), starts: 1, window: mergeWindow})})
	})
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) { startHubRuns(t, p, accounts) })
}

func (c *cluster) endsUnderADispatchEntry(t testing.TB) {
	t.Helper()
	const words = "this listener may not read who serves a group of roles"
	p := processNamed(t, dispatchListener)
	p.kind = "dispatch"
	l := c.prepare(t, p)
	c.startCallout(t, l, "")
	s := l.start(t, "the listener beside Dispatch under a dispatch entry")
	s.WaitExit(t, "a start with no right to read who serves a role")
	c.StopCallout(t)
	if code, output := s.Cmd.ProcessState.ExitCode(), s.Output.String(); code != 1 || !strings.Contains(output, words) {
		t.Errorf("under a dispatch entry, the listener ended with code %d, want 1 and the words %q; its last lines:\n%s", code, words, processhub.LastLines(output, 20))
	}
}

func TestTheListenerBesideDispatchMakesNoStore(t *testing.T) {
	onAHubOfItsOwn(t, "full", 2, func(t testing.TB, accounts []*cluster) {
		for i, name := range []string{dispatchListener, dispatchListenerConsumerCalls} {
			p := processNamed(t, name)
			printOutcomes(t, p, []outcome{accounts[i].fullRun(t, p)})
		}
		accounts[0].endsUnderADispatchEntry(t)
	})
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) {
		startHubRuns(t, processNamed(t, dispatchListener), accounts)
	})
}

func TestDispatchsWorkerMakesNoStore(t *testing.T) { makesNoStore(t, dispatchWorker) }

func TestDispatchsAPIMakesNoStore(t *testing.T) { makesNoStore(t, dispatchAPI) }
