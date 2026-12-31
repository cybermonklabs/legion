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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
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

// TestReadinessFenceMatchesRulesetPatterns checks when the window can verify
// a ruleset's contribution to the effective branch rules.
func TestReadinessFenceMatchesRulesetPatterns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch, condition string
		effective, verified     bool
	}{
		{"known-exclusion", "main", `"include":["~ALL"],"exclude":["refs/heads/main"]`, false, true},
		{"known-non-match", "main", `"include":["refs/heads/release"],"exclude":["refs/heads/other"]`, false, true},
		{"unknown-exclusion", "main", `"include":["refs/heads/release"],"exclude":["refs/heads/["]`, false, false},
		{"unknown-inclusion", "main", `"include":["refs/heads/["],"exclude":["refs/heads/main"]`, false, false},
		{"unknown-after-match", "main", `"include":["~ALL","~UNKNOWN"]`, true, false},
		{"missing-includes", "main", `"exclude":["refs/heads/release"]`, false, false},
		{"null-includes", "main", `"include":null,"exclude":["refs/heads/release"]`, false, false},
		{"missing-includes-matching-rules", "main", `"exclude":["refs/heads/release"]`, true, true},
		{"empty-includes", "main", `"include":[],"exclude":["refs/heads/release"]`, false, true},
		{"missing-includes-known-exclusion", "main", `"exclude":["refs/heads/main"]`, false, true},
		{"globstar", "qa/a/b", `"include":["refs/heads/qa/**/*"]`, true, true},
		{"single-star", "qa/a/b", `"include":["refs/heads/qa/*"]`, false, true},
		{"slash-in-set", "main", `"include":["refs/heads/[m/]ain"]`, true, true},
		{"inner-bracket", "main", `"include":["refs/heads/[m[^]ain"]`, true, true},
		{"leading-bracket-match", "main", `"include":["refs/heads/[]m]ain"]`, true, true},
		{"leading-bracket-non-match", "xain", `"include":["refs/heads/[]m]ain"]`, false, true},
		{"negated-leading-bracket-match", "!]topic", `"include":["refs/heads/[!]]*"]`, true, true},
		{"negated-leading-bracket-non-match", "]topic", `"include":["refs/heads/[!]]*"]`, false, true},
		{"unicode-star-does-not-split-a-rune", "€", `"include":["refs/heads/*??"]`, false, true},
		{"unicode-two-runes", "€a", `"include":["refs/heads/*??"]`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var policy windowReadinessPolicy
			body := `{"id":71,"target":"branch","enforcement":"active","conditions":{"ref_name":{` +
				tc.condition + `}},"rules":[{"type":"required_status_checks"}]}`
			if err := json.Unmarshal([]byte(body), &policy); err != nil {
				t.Fatal(err)
			}
			var effective []githubapp.BranchRuleEvidence
			if tc.effective {
				effective = []githubapp.BranchRuleEvidence{{Type: "required_status_checks"}}
			}
			if got := policy.matches(tc.branch, tc.branch == "main", effective); got != tc.verified {
				t.Errorf("verified = %t, want %t", got, tc.verified)
			}
		})
	}
}

// TestGitHubReadinessScopesADefaultBranchRulesetToTheDefaultBranch: active ruleset 71 includes
// only the default branch (~DEFAULT_BRANCH), and its delivered witness requires ci-ok. GitHub's
// effective rules hold nothing from ruleset 71. For the native task pull request #7 into release,
// that is the right answer, so the census reads #7's rules and completes. The same answer for #7
// into main, the default branch, misses the delivered rule, so the read stays incomplete.
func TestGitHubReadinessScopesADefaultBranchRulesetToTheDefaultBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		branch string
		read   bool
	}{
		{"release", true},
		{"main", false},
	} {
		t.Run(row.branch, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			seedWindowRepository(t, ctx, r.pool)
			seedLinkIssues(t, ctx, r.pool, 1)
			if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{"acme/widgets"}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `update pull_request_heads set base_ref = $1 where repo = 'acme/widgets' and number = 7`, row.branch); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `
				insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-1', 'default/work', 'work');
				insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', 7, 'LINK-1', 'default/work')`); err != nil {
				t.Fatal(err)
			}
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if _, err := in.route(ctx, nil, readinessPolicy(t, "ci-ok")); err != nil {
				t.Fatal(err)
			}
			p := readinessTestPull("MERGEABLE", "base")
			p["baseRefName"] = row.branch
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{}
			fake.readinessRuleTime = func(string) {}
			err := r.sweepGitHubReadiness(ctx)
			rules := readGitHubReadinessTest(t, r)["rules"]
			if read := err == nil && rules != nil; read != row.read {
				t.Fatalf("the read of #7 into %s ended with %v and rules %v, want it read = %t", row.branch, err, rules, row.read)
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
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-new", "COMPLETED", "SUCCESS", 100)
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
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-new", "QUEUED", "", 123)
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
			merge["statusCheckRollup"] = readinessCheckRollup(sha, "ci-ok", "COMPLETED", "SUCCESS", 10)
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
			merge["statusCheckRollup"] = readinessCheckRollup(sha, "ci-ok", "COMPLETED", "SUCCESS", 20)
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["merge_checks"] == nil {
				t.Fatalf("a completed read of the witnessed run did not restore test merge checks: %v", err)
			}
		})
	}
}

func TestReadinessFenceKeepsNewestDirectlyReadRun(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "QUEUED", "", 20)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	got := readGitHubReadinessTest(t, r)["head_checks"].(map[string]any)
	if runs := got["contexts"].([]any); len(runs) != 1 || runs[0].(map[string]any)["run"] != float64(20) {
		t.Fatalf("the first read did not save queued run 20: %v", got)
	}
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
	for range 2 {
		err := r.sweepGitHubReadiness(t.Context())
		if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil || !errors.Is(err, errReadinessIncomplete) {
			t.Errorf("a later read exposed superseded successful run 10: %v (sweep %v)", got, err)
		}
	}
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 21)
	if err := r.sweepGitHubReadiness(t.Context()); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("a newer run did not restore head checks: %v", err)
	}
}

// TestGitHubReadinessCompletesBesideACheckRecordWithNoApp: the CI record of #7's head holds a run
// of its required check with no App id, as a check run GitHub sent without its App leaves, and the
// rule names no App. GitHub's rollup shows run 7001 of that check by App 15368. A record that names
// no App matches only GitHub's run with the same run id, so a record of run 7001 leaves the rollup
// current, #7's head checks are read and the read completes. A record of an earlier run may come
// from another App whose run the rollup does not show, and a record of a later run is newer than
// the rollup: each holds the rollup behind, #7's head checks stay unread and the read stays
// incomplete. Each read lists every open pull request, so it records the first coverage and the
// window is read.
func TestGitHubReadinessCompletesBesideACheckRecordWithNoApp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		run      uint64
		complete bool
	}{
		{"a record of the same run", 7001, true},
		{"a record of an earlier run", 1, false},
		{"a record of a later run", 7002, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 7001)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 71,
				"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}}}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: row.run, Conclusion: "success"}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
				values ('acme/widgets', 7, 'head-7', $1::jsonb, '{}')
				on conflict (repo, number, head_sha) do update set settlement = excluded.settlement, unread = false`, string(settlement)); err != nil {
				t.Fatal(err)
			}
			err = r.sweepGitHubReadiness(ctx)
			if row.complete && err != nil || !row.complete && !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read of GitHub's readiness ended with %v, want it complete = %t", err, row.complete)
			}
			snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.Unread == "GitHub not read yet" {
				t.Fatalf("the window's unread fact = %q, want it read", snapshot.Unread)
			}
			if got := readGitHubReadinessTest(t, r)["head_checks"]; (got != nil) != row.complete {
				t.Fatalf("#7's head checks = %v, want them read = %t", got, row.complete)
			}
		})
	}
}

// TestReadinessChecksCannotReplaceAnUnknownProducerWithAnotherApp: the CI record holds failing run
// 100 of lint with no App id. A rollup that shows only passing run 110 of App 22 is behind, because
// run 100 can come from another App. The rollup that also shows run 100 with its failure has
// caught up.
func TestReadinessChecksCannotReplaceAnUnknownProducerWithAnotherApp(t *testing.T) {
	t.Parallel()
	rules := &mergewindow.GitHubReadinessRules{Required: []string{"lint"}}
	settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "failure"}}})
	if err != nil {
		t.Fatal(err)
	}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "lint", App: 22, Run: 110, State: "COMPLETED", Conclusion: "SUCCESS"}}}
	if readinessChecksNotBehind(checks, rules, windowCheckRecords{settlement: settlement}) {
		t.Error("a passing run of App 22 hid the missing failing run 100")
	}
	checks.Contexts = append(checks.Contexts, mergewindow.GitHubCheckEvidence{Name: "lint", App: 11, Run: 100, State: "COMPLETED", Conclusion: "FAILURE"})
	if !readinessChecksNotBehind(checks, rules, windowCheckRecords{settlement: settlement}) {
		t.Error("the rollup with the exact run and conclusion did not catch up")
	}
}

// TestReadinessChecksHoldAPinnedCheckBehindARecordWithNoApp: the rule pins lint to App 22, and the
// CI record holds failing run 100 of lint with no App id, which can be App 22's run. A rollup that
// shows only App 22's earlier passing run 90 is behind. The rollup that also shows run 100 with its
// failure has caught up.
func TestReadinessChecksHoldAPinnedCheckBehindARecordWithNoApp(t *testing.T) {
	t.Parallel()
	rules := &mergewindow.GitHubReadinessRules{Required: []string{"lint"},
		Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"lint": {22}}}}
	settlement, err := json.Marshal(cirecord.Summary{CheckRuns: []cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "failure"}}})
	if err != nil {
		t.Fatal(err)
	}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "lint", App: 22, Run: 90, State: "COMPLETED", Conclusion: "SUCCESS"}}}
	if readinessChecksNotBehind(checks, rules, windowCheckRecords{settlement: settlement}) {
		t.Error("App 22's earlier passing run 90 hid the failing run 100 of an unknown App")
	}
	checks.Contexts = append(checks.Contexts, mergewindow.GitHubCheckEvidence{Name: "lint", App: 22, Run: 100, State: "COMPLETED", Conclusion: "FAILURE"})
	if !readinessChecksNotBehind(checks, rules, windowCheckRecords{settlement: settlement}) {
		t.Error("the rollup with the exact run and conclusion did not catch up")
	}
}

func readinessLintRule() map[string]any {
	return map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "lint"}}}}
}

func readinessRollupOf(runs ...cirecord.CheckRunRef) map[string]any {
	nodes := make([]any, len(runs))
	for i, run := range runs {
		nodes[i] = map[string]any{"__typename": "CheckRun", "id": fmt.Sprintf("run-%d", run.ID), "databaseId": run.ID, "name": run.Name,
			"status": "COMPLETED", "conclusion": strings.ToUpper(run.Conclusion), "checkSuite": map[string]any{"app": map[string]any{"databaseId": run.AppID}}}
	}
	return map[string]any{"commit": map[string]any{"oid": "head-7"},
		"contexts": map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}
}

func recordReadinessLintRun(t *testing.T, pool *store.Pool, run cirecord.CheckRunRef, generation uint64) {
	t.Helper()
	failed, passed := []string{}, []string{run.Name}
	if run.Conclusion == "failure" {
		failed, passed = passed, failed
	}
	payload, err := json.Marshal(cirecord.Summary{Kind: "checks", Repo: "acme/widgets", Number: "7", SHA: "head-7", CheckRuns: []cirecord.CheckRunRef{run},
		Generation: generation, Failed: cirecord.StatusGroup{Count: len(failed), Checks: failed}, Passed: cirecord.StatusGroup{Count: len(passed), Checks: passed}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(t.Context(), pool, []string{"acme/widgets"}, string(payload)); err != nil {
		t.Fatalf("record run %d of %s: %v", run.ID, run.Name, err)
	}
}

func answerReadinessCheckRun(t *testing.T, w http.ResponseWriter, app int64) {
	t.Helper()
	if app == 0 {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	mustEncode(t, w, map[string]any{"id": 100, "name": "lint", "head_sha": strings.Repeat("7", 40), "status": "completed", "conclusion": "failure",
		"app": map[string]any{"id": app}})
}

// TestReadinessChecksStayBehindARunWithNoAppANewerRunReplaced: the CI writer records failing run
// 100 of lint with no App id, then passing run 110 of App 22. GitHub's rollup shows only run 110,
// and the rule names no App for lint. Run 100 can be another App's failure that the rollup does
// not show yet, so the read of #7 stays incomplete, with its head checks unread, until GitHub names
// run 100's App by its id. App 22: run 110 replaced run 100, and the read completes. App 11: the
// read stays incomplete until the rollup shows App 11's run 100. No answer: the read stays
// incomplete, and the next read asks again. Fails when the writer drops run 100 once run 110
// arrives, or when the read never asks GitHub for the run's App.
func TestReadinessChecksStayBehindARunWithNoAppANewerRunReplaced(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		app      int64
		complete bool
	}{
		{"GitHub names App 22", 22, true},
		{"GitHub names App 11", 11, false},
		{"GitHub does not answer", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			var app, asked atomic.Int64
			app.Store(row.app)
			fake.app.handle("GET /repos/acme/widgets/check-runs/100", func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				answerReadinessCheckRun(t, w, app.Load())
			})
			passed := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessRollupOf(passed)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessLintRule()}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			recordReadinessLintRun(t, r.pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure"}, 1)
			recordReadinessLintRun(t, r.pool, passed, 2)
			err := r.sweepGitHubReadiness(ctx)
			if row.complete && err != nil || !row.complete && !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read beside run 100 with no App ended with %v, want it complete = %t", err, row.complete)
			}
			if got := readGitHubReadinessTest(t, r)["head_checks"]; (got != nil) != row.complete {
				t.Fatalf("#7's head checks = %v, want them read = %t", got, row.complete)
			}
			if asked.Load() == 0 {
				t.Fatal("the read did not ask GitHub for the App of run 100")
			}
			switch row.app {
			case 22:
				return
			case 11:
				p["statusCheckRollup"] = readinessRollupOf(cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure", AppID: 11}, passed)
			default:
				app.Store(22)
			}
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
				t.Fatalf("the next read did not read #7's head checks: %v", err)
			}
		})
	}
}

// TestReadinessChecksEventHoldsALateRunWithNoAppAsTheReadDoes: the CI writer records passing run
// 110 of lint by App 22, and the read of #7 reads its head checks from GitHub's rollup, which
// shows run 110 alone. Failing run 100 of lint with no App id arrives after it. The writer keeps
// run 100 beside run 110, and the checks event leaves #7's head checks unread, as the read does
// while GitHub has not named run 100's App. Once GitHub names App 22, the read reads the head
// checks again, and a later checks event keeps them. Fails when the writer drops the late run, or
// when the checks event takes a settlement the read holds behind as caught up.
func TestReadinessChecksEventHoldsALateRunWithNoAppAsTheReadDoes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	var app atomic.Int64
	fake.app.handle("GET /repos/acme/widgets/check-runs/100", func(w http.ResponseWriter, _ *http.Request) {
		answerReadinessCheckRun(t, w, app.Load())
	})
	passed := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}
	p := readinessTestPull("MERGEABLE", "base")
	p["statusCheckRollup"] = readinessRollupOf(passed)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessLintRule()}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	recordReadinessLintRun(t, r.pool, passed, 2)
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("the read beside run 110 did not read #7's head checks: %v", err)
	}
	recordReadinessLintRun(t, r.pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure"}, 1)
	if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil {
		t.Fatalf("the checks event of run 100 with no App kept #7's head checks %v", got)
	}
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || readGitHubReadinessTest(t, r)["head_checks"] != nil {
		t.Fatalf("the read beside run 100 with no App ended with %v, want it incomplete with #7's head checks unread", err)
	}
	app.Store(22)
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("the read after GitHub named App 22 did not read #7's head checks: %v", err)
	}
	recordReadinessLintRun(t, r.pool, passed, 3)
	if got := readGitHubReadinessTest(t, r)["head_checks"]; got == nil {
		t.Fatal("a checks event after GitHub named run 100's App left #7's head checks unread")
	}
}

// TestReadinessChecksLearnTheAppOfALoneRunWithNoApp: the CI writer records passing run 100 of
// lint with no App id, and no other run of lint. GitHub's rollup shows only App 22's later run
// 110, and the rule names no App for lint. The read asks GitHub for run 100's App by its id. App
// 22: run 110 replaced run 100, and the read completes. App 11: the read stays incomplete until
// the rollup shows App 11's run 100. Fails when the read holds #7's head checks behind a run that
// GitHub's rollup no longer shows without asking GitHub for the run's App.
func TestReadinessChecksLearnTheAppOfALoneRunWithNoApp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		app      int64
		complete bool
	}{
		{"GitHub names App 22", 22, true},
		{"GitHub names App 11", 11, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			var asked atomic.Int64
			fake.app.handle("GET /repos/acme/widgets/check-runs/100", func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				answerReadinessCheckRun(t, w, row.app)
			})
			later := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessRollupOf(later)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessLintRule()}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			recordReadinessLintRun(t, r.pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "success"}, 1)
			err := r.sweepGitHubReadiness(ctx)
			if row.complete && err != nil || !row.complete && !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read beside lone run 100 with no App ended with %v, want it complete = %t", err, row.complete)
			}
			if got := readGitHubReadinessTest(t, r)["head_checks"]; (got != nil) != row.complete {
				t.Fatalf("#7's head checks = %v, want them read = %t", got, row.complete)
			}
			if asked.Load() == 0 {
				t.Fatal("the read did not ask GitHub for the App of lone run 100")
			}
			if row.complete {
				return
			}
			p["statusCheckRollup"] = readinessRollupOf(cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "success", AppID: 11}, later)
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
				t.Fatalf("the read after the rollup showed App 11's run 100 did not read #7's head checks: %v", err)
			}
		})
	}
}

// TestTheWindowStillJudgesLintByTheRunThatReplacedARunWithNoApp: the CI writer records failing run
// 100 of lint with no App id, then passing run 110 of App 22. The window's check lists and runs,
// which the snapshot reads and the release before reads after a rollback, judge lint by run 110
// alone. Fails when the writer keeps run 100 among the runs that decide the window's checks.
func TestTheWindowStillJudgesLintByTheRunThatReplacedARunWithNoApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	recordReadinessLintRun(t, pool, cirecord.CheckRunRef{Name: "lint", ID: 100, Conclusion: "failure"}, 1)
	recordReadinessLintRun(t, pool, cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 22}, 2)
	var stored cirecord.Summary
	if err := pool.QueryRow(ctx, `select settlement from pull_request_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	failed, passed, _, _ := windowCheckResults(stored)
	runs := legacyWindowCheckRuns(stored)
	if len(failed) != 0 || !slices.Equal(passed, []string{"lint"}) || !slices.Equal(runs, []mergewindow.CheckRun{{Name: "lint", Conclusion: "success", App: 22}}) {
		t.Fatalf("the window judges lint failed %v and passed %v by the runs %+v, want it passed by run 110 of App 22 alone", failed, passed, runs)
	}
}

// TestGitHubReadinessHoldsChecksBehindARunOnlyDispatchCIRecordHolds: Dispatch's own CI record
// serves (ci-lane serve), so Dispatch's reads write it and no longer the listener's record, and it
// holds a run of lint that GitHub's rollup does not show yet: running run 110, where the rollup shows
// passing run 100; or failing run 100 with no App id beside passing run 110 of App 15368, where the
// rollup shows run 110 alone. The read of #7 stays incomplete, with its head checks unread, until
// the rollup shows that run. Fails when the read compares GitHub's rollup with the listener's record
// alone.
func TestGitHubReadinessHoldsChecksBehindARunOnlyDispatchCIRecordHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		record           cievents.Head
		behind, caughtUp []cirecord.CheckRunRef
	}{
		{"a running run", windowRecord(2, windowRecordRun{"lint", 110, ""}),
			[]cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "success", AppID: 15368}},
			[]cirecord.CheckRunRef{{Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}}},
		{"a run with no App beside a newer run", cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{
			{ID: 100, Name: "lint", CheckSuiteID: 2, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionFailure, StartedAt: windowRunStart},
			{ID: 110, Name: "lint", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: windowRunStart}}},
			[]cirecord.CheckRunRef{{Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}},
			[]cirecord.CheckRunRef{{Name: "lint", ID: 100, Conclusion: "failure", AppID: 11}, {Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessRollupOf(row.behind...)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessLintRule()}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			recordWindowView(t, ctx, r.pool, 7, "head-7", row.record)
			err := r.sweepGitHubReadiness(ctx)
			if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil || !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read kept #7's head checks %v from a rollup behind Dispatch's CI record (sweep %v)", got, err)
			}
			p["statusCheckRollup"] = readinessRollupOf(row.caughtUp...)
			if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
				t.Fatalf("the read after the rollup caught up with Dispatch's CI record did not read #7's head checks: %v", err)
			}
		})
	}
}

// TestReadinessChecksEventHoldsChecksBehindARunOnlyDispatchCIRecordHolds: Dispatch's own CI record
// serves, and the read of #7 reads its head checks from GitHub's rollup of lint's run 110, which
// that record holds too. The record then holds re-run 120 of lint, and the listener's settlement of
// run 110 arrives after it. The checks event leaves #7's head checks unread, because the rollup does
// not show run 120. Fails when the checks event compares the rollup with the listener's settlement
// alone.
func TestReadinessChecksEventHoldsChecksBehindARunOnlyDispatchCIRecordHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	passed := cirecord.CheckRunRef{Name: "lint", ID: 110, Conclusion: "success", AppID: 15368}
	p := readinessTestPull("MERGEABLE", "base")
	p["statusCheckRollup"] = readinessRollupOf(passed)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = []any{readinessLintRule()}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	recordWindowView(t, ctx, r.pool, 7, "head-7", windowRecord(2, windowRecordRun{"lint", 110, "success"}))
	if err := r.sweepGitHubReadiness(ctx); err != nil || readGitHubReadinessTest(t, r)["head_checks"] == nil {
		t.Fatalf("the read beside run 110 did not read #7's head checks: %v", err)
	}
	recordWindowView(t, ctx, r.pool, 7, "head-7", windowRecord(3, windowRecordRun{"lint", 120, ""}))
	recordReadinessLintRun(t, r.pool, passed, 3)
	if got := readGitHubReadinessTest(t, r)["head_checks"]; got != nil {
		t.Fatalf("the listener's settlement of run 110 kept #7's head checks %v beside run 120 of Dispatch's CI record", got)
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
	if _, failures := sink.in.route(ctx, nil, &e); failures != nil {
		return joined(failures)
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

func (readinessWebhookSink) MaxPayload(context.Context) (int64, bool) { return 1 << 20, true }
func (readinessWebhookSink) Record(context.Context, contracts.CIObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, nil
}
func (readinessWebhookSink) RecordSuite(context.Context, contracts.CIObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, nil
}
func (readinessWebhookSink) RecordHeld(context.Context, contracts.CIObservation) ([]cirecord.HeldRecord, error) {
	return nil, nil
}

func (readinessWebhookSink) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cirecord.Decision, error) {
	return "", errors.New("unexpected suite event in a check-run delivery")
}

func (readinessWebhookSink) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cirecord.HeldRecord, error) {
	return nil, errors.New("unexpected held suite event in a check-run delivery")
}

func (readinessWebhookSink) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cirecord.HeldRecord, error) {
	return nil, errors.New("unexpected status in a check-run delivery")
}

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
			p["statusCheckRollup"] = readinessCheckRollup(headSHA, "pr-title", "COMPLETED", "SUCCESS", 100)
			merge := p["potentialMergeCommit"].(map[string]any)
			merge["oid"] = mergeSHA
			merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": headSHA}}}
			merge["statusCheckRollup"] = readinessCheckRollup(mergeSHA, "pr-title", "COMPLETED", "SUCCESS", 101)
			if tc.alreadyObserved {
				p["statusCheckRollup"] = readinessCheckRollup(headSHA, "pr-title", "QUEUED", "", 123)
			}
			fake.pulls = []map[string]any{p}
			fake.rest[7] = windowRESTPullAt(7, "the work", "main", headSHA)
			fake.readinessBranchRules = []any{readinessBranchRule("pr-title")}
			primeReadiness(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan struct{})
			var joinOnce sync.Once
			join := func() {
				joinOnce.Do(func() {
					close(release)
					testwait.Receive(t, "the census to finish", done)
				})
			}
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
			webhooktest.GitHubHandler(secret, "", "", sink, sink, webhooktest.WithCICopies(true, func() int64 { return 1 }, func(context.Context) (int64, error) { return 1, nil }), webhooktest.WithStatusApp("99"))(response, req)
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
				p["statusCheckRollup"] = readinessCheckRollup(headSHA, "pr-title", "COMPLETED", "SUCCESS", 100)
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
				p["statusCheckRollup"] = newRun
			} else {
				merge["statusCheckRollup"] = newRun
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
