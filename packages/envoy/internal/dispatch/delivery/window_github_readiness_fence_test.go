package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

func readinessDismissal(t *testing.T) *contracts.Envelope {
	t.Helper()
	body := windowReviewBody(7, 701, "alice", "dismissed", "head-7", "head-7", "2026-09-03T12:00:00Z")
	body["action"] = "dismissed"
	body["review"].(map[string]any)["node_id"] = "review-701"
	return windowBodyEnvelope(t, "dismissed-701", "pr.7.review", "pull_request_review", body)
}

func readinessPolicy(t *testing.T, context string) *contracts.Envelope {
	t.Helper()
	return readinessDelivery(t, "repository_ruleset", map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
		"repository_ruleset": map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": "2026-09-03T12:03:00Z",
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}},
			"rules":      []any{readinessBranchRule(context)}},
	})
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
	p["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{
		map[string]any{"databaseId": 701, "state": "APPROVED", "submittedAt": "2026-09-03T12:00:00Z",
			"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": "head-7"}},
		map[string]any{"databaseId": 702, "state": "APPROVED", "submittedAt": "2026-09-03T12:01:00Z",
			"author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-7"}},
	}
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
	// An APPROVED aggregate alone cannot show whether Alice's dismissal was applied.
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["review"] != "" {
		t.Fatalf("the stale aggregate restored the approval: %v", err)
	}
	// Bob's independent approval remains. Only Alice's exact review changes state.
	fake.readinessReviewNode["state"] = "DISMISSED"
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["review"] != "APPROVED" {
		t.Fatalf("an applied dismissal hid Bob's remaining approval and blocked coverage: %v", err)
	}
}

func TestReadinessFenceRejectsAStalePolicyResponseStartedAfterDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-old")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, readinessPolicy(t, "ci-new")); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["rules"] != nil {
		t.Fatalf("a GET started after delivery accepted the previous rules: %v", err)
	}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["rules"] == nil {
		t.Fatalf("a branch read reflecting the webhook did not restore the rules: %v", err)
	}
}

func TestReadinessFenceCoversEventsBeforeTheFirstObservation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"dismissal", "policy"} {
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
			started, err := r.windowClock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
			o := r.githubReadiness(ctx, scope, p, started, &windowPassCost{})
			if o == nil || o.Review != "APPROVED" || o.Rules == nil {
				t.Fatalf("the pending first read must be positive: %+v", o)
			}
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			e := readinessDismissal(t)
			if kind == "policy" {
				e = readinessPolicy(t, "ci-new")
			}
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			if _, err := r.storeReadinessSubject(ctx, scope, p, started, o); err != nil {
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

func TestReadinessFenceRetiresStatusOnlyAfterAValidatedTestMergeReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	e := readinessDelivery(t, "status", map[string]any{"id": 31, "sha": "test-merge", "context": "ci-ok", "state": "pending", "created_at": "2026-09-03T12:03:00Z", "repository": map[string]any{"full_name": "acme/widgets"}})
	if _, err := in.route(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	p := readinessTestPull("MERGEABLE", "base")
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	p["potentialMergeCommit"].(map[string]any)["oid"] = "test-merge-2"
	fake.pulls[0] = p
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["merge_checks"] != nil {
		t.Fatalf("a test merge with the wrong parent cleared the mask: %v", err)
	}
	p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base-2"}, map[string]any{"oid": "head-7"}}}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("the prior merge's status prevented coverage of the validated replacement: %v", err)
	}
	got, _ := readGitHubReadinessTest(t, r)["merge_checks"].(map[string]any)
	if got["commit"] != "test-merge-2" {
		t.Fatalf("the prior merge's status masked the replacement: %v", got)
	}
}

type readinessWebhookSink struct{ in *Intake }

func (sink readinessWebhookSink) PublishEachWithin(ctx context.Context, e contracts.Envelope, published func(string, bool, bool)) error {
	if _, err := sink.in.route(ctx, nil, &e); err != nil {
		return err
	}
	published(e.Topic, false, false)
	return nil
}
func (readinessWebhookSink) MaxPayload(context.Context) (int64, bool)                   { return 1 << 20, true }
func (readinessWebhookSink) Record(context.Context, contracts.CIObservation) error      { return nil }
func (readinessWebhookSink) RecordSuite(context.Context, contracts.CIObservation) error { return nil }

func TestReadinessFenceUsesCheckRunIngressBeforeSettlement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sha, field, context string
		app                       int64
		mask                      bool
		alreadyObserved           bool
	}{
		{"head", "head-7", "head_checks", "pr-title", 15368, true, false},
		{"test_merge", "test-merge", "merge_checks", "pr-title", 15368, true, false},
		{"other_app", "head-7", "head_checks", "pr-title", 12345, false, false},
		{"optional", "head-7", "head_checks", "not-required", 15368, false, false},
		{"already_observed", "head-7", "head_checks", "pr-title", 15368, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["readinessHead"] = readinessCheckRollup("head-7", "pr-title", "COMPLETED", "SUCCESS", 100)
			p["potentialMergeCommit"].(map[string]any)["readinessMerge"] = readinessCheckRollup("test-merge", "pr-title", "COMPLETED", "SUCCESS", 101)
			if tc.alreadyObserved {
				p["readinessHead"] = readinessCheckRollup("head-7", "pr-title", "QUEUED", "", 123)
			}
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan struct{})
			defer func() {
				close(release)
				testwait.Receive(t, "the census to finish", done)
			}()
			var held atomic.Bool
			fake.beforeList = func() {
				if held.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			go func() { defer close(done); _ = r.Pass(ctx) }()
			testwait.Receive(t, "the held census", entered)
			const secret = "fixture-only"
			body, err := json.Marshal(map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/widgets"},
				"check_run": map[string]any{"id": 123, "head_sha": tc.sha, "name": tc.context, "app": map[string]any{"id": tc.app},
					"status": "queued", "pull_requests": []any{map[string]any{"number": 7}}}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write(body)
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			req.Header.Set("X-GitHub-Event", "check_run")
			req.Header.Set("X-GitHub-Delivery", "rerun-123")
			req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "99")
			sink := readinessWebhookSink{in}
			response := httptest.NewRecorder()
			webhook.GitHubHandler(secret, "", "", sink, sink, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithCICopies(true), webhook.WithStatusApp("99"))(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("signed check-run delivery failed: %d %s", response.Code, response.Body.String())
			}
			if got := readGitHubReadinessTest(t, r)[tc.field]; (got == nil) != tc.mask {
				t.Fatalf("before any settlement and with the census held, %s = %v, want masked=%t", tc.field, got, tc.mask)
			}
			var invalidated *time.Time
			if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at from pull_request_window_facts
				where repo='acme/widgets' and number=7`).Scan(&invalidated); err != nil || (invalidated != nil) != tc.mask {
				t.Fatalf("invalidation = %v, %v; want one=%t", invalidated, err, tc.mask)
			}
			if tc.alreadyObserved {
				p["readinessHead"] = readinessCheckRollup("head-7", "pr-title", "COMPLETED", "SUCCESS", 100)
				if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)[tc.field] != nil {
					t.Fatalf("a late delivery of the observed run did not prevent a stale read from restoring success: %v", err)
				}
				return
			}
			if !tc.mask {
				return
			}
			if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)[tc.field] != nil {
				t.Fatalf("GitHub's old successful run restored readiness after the new run started: %v", err)
			}
			newRun := readinessCheckRollup(tc.sha, "pr-title", "QUEUED", "", 123)
			if tc.field == "head_checks" {
				p["readinessHead"] = newRun
			} else {
				p["potentialMergeCommit"].(map[string]any)["readinessMerge"] = newRun
			}
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("GitHub answered the pending new run but the sweep did not cover it: %v", err)
			}
			got, _ := readGitHubReadinessTest(t, r)[tc.field].(map[string]any)
			runs, _ := got["contexts"].([]any)
			if len(runs) != 1 || runs[0].(map[string]any)["run"] != float64(123) || runs[0].(map[string]any)["state"] != "QUEUED" {
				t.Fatalf("the new pending run was not recorded: %v", got)
			}
		})
	}
}
