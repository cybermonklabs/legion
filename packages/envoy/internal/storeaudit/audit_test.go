package storeaudit_test

import (
	"slices"
	"testing"
	"time"
)

const mergeWindow = 10 * time.Second

func (c *cluster) judge(t testing.TB, p process, r run) outcome {
	t.Helper()
	got := c.execute(t, p, r)
	o := outcome{Hub: r.hub, Lacks: r.lacks, Unset: r.unset, Window: span(r.window), Problems: p.problems(r, got), Unnamed: p.unnamed(r, got), record: got}
	o.Reduced = !slices.Equal(r.grant.Publish, grantOf(t, p).Publish)
	for _, problem := range o.Problems {
		t.Errorf("%s, %s: %s", p.name, o.label(), problem)
	}
	return o
}

func makesNoStore(t *testing.T, names ...string) {
	for i, c := range startHub(t, len(names)) {
		p := processNamed(t, names[i])
		c.fillFull(t, p)
		printOutcomes(t, p, []outcome{c.judge(t, p, run{hub: hubFull, grant: grantOf(t, p), starts: 1, window: mergeWindow})})
	}
}

func TestTheWebhookListenerMakesNoStore(t *testing.T) { makesNoStore(t, webhookListener) }

func TestTheListenerBesideDispatchMakesNoStore(t *testing.T) {
	makesNoStore(t, dispatchListener, dispatchListenerConsumerCalls)
}

func TestDispatchsWorkerMakesNoStore(t *testing.T) { makesNoStore(t, dispatchWorker) }

func TestDispatchsAPIMakesNoStore(t *testing.T) { makesNoStore(t, dispatchAPI) }
