package delivery

import (
	"maps"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestTheReaderReplacesAMergedPullFromARecreatedRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 71
	reader := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
	original := map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": repo, "number": "71",
		"head_repo": repo, "head_ref": "topic", "head_sha": headReadX, "base_ref": "main",
		"pull_repository_id": "31", "pull_request_id": "7171",
		"author":           "alice",
		"merge_commit_sha": headReadMerge, "merged_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
	}
	if _, err := reader.recordPullRequestHead(withDeliveryID(ctx, "old-merge"), original, number); err != nil {
		t.Fatal(err)
	}
	requirePullProviderIDs(t, ctx, pool, repo, number, 31, 7171)
	if got := readHead(t, ctx, pool, repo, number); got.State != "merged" {
		t.Fatalf("the original pull state = %q, want merged", got.State)
	}

	payload := maps.Clone(original)
	payload["action"], payload["merged"], payload["updated_at"] = "opened", "false", "2026-12-02T00:00:00Z"
	payload["pull_repository_id"], payload["pull_request_id"], payload["head_sha"] = "32", "8080", headReadXB
	payload["author"] = "bob"
	delete(payload, "merge_commit_sha")
	delete(payload, "merged_at")
	if _, err := reader.recordPullRequestHead(withDeliveryID(ctx, "new-open"), payload, number); err != nil {
		t.Fatal(err)
	}
	checkOpen := func() {
		t.Helper()
		requirePullProviderIDs(t, ctx, pool, repo, number, 32, 8080)
		if got := readHead(t, ctx, pool, repo, number); got.State != "open" || got.HeadSHA != headReadXB {
			t.Fatalf("the replacement pull has state %q and head %q, want open at %s", got.State, got.HeadSHA, headReadXB)
		}
		var author string
		if err := pool.QueryRow(ctx, `select coalesce(pull_request_author, '') from pull_request_heads where repo = $1 and number = $2`,
			repo, number).Scan(&author); err != nil {
			t.Fatal(err)
		}
		if author != "bob" {
			t.Fatalf("replacement pull keeps author %q, want bob", author)
		}
	}
	checkOpen()

	if _, err := reader.recordPullRequestHead(withDeliveryID(ctx, "late-old-merge"), original, number); err != nil {
		t.Fatal(err)
	}
	checkOpen()
}

func TestARecreatedPullDoesNotReuseTheOldPullsCommitKeys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	mentioned := seedGadgetsIssue(t, ctx, pool, 1)
	oldTrailer := seedGadgetsIssue(t, ctx, pool, 3)
	seedProjectRepositoryID(t, ctx, pool, "GDGT", gadgetsRepo, 31)
	const number = 71
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/71", func(w http.ResponseWriter, _ *http.Request) {
		pull := headReadPullJSON(number, true)
		pull["id"] = 7171
		base := pull["base"].(map[string]any)
		base["sha"] = headReadXB
		base["repo"].(map[string]any)["id"] = 31
		mustEncode(t, w, pull)
	})
	fake.handle("GET /repos/acme/gadgets/pulls/71/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadCommit(headReadFirst, "Earlier work\n\nDispatch: "+oldTrailer), headReadCommit(headReadX, "New work")})
	})
	attributor := NewAttributor()
	if err := attributor.RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatal(err)
	}
	requirePullProviderIDs(t, ctx, pool, gadgetsRepo, number, 31, 7171)
	if keys := storedCommitKeysAt(t, ctx, pool, number, headReadX); len(keys) != 1 || keys[0] != oldTrailer {
		t.Fatalf("old pull's stored commit keys = %v, want [%s]", keys, oldTrailer)
	}

	seedProjectRepositoryID(t, ctx, pool, "GDGT", gadgetsRepo, 32)
	in := newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: pool, Attributor: attributor})
	if _, err := in.recordPullRequestHead(ctx, map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": gadgetsRepo, "number": "71",
		"head_repo": gadgetsRepo, "head_ref": "topic", "head_sha": headReadX, "base_ref": "main",
		"base_sha": headReadFirst, "body": "This work addresses " + mentioned + ".",
		"pull_repository_id": "32", "pull_request_id": "8080", "updated_at": "2026-12-02T00:00:00Z",
	}, number); err != nil {
		t.Fatal(err)
	}
	requirePullProviderIDs(t, ctx, pool, gadgetsRepo, number, 32, 8080)
	var issue *string
	var complete bool
	if err := pool.QueryRow(ctx, `select issue_key, attribution_complete from pull_request_heads where repo = $1 and number = $2`,
		gadgetsRepo, number).Scan(&issue, &complete); err != nil {
		t.Fatal(err)
	}
	if issue != nil || complete {
		t.Fatalf("replacement pull stores issue %q, complete %t, want no issue and incomplete", creditedTo(issue), complete)
	}
	if keys := storedCommitKeysAt(t, ctx, pool, number, headReadX); keys != nil {
		t.Fatalf("replacement pull keeps the old pull's commit keys %v", keys)
	}
}

// The open event has no verified base, so the reader cannot cache its commit keys.
func TestBothPullIntakesCanReceiveTheSameDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 1)
	attributor := NewAttributor()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadCommit(headReadX, "The work\n\nDispatch: "+issue)})
	})
	reader := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, attributor)
	eventOnly := newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: pool, Attributor: attributor})
	for _, row := range []struct {
		name        string
		number      int
		readerFirst bool
	}{
		{name: "the reader completes the event-only write", number: 61},
		{name: "an event-only replay leaves the reader's write alone", number: 62, readerFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			number := strconv.Itoa(row.number)
			delivery := withDeliveryID(ctx, "same-pull-delivery-"+number)
			payload := map[string]string{
				"kind": "pr", "action": "opened", "merged": "false", "repo": gadgetsRepo, "number": number,
				"head_repo": gadgetsRepo, "head_ref": "topic", "head_sha": headReadX, "base_ref": "main",
				"updated_at": "2026-12-01T00:00:00Z",
			}
			record := func(in *Intake) {
				t.Helper()
				if _, err := in.recordPullRequestHead(delivery, payload, row.number); err != nil {
					t.Fatal(err)
				}
			}
			check := func(wantIssue string, wantComplete bool) {
				t.Helper()
				var gotIssue string
				var complete bool
				if err := pool.QueryRow(ctx, `select coalesce(issue_key, ''), attribution_complete
					from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, row.number).Scan(&gotIssue, &complete); err != nil {
					t.Fatal(err)
				}
				if gotIssue != wantIssue || complete != wantComplete {
					t.Fatalf("stored issue %q, complete %t, want issue %q, complete %t", gotIssue, complete, wantIssue, wantComplete)
				}
			}
			if !row.readerFirst {
				record(eventOnly)
				check("", false)
				record(reader)
				check(issue, true)
				return
			}

			record(reader)
			check(issue, true)
			record(eventOnly)
			check(issue, true)
		})
	}
}

func TestAReaderlessReplayLeavesRefreshedMergeAttributionAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = firstEventNumber
	seedEventPullRequest("merged")(t, pool, number)
	at := formerHeadsAt(10)
	payload := withTestIDs(envelopePayload(t, pullRequestWebhook("",
		"edited", number, eventHead(number), "main", "c"+eventHead(number)[1:],
		at.Format(time.RFC3339), at.Format(time.RFC3339))), deliveryRepo, number)
	reader := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
	eventOnly := newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: pool, Attributor: NewAttributor()})
	delivery := withDeliveryID(ctx, "edited-merged-pull")
	if _, failures := reader.eventApply().pullRequest(delivery, nil, payload); len(failures) != 0 {
		t.Fatalf("the reader applied the edit: %v", failures)
	}
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: deliveryRepo, Number: number, Title: "the work", URL: "https://github.com/" + deliveryRepo + "/pull/" + strconv.Itoa(number),
		Author: "octocat", CreatedAt: &at, MergedAt: &at, Attribution: ownHead(deliveryRepo, AttributionInputs{}),
	}); err != nil {
		t.Fatal(err)
	}
	read := func() (bool, time.Time) {
		t.Helper()
		var stale bool
		var updated time.Time
		if err := pool.QueryRow(ctx, `select attribution_inputs_stale, updated_at from delivery_pull_requests where repo = $1 and number = $2`,
			deliveryRepo, number).Scan(&stale, &updated); err != nil {
			t.Fatal(err)
		}
		return stale, updated
	}
	stale, refreshedAt := read()
	if stale {
		t.Fatal("the reader's refreshed attribution inputs are stale before replay")
	}
	if _, failures := eventOnly.eventApply().pullRequest(delivery, nil, payload); len(failures) != 0 {
		t.Fatalf("the readerless intake replayed the edit: %v", failures)
	}
	if stale, updated := read(); stale || !updated.Equal(refreshedAt) {
		t.Errorf("the readerless replay changed refreshed attribution: stale=%t, updated=%s, want fresh at %s", stale, updated, refreshedAt)
	}
}

func TestPullEventStoresIDsWhenTheMergeCommitIsMissing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 71
	in := newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: pool, Attributor: NewAttributor()})
	if _, err := in.recordPullRequestHead(ctx, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": repo, "number": "71",
		"head_repo": repo, "head_ref": "topic", "head_sha": headReadX, "base_ref": "main",
		"pull_repository_id": "31", "pull_request_id": "7171", "updated_at": "2026-12-01T00:00:00Z",
	}, number); err != nil {
		t.Fatal(err)
	}
	requirePullProviderIDs(t, ctx, pool, repo, number, 31, 7171)
}
