package storeaudit_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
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
		began := time.Now()
		accounts := startHub(waits, processhub.FindBinaries(waits, moduleRoot), runs)
		t.Logf("store audit probe: hub ready in %s", time.Since(began))
		body(waits, accounts)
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
	for i, grant := range []natsgrant.Permissions{whole, less(whole, startStores)} {
		began := time.Now()
		accounts[i].fillStart(t)
		t.Logf("store audit probe: %s start topology ready in %s", accounts[i].account, time.Since(began))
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

func TestTheListenerBesideDispatchMakesNoStore(t *testing.T) {
	onAHubOfItsOwn(t, "full", 2, func(t testing.TB, accounts []*cluster) {
		for i, name := range []string{dispatchListener, dispatchListenerConsumerCalls} {
			p := processNamed(t, name)
			printOutcomes(t, p, []outcome{accounts[i].fullRun(t, p)})
		}
	})
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) {
		startHubRuns(t, processNamed(t, dispatchListener), accounts)
	})
}

func TestDispatchsWorkerMakesNoStore(t *testing.T) { makesNoStore(t, dispatchWorker) }

func TestDispatchsAPIMakesNoStore(t *testing.T) { makesNoStore(t, dispatchAPI) }
