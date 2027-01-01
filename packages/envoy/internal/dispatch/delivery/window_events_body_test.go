package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

// Each push to a branch below, sent as a marker, moves its base at the push time its envelope's
// fields carry. A deletion of the branch moves it as a confirmed rewrite, whether or not those
// fields carry the push's force flag: a push that deletes the branch confirms the rewrite by
// itself. For any other push, where those fields carry the force flag, the move is known; without
// it, the move is one the window cannot judge. A tag's push marks no base.
func TestAPushWithoutItsBodyMarksTheBaseOfABranchAndNoneForATag(t *testing.T) {
	t.Parallel()
	const pushedAt = 1788433500
	for _, tc := range []struct {
		name, ref, before, after, want string
		keepFlag                       bool
	}{
		{"a branch deleted with its force flag", "refs/heads/release", "4", "0", "release uncertain=false at the push time=true", true},
		{"a branch deleted without a force flag", "refs/heads/release", "4", "0", "release uncertain=false at the push time=true", false},
		{"a tag deleted", "refs/tags/release", "4", "0", "", true},
		{"a tag made", "refs/tags/release", "0", "5", "", true},
		{"a branch made with its force flag", "refs/heads/release", "0", "5", "release uncertain=false at the push time=true", true},
		{"a branch moved without a force flag", "refs/heads/release", "4", "5", "release uncertain=true at the push time=true", false},
		{"a tag moved without a force flag", "refs/tags/release", "4", "5", "", false},
	} {
		for format, digits := range map[string]int{"SHA-1": 40, "SHA-256": 64} {
			t.Run(tc.name+", "+format, func(t *testing.T) {
				t.Parallel()
				r, _, in := windowRepairTestRig(t)
				after := strings.Repeat(tc.after, digits)
				body := windowPushBody(strings.Repeat(tc.before, digits), after)
				body["ref"], body["created"] = tc.ref, tc.before == "0"
				head := after
				if tc.after == "0" {
					head = ""
					body["deleted"], body["head_commit"], body["commits"] = true, nil, []any{}
				}
				// A decoded body holds its numbers as float64, the type the envelope reads a push time from.
				body["repository"].(map[string]any)["pushed_at"] = float64(pushedAt)
				if !tc.keepFlag {
					delete(body, contracts.GithubPushForcedField)
				}
				input := contracts.GithubEnvelopeInput{Event: "push", Delivery: "delivery-ref", Body: body, EventID: "event-ref", TraceID: "trace-ref"}
				marker := contracts.GithubBodyMarker(contracts.GithubEnvelope(input), input, 2<<20, "past max_payload")
				if got := marker.GithubBodyOmitted.HeadSha; got != head {
					t.Errorf("the marker names head %q, want %q", got, head)
				}
				if _, err := in.route(t.Context(), nil, &marker); err != nil {
					t.Fatalf("route the marker: %v", err)
				}
				var moved string
				if err := r.pool.QueryRow(t.Context(), `
					select coalesce(string_agg(base_ref || ' uncertain=' || uncertain::text ||
						' at the push time=' || (pushed_at = to_timestamp($1::bigint))::text, ', ' order by base_ref), '')
					from merge_window_base_force_pushes where repo = 'acme/widgets'`, pushedAt).Scan(&moved); err != nil {
					t.Fatal(err)
				}
				if moved != tc.want {
					t.Errorf("bases marked as moved = %q, want %q", moved, tc.want)
				}
			})
		}
	}
}

func TestAMalformedBodyReturnsItsWindowSourceWithoutParking(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := &contracts.Envelope{EventID: "delivery-bad-labels", Source: "github", SourceEventID: "delivery-bad-labels",
		Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.7", GithubEvent: "pull_request",
		GithubBody: `{"action":"labeled","number":7,"repository":{"full_name":"acme/widgets"},"pull_request":{"number":7,"labels":"bug"}}`}
	handled, failures := in.route(ctx, nil, envelope)
	err := joined(failures)
	var window *windowDeliveryError
	if handled || !errors.Is(err, errWindowMalformed) || !errors.As(err, &window) {
		t.Fatalf("route of a body whose view does not decode = %t, %v; want not handled and its malformed source", handled, err)
	}
	if window.source.repo != "acme/widgets" || window.source.number != 7 {
		t.Fatalf("the malformed body returned source %+v, want acme/widgets#7", window.source)
	}
	if got := windowGapsRecorded(t, ctx, pool); got != 0 {
		t.Errorf("%d gaps recorded before the delivery settles, want none", got)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-bad-labels"); effects["merge_window"] != 0 {
		t.Errorf("the malformed body's delivery claimed %v, want no window effect", effects)
	}
}

func TestAnEventPastItsDeliveriesIsParkedOnAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	client := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	gate, message := storetest.NewStatementGate(), clocktest.New(time.Now())
	in := newIntake(tuning, client, storetest.Traced(t, pool, gate, nil), deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.windowRepos, in.clock = []string{deliveryRepo}, message
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return writesWindowFacts.MatchString(data.SQL) }, func(ctx context.Context, _ *pgx.Conn) {
		message.Advance(tuning.messageTimeout)
		<-ctx.Done()
	})
	startIntake(t, in)
	awaitBoundDurable(t, client)
	if err := client.Publish(*windowBodyEnvelope(t, "delivery-slow", "pr.7", "pull_request",
		windowPullRequestBody("opened", 7, "head-7", "2026-09-03T12:02:00Z", 3, 40, 2))); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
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
	var position uint64
	if err := pool.QueryRow(ctx, `select stream_seq from merge_window_event_positions where repo = 'acme/widgets'`).Scan(&position); err != nil {
		t.Fatal(err)
	}
	if last := streamLastSeq(t, client); position != last {
		t.Errorf("the window stands at the stream's message %d after the park, want the parked event's %d", position, last)
	}
}
