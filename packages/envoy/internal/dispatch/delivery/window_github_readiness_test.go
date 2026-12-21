package delivery

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func readinessTestPull(mergeable, parent string) map[string]any {
	p := windowTestPull(7, "main")
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	p["reviewDecision"], p["mergeable"] = "APPROVED", mergeable
	p["readinessHead"] = nil
	p["potentialMergeCommit"] = map[string]any{
		"oid": "test-merge", "parents": map[string]any{"nodes": []any{map[string]any{"oid": parent}, map[string]any{"oid": "head-7"}}},
		"readinessMerge": nil,
	}
	return p
}

// Read through the actual reconciliation transaction. On a baseline image the row exists but
// the independent GitHub observation does not; a baseline column must not satisfy the test.
func readGitHubReadinessTest(t *testing.T, r *WindowReconcile) map[string]any {
	t.Helper()
	var raw []byte
	if err := r.pool.QueryRow(t.Context(), `select to_jsonb(f)->'github_readiness' from pull_request_window_facts f
		where repo = 'acme/widgets' and number = 7`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &got) != nil || got == nil {
		t.Fatalf("reconcile did not record a GitHub readiness observation: %s", raw)
	}
	return got
}

func TestGitHubReadinessRepair(t *testing.T) {
	for _, tc := range []struct {
		name, mergeable, parent, conflict string
	}{
		{"scope", "MERGEABLE", "base", "MERGEABLE"},
		{"explicit_unknown", "UNKNOWN", "base", "UNKNOWN"},
		{"stale_base", "MERGEABLE", "previous-base", "UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.WithGitHubReadiness([]string{"acme/widgets"})
			fake.pulls = []map[string]any{readinessTestPull(tc.mergeable, tc.parent)}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := readGitHubReadinessTest(t, r)
			if got["head"] != "head-7" || got["base_ref"] != "main" || got["base"] != "base" ||
				got["review"] != "APPROVED" || got["conflict"] != tc.conflict {
				t.Fatalf("wrong observation at head-7 and main@base: %v", got)
			}
			if got["rules"] == nil {
				t.Fatalf("the already-read rules for main were not attached: %v", got)
			}
		})
	}
	testGitHubReadinessEvents(t)
	testGitHubReadinessCoverage(t)
}

func testGitHubReadinessEvents(t *testing.T) {
	for _, kind := range []string{"status", "policy", "review_change", "label_only", "post_event_old_positive", "delayed_old_answer"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.WithGitHubReadiness([]string{"acme/widgets"})
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
				windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			var e *contracts.Envelope
			var unread string
			switch kind {
			case "status":
				unread = "head_checks"
				e = readinessDelivery(t, "status", map[string]any{
					"id": 31, "sha": "head-7", "context": "ci-ok", "state": "pending", "created_at": "2026-09-03T12:03:00Z",
					"repository": map[string]any{"full_name": "acme/widgets"},
				})
			case "policy":
				unread = "rules"
				e = readinessDelivery(t, "repository_ruleset", map[string]any{
					"action": "edited", "repository": map[string]any{"full_name": "acme/widgets"},
					"repository_ruleset": map[string]any{"id": 71, "target": "branch", "enforcement": "active"},
				})
			case "label_only":
				e = windowBodyEnvelope(t, "label", "pr.7", "pull_request", windowPullRequestBody("unlabeled", 7, "head-7", "2026-09-03T12:03:00Z", 1, 2, 1))
			default:
				unread = "review"
				e = windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
					windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
			}
			if kind == "delayed_old_answer" {
				fresh := readinessTestPull("MERGEABLE", "base")
				fresh["reviewDecision"] = "CHANGES_REQUESTED"
				fake.direct[7] = fresh
				entered, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				fake.beforeList = func() {
					close(entered)
					<-release
				}
				finished := make(chan error, 1)
				go func() { finished <- r.Pass(ctx) }()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if _, err := in.route(ctx, nil, e); err != nil {
					t.Fatal(err)
				}
				if _, err := r.refreshGitHubReadiness(ctx); err != nil {
					t.Fatal(err)
				}
				if got := readGitHubReadinessTest(t, r)["review"]; got != "CHANGES_REQUESTED" {
					t.Fatalf("targeted repair while the census is held gave %v", got)
				}
				release <- struct{}{}
				if err := <-finished; err != nil {
					t.Fatal(err)
				}
				if got := readGitHubReadinessTest(t, r)["review"]; got != "CHANGES_REQUESTED" {
					t.Fatalf("late census restored an old decision: %v", got)
				}
				return
			}
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			if kind == "post_event_old_positive" {
				if err := r.Pass(ctx); err != nil {
					t.Fatal(err)
				}
			}
			got := readGitHubReadinessTest(t, r)
			if unread == "" {
				if got["review"] != "APPROVED" {
					t.Fatalf("label-only delivery lost the readiness observation: %v", got)
				}
			} else if got[unread] != nil && got[unread] != "" {
				t.Fatalf("delivery of %s left %s readable: %v", kind, unread, got)
			}
		})
	}
}

func readinessDelivery(t *testing.T, event string, body map[string]any) *contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	delivery, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: event, Delivery: event, Body: body, Raw: raw})
	if !ok {
		t.Fatalf("the configured App did not emit a GitHub %s observation", event)
	}
	return &delivery
}

func testGitHubReadinessCoverage(t *testing.T) {
	for _, kind := range []string{"incomplete_page", "stale_head", "lost_event"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.WithGitHubReadiness([]string{"acme/widgets"})
			p := readinessTestPull("MERGEABLE", "base")
			fake.pulls = []map[string]any{p}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			readAt := func() time.Time {
				t.Helper()
				var at time.Time
				if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at from merge_window_repositories
					where repo = 'acme/widgets'`).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			first := readAt()
			switch kind {
			case "stale_head":
				head := PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "new-head", HeadRef: "branch-7", BaseRef: "main", State: "open"}
				if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
					t.Fatal(err)
				}
				if got := windowFactsOf(t, r, 7).Facts; got == nil || got.GitHubReadiness != nil {
					t.Fatalf("the observation of head-7 survived the head move: %+v", got)
				}
				return
			case "incomplete_page":
				p["readinessHead"] = map[string]any{"commit": map[string]any{"oid": "head-7"},
					"contexts": map[string]any{"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": true}, "nodes": []any{}}}
			case "lost_event":
				p["reviewDecision"] = "CHANGES_REQUESTED"
				p["mergeable"] = "UNKNOWN"
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			now, got := readAt(), readGitHubReadinessTest(t, r)
			if kind == "incomplete_page" && (!now.Equal(first) || got["head_checks"] != nil) {
				t.Fatalf("incomplete check page advanced the completeness clock or kept old checks: %s -> %s, %v", first, now, got)
			}
			if kind == "lost_event" && (!now.After(first) || got["review"] != "CHANGES_REQUESTED" || got["conflict"] != "UNKNOWN") {
				t.Fatalf("complete repair did not replace old facts or cover the explicit unknown: %s -> %s, %v", first, now, got)
			}
		})
	}
}

func TestGitHubReadinessDoesNotReplaceMergeabilityRepair(t *testing.T) {
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithGitHubReadiness([]string{"acme/widgets"})
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	readDebt := func() (string, time.Time, error) {
		var reason string
		var owedAt time.Time
		err := r.pool.QueryRow(ctx, `select reason, owed_at from merge_window_repairs
			where repo = 'acme/widgets' and number = 7`).Scan(&reason, &owedAt)
		return reason, owedAt, err
	}
	reason, owedAt, err := readDebt()
	if err != nil || reason != windowRepairMergeable {
		t.Fatalf("control did not seed a mergeability repair: %q, %v", reason, err)
	}
	requireSameDebt := func(phase string) {
		t.Helper()
		got, at, err := readDebt()
		if err != nil || got != reason || !at.Equal(owedAt) {
			t.Errorf("%s: repair = (%q, %v, %v), want the original (%q, %v)", phase, got, at, err, reason, owedAt)
		}
	}

	fresh := readinessTestPull("UNKNOWN", "base")
	fresh["reviewDecision"] = "CHANGES_REQUESTED"
	fake.direct[7] = fresh
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatal(err)
	}
	requireSameDebt("after readiness invalidation")
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	got := readGitHubReadinessTest(t, r)
	if got["review"] != "CHANGES_REQUESTED" || got["conflict"] != "UNKNOWN" {
		t.Fatalf("the readiness refresh did not record the new review and the unknown conflict: %v", got)
	}
	requireSameDebt("after readiness refresh answered UNKNOWN")
}

func TestGitHubReadinessRecoversAfterApproval(t *testing.T) {
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithGitHubReadiness([]string{"acme/widgets"})
	p := readinessTestPull("MERGEABLE", "base")
	p["reviewDecision"] = "REVIEW_REQUIRED"
	fake.pulls = []map[string]any{p}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "REVIEW_REQUIRED" {
		t.Fatalf("test must start at REVIEW_REQUIRED; got %v", got)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	e := windowBodyEnvelope(t, "approved", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "APPROVED" {
		t.Fatalf("a new approval at the same head did not become readable: %v", got)
	}
}

func TestGitHubReadinessBasePushPreservesHeadEvidence(t *testing.T) {
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithGitHubReadiness([]string{"acme/widgets"})
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	push := windowBodyEnvelope(t, "base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
	if _, err := in.route(ctx, nil, push); err != nil {
		t.Fatal(err)
	}
	observation := windowFactsOf(t, r, 7).Facts.GitHubReadiness
	if observation == nil || observation.Review != "APPROVED" || observation.HeadChecks == nil ||
		observation.Rules == nil || observation.Conflict != "UNKNOWN" || observation.MergeChecks != nil {
		t.Fatalf("base push hid unchanged head evidence or kept the old merge: %+v", observation)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	due, more, err := r.windowRepairsDue(ctx, repo, false)
	if err != nil || more || len(due) != 0 {
		t.Fatalf("one push to main created per-head repairs: %v, %v, %v", due, more, err)
	}
}
