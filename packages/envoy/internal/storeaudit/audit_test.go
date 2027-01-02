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

func onAHubOfItsOwn(t *testing.T, name string, body func(t testing.TB, c *cluster)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		waits := late{t}
		body(waits, startHub(waits, processhub.FindBinaries(waits, moduleRoot), 1)[0])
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

func makesNoStoreOnTheFullHub(t *testing.T, name string) {
	p := processNamed(t, name)
	onAHubOfItsOwn(t, "full", func(t testing.TB, c *cluster) {
		printOutcomes(t, p, []outcome{c.fullRun(t, p)})
	})
}

func makesNoStoreOnTheStartHub(t *testing.T, name string) {
	p := processNamed(t, name)
	whole := grantOf(t, p)
	onAHubOfItsOwn(t, "start", func(t testing.TB, c *cluster) {
		printOutcomes(t, p, []outcome{c.startRun(t, p, whole)})
	})
	onAHubOfItsOwn(t, "start with less", func(t testing.TB, c *cluster) {
		printOutcomes(t, p, []outcome{c.startRun(t, p, less(whole))})
	})
}

func TestTheWebhookListenerMakesNoStore(t *testing.T) {
	makesNoStoreOnTheFullHub(t, webhookListener)
	p := processNamed(t, webhookListener)
	onAHubOfItsOwn(t, "without ENVOY_CI_EVENTS", func(t testing.TB, c *cluster) {
		c.fillFull(t, p)
		c.remove(t, "ENVOY_CI_EVENTS")
		printOutcomes(t, p, []outcome{c.judge(t, p, run{hub: hubMissing, lacks: "ENVOY_CI_EVENTS", grant: grantOf(t, p), starts: 1, window: mergeWindow})})
	})
}

func TestTheWebhookListenerMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, webhookListener)
}

func TestTheListenerBesideDispatchMakesNoStore(t *testing.T) {
	makesNoStoreOnTheFullHub(t, dispatchListener)
}

func TestTheListenerBesideDispatchMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, dispatchListener)
}

func TestDispatchsWorkerMakesNoStore(t *testing.T) { makesNoStoreOnTheFullHub(t, dispatchWorker) }

func TestDispatchsWorkerMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, dispatchWorker)
}

func TestDispatchsAPIMakesNoStore(t *testing.T) { makesNoStoreOnTheFullHub(t, dispatchAPI) }

func TestDispatchsAPIMakesNoStoreOnTheStartHub(t *testing.T) {
	makesNoStoreOnTheStartHub(t, dispatchAPI)
}
