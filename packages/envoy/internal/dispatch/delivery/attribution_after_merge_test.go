package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAnEditAfterTheMergeMovesTheTimelineRowWithTheResultsRow: GitHub lets a merged pull request's
// title and body be edited, and sends an `edited` envelope for it. Where a release stored the
// attribution inputs of a timeline row once, at the merge, and read them again never, the edit
// moved the results row alone and the two rows of one pull request disagreed for good. This build
// stores no verdict and no input on either row: the envelope's head write reads the pull request
// from GitHub and stores its texts (recordPullRequestHead, storePullRequestFacts), and one
// statement answers both rows from those texts, so the edit moves the timeline's credit with the
// results row's at the next read, and a pass writes that answer to both stored rows
// (SyncAttributions).
func TestAnEditAfterTheMergeMovesTheTimelineRowWithTheResultsRow(t *testing.T) {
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

	// The merge as Dispatch stores it: the results row read from GitHub, and the timeline row
	// stored from the same answer, both credited to the issue the body's trailer names.
	if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, client, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)
	if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}
	if timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", number); timeline != issues.bystander {
		t.Fatalf("#%d's timeline row at the merge is credited to %q, want %s, the issue its trailer named then", number, timeline, issues.bystander)
	}

	// The edit after the merge, as the listener's normalizer delivers it.
	pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, unrenamed())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, "acme/gadgets", number, "edited", pull)); err != nil {
		t.Fatalf("handle the edited envelope of #%d: %v", number, err)
	}
	if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}

	head := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", number).IssueKey)
	if timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", number); head != issues.own || timeline != issues.own {
		t.Fatalf("after the edit and a pass #%d's results row is credited to %q and its timeline row to %q, want both %s, the issue the edited trailer names",
			number, head, timeline, issues.own)
	}
}

// TestAnEnvelopeUnderARenamedRepositorysOldNameReachesItsTimelineRow: a publisher can key a
// `pull_request` envelope by the name its repository was renamed away from, and the head write
// canonicalises it (recordPullRequestHead), while the boot's rename pass has moved the timeline
// row to the new name. Keyed by the envelope's own name, a merge wrote a second timeline row
// under the old name, which no reader of the new name sees. The envelope's handler now keys the
// timeline row by the canonical name too (handlePullRequestEnvelope).
func TestAnEnvelopeUnderARenamedRepositorysOldNameReachesItsTimelineRow(t *testing.T) {
	fastPageRetries(t)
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
	payload := firstSourceEnvelope(t, gadgetsOldRepo, number, "closed", pull)
	settings := DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"octocat"}}
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, attributor)
	wrote, err := intake.handlePullRequestEnvelope(ctx, &settings, payload)
	if err != nil || !wrote {
		t.Fatalf("handle the merge envelope of #%d under %s = stored a timeline row %v, %v; want true, nil", number, gadgetsOldRepo, wrote, err)
	}
	var repos []string
	if err := pool.QueryRow(ctx, `select array_agg(repo order by repo) from delivery_pull_requests where number = $1`, number).Scan(&repos); err != nil {
		t.Fatalf("read #%d's timeline rows: %v", number, err)
	}
	if len(repos) != 1 || repos[0] != gadgetsRepo {
		t.Fatalf("#%d's timeline rows are under %v, want one under %s alone", number, repos, gadgetsRepo)
	}
	if _, err := attributor.SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}
	if timeline := timelineIssueOf(t, ctx, pool, gadgetsRepo, number); timeline != issues.own {
		t.Fatalf("#%d's timeline row is credited to %q, want %s", number, timeline, issues.own)
	}
}
