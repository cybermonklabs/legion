package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow(t *testing.T) {
	t.Parallel()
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

	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)

	pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the edited envelope of #%d: %v", number, err)
	}

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey)
	if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", number); head != issues.own || delivery != issues.own {
		t.Fatalf("after the edit and a pass #%d's head row is credited to %q and its delivery row to %q, want both %s, the issue the edited trailer names",
			number, head, delivery, issues.own)
	}
}

// requireWordsRead takes the outsider's reads of a merged pull request and of its checks run, both hidden while its words
// are unread, since the repository is one that a hidden project names.
func (r *itemProtectionRig) requireWordsRead(t *testing.T, when string, number int, want bool) {
	t.Helper()
	r.settle(t)
	if got := r.windowHolds(t, r.outsider, number); got != want {
		t.Errorf("%s, the delivery window answers the outsider with #%d: %t, want %t", when, number, got, want)
	}
	var runs int
	if err := r.requests.QueryRow(r.outsider, `select count(*) from delivery_runs where repo = $1 and pr_number = $2`, gadgetsRepo, number).Scan(&runs); err != nil {
		t.Fatalf("%s, read the checks run of #%d as the outsider: %v", when, number, err)
	}
	if got := runs == 1; got != want {
		t.Errorf("%s, the outsider reads the checks run of #%d: %t, want %t", when, number, got, want)
	}
}

func TestAMergeReadWithANewTitleLeavesItsPullRequestReadable(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	settings := DeliverySettings{DeployRepo: deliveryRepo, PopulationAuthors: []string{"octocat"}}
	number := 760
	for _, title := range []struct{ name, text string }{
		{"names the same issue", rig.own + ": the work"},
		{"names no issue", "feat: the work"},
	} {
		for _, writer := range []struct {
			name  string
			write func(t *testing.T, fake *fakeGitHub, number int, pull firstSourcePull)
		}{
			{"the merged event", func(t *testing.T, fake *fakeGitHub, number int, pull firstSourcePull) {
				intake := newIntake(tuningFor(t), nil, rig.pool, deliveryTestLeases(t, rig.pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
				if wrote, err := intake.handlePullRequestEnvelope(rig.ctx, &settings, firstSourceEnvelope(t, number, "closed", pull)); err != nil || !wrote {
					t.Fatalf("handle the merged event of #%d = stored its row %t, %v; want true", number, wrote, err)
				}
			}},
			{"the reconcile's completion of a row that an event completed first", func(t *testing.T, fake *fakeGitHub, number int, _ firstSourcePull) {
				reconcile := NewReconcile(rig.pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
				if err := reconcile.completePartialPullRequest(rig.ctx, DeliveryPullRequest{Repo: gadgetsRepo, Number: number}); err != nil {
					t.Fatalf("complete #%d: %v", number, err)
				}
			}},
		} {
			number++
			t.Run(writer.name+", with a title that "+title.name, func(t *testing.T) {
				pull := firstSourcePull{title: title.text, body: "Some work.", branch: "legion/" + rig.own, commits: []string{"Do the work"}, merged: true}
				storeFirstSourceDelivery(t, rig.ctx, rig.pool, number, pull, &rig.own)
				rig.recordRun(t, number)
				rig.requireWordsRead(t, "before the new title", number, true)

				pull.title += ", renamed"
				fake := newFakeGitHub(t)
				serveFirstSourcePull(t, fake, number, &pull)
				writer.write(t, fake, number, pull)
				var stored string
				if err := rig.pool.QueryRow(rig.ctx, `select title from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&stored); err != nil || stored != pull.title {
					t.Fatalf("#%d is stored under the title %q (%v), want %q", number, stored, err, pull.title)
				}
				if got, want := rig.evidence(t, number), (inputEvidence{issue: rig.own, arrays: 7, headRead: true}); got != want {
					t.Errorf("after the new title the row of #%d holds %+v, want %+v", number, got, want)
				}
				rig.requireWordsRead(t, "after the new title", number, true)

				claimMarkExec(t, rig.pool, `update delivery_pull_requests
					set title = title || ' again', attribution_title_only_keys = attribution_title_only_keys
					where repo = $1 and number = $2`, gadgetsRepo, number)
				rig.requireWordsRead(t, "control: after one statement stored a new title beside equal keys", number, false)
			})
		}
	}
}

func TestANewTitleWhoseWordsAreNotReadHidesItsPullRequestUntilTheyAre(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	settings := DeliverySettings{DeployRepo: deliveryRepo, PopulationAuthors: []string{"octocat"}}
	for _, tc := range []struct {
		name   string
		number int
		write  func(t *testing.T, fake *fakeGitHub, number int, pull firstSourcePull)
	}{
		{"a write that gives no words", 771, func(t *testing.T, _ *fakeGitHub, number int, pull firstSourcePull) {
			if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
				Repo: gadgetsRepo, Number: number, Title: pull.title, URL: firstSourceURL(number), Author: "octocat",
				CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, IssueKey: &rig.own,
			}); err != nil {
				t.Fatalf("store the title of #%d alone: %v", number, err)
			}
		}},
		{"a merged event on a row that an edit made stale", 772, func(t *testing.T, fake *fakeGitHub, number int, pull firstSourcePull) {
			intake := newIntake(tuningFor(t), nil, rig.pool, deliveryTestLeases(t, rig.pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
			for _, action := range []string{"edited", "closed"} {
				if _, err := intake.handlePullRequestEnvelope(rig.ctx, &settings, firstSourceEnvelope(t, number, action, pull)); err != nil {
					t.Fatalf("handle the %s event of #%d: %v", action, number, err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := firstSourcePull{title: "feat: the work", body: "Some work.", branch: "legion/" + rig.own, commits: []string{"Do the work"}, merged: true}
			storeFirstSourceDelivery(t, rig.ctx, rig.pool, tc.number, pull, &rig.own)
			rig.recordRun(t, tc.number)
			rig.requireWordsRead(t, "before the new title", tc.number, true)

			pull.title += ", renamed"
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &pull)
			tc.write(t, fake, tc.number, pull)
			rig.requireWordsRead(t, "after the new title", tc.number, false)

			reconcile := NewReconcile(rig.pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			if err := reconcile.reconcileAttributionInputs(rig.ctx); err != nil {
				t.Fatalf("read the unread attribution inputs: %v", err)
			}
			rig.requireWordsRead(t, "after the next read of its words", tc.number, true)
		})
	}
}
