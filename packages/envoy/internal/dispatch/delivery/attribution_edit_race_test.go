package delivery

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestAnEditDuringAReadOfADeliveryRowIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		number  int
		partial bool
	}{
		{"the backfill of a row whose trailer keys were never read", 505, false},
		{"the completion of a partial row", 506, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			pull := firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
				commits: []string{"Do the work"}, merged: true,
			}
			fake := newFakeGitHub(t)
			client := fake.newTestClient()
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
			armed, edited := false, false
			serveFirstSourcePullWith(t, fake, tc.number, &pull, func(http.ResponseWriter) bool {
				if armed && !edited {
					edited = true
					pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
					if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, tc.number, "edited", pull)); err != nil {
						t.Errorf("handle the edited envelope of #%d: %v", tc.number, err)
					}
				}
				return false
			})

			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", tc.number, time.Now()); err != nil {
				t.Fatalf("read #%d: %v", tc.number, err)
			}
			if tc.partial {
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: "acme/gadgets", Number: tc.number, Title: pull.title, URL: firstSourceURL(tc.number), Author: "octocat",
					CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, Partial: true,
				}); err != nil {
					t.Fatalf("store #%d as a partial row, as the merged search writes one: %v", tc.number, err)
				}
			} else {
				storeFirstSourceDelivery(t, ctx, pool, tc.number, pull, &issues.bystander)
				eraseFirstSourceTrailerKeys(t, ctx, pool, tc.number)
			}

			armed = true
			reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
			if tc.partial {
				if err := reconcile.reconcilePartialPullRequests(ctx); err != nil {
					t.Fatalf("complete the partial rows: %v", err)
				}
			} else if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
				t.Fatalf("read the unread attribution inputs: %v", err)
			}
			if !edited {
				t.Fatalf("no read of #%d's commits came after the reader's read of the pull request, so the edit never landed during a read", tc.number)
			}
			var listed []DeliveryPullRequest
			var err error
			if tc.partial {
				listed, err = ListPartialPullRequests(ctx, pool)
			} else {
				listed, err = ListUnreadAttributionPullRequests(ctx, pool, attributionBackfillRows)
			}
			if err != nil {
				t.Fatalf("list the rows awaiting another read: %v", err)
			}
			if len(listed) != 1 || listed[0].Number != tc.number {
				t.Errorf("after a read the edit overtook, the recovery queue lists %d rows, want #%d alone: that read saw the text before the edit",
					len(listed), tc.number)
			}

			if tc.partial {
				err = reconcile.reconcilePartialPullRequests(ctx)
			} else {
				err = reconcile.reconcileAttributionInputs(ctx)
			}
			if err != nil {
				t.Fatalf("read the recovery queue again: %v", err)
			}
			if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
				t.Fatalf("attribute the stored rows: %v", err)
			}
			head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", tc.number).IssueKey)
			if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", tc.number); head != issues.own || delivery != issues.own {
				t.Fatalf("after the edit #%d's head row is credited to %q and its delivery row to %q, want both %s, the issue the edited trailer names",
					tc.number, head, delivery, issues.own)
			}
		})
	}
}

func TestARateLimitedEditAfterTheMergeLeavesTheHeadRowUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 507
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work\n\nDispatch: " + issues.own}, merged: true,
	}
	fake := newFakeGitHub(t)
	limited := false
	serveFirstSourcePullWith(t, fake, number, &pull, func(w http.ResponseWriter) bool {
		if !limited {
			return false
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		return true
	})

	now := time.Now()
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, "acme/gadgets", number, now); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)

	pull.body, pull.updated, limited = "The work, described.", "2026-11-28T13:30:00Z", true
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the rate-limited edited envelope of #%d: %v", number, err)
	}
	if stored := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(stored.IssueKey) != issues.bystander || stored.CheckedAt != nil {
		t.Fatalf("the rate-limited envelope left #%d credited to %q and read at %v, want %s kept and the row unread: its write saw less than the read before it",
			number, creditedTo(stored.IssueKey), stored.CheckedAt, issues.bystander)
	}

	limited = false
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("re-read the pull request heads: %v", err)
	}
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey)
	if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", number); head != issues.own || delivery != issues.own {
		t.Fatalf("after the edit and a pass #%d's head row is credited to %q and its delivery row to %q, want both %s, the issue the commit messages' trailer names",
			number, head, delivery, issues.own)
	}
}
