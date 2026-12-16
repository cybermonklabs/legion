package delivery

// The intake in a deployment that has never saved delivery settings. A pull request's head row is
// what a `before_merge` check's results are compared with and what a check CI proves is read at
// (api/results_ci.go, NewestPullRequestHead), and no part of the delivery timeline, so the intake
// binds its durable and writes that row whatever the settings say; only the delivery timeline's
// own work waits for the settings. Its first bind starts at the stream's next message, so a
// deployment that turns the intake on does not replay the stream's whole retained history.

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// openedForKey is the `pull_request` envelope GitHub's `opened` makes for a pull request of
// deliveryRepo whose branch is legion/<key> and whose body names the issue on a `Dispatch:` line,
// at head sha: the shape a Legion implementer opens.
func openedForKey(number int, key, sha string) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": deliveryRepo,
		"number": fmt.Sprint(number), "title": "feat: a widget",
		"body": "Dispatch: " + key, "author": "legion-implementer[bot]",
		"url":      fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number),
		"head_ref": "legion/" + key, "head_repo": deliveryRepo, "head_sha": sha, "base_ref": "main",
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
}

// headRows is how many pull_request_heads rows deliveryRepo's pull request number has.
func headRows(t *testing.T, ctx context.Context, pool *store.Pool, number int) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = $1 and number = $2`,
		deliveryRepo, number).Scan(&rows); err != nil {
		t.Fatalf("count the head rows of %s#%d: %v", deliveryRepo, number, err)
	}
	return rows
}

// The reported case: a deployment with no delivery_settings row, and a pull request opened on a
// repository Dispatch serves, its branch legion/<KEY> and its body `Dispatch: <KEY>`. The intake
// binds its durable, writes the head row attributed to KEY, and the read `dispatch results` makes
// (NewestPullRequestHead) finds that head, so a check CI proves is derived at it rather than read
// as no_head. The branch names an issue held to the pull request's repository, so no commit
// message is read and GitHub is asked nothing for the opened pull request. A workflow run and a
// merge in the same deployment are the delivery timeline's: the run is acknowledged and fetches
// nothing, and the merge writes its head row from GitHub's answer to the one read of the pull
// request it asks for (recordMergeRead), under the one installation token the intake mints, and
// no delivery row.
func TestAnIntakeWithNoDeliverySettingsRecordsAPullRequestsHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 58)
	settings := loadedSettingsCache(t, ctx, pool)
	if held := settings.Load(); held != nil {
		t.Fatalf("the settings cache holds %+v in a database with no delivery_settings row, want nothing", held)
	}
	fake := newFakeGitHub(t)
	const merged = 5802
	mergedHead := "5802580258025802580258025802580258025802"
	var mergeReads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", deliveryRepo, merged), func(w http.ResponseWriter, _ *http.Request) {
		mergeReads.Add(1)
		at := time.Now().UTC().Format(time.RFC3339)
		mustEncode(t, w, map[string]any{
			"number": merged, "title": "feat: a widget", "body": "Dispatch: " + key,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, merged),
			"user":     map[string]any{"login": "octocat"}, "state": "closed", "merged": true,
			"merged_at": at, "merge_commit_sha": fmt.Sprintf("%040x", merged), "updated_at": at,
			"head": map[string]any{"ref": "legion/" + key, "sha": mergedHead, "repo": map[string]any{"full_name": deliveryRepo}},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/", func(w http.ResponseWriter, r *http.Request) {
		refuseRequest(t, w, "GitHub was asked GET %s: with no settings the merge reads its pull request alone, and a workflow run reads nothing", r.URL)
	})
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), settings, NewAttributor())
	startIntake(t, intake)
	awaitPushBound(t, natsClient, "", "the intake of a deployment with no delivery settings did not bind its durable")

	const number = 5801
	sha := "5801580158015801580158015801580158015801"
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", number, openedForKey(number, key, sha))
	waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
		return fmt.Sprintf("%s#%d has %d head rows after its opened envelope, want 1\n%s",
			deliveryRepo, number, headRows(t, ctx, pool, number), intakeStateReport(t, natsClient))
	})
	head := readHead(t, ctx, pool, deliveryRepo, number)
	if head.IssueKey == nil || *head.IssueKey != key || head.State != "open" || head.HeadSHA != sha {
		t.Fatalf("the head row of %s#%d = %+v, want open at %s and attributed to %s", deliveryRepo, number, head, sha, key)
	}
	newest, found, err := NewestPullRequestHead(ctx, pool, key, HeadAnswers{})
	if err != nil || !found || newest.Number != number || newest.HeadSHA != sha {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, found %t, %v; want %s#%d at %s", key, newest, found, err, deliveryRepo, number, sha)
	}

	mergedEnvelope := openedForKey(merged, key, mergedHead)
	mergedEnvelope["action"], mergedEnvelope["merged"], mergedEnvelope["author"] = "closed", "true", "octocat"
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", merged, mergedEnvelope)
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/deploy.yml", 9101)
	awaitAcknowledged(t, natsClient)
	if rows := headRows(t, ctx, pool, merged); rows != 1 {
		t.Fatalf("%s#%d, merged with no delivery settings, has %d head rows, want 1", deliveryRepo, merged, rows)
	}
	var delivered int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests`).Scan(&delivered); err != nil {
		t.Fatalf("count the delivery rows: %v", err)
	}
	if delivered != 0 {
		t.Fatalf("delivery_pull_requests rows = %d after a merge with no delivery settings, want 0", delivered)
	}
	if runs := countRuns(t, ctx, pool); runs != 0 {
		t.Fatalf("delivery_runs rows = %d after a workflow run with no delivery settings, want 0", runs)
	}
	if reads := mergeReads.Load(); reads != 1 {
		t.Fatalf("GitHub was asked for %s#%d %d times, want once: the merge's head row is that read's answer", deliveryRepo, merged, reads)
	}
	if mints := fake.tokenMints.Load(); mints != 1 {
		t.Fatalf("minted %d installation tokens, want the one the merge's read takes: the branch attributes the pull requests, and with no settings a merge and a workflow run fetch nothing else", mints)
	}
}

// The first bind of a deployment that never had the durable starts at the stream's next message,
// as an explicit start sequence: a pull request opened before the bind, which the stream still
// holds, gets no head row from it. A take-over of that durable before it has acknowledged anything
// replays none of it either, and a pull request opened after the take-over gets its row. The
// take-over's start rules, row by row, are TestATakeOverStartsAtTheFloorRuleOrTheTip's, and the
// tests beside it take a never-bound durable and one whose floor lies past the stream's end over on
// a server (takeover_start_test.go).
func TestAFirstBindStartsAtTheStreamsNextMessageAndATakeOverKeepsThatStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 59)
	fake := newFakeGitHub(t)
	publisher := intakeTestClient(t)

	const before, after = 5901, 5902
	stored := publishPullRequestEnvelope(t, publisher, "acme", "widgets", before, openedForKey(before, key, "5901590159015901590159015901590159015901"))

	firstClient := intakeTestClient(t)
	first := newIntake(tuningFor(t), firstClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	firstCtx, stopFirst := context.WithCancel(t.Context())
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		first.Run(firstCtx)
	}()
	t.Cleanup(func() {
		stopFirst()
		<-firstDone
	})
	bound := awaitPushBound(t, publisher, "", "the first bind did not bind the durable")
	if bound.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || bound.Config.OptStartSeq != stored+1 {
		t.Fatalf("the first bind created the durable with deliver policy %v at start %d, want an explicit start at %d, the message after the one the stream held",
			bound.Config.DeliverPolicy, bound.Config.OptStartSeq, stored+1)
	}
	stopFirst()
	<-firstDone

	second := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, second)
	awaitPushBound(t, publisher, bound.Config.DeliverSubject, "the take-over did not bind the durable afresh")
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", after, openedForKey(after, key, "5902590259025902590259025902590259025902"))
	awaitAcknowledged(t, publisher)
	if rows := headRows(t, ctx, pool, after); rows != 1 {
		t.Fatalf("%s#%d, opened after the take-over, has %d head rows, want 1", deliveryRepo, after, rows)
	}
	if rows := headRows(t, ctx, pool, before); rows != 0 {
		t.Fatalf("%s#%d, opened before the first bind, has %d head rows, want 0: the take-over replayed the stream from before the durable's start", deliveryRepo, before, rows)
	}
}
