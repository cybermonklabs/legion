package delivery

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAnEditDuringAReadIsNoReadOfTheEditedText: an edit of a merged pull request is a read of
// GitHub of its own (the `edited` envelope's head write, recordPullRequestHead), and a read that
// began before it read the text as it stood then. Such a read must not leave either stored row
// credited by the text before the edit: that is the shape in which a release that stored the
// attribution inputs of a timeline row at the merge, and read them again never, left the two rows
// of one pull request disagreeing for good.
//
// Here the edit, and its envelope, land while a reader of GitHub is between its read of the pull
// request and its read of the commits: the facts line's refresh (#505) and the completion of a
// partial row (#506). The older answer carries the updated_at of the text before the edit, which
// the event-time guard of the head write refuses (upsertHeadRow), so the stored texts stay the
// edited ones and one statement answers both rows from them. Each case has a database of its own,
// so neither rests on the rows the other leaves.
func TestAnEditDuringAReadIsNoReadOfTheEditedText(t *testing.T) {
	fastPageRetries(t)
	for _, tc := range []struct {
		name    string
		number  int
		partial bool
	}{
		{"the facts line's read of a pull request with no texts", 505, false},
		{"the completion of a partial row", 506, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			seedDeliverySettings(t, ctx, pool)
			// The text before the edit names its issue in the commit messages alone, so the
			// reader pages them and the edit can land between its two reads.
			pull := firstSourcePull{
				title: "feat: the work", body: "The work, described.", branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + issues.bystander}, merged: true,
			}
			fake := newFakeGitHub(t)
			client := fake.newTestClient()
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, unrenamed())
			// Once armed, the first read of the commits lets the edit, and its envelope, land
			// before it is answered: after the reader's own read of the pull request.
			armed, edited := false, false
			serveFirstSourcePullIn(t, fake, "acme/gadgets", tc.number, &pull, func(http.ResponseWriter) bool {
				if armed && !edited {
					edited = true
					// The edit is GitHub's answer from now on, and the envelope's own read of the
					// pull request takes it: the reader in flight holds the answer it read before.
					pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
					if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, "acme/gadgets", tc.number, "edited", pull)); err != nil {
						t.Errorf("handle the edited envelope of #%d: %v", tc.number, err)
					}
				}
				return false
			})

			if tc.partial {
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: "acme/gadgets", Number: tc.number, Title: pull.title, URL: firstSourceURL(tc.number), Author: "octocat",
					CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, Partial: true,
				}); err != nil {
					t.Fatalf("store #%d as a partial row, as the merged search writes one: %v", tc.number, err)
				}
			} else {
				storeFirstSourceDelivery(t, ctx, pool, tc.number, pull, &issues.bystander)
			}

			armed = true
			reconcile := NewReconcile(pool, client, events.NewBroker(), unrenamed())
			if tc.partial {
				if err := reconcile.reconcilePartialPullRequests(ctx, newAbsenceBudget()); err != nil {
					t.Fatalf("complete the partial rows: %v", err)
				}
			} else if err := reconcile.reconcilePullRequestHeads(ctx, time.Now(), newAbsenceBudget()); err != nil {
				t.Fatalf("read the facts line: %v", err)
			}
			if !edited {
				t.Fatalf("no read of #%d's commits came after the reader's read of the pull request, so the edit never landed during a read", tc.number)
			}
			if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
				t.Fatalf("write the issue of every stored pull request: %v", err)
			}

			head := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number).IssueKey)
			if timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", tc.number); head != issues.own || timeline != issues.own {
				t.Fatalf("after a read the edit overtook, #%d's results row is credited to %q and its timeline row to %q, want both %s: that read saw the text before the edit",
					tc.number, head, timeline, issues.own)
			}
		})
	}
}

// TestARateLimitedEditAfterTheMergeLeavesTheAnswerToTheNextPass: an `edited` envelope of a merged
// pull request whose edited text names no issue above the commit messages needs those messages,
// and GitHub can answer that read with a rate limit. The texts are then stored with the messages
// not read, so the statement answers that the pull request's issue is not known rather than
// keeping the issue the read before the edit credited: no reader by issue holds it, and the facts
// line reads it again at the next pass, a merged row included (factsLineJudged). A rule that kept
// the earlier read's issue, and the earlier read's time, left a merged row credited by the text
// before the edit for good.
func TestARateLimitedEditAfterTheMergeLeavesTheAnswerToTheNextPass(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	seedDeliverySettings(t, ctx, pool)
	const number = 507
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work\n\nDispatch: " + issues.own}, merged: true,
	}
	fake := newFakeGitHub(t)
	limited := false
	serveFirstSourcePullIn(t, fake, "acme/gadgets", number, &pull, func(w http.ResponseWriter) bool {
		if !limited {
			return false
		}
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		return true
	})

	// The merge as Dispatch stores it: both rows credited to the issue the body's trailer names.
	if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)
	if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}

	// The edit takes the trailer out of the body, so only the commit messages name an issue, and
	// GitHub answers their read with a rate limit.
	pull.body, pull.updated, limited = "The work, described.", "2026-11-28T13:30:00Z", true
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, unrenamed())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, "acme/gadgets", number, "edited", pull)); err == nil {
		t.Fatalf("the rate-limited edited envelope of #%d was acknowledged, want the read owed and the envelope handed back", number)
	}
	if answer := answerOf(t, unrenamed(), ctx, pool, "acme/gadgets", number); answer != "nobody from none, no facts" {
		t.Fatalf("after the rate-limited edit #%d answers %q, want %q: the edited text names no issue above the commit messages, which are not read",
			number, answer, "nobody from none, no facts")
	}
	if headSetHolds(t, ctx, pool, issues.bystander, number) {
		t.Fatalf("%s's head set still holds #%d after the edit, want it out: the issue it was credited by is no longer in its text", issues.bystander, number)
	}

	limited = false
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed())
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now(), newAbsenceBudget()); err != nil {
		t.Fatalf("re-read the pull request heads: %v", err)
	}
	head := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", number).IssueKey)
	if timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", number); head != issues.own || timeline != issues.own {
		t.Fatalf("after the edit and a pass #%d's results row is credited to %q and its timeline row to %q, want both %s, the issue the commit messages' trailer names",
			number, head, timeline, issues.own)
	}
}
