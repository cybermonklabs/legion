package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// releaseBeforeRulesetWitness is the witness that the release before this reader,
// legion-envoy-v67.4.1, stores for a delivered ruleset (recordReadinessPolicy there), the ruleset's
// own id in it: GitHub's body of the ruleset, its rules whole.
const releaseBeforeRulesetWitness = `{"action":"edited","id":%d,"target":"branch","enforcement":"active",
	"updated_at":"2026-12-31T01:34:44Z","conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}},
	"rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}}]}`

// recordReleaseBeforeRuleset stores the row that the release before this reader stores for a
// delivery of ruleset id of repo: the ruleset's own id, and its rules (releaseBeforeRulesetWitness).
func recordReleaseBeforeRuleset(t *testing.T, r *WindowReconcile, repo string, id int64) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp() - interval '1 hour', $3::jsonb)`, repo, id, fmt.Sprintf(releaseBeforeRulesetWitness, id)); err != nil {
		t.Fatal(err)
	}
}

// policyFenceRows is each row of merge_window_readiness_policy_fences, as repository:ruleset id, in
// that order.
func policyFenceRows(t *testing.T, r *WindowReconcile) []string {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select repo || ':' || ruleset_id from merge_window_readiness_policy_fences order by repo, ruleset_id`)
	if err != nil {
		t.Fatal(err)
	}
	fences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return fences
}

// The release before this reader, legion-envoy-v67.4.1, stores each ruleset delivery as a row of
// merge_window_readiness_policy_fences under the ruleset's own id, with its rules, and on each read
// compares those rules with the rules GitHub applies now. After a roll back, a rule that changed
// after such a row was stored fails each read of that release ("effective branch rules do not show
// the delivered policy"), and every pull request stays unread. So a ruleset wake deletes the other
// rows of each repository it wakes, and keeps the rows of a repository it does not wake.
//
// Fails where the wake leaves the release before's row of ruleset 71 in the repository it wakes, or
// deletes the row of another repository.
func TestARulesetWakeDropsTheRulesetRowsOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	r, _ := newReadinessTestReconcile(t)
	recordReleaseBeforeRuleset(t, r, "acme/widgets", 71)
	recordReleaseBeforeRuleset(t, r, "acme/gadgets", 71)
	if got, want := policyFenceRows(t, r), []string{"acme/gadgets:71", "acme/widgets:71"}; !slices.Equal(got, want) {
		t.Fatalf("setup: the fence rows are %v, want %v", got, want)
	}
	deliverRulesetWake(t, r)
	want := []string{"acme/gadgets:71", fmt.Sprintf("acme/widgets:%d", mergewindow.RulesetWakeFenceID)}
	if got := policyFenceRows(t, r); !slices.Equal(got, want) {
		t.Fatalf("after a ruleset wake of acme/widgets the fence rows are %v, want %v: a row of the release before left in "+
			"acme/widgets fails each of its reads after a roll back once the ruleset's rules change", got, want)
	}
}

// releaseBeforeRulesetDelivery is the envelope that the listener of legion-envoy-v67.4.1 publishes
// for a repository_ruleset delivery of the readiness App to acme/widgets (GithubReadinessEnvelope
// there): a payload of kind policy on the repository's readiness subject, with GitHub's whole body,
// or, where omitted is set, with the marker that takes the body's place when the envelope is past
// the hub's size (GithubBodyMarker there).
func releaseBeforeRulesetDelivery(t *testing.T, delivery string, omitted bool) *contracts.Envelope {
	t.Helper()
	body, err := json.Marshal(map[string]any{"action": "edited",
		"repository_ruleset": map[string]any{"id": 71, "name": "main", "target": "branch", "enforcement": "active",
			"updated_at": "2026-12-31T01:34:44Z", "rules": []any{readinessBranchRule("ci-new")}},
		"repository": map[string]any{"id": 1, "node_id": "R_1", "full_name": "acme/widgets", "name": "widgets",
			"owner": map[string]any{"login": "acme"}}})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]string{"kind": "policy", "repo": "acme/widgets", "action": "edited",
		"ruleset_id": "71", "ruleset_updated_at": "2026-12-31T01:34:44Z", "repository_id": "1", "repository_node_id": "R_1"})
	if err != nil {
		t.Fatal(err)
	}
	envelope := &contracts.Envelope{EventID: "event-" + delivery, Source: "github", SourceEventID: delivery,
		Topic:     contracts.GithubSubject("acme", "widgets", contracts.GithubReadinessKind),
		DedupeKey: "github." + delivery, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "repository_ruleset edited",
		Payload: string(payload), TraceID: "trace-" + delivery, GithubEvent: "repository_ruleset", GithubBody: string(body)}
	if omitted {
		envelope.GithubBody = ""
		envelope.GithubBodyOmitted = &contracts.EnvelopeGithubBodyOmitted{
			BodyOmitted: "an envelope of 1048577 bytes is past the hub's max payload of 1048576 bytes less 8192 bytes of headroom",
			BodyBytes:   int64(len(body)), Event: "repository_ruleset", Action: "edited", Delivery: delivery,
			Repository: "acme/widgets", ObjectID: "71"}
	}
	return envelope
}

// While two releases run, the listener of the release before, legion-envoy-v67.4.1, sends a ruleset
// delivery as kind policy, which this reader's listener no longer sends, and the Dispatch of that
// release does not know this reader's kind ruleset. This reader takes kind policy on the readiness
// subject, with GitHub's body or with the omitted-body marker, as the wake of the repository it
// names: it records the repository's wake and drops the rules of each pull request's facts.
//
// Fails where the reader drops the release before's ruleset delivery, so no wake is recorded and #7
// keeps the rules its facts were read under.
func TestARulesetDeliveryOfTheReleaseBeforeWakesItsRepository(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		omitted bool
	}{{"with its body", false}, {"with the omitted-body marker", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
			primeReadiness(t, r)
			if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
				t.Fatalf("setup: #7's facts hold the rules %v, want [ci-old]", required)
			}
			_, failures := readinessIntake(t, r).route(t.Context(), nil, releaseBeforeRulesetDelivery(t, "policy-delivery", row.omitted))
			want := []string{fmt.Sprintf("acme/widgets:%d", mergewindow.RulesetWakeFenceID)}
			fences, required := policyFenceRows(t, r), readinessRequired(t, r)
			if err := joined(failures); err != nil || !slices.Equal(fences, want) || len(required) != 0 {
				t.Fatalf("the release before's ruleset delivery %s left the fence rows %v and #7's rules %v (route: %v); "+
					"want the wake's fence %v and no rules", row.name, fences, required, err, want)
			}
		})
	}
}

// A ruleset wake is an event of the window's decision journal: each delivery writes one entry of
// kind ruleset_changed in merge_window_events for each repository it wakes, keyed by the delivery's
// GUID. A redelivery writes no second one, also after the delivery's applied_deliveries row is gone
// and the wake runs again; another delivery writes its own.
//
// Fails where the wake writes no journal entry, or one each time it runs.
func TestARulesetWakeJournalsOneEntryPerDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	entries := func(delivery string) int {
		t.Helper()
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_events where repo = 'acme/widgets' and kind = 'ruleset_changed'
			and source = 'github' and source_id = $1 and number = 0 and head = ''`, delivery).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// rulesetWake's delivery GUID is its event's name (readinessDelivery).
	const delivery = "repository_ruleset"
	wake := rulesetWake(t, r)
	for _, step := range []string{"the delivery", "its redelivery"} {
		if err := wake(ctx); err != nil {
			t.Fatal(err)
		}
		if n := entries(delivery); n != 1 {
			t.Fatalf("after %s the journal holds %d ruleset_changed entries of it, want 1", step, n)
		}
	}
	settleRulesetWake(t, r)
	if _, err := r.pool.Exec(ctx, `delete from applied_deliveries where delivery_id = $1`, delivery); err != nil {
		t.Fatal(err)
	}
	if err := wake(ctx); err != nil {
		t.Fatal(err)
	}
	var renewed bool
	if err := r.pool.QueryRow(ctx, `select recorded_at > clock_timestamp() - interval '10 minutes' from merge_window_readiness_policy_fences
		where repo = 'acme/widgets' and ruleset_id = $1`, mergewindow.RulesetWakeFenceID).Scan(&renewed); err != nil || !renewed {
		t.Fatalf("control: with its applied_deliveries row gone, the redelivery did not run the wake again: renewed=%t, %v", renewed, err)
	}
	if n := entries(delivery); n != 1 {
		t.Fatalf("a redelivery whose applied_deliveries row was gone left %d ruleset_changed entries of the delivery, want 1", n)
	}
	body := map[string]any{"action": "edited", "repository_ruleset": map[string]any{"id": 71, "target": "branch"},
		"repository": map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	other, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset", Delivery: "another-ruleset-delivery",
		Body: body, BodyProjection: string(raw)})
	if !ok {
		t.Fatal("setup: the second ruleset delivery made no readiness envelope")
	}
	if _, failures := readinessIntake(t, r).route(ctx, nil, &other); joined(failures) != nil {
		t.Fatal(joined(failures))
	}
	if n, first := entries("another-ruleset-delivery"), entries(delivery); n != 1 || first != 1 {
		t.Fatalf("after another delivery the journal holds %d ruleset_changed entries of it and %d of the first, want 1 and 1", n, first)
	}
}

// An organization's ruleset delivery wakes each window repository of the organization. Parked past
// the intake's cap, it records a gap in the event record of each of them, and each one's position,
// so each repository's next read is a complete one.
//
// Fails where the park records the gap and the position of the delivery's first repository alone.
func TestAParkedOrganizationRulesetWakeLeavesAGapForEachRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	repos := []string{"acme/gadgets", "acme/widgets"}
	subject := "notifications.github.acme." + contracts.GithubOrganizationSegment + "." + contracts.GithubReadinessKind
	source := windowRulesetSource(repos, subject, map[string]string{"kind": "ruleset", "org": "acme"})
	if !slices.Equal(source.wakes, repos) {
		t.Fatalf("setup: the organization's delivery wakes %v, want %v", source.wakes, repos)
	}
	in := &Intake{pool: pool, windowRepos: repos}
	failed := &windowDeliveryError{source: source, err: fmt.Errorf("%w: %w", errWindowNotRecorded, errors.New("the database was away"))}
	parked, err := in.parkPastCap(withStreamSeq(withDeliveryID(ctx, "organization-ruleset"), 42), subject, failed)
	if err != nil || !parked {
		t.Fatalf("park the organization's ruleset delivery = %t, %v; want parked", parked, err)
	}
	rows, err := pool.Query(ctx, `select r.repo || ' gaps=' || (select count(*) from merge_window_event_gaps g where g.repo = r.repo) ||
			' position=' || coalesce((select p.stream_seq from merge_window_event_positions p where p.repo = r.repo), 0)
		from unnest($1::text[]) r(repo) order by r.repo`, repos)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/gadgets gaps=1 position=42", "acme/widgets gaps=1 position=42"}; !slices.Equal(got, want) {
		t.Fatalf("the parked organization's ruleset delivery left %v, want %v", got, want)
	}
}

// GitHub's review decision answers the rules GitHub applies. A pull request whose decision made it
// no candidate (a review required, or changes requested) holds the mark non_candidate, which the
// intake reads to pass over the pull request's statuses. A ruleset wake drops the review decision
// and the mark with it, as the readiness sweep drops the mark of facts it leaves unread.
//
// Fails where the wake keeps non_candidate, so the intake passes over the statuses of a pull request
// that the changed rules may have made a candidate, until the next read of it.
func TestARulesetWakeDropsTheNonCandidateMark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	marked := func() bool {
		t.Helper()
		var marked bool
		if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness ? 'non_candidate', false) from pull_request_window_facts
			where repo = 'acme/widgets' and number = 7`).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		return marked
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = github_readiness || '{"non_candidate": true}'
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if !marked() {
		t.Fatal("setup: #7's facts hold no non_candidate mark")
	}
	deliverRulesetWake(t, r)
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("control: the ruleset wake left #7's facts with the rules %v", required)
	}
	if marked() {
		t.Fatal("the ruleset wake kept #7's non_candidate mark, which answers the review decision it dropped")
	}
}
