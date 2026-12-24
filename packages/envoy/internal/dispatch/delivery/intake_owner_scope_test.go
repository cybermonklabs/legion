package delivery

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestOnlyAProjectThatHoldsTheRepositoryCanReadAnUnownedIntakeReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedHeadIssue(t, ctx, pool, 957)
	seedGadgetsIssue(t, ctx, pool, 957)
	const repo = "acme/widgets"
	for _, tc := range []struct {
		project string
		holds   bool
	}{{"DLVY", true}, {"GDGT", false}} {
		repos, err := refs.ProjectRepositories(ctx, pool, tc.project)
		if err != nil || len(repos) == 0 || slices.Contains(repos, repo) != tc.holds {
			t.Fatalf("repository scope of %s = %v, error %v; want nonempty scope, contains %s: %t", tc.project, repos, err, repo, tc.holds)
		}
	}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/46/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	const deliveryID = "unowned-receipt-scope"
	topic := contracts.GithubResourceSubject("acme", "widgets", "pr", "46")
	id := publishDelivery(t, natsClient, topic, deliveryID, map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": repo, "number": "46",
		"head_repo": repo, "head_ref": "unassociated-branch", "base_ref": "main",
		"head_sha": "4646464646464646464646464646464646464646", "title": "Unassociated change",
		"url": "https://github.com/acme/widgets/pull/46", "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, `select count(*) from applied_deliveries
		where delivery_id = $1 and effect = $2 and intake_owner_event = $3 and intake_owner_kind = 'unowned'`,
		deliveryID, effectPullRequestHead, id); got != 1 {
		t.Fatalf("recorded %d exact unowned receipts; want one", got)
	}
	stored, err := natsClient.LastStoredMessage(ctx, topic)
	if err != nil || stored.Sequence == 0 {
		t.Fatalf("read the stored event sequence: %d, %v", stored.Sequence, err)
	}
	for _, tc := range []struct {
		project string
		want    dispatchwire.IntakeOwnerKind
	}{{"DLVY", dispatchwire.IntakeOwnerUnowned}, {"GDGT", dispatchwire.IntakeOwnerUnread}} {
		got, err := ReadIntakeOwner(ctx, pool, natsClient.NextStoredMessage, tc.project, stored.Sequence, id)
		if err != nil || got.Kind != tc.want || got.Issue != "" {
			t.Errorf("project %s read exact receipt %d: %+v, error %v; want %s with no issue", tc.project, stored.Sequence, got, err, tc.want)
		}
	}
}
