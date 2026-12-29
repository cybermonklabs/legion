package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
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

// TestReadinessFenceCoversAppliedDismissal retains Bob's approval only once
// GitHub confirms the specific dismissal of Alice's review.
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
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["review"] != "" {
		t.Fatalf("the stale aggregate restored the approval: %v", err)
	}
	fake.readinessReviewNode["state"] = "DISMISSED"
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["review"] != "APPROVED" {
		t.Fatalf("an applied dismissal hid Bob's remaining approval and blocked coverage: %v", err)
	}
}

// TestReadinessFenceRejectsAStalePolicyResponseStartedAfterDelivery holds rules
// unread until the effective rules reflect the delivered edit.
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

// TestReadinessRecoversAnOmittedRulesetAtItsRevision rejects an older snapshot even
// when it agrees with the effective branch rules, then accepts the delivered revision.
func TestReadinessRecoversAnOmittedRulesetAtItsRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const revision = "2026-09-03T12:03:00Z"
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-current")}
	primeReadiness(t, r)
	var current atomic.Bool
	fake.app.handle("GET /repos/"+repo+"/rulesets/71", func(w http.ResponseWriter, _ *http.Request) {
		at := "2026-09-03T12:02:00Z"
		if current.Load() {
			at = revision
		}
		mustEncode(t, w, map[string]any{
			"id": 71, "target": "branch", "enforcement": "active", "updated_at": at,
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}}},
			"rules":      fake.readinessBranchRules,
		})
	})
	full := readinessPolicy(t, "ci-current")
	var body map[string]any
	if err := json.Unmarshal([]byte(full.GithubBody), &body); err != nil {
		t.Fatal(err)
	}
	e := contracts.GithubBodyMarker(*full, contracts.GithubEnvelopeInput{
		Event: "repository_ruleset", Delivery: "repository_ruleset", Body: body,
	}, len(full.GithubBody), "body exceeds the hub limit")
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{repo},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, &e); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["rules"] != nil {
		t.Fatalf("an older ruleset revision restored the rules: %v", err)
	}
	current.Store(true)
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["rules"] == nil {
		t.Fatalf("the delivered ruleset revision did not restore the rules: %v", err)
	}
}

// TestReadinessFenceAppliesRulesetRefConditionsBeforeComparingAppPins checks
// pins only for a ruleset that targets the default branch.
func TestReadinessFenceAppliesRulesetRefConditionsBeforeComparingAppPins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		include, exclude []string
		applicable       bool
	}{
		{"release-only", []string{"refs/heads/release/*"}, nil, false},
		{"excludes-main", []string{"~ALL"}, []string{"refs/heads/m*"}, false},
		{"applies-to-main", []string{"refs/heads/m*"}, nil, true},
		{"globstar-applies-to-main", []string{"refs/**/main"}, nil, true},
		{"character-set-applies-to-main", []string{"refs/heads/[z-m]ain"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			active := readinessBranchRule("ci-ok")
			if tc.applicable {
				active["parameters"].(map[string]any)["required_status_checks"].([]any)[0].(map[string]any)["integration_id"] = 12345
			} else {
				active["ruleset_id"] = 72
			}
			fake.readinessBranchRules = []any{active}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			e := readinessDelivery(t, "repository_ruleset", map[string]any{
				"action": "edited", "repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
				"repository_ruleset": map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": "2026-09-03T12:03:00Z",
					"conditions": map[string]any{"ref_name": map[string]any{"include": tc.include, "exclude": tc.exclude}},
					"rules":      []any{readinessBranchRule("ci-ok")}},
			})
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			err := r.sweepGitHubReadiness(ctx)
			got := readGitHubReadinessTest(t, r)["rules"]
			if !tc.applicable {
				if err != nil || got == nil {
					t.Fatalf("a rule that does not target main left its rules unread: %v", err)
				}
				return
			}
			if !errors.Is(err, errReadinessIncomplete) || got != nil {
				t.Fatalf("an applicable rule's missing App pin went unnoticed: %v (rules %v)", err, got)
			}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["rules"] == nil {
				t.Fatalf("the witnessed App pin did not restore main's rules: %v", err)
			}
		})
	}
}

// TestReadinessFenceKeepsNewRequiredRunsUntilPolicyIsVerified retains check
// events while it cannot yet determine which new runs the rules require.
func TestReadinessFenceKeepsNewRequiredRunsUntilPolicyIsVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, oldContext string
		oldApp           int
	}{
		{"changed_context", "ci-old", 15368},
		{"changed_app", "ci-new", 12345},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["readinessHead"] = readinessCheckRollup("head-7", "ci-new", "COMPLETED", "SUCCESS", 100)
			fake.pulls = []map[string]any{p}
			oldRule := readinessBranchRule(tc.oldContext)
			oldCheck := oldRule["parameters"].(map[string]any)["required_status_checks"].([]any)[0].(map[string]any)
			oldCheck["integration_id"] = tc.oldApp
			fake.readinessBranchRules = []any{oldRule}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if _, err := in.route(ctx, nil, readinessPolicy(t, "ci-new")); err != nil {
				t.Fatal(err)
			}
			if _, err := in.route(ctx, nil, readinessQueuedRun(t, 123, "ci-new", 15368)); err != nil {
				t.Fatal(err)
			}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
			err := r.sweepGitHubReadiness(ctx)
			got := readGitHubReadinessTest(t, r)
			if !errors.Is(err, errReadinessIncomplete) || got["rules"] == nil || got["head_checks"] != nil {
				t.Fatalf("the verified policy accepted the old success instead of the queued run: rules=%v checks=%v err=%v",
					got["rules"], got["head_checks"], err)
			}
			p["readinessHead"] = readinessCheckRollup("head-7", "ci-new", "QUEUED", "", 123)
			if _, err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			checks, _ := readGitHubReadinessTest(t, r)["head_checks"].(map[string]any)
			runs, _ := checks["contexts"].([]any)
			if len(runs) != 1 || runs[0].(map[string]any)["run"] != float64(123) {
				t.Fatalf("the read did not record the required queued run: %v", checks)
			}
		})
	}
}

// TestReadinessFenceCoversEventsBeforeTheFirstObservation applies a dismissal or
// policy event even when it arrived before the first readiness write.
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

// TestReadinessFenceRetiresStatusOnlyAfterAValidatedTestMergeReplacement keeps
// old test-merge status evidence until the replacement's parents are verified.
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

// TestReadinessFenceUsesChecksOfAnUnobservedTestMerge retains a check run
// delivered before the reader knows its test merge.
func TestReadinessFenceUsesChecksOfAnUnobservedTestMerge(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%t", replacement), func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			merge := p["potentialMergeCommit"].(map[string]any)
			sha := strings.Repeat("8", 40)
			if replacement {
				if err := r.sweepGitHubReadiness(ctx); err != nil {
					t.Fatal(err)
				}
				p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
				merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base-2"}, map[string]any{"oid": "head-7"}}}
			}
			merge["oid"] = sha
			merge["readinessMerge"] = readinessCheckRollup(sha, "ci-ok", "COMPLETED", "SUCCESS", 10)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			e := readinessDelivery(t, "check_run", map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/widgets"},
				"check_run": map[string]any{"id": 20, "head_sha": sha, "name": "ci-ok", "status": "queued", "app": map[string]any{"id": 15368}}})
			if _, err := in.route(ctx, nil, e); err != nil {
				t.Fatal(err)
			}
			err := r.sweepGitHubReadiness(ctx)
			got := readGitHubReadinessTest(t, r)
			if got["merge_checks"] != nil || !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("unobserved test merge exposed run 10 after queued run 20: %v (sweep %v)", got["merge_checks"], err)
			}
			merge["readinessMerge"] = readinessCheckRollup(sha, "ci-ok", "COMPLETED", "SUCCESS", 20)
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["merge_checks"] == nil {
				t.Fatalf("a completed read of the witnessed run did not restore test merge checks: %v", err)
			}
		})
	}
}

// TestReadinessFenceKeepsNewestDirectlyReadRun keeps a newer check read from
// GitHub from being replaced by a delivery for an older run.
func TestReadinessFenceKeepsNewestDirectlyReadRun(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["readinessHead"] = readinessCheckRollup("head-7", "ci-ok", "QUEUED", "", 20)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	got := readGitHubReadinessTest(t, r)["head_checks"].(map[string]any)
	if runs := got["contexts"].([]any); len(runs) != 1 || runs[0].(map[string]any)["run"] != float64(20) {
		t.Fatalf("the first read did not save queued run 20: %v", got)
	}
	p["readinessHead"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
	for range 2 {
		err := r.sweepGitHubReadiness(t.Context())
		if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil || !errors.Is(err, errReadinessIncomplete) {
			t.Errorf("a later read exposed superseded successful run 10: %v (sweep %v)", got, err)
		}
	}
	p["readinessHead"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 21)
	if err := r.sweepGitHubReadiness(t.Context()); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("a newer run did not restore head checks: %v", err)
	}
}

func TestReadinessFenceRejectsAnOlderRunAfterTheHeadReturnsOrReopens(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 7
	const head = "7777777777777777777777777777777777777777"
	const otherHead = "8888888888888888888888888888888888888888"
	for _, reset := range []string{"head leaves and returns", "pull request closes and reopens"} {
		t.Run(reset, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{repo}, heldDurable: heldDurable{tuning: tuningFor(t)}}

			answerRun := func(sha, state, conclusion string, run int64) {
				p := readinessTestPull("MERGEABLE", "base")
				p["headRefOid"] = sha
				reviews := p["latestOpinionatedReviews"].(map[string]any)["nodes"].([]any)
				reviews[0].(map[string]any)["commit"] = map[string]any{"oid": sha}
				merge := p["potentialMergeCommit"].(map[string]any)
				merge["oid"] = "test-merge-" + sha
				merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": sha}}}
				p["readinessHead"] = readinessCheckRollup(sha, "ci-ok", state, conclusion, run)
				fake.pulls = []map[string]any{p}
			}
			requireRun := func(step, sha, state, conclusion string, run int64) {
				t.Helper()
				got := readGitHubReadinessTest(t, r)
				checks, _ := got["head_checks"].(map[string]any)
				runs, _ := checks["contexts"].([]any)
				if got["head"] != sha || checks["commit"] != sha || len(runs) != 1 {
					t.Fatalf("%s: readiness = %v, want one check run at %s", step, got, sha)
				}
				check, _ := runs[0].(map[string]any)
				if check["name"] != "ci-ok" || check["app"] != float64(15368) || check["run"] != float64(run) ||
					check["state"] != state || (conclusion != "" && check["conclusion"] != conclusion) {
					t.Fatalf("%s: check = %v, want ci-ok from App 15368, run %d %s %s", step, check, run, state, conclusion)
				}
			}
			deliver := func(action, state, before, sha, at string) {
				t.Helper()
				body := windowPullRequestBody(action, number, sha, at, 1, 1, 0)
				pull := body["pull_request"].(map[string]any)
				pull["state"] = state
				if before != "" {
					body["before"], body["after"] = before, sha
				}
				fake.mu.Lock()
				fake.rest[number] = pull
				fake.mu.Unlock()
				e := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: action + "-" + at, Body: body})
				if _, err := in.route(ctx, nil, &e); err != nil {
					t.Fatalf("deliver %s at %s: %v", action, sha, err)
				}
				if got := readHead(t, ctx, r.pool, repo, number); got.HeadSHA != sha || got.State != state {
					t.Fatalf("after %s: #%d is %s at %s, want %s at %s", action, number, got.State, got.HeadSHA, state, sha)
				}
			}

			deliver("opened", "open", "", head, "2026-09-03T12:02:00Z")
			answerRun(head, "QUEUED", "", 20)
			primeReadiness(t, r)
			requireRun("before the reset", head, "QUEUED", "", 20)

			switch reset {
			case "head leaves and returns":
				deliver("synchronize", "open", head, otherHead, "2026-09-03T12:03:00Z")
				answerRun(otherHead, "COMPLETED", "SUCCESS", 30)
				if err := r.sweepGitHubReadiness(ctx); err != nil {
					t.Fatalf("read readiness while the pull holds the other head: %v", err)
				}
				requireRun("while the pull holds the other head", otherHead, "COMPLETED", "SUCCESS", 30)
				deliver("synchronize", "open", otherHead, head, "2026-09-03T12:04:00Z")
			case "pull request closes and reopens":
				deliver("closed", "closed", "", head, "2026-09-03T12:03:00Z")
				deliver("reopened", "open", "", head, "2026-09-03T12:04:00Z")
			}
			if checks := readGitHubReadinessTest(t, r)["head_checks"]; checks != nil {
				t.Fatalf("the reset left old check readiness visible: %v", checks)
			}

			answerRun(head, "COMPLETED", "SUCCESS", 10)
			err := r.sweepGitHubReadiness(ctx)
			got := readGitHubReadinessTest(t, r)
			if got["head"] != head || got["head_checks"] != nil || !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("after the older successful run 10, readiness = %v (sweep %v), want %s with checks unread", got, err, head)
			}

			answerRun(head, "COMPLETED", "SUCCESS", 21)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("read readiness for the newer run: %v", err)
			}
			requireRun("after the newer run 21", head, "COMPLETED", "SUCCESS", 21)
		})
	}
}

// TestReadinessFenceAcceptsReplacementReviewWithoutReadingNegativeFirst
// accepts a later, verified approval even if GitHub never returned the intervening denial.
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
		p["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{
			map[string]any{"id": fmt.Sprintf("review-%d", id), "databaseId": id, "state": "APPROVED", "submittedAt": at,
				"author": map[string]any{"login": login}, "commit": map[string]any{"oid": "head-7"}},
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

// TestReadinessFenceReadsReplacementApprovalPages verifies an approval beyond
// the first page without trusting a continuation for a different head.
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
			page := withReviewPage(p, windowMorePages())["latestOpinionatedReviews"].(map[string]any)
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

// TestReadinessFenceDoesNotPinBaseToOutOfOrderPush uses GitHub's target ref,
// not an older delivered push, for the next observation.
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
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["conflict"] != "UNKNOWN" {
		t.Fatalf("a stale test merge cleared the conflict invalidation: %v", err)
	}
	merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base-2"}, map[string]any{"oid": "head-7"}}}
	err := r.sweepGitHubReadiness(ctx)
	got := readGitHubReadinessTest(t, r)
	if err != nil || got["conflict"] != "MERGEABLE" || got["base"] != "base-2" {
		t.Fatalf("reverse pushes pinned conflict away from GitHub's verified base: %v (sweep %v)", got, err)
	}
}

type readinessWebhookSink struct {
	in       *Intake
	sequence uint64
}

func (sink *readinessWebhookSink) PublishEachWithin(ctx context.Context, e contracts.Envelope, published func(string, bool, bool)) error {
	if _, err := sink.in.route(ctx, nil, &e); err != nil {
		return err
	}
	if published != nil {
		published(e.Topic, false, false)
	}
	return nil
}

func (sink *readinessWebhookSink) PublishStoredEachWithin(_ context.Context, e contracts.Envelope, stream, _ string, published func(string, bool, bool, int)) (uint64, error) {
	if stream != cievidence.CopiesStream && stream != cievidence.ReceiptsStream {
		return 0, fmt.Errorf("unexpected stored GitHub topic %q", e.Topic)
	}
	sink.sequence++
	if published != nil {
		published(e.Topic, false, false, len(e.Payload))
	}
	return sink.sequence, nil
}

func (readinessWebhookSink) MaxPayload(context.Context) (int64, bool)                   { return 1 << 20, true }
func (readinessWebhookSink) Record(context.Context, contracts.CIObservation) error      { return nil }
func (readinessWebhookSink) RecordSuite(context.Context, contracts.CIObservation) error { return nil }
func (readinessWebhookSink) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, nil
}

func (readinessWebhookSink) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) error {
	return errors.New("unexpected suite event in a check-run delivery")
}

func (readinessWebhookSink) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	return nil, errors.New("unexpected held suite event in a check-run delivery")
}

func (readinessWebhookSink) RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error) {
	return 0, errors.New("unexpected status in a check-run delivery")
}

// TestReadinessFenceUsesCheckRunIngressBeforeSettlement exercises the signed
// webhook route and masks stale rollups before the combined check result settles.
func TestReadinessFenceUsesCheckRunIngressBeforeSettlement(t *testing.T) {
	t.Parallel()
	headSHA := strings.Repeat("7", 40)
	mergeSHA := strings.Repeat("8", 40)
	for _, tc := range []struct {
		name, sha, field, context string
		app                       int64
		mask                      bool
		alreadyObserved           bool
	}{
		{"head", headSHA, "head_checks", "pr-title", 15368, true, false},
		{"test_merge", mergeSHA, "merge_checks", "pr-title", 15368, true, false},
		{"other_app", headSHA, "head_checks", "pr-title", 12345, false, false},
		{"optional", headSHA, "head_checks", "not-required", 15368, false, false},
		{"already_observed", headSHA, "head_checks", "pr-title", 15368, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["headRefOid"] = headSHA
			reviews := p["latestOpinionatedReviews"].(map[string]any)["nodes"].([]any)
			reviews[0].(map[string]any)["commit"] = map[string]any{"oid": headSHA}
			p["readinessHead"] = readinessCheckRollup(headSHA, "pr-title", "COMPLETED", "SUCCESS", 100)
			merge := p["potentialMergeCommit"].(map[string]any)
			merge["oid"] = mergeSHA
			merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": headSHA}}}
			merge["readinessMerge"] = readinessCheckRollup(mergeSHA, "pr-title", "COMPLETED", "SUCCESS", 101)
			if tc.alreadyObserved {
				p["readinessHead"] = readinessCheckRollup(headSHA, "pr-title", "QUEUED", "", 123)
			}
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan struct{})
			join := sync.OnceFunc(func() {
				close(release)
				testwait.Receive(t, "the census to finish", done)
			})
			defer join()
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
			sink := &readinessWebhookSink{in: in}
			response := httptest.NewRecorder()
			webhook.GitHubHandler(secret, "", "", sink, sink, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithCICopies(true, func() int64 { return 1 }, nil), webhook.WithStatusApp("99"))(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("signed check-run delivery failed: %d %s", response.Code, response.Body.String())
			}
			if sink.sequence != 2 {
				t.Fatalf("stored %d envelopes, want the raw check run and its receipt", sink.sequence)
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
				join()
				p["readinessHead"] = readinessCheckRollup(headSHA, "pr-title", "COMPLETED", "SUCCESS", 100)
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
			join()
			newRun := readinessCheckRollup(tc.sha, "pr-title", "QUEUED", "", 123)
			if tc.field == "head_checks" {
				p["readinessHead"] = newRun
			} else {
				merge["readinessMerge"] = newRun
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

// TestReadinessFenceSkipsCheckTrafficOnNonCandidates keeps check events for
// non-candidates from scheduling a targeted readiness read.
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

// TestReadinessFenceKeepsUnreadCandidateChecksWithoutSchedulingRepair retains
// check evidence while the rules are unread without waking another repair.
func TestReadinessFenceKeepsUnreadCandidateChecksWithoutSchedulingRepair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{rules}', 'null')
		where repo='acme/widgets' and number=7`); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, e := range []*contracts.Envelope{
		readinessQueuedRun(t, 31, "optional", 15368),
		readinessQueuedRun(t, 32, "pr-title", 12345),
		readinessQueuedRun(t, 33, "pr-title", 15368),
	} {
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	var invalidated *time.Time
	var statuses []windowReadinessStatus
	if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at, github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&invalidated, &statuses); err != nil {
		t.Fatal(err)
	}
	if invalidated != nil || len(statuses) != 3 {
		t.Fatalf("unread candidate rules gave invalidation=%v, statuses=%+v; want every delivery kept without invalidation", invalidated, statuses)
	}
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") {
			t.Error("checks under unread rules scheduled a repair")
		}
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	fake.readinessQueryTime = nil
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the verified rules did not mask the check result pending run 33: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `select github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&statuses); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Run != 33 {
		t.Fatalf("verified candidate rules retained %+v; want only the required run from the pinned App", statuses)
	}
}

// TestReadinessFenceUsesRepositoryRulesBeforeFirstObservation filters check
// deliveries by the repository's already-read rules until the first observation.
func TestReadinessFenceUsesRepositoryRulesBeforeFirstObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, e := range []*contracts.Envelope{
		readinessQueuedRun(t, 31, "optional", 15368),
		readinessQueuedRun(t, 32, "pr-title", 12345),
		readinessQueuedRun(t, 33, "pr-title", 15368),
	} {
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	var observed bool
	var statuses []windowReadinessStatus
	if err := r.pool.QueryRow(ctx, `select github_readiness is not null, github_readiness_fence->'statuses'
		from pull_request_window_facts where repo='acme/widgets' and number=7`).Scan(&observed, &statuses); err != nil {
		t.Fatal(err)
	}
	if observed || len(statuses) != 1 || statuses[0].Run != 33 {
		t.Fatalf("bootstrap evidence: observed=%t statuses=%+v; want only the pinned required run before the first observation", observed, statuses)
	}
}

// TestIntakeAcceptsReadinessOnItsOwnRepositoryLane verifies that the durable
// consumer accepts the readiness subject for its configured repository.
func TestIntakeAcceptsReadinessOnItsOwnRepositoryLane(t *testing.T) {
	t.Parallel()
	e := readinessQueuedRun(t, 31, "pr-title", 15368)
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.github.acme.widgets.readiness"
	msg := &natsgo.Msg{Subject: topic, Data: raw}
	key, _, wanted := intakeKey(msg, []string{"acme/widgets"}, nil)
	if !wanted || key != "readiness acme/widgets" || e.Topic != topic {
		t.Fatalf("readiness publication=%q, intake key=%q, wanted=%t; want the dedicated repository readiness lane", e.Topic, key, wanted)
	}
	if _, _, wanted := intakeKey(msg, []string{"acme/other"}, nil); wanted {
		t.Fatal("the readiness intake accepted a delivery for a repository it does not read")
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
