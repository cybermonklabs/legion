package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func windowBodyEnvelope(t *testing.T, delivery, kind, event string, body map[string]any) *contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return &contracts.Envelope{EventID: delivery, Source: "github", SourceEventID: delivery,
		Topic: contracts.GithubTopicPrefix + "acme.widgets." + kind, GithubEvent: event, GithubBody: string(raw)}
}

func windowPullRequestBody(action string, number int, head, updatedAt string, changedFiles, additions, deletions int) map[string]any {
	return map[string]any{
		"action": action, "number": number,
		"pull_request": map[string]any{
			"number": number, "state": "open", "draft": false, "merged": false, "title": "a change",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), "user": map[string]any{"login": "octocat"},
			"created_at": "2026-09-03T11:00:00Z", "updated_at": updatedAt, "labels": []any{},
			"changed_files": changedFiles, "additions": additions, "deletions": deletions,
			"head": map[string]any{"ref": fmt.Sprintf("branch-%d", number), "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main", "sha": "base", "repo": map[string]any{"full_name": "acme/widgets"}},
		},
		"repository": map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}, "default_branch": "main"},
		"sender":     map[string]any{"login": "octocat"},
	}
}

func TestWindowLabelJournalUsesTheWebhookLabelAndActor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, row := range []struct {
		number int
		action string
		extra  map[string]any
		want   string
	}{
		{7, "labeled", map[string]any{
			"label": map[string]any{"name": "merge-window:held"}, "sender": map[string]any{"login": "label-writer[bot]"},
			"installation": map[string]any{"id": 99}, "performed_via_github_app": map[string]any{"id": 42},
		}, "labeled merge-window:held label-writer[bot] 42"},
		{8, "unlabeled", map[string]any{
			"label": map[string]any{"name": "priority"}, "sender": map[string]any{"login": "octocat"},
			"installation": map[string]any{"id": 99},
		}, "unlabeled priority octocat -"},
		{9, "labeled", map[string]any{"sender": nil}, "labeled - - -"},
		{10, "synchronize", map[string]any{"label": map[string]any{"name": "priority"}}, "push - - -"},
		{11, "unlabeled", map[string]any{"label": "malformed", "performed_via_github_app": map[string]any{"id": "invalid"}}, "unlabeled - octocat -"},
	} {
		body := windowPullRequestBody(row.action, row.number, "head", "2026-09-03T12:02:00Z", 3, 40, 2)
		for key, value := range row.extra {
			body[key] = value
		}
		envelope := windowBodyEnvelope(t, fmt.Sprintf("label-delivery-%d", row.number), fmt.Sprintf("pr.%d", row.number), "pull_request", body)
		if _, err := in.route(ctx, nil, envelope); err != nil {
			t.Fatalf("route %s: %v", envelope.SourceEventID, err)
		}
		var got string
		if err := pool.QueryRow(ctx, `
			select kind || ' ' || coalesce(label_name, '-') || ' ' || coalesce(actor_login, '-') || ' ' || coalesce(actor_app_id::text, '-')
			from merge_window_events where repo = 'acme/widgets' and number = $1`, row.number).Scan(&got); err != nil || got != row.want {
			t.Fatalf("journal for #%d = %q, %v; want %q", row.number, got, err, row.want)
		}
	}
}

func windowReviewBody(number int, id int64, reviewer, state, commit, head, submittedAt string) map[string]any {
	return map[string]any{
		"action": "submitted",
		"review": map[string]any{"id": id, "state": state, "commit_id": commit, "submitted_at": submittedAt,
			"user": map[string]any{"login": reviewer}, "html_url": "https://github.com/acme/widgets/pull/7#review"},
		"pull_request": map[string]any{"number": number, "head": map[string]any{"sha": head, "ref": fmt.Sprintf("branch-%d", number)},
			"base": map[string]any{"ref": "main"}},
		"repository": map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}},
		"sender":     map[string]any{"login": reviewer},
	}
}

func windowPushBody(before, after string, paths ...string) map[string]any {
	return map[string]any{
		"ref": "refs/heads/main", "before": before, "after": after, "forced": false, "created": false, "deleted": false,
		"pusher": map[string]any{"name": "octocat"}, "sender": map[string]any{"login": "octocat"},
		"head_commit": map[string]any{"id": after, "message": "a change"},
		"commits":     []any{map[string]any{"id": after, "added": []any{}, "removed": []any{}, "modified": paths}},
		"repository":  map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}, "default_branch": "main", "pushed_at": 1788433500},
	}
}

func windowFactsCounts(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
	t.Helper()
	var line string
	if err := pool.QueryRow(ctx, `
		select 'head=' || head_sha || ' files=' || coalesce(changed_files::text, '-') || ' +' || coalesce(additions::text, '-') ||
			' -' || coalesce(deletions::text, '-')
		from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).Scan(&line); err != nil {
		t.Fatalf("read the window facts of #%d: %v", number, err)
	}
	return line
}

// Each of GitHub's events the window reads moves the window's state from the body it carries, with
// no read of GitHub at all: a synchronize moves #7's head and records the counts its files are keyed
// by, an approval records the reviewer's opinion (unconfirmed until a writers-only read answers it),
// and a push to the base moves the base and owes the CODEOWNERS file a read, since it touched it.
// Each envelope carries its body alone, as a listener whose capped payload has gone publishes it.
// Each event's write is claimed for its delivery (applied_deliveries, effect merge_window) in its
// transaction, so the same deliveries again write nothing more: the facts, the opinion, the journal
// and the claims stand as they were. A marker, the stand-in for a body too large for one message,
// builds no fact and owes one read of the pull request it names.
//
// Fails at the base: route drops an envelope with no payload before the window sees it, so #7 stays
// at head-7, no opinion or base moves, and no column holds the counts.
func TestAWindowEventMovesTheStateWithNoFullRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the cold start's read: %v", err)
	}
	requests := fake.requests.Load()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelopes := []*contracts.Envelope{
		windowBodyEnvelope(t, "delivery-synchronize", "pr.7", "pull_request", windowPullRequestBody("synchronize", 7, "head-7b", "2026-09-03T12:02:00Z", 3, 40, 2)),
		windowBodyEnvelope(t, "delivery-review", "pr.7.review", "pull_request_review", windowReviewBody(7, 701, "bob", "approved", "head-7b", "head-7b", "2026-09-03T12:03:00Z")),
		windowBodyEnvelope(t, "delivery-push", "push.branch.main", "push", windowPushBody("base", "base-2", ".github/CODEOWNERS")),
	}
	route := func(step string) {
		t.Helper()
		for _, envelope := range envelopes {
			if _, err := in.route(ctx, nil, envelope); err != nil {
				t.Fatalf("%s: route %s: %v", step, envelope.SourceEventID, err)
			}
		}
	}
	route("the events")
	state := func(step string) string {
		t.Helper()
		var review, base string
		if err := r.pool.QueryRow(ctx, `select state || ' writer=' || write_access::text || ' at ' || commit_sha from pull_request_reviews
			where repo = 'acme/widgets' and number = 7 and reviewer = 'bob'`).Scan(&review); err != nil {
			t.Fatalf("%s: read bob's opinion of #7: %v", step, err)
		}
		if err := r.pool.QueryRow(ctx, `select base_sha || ' code_owners_owed=' || code_owners_owed::text from merge_window_repositories
			where repo = 'acme/widgets'`).Scan(&base); err != nil {
			t.Fatalf("%s: read the repository's base: %v", step, err)
		}
		return windowFactsCounts(t, ctx, r.pool, 7) + "\nreview " + review + "\nbase " + base
	}
	const want = "head=head-7b files=3 +40 -2\nreview APPROVED writer=false at head-7b\nbase base-2 code_owners_owed=true"
	if got := state("after the events"); got != want {
		t.Fatalf("the window after the events:\n%s\nwant\n%s", got, want)
	}
	journal := journalRowsSince(t, ctx, r.pool, 0)
	for _, envelope := range envelopes {
		if effects := appliedEffects(t, ctx, r.pool, envelope.SourceEventID); effects["merge_window"] != 1 {
			t.Errorf("delivery %s claimed %v, want the window's effect once", envelope.SourceEventID, effects)
		}
	}

	route("the same deliveries again")
	if got := state("after the same deliveries again"); got != want {
		t.Errorf("the window after the same deliveries again:\n%s\nwant\n%s", got, want)
	}
	if got := journalRowsSince(t, ctx, r.pool, 0); got != journal {
		t.Errorf("the journal after the same deliveries again:\n%s\nwant\n%s", got, journal)
	}
	for _, envelope := range envelopes {
		if effects := appliedEffects(t, ctx, r.pool, envelope.SourceEventID); effects["merge_window"] != 1 {
			t.Errorf("delivery %s claimed %v after it came again, want the window's effect once", envelope.SourceEventID, effects)
		}
	}

	marker := &contracts.Envelope{EventID: "delivery-marker", Source: "github", SourceEventID: "delivery-marker",
		Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.8", GithubEvent: "pull_request",
		GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", BodyBytes: 2 << 20, Event: "pull_request",
			Action: "synchronize", Delivery: "delivery-marker", Repository: "acme/widgets", Number: "8", HeadSha: "head-8"}}
	if _, err := in.route(ctx, nil, marker); err != nil {
		t.Fatalf("route the marker: %v", err)
	}
	var facts int
	var owed string
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts where repo = 'acme/widgets' and number = 8`).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(ctx, `select coalesce(string_agg(number || ' ' || reason, ', ' order by number), '') from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatalf("read the repairs owed: %v", err)
	}
	if facts != 0 || owed != "7 mergeable, 8 marker" {
		t.Errorf("after the marker of #8: %d facts rows of #8 and repairs owed %q, want none and a mergeable read of #7 for its push and one read of #8 for its marker", facts, owed)
	}
	if got := fake.requests.Load(); got != requests {
		t.Errorf("the events made %d requests to GitHub, want none", got-requests)
	}
}

// A body that names its repository and pull request but whose view does not decode (labels as a
// string, where GitHub sends objects) is malformed: no delivery of it can apply it, so it is parked
// as a gap of the repository its subject names, which owes acme/widgets a cold start, and its
// delivery's merge_window claim is recorded with it; route answers no error, so the envelope is
// acknowledged only once the park has committed.
//
// Fails where the view's failure loses the source's repository: the park records nothing.
func TestAMalformedBodyIsParkedAsAGapOfItsRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := &contracts.Envelope{EventID: "delivery-bad-labels", Source: "github", SourceEventID: "delivery-bad-labels",
		Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.7", GithubEvent: "pull_request",
		GithubBody: `{"action":"labeled","number":7,"repository":{"full_name":"acme/widgets"},"pull_request":{"number":7,"labels":"bug"}}`}
	if handled, err := in.route(ctx, nil, envelope); err != nil || handled {
		t.Fatalf("route of a body whose view does not decode = %t, %v; want not handled and no error", handled, err)
	}
	if got := windowGapsRecorded(t, ctx, pool); got != 1 {
		t.Errorf("%d gaps recorded after a body whose view does not decode, want one of acme/widgets", got)
	}
	var repo string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(coalesce(repo, '(every)'), ','), '') from merge_window_event_gaps`).Scan(&repo); err != nil {
		t.Fatal(err)
	}
	if repo != "acme/widgets" {
		t.Errorf("the gap names %q, want acme/widgets", repo)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-bad-labels"); effects["merge_window"] != 1 {
		t.Errorf("the malformed body's delivery claimed %v, want the window's effect once", effects)
	}
}

// An event whose window write failed in every delivery allowed is parked on a context of its own
// (parkPastCap), so a write that failed because the message's context ended, as one whose handler
// used the whole deadline does, still has its pull request owe one read, with the delivery's claim;
// deliver then acknowledges the envelope rather than hand it back to hold one of the durable's few
// in-flight places again (windowNotRecorded).
//
// Fails where the park runs on the message's ended context: no debt and no claim.
func TestAnEventPastItsDeliveriesIsParkedOnAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	ended, cancel := context.WithCancel(withDeliveryID(ctx, "delivery-slow"))
	cancel()
	in.parkPastCap(ended, contracts.GithubTopicPrefix+"acme.widgets.pr.7", errWindowNotRecorded)
	var owed string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(number || ' ' || reason, ', '), '') from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed != "7 not_applied" {
		t.Errorf("repairs owed after the park = %q, want one read of #7", owed)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-slow"); effects["merge_window"] != 1 {
		t.Errorf("the parked event's delivery claimed %v, want the window's effect once", effects)
	}
}
