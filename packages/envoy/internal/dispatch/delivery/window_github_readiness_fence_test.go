package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readinessDismissal(t *testing.T) *contracts.Envelope {
	t.Helper()
	return readinessDismissalAt(t, "head-7", "head-7")
}

func readinessDismissalAt(t *testing.T, commit, head string) *contracts.Envelope {
	t.Helper()
	body := windowReviewBody(7, 701, "alice", "dismissed", commit, head, "2026-09-03T12:00:00Z")
	body["action"] = "dismissed"
	body["review"].(map[string]any)["node_id"] = "review-701"
	return windowBodyEnvelope(t, "dismissed-701", "pr.7.review", "pull_request_review", body)
}

func readinessIntake(t *testing.T, r *WindowReconcile) *Intake {
	t.Helper()
	return &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
}

func earlierApprovalReadiness(t *testing.T) (r *WindowReconcile, fake *windowTestGitHub, pull, alice map[string]any) {
	t.Helper()
	r, fake = newReadinessTestReconcile(t)
	pull = readinessTestPull("MERGEABLE", "base")
	alice = map[string]any{"id": "review-701", "databaseId": 701, "state": "APPROVED", "submittedAt": "2026-09-03T12:00:00Z",
		"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": "approved-7"}}
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{alice}}
	fake.readinessBranchRules = []any{map[string]any{"ruleset_id": 71, "type": "pull_request",
		"parameters": map[string]any{"required_approving_review_count": 1}}}
	fake.pulls = []map[string]any{pull}
	fake.readinessReviewNode = map[string]any{"id": "review-701", "databaseId": 701, "state": "APPROVED",
		"commit": map[string]any{"oid": "approved-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7", "reviewDecision": "APPROVED",
			"repository": map[string]any{"nameWithOwner": "acme/widgets"}}}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r)["head_approvals"]; got != 1.0 {
		t.Fatalf("control: the earlier approval counted %v before its dismissal, want 1", got)
	}
	return r, fake, pull, alice
}

func readinessFenceDismissals(t *testing.T, r *WindowReconcile) []windowReadinessReviewRef {
	t.Helper()
	var fence windowReadinessFence
	if err := r.pool.QueryRow(t.Context(), `select coalesce(github_readiness_fence, '{}') from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&fence); err != nil {
		t.Fatal(err)
	}
	return fence.Dismissals
}
func readinessBranchRule(context string) map[string]any {
	return map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": context, "integration_id": 15368}}}}
}

func readinessCheckRollup(sha, name, state, conclusion string, id int64) map[string]any {
	return map[string]any{"commit": map[string]any{"oid": sha},
		"contexts": map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{map[string]any{"__typename": "CheckRun", "id": "run", "databaseId": id, "name": name,
				"status": state, "conclusion": conclusion, "checkSuite": map[string]any{"app": map[string]any{"databaseId": 15368}}}}}}
}

func TestReadinessFenceCoversAppliedDismissal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	fake.readinessBranchRules = []any{map[string]any{"ruleset_id": 71, "type": "pull_request",
		"parameters": map[string]any{"required_approving_review_count": 1}}}
	fake.pulls = []map[string]any{p}
	fake.readinessReviewNode = map[string]any{"id": "review-701", "databaseId": 701, "state": "APPROVED",
		"commit": map[string]any{"oid": "head-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7", "reviewDecision": "APPROVED",
			"repository": map[string]any{"nameWithOwner": "acme/widgets"}}}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, readinessDismissal(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["review"] != "" {
		t.Fatalf("the stale aggregate restored the approval: %v", err)
	}
	fake.readinessReviewNode["state"] = "DISMISSED"
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["review"] != "APPROVED" {
		t.Fatalf("an applied dismissal hid Bob's remaining approval and blocked coverage: %v", err)
	}
}

// GitHub keeps an approval at an earlier commit across pushes, so its dismissal matters whichever
// head the event names: a later head the record has not seen yet, or an earlier head when the
// event arrives after a later push. The fence holds it as it holds one that names the head.
func TestADismissalWhoseEventNamesAnotherHeadIsHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, head string }{
		{"control: the event names the recorded head", "head-7"},
		{"the event names a later head", "head-8"},
		{"the event names an earlier head", "head-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _, _, _ := earlierApprovalReadiness(t)
			if _, err := readinessIntake(t, r).route(ctx, nil, readinessDismissalAt(t, "approved-7", tc.head)); err != nil {
				t.Fatal(err)
			}
			if held := readinessFenceDismissals(t, r); !slices.Contains(held, windowReadinessReviewRef{Node: "review-701", Commit: "approved-7"}) {
				t.Fatalf("the fence holds dismissals %v, want Alice's", held)
			}
			if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the held dismissal did not hold the aggregate: %v", err)
			}
		})
	}
}
func TestReadinessFenceCoversEventsBeforeTheFirstObservation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"dismissal"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(fake.pulls[0])
			if err != nil {
				t.Fatal(err)
			}
			var p windowGitHubPull
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
			// A read keeps the rules read before its facts (readReadinessBatch).
			cost := &windowPassCost{}
			r.readinessRules(ctx, scope, "main", cost)
			started, err := r.windowClock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			o := r.githubReadiness(ctx, scope, p, started, cost)
			if o == nil || o.Review != "APPROVED" || o.Rules == nil {
				t.Fatalf("the pending first read must be positive: %+v", o)
			}
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			e := readinessDismissal(t)
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			if _, err := r.storeReadinessSubject(ctx, scope, p, started, o, nil); err != nil {
				t.Fatal(err)
			}
			var positive bool
			if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness->>'review' = 'APPROVED'
				and github_readiness->'rules' <> 'null'::jsonb, false) from pull_request_window_facts
				where repo='acme/widgets' and number=7`).Scan(&positive); err != nil || positive {
				t.Fatalf("%s accepted a positive first read that began before the event: positive=%t, err=%v", kind, positive, err)
			}
		})
	}
}

// A readiness pass reads a branch's rules once and keeps them for each later batch of the pass. A
// ruleset wake after that read invalidates each pull request's facts; a later batch that reads a
// pull request after the wake still holds the rules read before it, so it stores nothing: the
// facts stay owed to the readiness repair, which reads them under the rules GitHub applies now.
//
// Fails where the store compares the invalidation only with when the batch read the pull request,
// so facts under rules read before the wake replace the owed facts and the repair passes them over.
func TestReadinessFenceRefusesRulesReadBeforeARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	raw, err := json.Marshal(fake.pulls[0])
	if err != nil {
		t.Fatal(err)
	}
	var p windowGitHubPull
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	cost := &windowPassCost{}
	r.readinessRules(ctx, scope, "main", cost)
	first, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := r.githubReadiness(ctx, scope, p, first, cost)
	if read == nil || read.Rules == nil {
		t.Fatalf("setup: the first batch read no rules: %+v", read)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	wake := readinessDelivery(t, "repository_ruleset", map[string]any{"action": "edited",
		"repository_ruleset": map[string]any{"id": 71, "target": "branch"},
		"repository":         map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}})
	if _, err := in.route(ctx, nil, wake); err != nil {
		t.Fatal(err)
	}
	// Past the settle margin, the wake's own invalidation of the facts refuses the read.
	settleRulesetWake(t, r)
	later, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := r.githubReadiness(ctx, scope, p, later, cost)
	if o == nil || o.Rules == nil || !o.Rules.ReadAt.Equal(read.Rules.ReadAt) || !o.Rules.ReadAt.Before(later) {
		t.Fatalf("setup: the later batch at %s did not keep the rules the first batch read at %s: %+v", later, read.Rules.ReadAt, o)
	}
	if _, err := r.storeReadinessSubject(ctx, scope, p, later, o, nil); err != nil {
		t.Fatal(err)
	}
	var owed bool
	if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_invalidated_at >=
			coalesce((github_readiness->>'read_at')::timestamptz, '-infinity'), false)
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&owed); err != nil || !owed {
		t.Fatalf("facts read under rules read before the ruleset wake were stored as current: owed=%t, %v", owed, err)
	}
}

// deliverRulesetWake routes a repository_ruleset delivery of acme/widgets, which wakes the
// window and the readiness repair (writeRulesetWake).
func deliverRulesetWake(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if err := rulesetWake(t, r)(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// rulesetWake is the route of a repository_ruleset delivery of acme/widgets (deliverRulesetWake),
// for a test to run where it chooses.
func rulesetWake(t *testing.T, r *WindowReconcile) func(context.Context) error {
	t.Helper()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	wake := readinessDelivery(t, "repository_ruleset", map[string]any{"action": "edited",
		"repository_ruleset": map[string]any{"id": 71, "target": "branch"},
		"repository":         map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}})
	return func(ctx context.Context) error {
		_, failures := in.route(ctx, nil, wake)
		return joined(failures)
	}
}

// queuedBehind waits until a backend queues behind the locks holder holds, or until finished, the
// buffered channel of the call expected to queue, holds its answer. It fails the test where the
// call answered without queuing.
func queuedBehind[T any](t *testing.T, holder pgx.Tx, what string, finished chan T) {
	t.Helper()
	waiting := testwait.Until(t, what+" to queue behind the held lock, or to answer (the count of waiters)", func() (int, bool) {
		if len(finished) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	if waiting == 0 {
		t.Fatalf("%s answered without waiting for the held lock: %v", what, <-finished)
	}
}

// settleRulesetWake moves each ruleset wake of acme/widgets an hour back, past its settle margin,
// as if that margin had passed.
func settleRulesetWake(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update merge_window_readiness_policy_fences
		set recorded_at = recorded_at - interval '1 hour' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
}

// releaseBeforePolicy is a row of merge_window_readiness_policy_fences as the release before this
// reader, legion-envoy-v67.4.1, decodes it: each row is a delivered ruleset policy
// (readReadinessPolicies there), its witness a windowReadinessPolicy of action and ruleset.
type releaseBeforePolicy struct {
	Action      string            `json:"action"`
	ID          int64             `json:"id"`
	Enforcement string            `json:"enforcement"`
	Rules       []json.RawMessage `json:"rules"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

// acceptedByReleaseBefore is legion-envoy-v67.4.1's check of a policy row against the branch's
// effective rules of that ruleset (windowReadinessPolicy.matches and verifyReadinessPolicies
// there), copied: a row with no positive ruleset id never matches, a deleted, disabled or evaluate
// ruleset matches while GitHub applies no rule of it. The copy is stricter for an active ruleset,
// which here never matches, as a wake's fence holds no rules to compare; the release re-reads from
// GitHub only a positive, not deleted ruleset with no rules and an update time. The two-build case
// TestTheReleaseBeforeReadsTheRulesOverARulesetWakesFence runs the release itself.
func acceptedByReleaseBefore(p releaseBeforePolicy, effective int) bool {
	if p.ID <= 0 {
		return false
	}
	if p.Action == "deleted" || p.Enforcement == "disabled" || p.Enforcement == "evaluate" {
		return effective == 0
	}
	return false
}

// A ruleset wake's fence is a row of a table the release before this reader also reads, as a
// delivered ruleset policy that the branch's effective rules must show. Rolled back to that
// release, a row it cannot accept fails each of its rules reads, so every pull request's rules stay
// unread. The fence is the policy of a deleted ruleset no rule of GitHub's carries, which that
// release accepts, and a later wake keeps it so.
//
// Fails where the wake's fence is a row the release before rejects, as a ruleset id of 0 is.
func TestARulesetWakesFenceIsAPolicyTheReleaseBeforeAccepts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	effective := func(id int64) int {
		n := 0
		for _, rule := range fake.readinessBranchRules {
			if ruleset, _ := rule.(map[string]any)["ruleset_id"].(int); int64(ruleset) == id {
				n++
			}
		}
		return n
	}
	for wake := range 2 {
		deliverRulesetWake(t, r)
		rows, err := r.pool.Query(ctx, `select ruleset_id, witness from merge_window_readiness_policy_fences
			where repo = 'acme/widgets' order by ruleset_id`)
		if err != nil {
			t.Fatal(err)
		}
		type fence struct {
			id      int64
			witness releaseBeforePolicy
		}
		fences, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (fence, error) {
			var f fence
			err := row.Scan(&f.id, &f.witness)
			return f, err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(fences) != 1 {
			t.Fatalf("after wake %d the repository holds %d fence rows, want the wake's one: %+v", wake+1, len(fences), fences)
		}
		f := fences[0]
		if f.witness.ID != f.id || !acceptedByReleaseBefore(f.witness, effective(f.witness.ID)) {
			t.Fatalf("after wake %d the release before rejects the wake's fence of ruleset %d, witness %+v: "+
				"it would fail each rules read with \"effective branch rules do not show the delivered policy of ruleset %d\"",
				wake+1, f.id, f.witness, f.witness.ID)
		}
	}
}

// readinessRequired is the required checks of the rules #7's stored GitHub facts were read under,
// none where they hold no rules.
func readinessRequired(t *testing.T, r *WindowReconcile) []string {
	t.Helper()
	var required []string
	if err := r.pool.QueryRow(t.Context(), `select array(select jsonb_array_elements_text(f.github_readiness#>'{rules,required}'))
		from pull_request_window_facts f where repo = 'acme/widgets' and number = 7`).Scan(&required); err != nil {
		t.Fatal(err)
	}
	return required
}

func readinessTestSubject(t *testing.T, pull map[string]any) windowGitHubPull {
	t.Helper()
	raw, err := json.Marshal(pull)
	if err != nil {
		t.Fatal(err)
	}
	var p windowGitHubPull
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// GitHub's rules endpoint can answer the rules from before a change for a time after the ruleset
// delivery reached Dispatch. So until a settle margin after the wake has passed, a readiness read
// stores no facts: they stay owed to the readiness repair, which waits for the margin to pass and
// reads them then.
//
// Fails where a read that started after the wake, within its settle margin, stores facts under the
// rules the endpoint still answered, or where the repair sets no time to read them after the margin.
func TestReadinessFenceRefusesRulesReadWithinTheSettleOfARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	_ = r.sweepGitHubReadiness(ctx)
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a read within the settle margin of the wake stored the rules the endpoint still answered: %v", required)
	}
	if next, _ := r.refreshGitHubReadiness(ctx); next.IsZero() {
		t.Fatal("within the settle margin of the wake the repair set no time to read the owed facts again")
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("the repair within the settle margin stored the rules %v", required)
	}
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
	fake.mu.Unlock()
	_, _ = r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-new"}) {
		t.Fatalf("after the settle margin the repair stored the rules %v, want [ci-new]", required)
	}
}

// GitHub's answers of a readiness batch (a review decision, the runs a check rollup keeps) answer
// the rules GitHub applied when it answered. A pass reads the rules a pull request's facts are kept
// with before it reads the facts: rules that change between the two reads leave facts that answer
// newer rules than the ones kept with them, which the window finds other than the rules it reads
// now, never facts kept with rules newer than the ones they answer.
//
// Fails where the pass reads the rules after the facts, so facts GitHub answered under the old
// rules are kept with the new rules' Version.
func TestReadinessReadsTheRulesBeforeThePullRequestFacts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest(number:$n0)") {
			fake.mu.Lock()
			fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
			fake.mu.Unlock()
		}
	}
	fake.mu.Unlock()
	_ = r.sweepGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("facts read under the rules of ci-old are kept with the rules %v; want [ci-old], read before the facts", required)
	}
}

// A pull request with no facts row has nothing for a ruleset wake to invalidate. A read of it that
// started before the wake answers the rules from before the change, so the wake fences the
// repository: no read that started before it stores facts, and the pull request stays owed to the
// readiness repair, which reads it once the settle margin has passed.
//
// Fails where the store compares a read only with its row's own invalidation, which the row the
// read creates after the wake does not have, or where the repair passes over the pull request.
func TestReadinessFenceRefusesAFirstReadStartedBeforeARulesetWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	deliverRulesetWake(t, r)
	if _, err := r.storeReadinessSubject(ctx, scope, p, started, o, nil); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a first read that started before the ruleset wake stored facts under the rules %v", required)
	}
	settleRulesetWake(t, r)
	_, _ = r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("after the settle margin the repair stored the rules %v; want [ci-old], read after the wake", required)
	}
}

// A ruleset wake locks the repository's row before the pull requests' facts rows, as a push to the
// default branch does (recordWindowPush, then invalidateWindowReadiness), so a wake that meets such
// a push waits for it, and neither fails.
//
// Fails where the wake locks the facts rows first: it then waits for the push's row while the push
// waits for the facts rows, and Postgres ends one of them.
func TestARulesetWakeLocksInThePushOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("setup: #7's facts hold the rules %v, want [ci-old]", required)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set reviews_read = true where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	push, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = push.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := push.Exec(ctx, `update merge_window_repositories set code_owners_owed = not code_owners_owed where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	route := rulesetWake(t, r)
	routed := make(chan error, 1)
	go func() { routed <- route(ctx) }()
	queuedBehind(t, push, "the ruleset wake", routed)
	if _, err := push.Exec(ctx, `select from pull_request_window_facts where repo = 'acme/widgets' order by number for update`); err != nil {
		t.Fatalf("the push's lock of the facts rows, with the ruleset wake waiting: %v", err)
	}
	if err := push.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the push commits", routed); err != nil {
		t.Fatalf("the ruleset wake that waited for the push: %v", err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("the ruleset wake left #7's facts with the rules %v", required)
	}
}

// A readiness write holds the repository's row shared from before it inserts a pull request's first
// facts row until it commits, and a ruleset wake locks that row before it drops the rules of the
// facts rows: a wake that meets such a write waits for it, then drops the rules of the row the write
// inserted, which the wake's update would not see before the write commits.
//
// Fails where the wake updates the facts rows before it waits for the repository's row.
func TestARulesetWakeDropsTheRulesOfAFirstWriteItWaitedFor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	var observation []byte
	if err := r.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&observation); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `delete from pull_request_window_facts where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	census, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = census.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := census.Exec(ctx, `select from merge_window_repositories where repo = 'acme/widgets' for share`); err != nil {
		t.Fatal(err)
	}
	if _, err := census.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ('acme/widgets', 7, $1::jsonb->>'head', $1)`, observation); err != nil {
		t.Fatal(err)
	}
	route := rulesetWake(t, r)
	routed := make(chan error, 1)
	go func() { routed <- route(ctx) }()
	queuedBehind(t, census, "the ruleset wake", routed)
	if err := census.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the first write commits", routed); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("the ruleset wake left the rules %v on the facts row a first write inserted while the wake waited", required)
	}
}

// A ruleset wake (writeRulesetWake) that has not committed holds a readiness write of a pull request
// with no facts row: the write waits for the wake, then reads its fence and stores nothing.
//
// Fails where the write takes no lock that orders it with the wake, so it reads no fence of the wake,
// which has not committed, and stores facts under the rules it read before the wake.
func TestAFirstReadinessWriteWaitsForARulesetWakeOfItsRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	wake, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wake.Rollback(context.WithoutCancel(ctx)) }()
	if err := writeRulesetWake(ctx, wake, windowSource{repo: "acme/widgets", p: map[string]string{"kind": "ruleset"},
		wakes: []string{"acme/widgets"}}); err != nil {
		t.Fatal(err)
	}
	stored := make(chan error, 1)
	go func() {
		_, err := r.storeReadinessSubject(ctx, scope, p, started, o, nil)
		stored <- err
	}()
	queuedBehind(t, wake, "the readiness write", stored)
	if err := wake.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the readiness write after the wake commits", stored); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a first write that waited for a ruleset wake stored facts under the rules %v, read before the wake", required)
	}
}

// readFirstObservation reads #7's GitHub facts as a first read does, with no facts row: the rules,
// then the facts (githubReadiness). It answers what storeReadinessSubject takes to store them.
func readFirstObservation(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) (windowReadinessRepo, windowGitHubPull, time.Time, *mergewindow.GitHubReadiness) {
	t.Helper()
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, `delete from pull_request_window_facts where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	p := readinessTestSubject(t, fake.pulls[0])
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope, cost := windowReadinessRepo{windowRepo: repo, trunk: "main"}, &windowPassCost{}
	rulesStarted, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := r.readRules(ctx, repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	cost.rememberReadinessRules(repo, "main", rules, nil, rulesStarted)
	started, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := r.githubReadiness(ctx, scope, p, started, cost)
	if o == nil || o.Rules == nil {
		t.Fatalf("setup: the read read no rules: %+v", o)
	}
	return scope, p, started, o
}

// renameWindowRepository renames the repository of a row of merge_window_repositories from from to
// to. Renamed away, a repository has no row, as before a pass records it.
func renameWindowRepository(t *testing.T, r *WindowReconcile, from, to string) {
	t.Helper()
	tag, err := r.pool.Exec(t.Context(), `update merge_window_repositories set repo = $2 where repo = $1`, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("setup: renamed %d rows of %s, want one", tag.RowsAffected(), from)
	}
}

// A readiness write of a repository whose row no pass has recorded yet has no row to hold against
// a ruleset wake of the repository, which may be dropping its facts now: it stores nothing, and the
// pull request stays uncovered for a later pass. Once the row is recorded, the same write stores.
//
// Fails where the write stores facts with no repository row to order it with a ruleset wake.
func TestAReadinessWriteOfARepositoryWithNoRowStoresNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	stored := func() bool {
		t.Helper()
		var stored bool
		if err := r.pool.QueryRow(ctx, `select exists(select from pull_request_window_facts where repo = 'acme/widgets' and number = 7)`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	renameWindowRepository(t, r, "acme/widgets", "acme/widgets-unrecorded")
	covered, err := r.storeReadinessSubject(ctx, scope, p, started, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if covered || stored() {
		t.Fatalf("with no row of its repository a readiness write covered #7 (%t) or stored its facts (%t)", covered, stored())
	}
	renameWindowRepository(t, r, "acme/widgets-unrecorded", "acme/widgets")
	if _, err := r.storeReadinessSubject(ctx, scope, p, started, o, nil); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-old"}) {
		t.Fatalf("control: with the repository's row recorded the write stored the rules %v, want [ci-old]", required)
	}
}

// A pass records a repository's merge window row under the lock that the record of the
// repository's default branch holds alone (writeRepositoryBranch). A ruleset wake shares that lock
// before it locks any row: a wake that meets a record creating the row waits for it, then locks the
// row, so a readiness write that holds the row next waits for the wake and reads its fence.
//
// Fails where the wake locks the rows of its repositories without waiting for a record that is
// creating one: the new row then holds no lock of the wake for a readiness write to wait on.
func TestARulesetWakeWaitsForTheRecordOfItsRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	// The fence of an earlier wake, past its settle margin: the test holds its row to stop the wake
	// before it writes its own fence. The wake is the test's one delivery, as each has one id.
	if _, err := r.pool.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ('acme/widgets', $1, clock_timestamp() - interval '1 hour', '{}')`, mergewindow.RulesetWakeFenceID); err != nil {
		t.Fatal(err)
	}
	scope, p, started, o := readFirstObservation(t, r, fake)
	renameWindowRepository(t, r, "acme/widgets", "acme/widgets-unrecorded")
	record, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = record.Rollback(context.WithoutCancel(ctx)) }()
	if err := store.LockAdvisory(ctx, record, store.AdvisoryLock{Key: repositoryBranchLockKey, Arg: "acme/widgets"}); err != nil {
		t.Fatal(err)
	}
	if _, err := record.Exec(ctx, `update merge_window_repositories set repo = 'acme/widgets' where repo = 'acme/widgets-unrecorded'`); err != nil {
		t.Fatal(err)
	}
	fence, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := fence.Exec(ctx, `select from merge_window_readiness_policy_fences where repo = 'acme/widgets' and ruleset_id = $1 for update`,
		mergewindow.RulesetWakeFenceID)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("setup: the test holds %d fence rows, want one", tag.RowsAffected())
	}
	route := rulesetWake(t, r)
	routed := make(chan error, 1)
	go func() { routed <- route(ctx) }()
	waiters := func(holder pgx.Tx) int {
		t.Helper()
		n, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	behind := testwait.Until(t, "the ruleset wake to queue behind the record or the fence, or to answer", func() (string, bool) {
		switch {
		case len(routed) > 0:
			return "its answer", true
		case waiters(record) > 0:
			return "the record", true
		case waiters(fence) > 0:
			return "the fence", true
		}
		return "", false
	})
	if behind != "the record" {
		t.Fatalf("the ruleset wake went on to %s without waiting for the record that creates its repository's row", behind)
	}
	if err := record.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	queuedBehind(t, fence, "the ruleset wake after the record", routed)
	stored := make(chan error, 1)
	go func() {
		_, err := r.storeReadinessSubject(ctx, scope, p, started, o, nil)
		stored <- err
	}()
	if err := fence.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the fence's holder commits", routed); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the readiness write", stored); err != nil {
		t.Fatal(err)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("a first write of a repository whose row was recorded during a ruleset wake stored the rules %v, read before the wake", required)
	}
}

// A failed read of the rules leaves a pull request's facts uncovered. Where a ruleset wake owes the
// read, the facts stay owed: the readiness repair runs again on its own, at the time it asked for,
// with no wake to come, and the read after the rules answer stores them.
//
// Fails where the observation the failed read stores, with no rules and newer than the wake, drops
// the pull request from the repair, or where the repair asks for no later run.
func TestReadinessRepairReadsAgainAfterAFailedRulesReadOfAWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.rulesRefused = true
	fake.mu.Unlock()
	before := r.clock.Now()
	next, _ := r.refreshGitHubReadiness(ctx)
	if next.IsZero() || next.After(r.clock.Now().Add(windowReadinessRetryAfter)) || next.Before(before) {
		t.Fatalf("after a failed rules read the repair asked to run again at %v; want within %s after %s", next, windowReadinessRetryAfter, before)
	}
	if required := readinessRequired(t, r); len(required) != 0 {
		t.Fatalf("setup: a failed rules read stored the rules %v", required)
	}
	fake.mu.Lock()
	fake.rulesRefused = false
	fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
	fake.mu.Unlock()
	clk.Set(next)
	_, _ = r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-new"}) {
		t.Fatalf("after the rules answered, the repair stored the rules %v; want [ci-new], read again", required)
	}
}

func TestReadinessFenceAcceptsReplacementReviewWithoutReadingNegativeFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	fake.pulls = []map[string]any{p}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	deliver := func(id int64, login, state, at string) {
		t.Helper()
		key := fmt.Sprintf("review-%d", id)
		body := windowReviewBody(7, id, login, state, "head-7", "head-7", at)
		body["review"].(map[string]any)["node_id"] = key
		if _, err := in.route(ctx, nil, windowBodyEnvelope(t, key, "pr.7.review", "pull_request_review", body)); err != nil {
			t.Fatal(err)
		}
	}
	setOpinion := func(id int, login, at string) {
		p["latestOpinionatedReviews"] = map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{map[string]any{"id": fmt.Sprintf("review-%d", id), "databaseId": id, "state": "APPROVED", "submittedAt": at,
				"author": map[string]any{"login": login}, "commit": map[string]any{"oid": "head-7"}}},
		}
	}
	deliver(701, "alice", "changes_requested", "2026-09-03T12:01:00Z")
	deliver(702, "bob", "approved", "2026-09-03T12:02:00Z")
	setOpinion(702, "bob", "2026-09-03T12:02:00Z")
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["review"] != "" {
		t.Fatalf("Bob's approval let a stale APPROVED decision clear Alice's request: %v", err)
	}
	deliver(703, "alice", "approved", "2026-09-03T12:03:00Z")
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["review"] != "" {
		t.Fatalf("Alice's approval delivery let a read that missed it clear the request: %v", err)
	}
	setOpinion(703, "alice", "2026-09-03T12:03:00Z")
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["review"] != "APPROVED" {
		t.Fatalf("the read of Alice's replacement approval left the decision unread: %v", err)
	}
	setOpinion(702, "bob", "2026-09-03T12:02:00Z")
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["review"] != "" {
		t.Fatalf("a subsequent replica missed Alice's replacement but restored approval: %v", err)
	}
	fake.readinessReviewNode = map[string]any{"id": "review-703", "state": "APPROVED",
		"commit": map[string]any{"oid": "head-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7", "reviewDecision": "APPROVED",
			"repository": map[string]any{"nameWithOwner": "acme/widgets"}}}
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["review"] != "APPROVED" {
		t.Fatalf("the exact replacement proved the decision, but its absence from the review page still hid it: %v", err)
	}
}

func TestReadinessFenceReadsReplacementApprovalPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		pageHead   string
		pastBound  bool
		wantReview string
		wantPages  int
	}{
		{name: "approval on page two", pageHead: "head-7", wantReview: "APPROVED", wantPages: 1},
		{name: "approval page at another head", pageHead: "head-8", wantPages: 1},
		{name: "more than ten pages", pageHead: "head-7", pastBound: true, wantPages: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			fake.pulls = []map[string]any{p}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			body := windowReviewBody(7, 701, "alice", "changes_requested", "head-7", "head-7", "2026-09-03T12:01:00Z")
			review := body["review"].(map[string]any)
			review["node_id"] = "review-701"
			review["user"].(map[string]any)["node_id"] = "user-alice"
			if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "review-701", "pr.7.review", "pull_request_review", body)); err != nil {
				t.Fatal(err)
			}
			approval := map[string]any{"databaseId": 702, "state": "APPROVED", "submittedAt": "2026-09-03T12:02:00Z",
				"author": map[string]any{"login": "alice-renamed", "id": "user-alice"}, "commit": map[string]any{"oid": "head-7"}}
			fake.mu.Lock()
			fake.reviewPageHead = tc.pageHead
			page := map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "page-0"}}
			p["latestOpinionatedReviews"] = page
			page["nodes"] = []any{map[string]any{"databaseId": 703, "state": "APPROVED", "submittedAt": "2026-09-03T12:03:00Z",
				"author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-7"}}}
			if tc.pastBound {
				page["nodes"] = append(page["nodes"].([]any), approval)
				fake.reviewsPastBound = true
			} else {
				fake.nextReviews = map[int][]any{7: {approval}}
			}
			fake.mu.Unlock()

			err := r.sweepGitHubReadiness(ctx)
			got := readGitHubReadinessTest(t, r)
			if got["head"] != "head-7" || got["review"] != tc.wantReview ||
				(tc.wantReview == "" && !errors.Is(err, errReadinessIncomplete)) || (tc.wantReview != "" && err != nil) {
				t.Errorf("readiness at head-7 = %q (sweep %v), want review %q; observation: %v", got["review"], err, tc.wantReview, got)
			}
			fake.mu.Lock()
			pages := fake.reviewPages
			fake.mu.Unlock()
			if pages != tc.wantPages {
				t.Errorf("read %d continuation pages, want %d", pages, tc.wantPages)
			}
		})
	}
}

func TestReadinessFenceDoesNotPinBaseToOutOfOrderPush(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	fake.pulls = []map[string]any{p}
	primeReadiness(t, r)
	fake.base = "base-2"
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, move := range [][2]string{{"base-1", "base-2"}, {"base", "base-1"}} {
		e := windowBodyEnvelope(t, "push-"+move[1], "push.branch.main", "push", windowPushBody(move[0], move[1], "file.txt"))
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	merge := p["potentialMergeCommit"].(map[string]any)
	merge["oid"] = "test-merge-2"
	// A test merge on a commit that GitHub does not place in main's history answers nothing.
	fake.mu.Lock()
	fake.comparisonOf = map[string]string{"base-2...base": "diverged"}
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["conflict"] != "UNKNOWN" {
		t.Fatalf("a stale test merge outside main's history cleared the conflict invalidation: %v", err)
	}
	// base is in main's history, so GitHub's answer is its conflict result at base: the facts keep
	// it there, marked as older than the tip that the read saw.
	fake.mu.Lock()
	fake.comparisonOf = nil
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("the test merge on base, in main's history, left the sweep incomplete: %v", err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["base"] != "base" || got["base_behind_read"] != true {
		t.Fatalf("the test merge on base, in main's history, was not kept at base: %v", got)
	}
	merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base-2"}, map[string]any{"oid": "head-7"}}}
	err := r.sweepGitHubReadiness(ctx)
	got := readGitHubReadinessTest(t, r)
	if err != nil || got["conflict"] != "MERGEABLE" || got["base"] != "base-2" {
		t.Fatalf("reverse pushes pinned conflict away from GitHub's verified base: %v (sweep %v)", got, err)
	}
}

func TestReadinessFenceSkipsCheckTrafficOnNonCandidates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["reviewDecision"] = "REVIEW_REQUIRED"
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for i := range 50 {
		name := "pr-title"
		if i%2 == 0 {
			name = fmt.Sprintf("optional-%d", i)
		}
		if _, err := in.route(ctx, nil, readinessQueuedRun(t, i+1, name, 15368)); err != nil {
			t.Fatal(err)
		}
	}
	var repairReads int
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") {
			repairReads++
		}
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	var invalidated *time.Time
	var watermarks int
	if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at,
		coalesce(jsonb_array_length(github_readiness_fence->'statuses'), 0) from pull_request_window_facts
		where repo='acme/widgets' and number=7`).Scan(&invalidated, &watermarks); err != nil {
		t.Fatal(err)
	}
	if invalidated != nil || watermarks != 0 || repairReads != 0 {
		t.Fatalf("non-candidate check traffic left invalidation=%v, watermarks=%d, repair reads=%d; want none", invalidated, watermarks, repairReads)
	}
}

func TestOfTheListenersReadinessTheIntakeTakesARulesetsAlone(t *testing.T) {
	t.Parallel()
	const topic = "notifications.github.acme.widgets.readiness"
	repository := map[string]any{"full_name": "acme/widgets"}
	for _, tc := range []struct {
		event  string
		body   map[string]any
		wanted bool
	}{
		{event: "check_run", body: map[string]any{"action": "created", "repository": repository,
			"check_run": map[string]any{"id": 31, "name": "ci", "status": "queued", "head_sha": "head-7", "app": map[string]any{"id": 15368}}}},
		{event: "status", body: map[string]any{"repository": repository, "sha": "head-7", "context": "ci", "state": "pending"}},
		{event: "repository_ruleset", body: map[string]any{"action": "edited", "repository": repository,
			"repository_ruleset": map[string]any{"id": 71, "target": "branch"}}, wanted: true},
	} {
		t.Run(tc.event, func(t *testing.T) {
			t.Parallel()
			e, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: tc.event, Delivery: tc.event, Body: tc.body})
			if !ok || e.Topic != topic {
				t.Fatalf("the listener's readiness envelope: made=%t, topic %q; want one on %s", ok, e.Topic, topic)
			}
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			wantKey := ""
			if tc.wanted {
				wantKey = "readiness acme/widgets"
			}
			if key, _, wanted := intakeKey(&natsgo.Msg{Subject: topic, Data: raw}, []string{"acme/widgets"}, nil); wanted != tc.wanted || key != wantKey {
				t.Fatalf("the intake's key = %q, wanted=%t; want %q, %t", key, wanted, wantKey, tc.wanted)
			}
		})
	}
}

func readinessQueuedRun(t *testing.T, id int, name string, app int) *contracts.Envelope {
	t.Helper()
	body := map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/widgets"},
		"check_run": map[string]any{"id": id, "name": name, "status": "queued", "head_sha": "head-7", "app": map[string]any{"id": app}}}
	e, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "check_run", Delivery: fmt.Sprintf("check-%d", id), Body: body})
	if !ok {
		t.Fatal("the check run had no readiness envelope")
	}
	return &e
}
