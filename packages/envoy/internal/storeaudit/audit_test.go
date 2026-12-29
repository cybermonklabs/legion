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
		body(waits, startHub(waits, processhub.FindBinaries(waits, moduleRoot), runs))
	})
}

func (c *cluster) fullRun(t testing.TB, name string) {
	t.Helper()
	p := processNamed(t, name)
	c.fillFull(t, p)
	printOutcomes(t, p, []outcome{c.judge(t, p, run{hub: hubFull, grant: grantOf(t, p), starts: 1, window: mergeWindow})})
}

func startHubRuns(t testing.TB, name string, accounts []*cluster) []outcome {
	t.Helper()
	p := processNamed(t, name)
	whole := grantOf(t, p)
	var outcomes []outcome
	for i, grant := range []natsgrant.Permissions{whole, less(whole, startStores)} {
		accounts[i].fillStart(t)
		outcomes = append(outcomes, accounts[i].judge(t, p, run{hub: hubStart, grant: grant, starts: 1, window: mergeWindow}))
	}
	return outcomes
}

func makesNoStore(t *testing.T, name string) {
	onAHubOfItsOwn(t, "full", 1, func(t testing.TB, accounts []*cluster) { accounts[0].fullRun(t, name) })
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) {
		printOutcomes(t, processNamed(t, name), startHubRuns(t, name, accounts))
	})
}

func TestTheWebhookListenerMakesNoStore(t *testing.T) {
	onAHubOfItsOwn(t, "full", 1, func(t testing.TB, accounts []*cluster) { accounts[0].fullRun(t, webhookListener) })
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) {
		p, last := processNamed(t, webhookListener), accounts[1]
		outcomes := startHubRuns(t, webhookListener, accounts)
		last.remove(t, "ENVOY_CI_EVENTS")
		without := run{hub: hubMissing, lacks: "ENVOY_CI_EVENTS", grant: grantOf(t, p), starts: 1, window: mergeWindow}
		printOutcomes(t, p, append(outcomes, last.judge(t, p, without)))
	})
}

func TestTheListenerBesideDispatchMakesNoStore(t *testing.T) {
	onAHubOfItsOwn(t, "full", 2, func(t testing.TB, accounts []*cluster) {
		accounts[0].fullRun(t, dispatchListener)
		accounts[1].fullRun(t, dispatchListenerConsumerCalls)
	})
	onAHubOfItsOwn(t, "start", 2, func(t testing.TB, accounts []*cluster) {
		printOutcomes(t, processNamed(t, dispatchListener), startHubRuns(t, dispatchListener, accounts))
	})
}

func TestDispatchsWorkerMakesNoStore(t *testing.T) { makesNoStore(t, dispatchWorker) }

func TestDispatchsAPIMakesNoStore(t *testing.T) { makesNoStore(t, dispatchAPI) }
