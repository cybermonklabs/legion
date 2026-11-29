package delivery

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// sentBeforeTheRename is payload, an envelope of a pull request of gadgetsRepo headed in that
// repository, as GitHub sent it before the repository was renamed from gadgetsOldRepo: the pull
// request's repository, its head's repository and its URL all under the old name, since GitHub
// names all three in one payload.
func sentBeforeTheRename(payload map[string]string) map[string]string {
	payload["repo"], payload["head_repo"] = gadgetsOldRepo, gadgetsOldRepo
	payload["url"] = strings.Replace(payload["url"], "/"+gadgetsRepo+"/", "/"+gadgetsOldRepo+"/", 1)
	return payload
}

// TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow: GitHub lets a merged pull request's
// title and body be edited, and sends an `edited` envelope for it. The envelope re-attributes the
// head row (recordPullRequestHead), but a delivery row's inputs were read from GitHub once, at the
// merge, and nothing read them again, so the batch went on crediting the delivery row from the body
// as it was: two rows of one pull request disagreeing for good. The envelope now marks the
// delivery row's inputs stale, and the backfill reads them again from GitHub.
func TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 502
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work"}, merged: true,
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	client := fake.newTestClient()

	// The merge as Dispatch stores it: the head row read from GitHub, and the delivery row completed
	// from the same answer, both credited to the issue the body's trailer names.
	if err := unrenamed().RefreshPullRequestHead(ctx, pool, client, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)

	// The edit after the merge, as the listener's normalizer delivers it.
	pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, unrenamed())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the edited envelope of #%d: %v", number, err)
	}

	reconcile := NewReconcile(pool, client, events.NewBroker(), unrenamed())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := unrenamed().AttributePullRequests(ctx, pool, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey)
	if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", number); head != issues.own || delivery != issues.own {
		t.Fatalf("after the edit and a pass #%d's head row is credited to %q and its delivery row to %q, want both %s, the issue the edited trailer names",
			number, head, delivery, issues.own)
	}
}

// TestAnEnvelopeUnderARenamedRepositorysOldNameReachesItsDeliveryRow: a publisher can key a
// `pull_request` envelope by the name its repository was renamed away from, and the head write
// canonicalises it (recordPullRequestHead), while the boot's rename pass has moved the delivery
// row to the new name. Keyed by the envelope's own name, an edit after the merge forgot nothing,
// so the delivery row kept its old inputs while the head row followed the edit, and a merge
// fetched and stored its row under the old name. Both now key the delivery row by the canonical
// name (handlePullRequestEnvelope). The envelope names the pull request, its head and its URL
// under the old name, as GitHub sent an event before the rename (sentBeforeTheRename), and GitHub
// answers the old name with a redirect to the renamed repository, as it does until a new
// repository takes the name, so the event is stored at all (oldNameReads.stillRenamed).
func TestAnEnvelopeUnderARenamedRepositorysOldNameReachesItsDeliveryRow(t *testing.T) {
	fastPageRetries(t)
	t.Run("an edit after the merge", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		issues := seedFirstSourceIssues(t, ctx, pool)
		seedRenamedGadgets(t, ctx, pool)
		attributor := NewAttributor(renamesOf(t, ctx, pool))
		const number = 508
		pull := firstSourcePull{
			title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
			commits: []string{"Do the work"}, merged: true,
		}
		fake := newFakeGitHub(t)
		serveFirstSourcePull(t, fake, number, &pull)
		answerGadgetsRenamed(t, fake)
		client := fake.newTestClient()
		if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, gadgetsRepo, number, time.Now()); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)

		pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
		payload := sentBeforeTheRename(firstSourceEnvelope(t, number, "edited", pull))
		intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, attributor)
		if _, err := intake.handlePullRequestEnvelope(ctx, nil, payload); err != nil {
			t.Fatalf("handle the edited envelope of #%d under %s: %v", number, gadgetsOldRepo, err)
		}
		listed, err := ListUnreadAttributionPullRequests(ctx, pool, attributionBackfillRows)
		if err != nil {
			t.Fatalf("list the unread rows: %v", err)
		}
		if len(listed) != 1 || listed[0].Repo != gadgetsRepo || listed[0].Number != number {
			t.Fatalf("after an edit keyed by %s the backfill lists %d rows, want %s#%d alone: the edit forgot nothing",
				gadgetsOldRepo, len(listed), gadgetsRepo, number)
		}

		reconcile := NewReconcile(pool, client, events.NewBroker(), attributor)
		if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
			t.Fatalf("read the unread attribution inputs: %v", err)
		}
		if _, err := attributor.AttributePullRequests(ctx, pool, AttributionResolveBatch); err != nil {
			t.Fatalf("attribute the stored rows: %v", err)
		}
		head := creditedTo(readHead(t, ctx, pool, gadgetsRepo, number).IssueKey)
		if delivery := storedIssueKey(t, ctx, pool, gadgetsRepo, number); head != issues.own || delivery != issues.own {
			t.Fatalf("after the edit and a pass #%d's head row is credited to %q and its delivery row to %q, want both %s",
				number, head, delivery, issues.own)
		}
	})

	t.Run("a merge", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		issues := seedFirstSourceIssues(t, ctx, pool)
		seedRenamedGadgets(t, ctx, pool)
		attributor := NewAttributor(renamesOf(t, ctx, pool))
		const number = 509
		pull := firstSourcePull{
			title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic",
			commits: []string{"Do the work"}, merged: true,
		}
		fake := newFakeGitHub(t)
		serveFirstSourcePull(t, fake, number, &pull)
		answerGadgetsRenamed(t, fake)
		payload := sentBeforeTheRename(firstSourceEnvelope(t, number, "closed", pull))
		settings := DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"octocat"}}
		intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, attributor)
		wrote, err := intake.handlePullRequestEnvelope(ctx, &settings, payload)
		if err != nil || !wrote {
			t.Fatalf("handle the merge envelope of #%d under %s = stored a delivery row %v, %v; want true, nil", number, gadgetsOldRepo, wrote, err)
		}
		var repos []string
		if err := pool.QueryRow(ctx, `select array_agg(repo order by repo) from delivery_pull_requests where number = $1`, number).Scan(&repos); err != nil {
			t.Fatalf("read #%d's delivery rows: %v", number, err)
		}
		if len(repos) != 1 || repos[0] != gadgetsRepo {
			t.Fatalf("#%d's delivery rows are under %v, want one under %s alone", number, repos, gadgetsRepo)
		}
		if delivery := storedIssueKey(t, ctx, pool, gadgetsRepo, number); delivery != issues.own {
			t.Fatalf("#%d's delivery row is credited to %q, want %s", number, delivery, issues.own)
		}
	})
}
