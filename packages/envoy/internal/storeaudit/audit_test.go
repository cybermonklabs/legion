package storeaudit_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testnats/processhub"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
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

func (c *cluster) startRun(t testing.TB, p process, grant natsgrant.Permissions) outcome {
	t.Helper()
	c.fillStart(t)
	return c.judge(t, p, run{hub: hubStart, grant: grant, starts: 1, window: mergeWindow})
}

func startHubRuns(t testing.TB, p process, accounts []*cluster) {
	t.Helper()
	whole := grantOf(t, p)
	printOutcomes(t, p, []outcome{accounts[0].startRun(t, p, whole), accounts[1].startRun(t, p, less(whole))})
}

func makesNoStoreOnTheFullHub(t *testing.T, name string) {
	p := processNamed(t, name)
	onAHubOfItsOwn(t, "full", 1, func(t testing.TB, accounts []*cluster) {
		printOutcomes(t, p, []outcome{accounts[0].fullRun(t, p)})
	})
}

func makesNoStoreOnTheStartHub(t *testing.T, name string) {
	p := processNamed(t, name)
	whole := grantOf(t, p)
	onAHubOfItsOwn(t, "start", 1, func(t testing.TB, accounts []*cluster) {
		printOutcomes(t, p, []outcome{accounts[0].startRun(t, p, whole)})
	})
	onAHubOfItsOwn(t, "start with less", 1, func(t testing.TB, accounts []*cluster) {
		printOutcomes(t, p, []outcome{accounts[0].startRun(t, p, less(whole))})
	})
}

func TestTheWebhookListenerMakesNoStore(t *testing.T) {
	makesNoStoreOnTheFullHub(t, webhookListener)
	p := processNamed(t, webhookListener)
	onAHubOfItsOwn(t, "without ENVOY_CI_EVENTS", 1, func(t testing.TB, accounts []*cluster) {
		accounts[0].fillFull(t, p)
		accounts[0].remove(t, "ENVOY_CI_EVENTS")
		printOutcomes(t, p, []outcome{accounts[0].judge(t, p, run{hub: hubMissing, lacks: "ENVOY_CI_EVENTS", grant: grantOf(t, p), starts: 1, window: mergeWindow})})
	})
}

func TestTheWebhookListenerMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, webhookListener)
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

func TestDispatchsWorkerMakesNoStore(t *testing.T) { makesNoStoreOnTheFullHub(t, dispatchWorker) }

func TestDispatchsWorkerMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, dispatchWorker)
}

func TestDispatchsAPIMakesNoStore(t *testing.T) { makesNoStoreOnTheFullHub(t, dispatchAPI) }

func TestDispatchsAPIMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, dispatchAPI)
}
