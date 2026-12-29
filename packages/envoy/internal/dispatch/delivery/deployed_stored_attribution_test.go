package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeployedPullRequestAndAMoveThatFreesItsIssueAreBothRecordedAtOnce(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	ctx, pool := m.ctx, m.pool
	const moving, shipped = 2191, 601
	delivered, freed := m.issues.own, seedHeadIssue(t, ctx, pool, shipped)
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, freed, delivered); err != nil {
		t.Fatalf("block %s by %s: %v", freed, delivered, err)
	}
	if _, err := pool.Exec(ctx, `insert into repository_default_branches (repo, default_branch, read_at) values ('acme/gadgets', 'main', now())`); err != nil {
		t.Fatalf("record the default branch: %v", err)
	}
	settings := seedDeliverySettings(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", shipped, merged, freed)
	seedDeployRun(t, ctx, pool, 910, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	m.merge(moving, &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	})
	m.credited(moving, "the merge", m.issues.bystander)
	m.link(delivered, firstSourceURL(moving))

	pause, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = pause.Rollback(context.Background()) })
	if _, err := pause.Exec(ctx, `select from issues where key = $1 for no key update`, freed); err != nil {
		t.Fatalf("pause the deploy recorder at its event, once it holds %s: %v", freed, err)
	}
	recorder, recorderPID := oneConnectionPool(t, pool)
	attributor, attributorPID := oneConnectionPool(t, pool)
	recorded, attributed := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := RecordDeployedEvents(context.Background(), recorder, settings, events.NewBroker())
		recorded <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, pause, recorderPID, recorded); early {
		t.Fatalf("the deploy recorder did not wait at its event: %v", err)
	}
	go func() {
		_, err := NewAttributor().AttributePullRequests(context.Background(), attributor, events.NewBroker(), AttributionResolveBatch)
		attributed <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, pause, attributorPID, attributed); early {
		t.Fatalf("the attribution did not wait for %s, which the deploy recorder holds: %v", freed, err)
	}
	if holdsTransactionID(t, pool, attributorPID) {
		t.Errorf("the attribution waits for %s with a transaction id already open: it wrote its rows before it took that lock", freed)
	}
	if err := pause.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the deploy recorder", recorded); err != nil {
		t.Errorf("record the deploy beside the attribution: %v", err)
	}
	if err := testwait.Receive(t, "the attribution", attributed); err != nil {
		t.Errorf("attribute beside the deploy recorder: %v", err)
	}
	if t.Failed() {
		return
	}
	m.credited(moving, "the attribution", delivered)
	for _, want := range []struct{ issue, event string }{
		{freed, DeployedEventType}, {freed, model.IssueEligibilityChangedEventType}, {delivered, FinalizedEventType}, {delivered, AttributionEventType},
	} {
		var found int
		if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2`, want.issue, want.event).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found != 1 {
			t.Errorf("%s holds %d %s events, want 1", want.issue, found, want.event)
		}
	}
}
