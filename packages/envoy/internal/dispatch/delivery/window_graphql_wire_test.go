package delivery

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestWindowGraphQLRequestBytes(t *testing.T) {
	t.Parallel()
	repo := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
	const numbered = `{"n0":7,"n1":8,"n10":17,"n11":18,"n2":9,"n3":10,"n4":11,"n5":12,"n6":13,"n7":14,"n8":15,"n9":16,"name":"widgets","owner":"acme"}`
	numbers := []int{7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18}
	for _, row := range []struct {
		name      string
		variables []string
		first     string
		call      func(context.Context, *WindowReconcile, *windowPassCost)
	}{
		{name: "code owners", variables: []string{`{"a":"base:.github/CODEOWNERS","b":"base:CODEOWNERS","c":"base:docs/CODEOWNERS","name":"widgets","owner":"acme","root":"base"}`}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.readCodeOwnersFile(ctx, repo, "base", cost)
		}},
		{name: "queue event", variables: []string{`{"number":7,"owner":"acme","repo":"widgets","type":"ENQUEUED_EVENT"}`}, call: func(ctx context.Context, r *WindowReconcile, _ *windowPassCost) {
			_, _ = windowQueueEventAt(ctx, r.github, repo.full, 7, "ENQUEUED_EVENT", "EnqueuedEvent")
		}},
		{name: "check continuation", variables: []string{`{"after":"next","name":"widgets","oid":"head","owner":"acme"}`}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.windowReadinessChecks(ctx, repo, cost, json.RawMessage(`{"commit":{"oid":"head"},"contexts":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"__typename":"StatusContext","id":"S1","context":"build","state":"SUCCESS","createdAt":"2026-01-01T00:00:00Z"}]}}`), "head", nil)
		}},
		{name: "review identity", variables: []string{`{"id":"review-node"}`}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			r.readVerifiedReadinessReviews(ctx, repo, windowGitHubPull{Number: 7, Head: "head"}, "APPROVED", []windowReadinessReviewProof{{windowReadinessReviewRef: windowReadinessReviewRef{Node: "review-node", Commit: "head"}, state: "APPROVED"}}, cost)
		}},
		{name: "readiness census", variables: []string{`{"cursor":null,"name":"widgets","owner":"acme"}`, `{"cursor":"next","name":"widgets","owner":"acme"}`}, first: `{"data":{"repository":{"nameWithOwner":"acme/widgets","pullRequests":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"number":7,"state":"OPEN","headRefOid":"head","baseRefName":"main"}]}}}}`, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.readReadinessCensus(ctx, windowReadinessRepo{windowRepo: repo}, cost, windowReadinessIdentity, nil, func([]windowGitHubPull, time.Time) error { return nil })
		}},
		{name: "readiness census with its default branch", variables: []string{`{"cursor":null,"name":"widgets","owner":"acme"}`, `{"cursor":"next","name":"widgets","owner":"acme"}`}, first: `{"data":{"repository":{"nameWithOwner":"acme/widgets","defaultBranchRef":{"name":"main","target":{"oid":"base"}},"pullRequests":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"number":7,"state":"OPEN","headRefOid":"head","baseRefName":"main"}]}}}}`, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			start := func(page windowReadinessCensusStart) (windowReadinessRepo, error) {
				return windowReadinessRepo{windowRepo: page.repo, trunk: page.branch}, nil
			}
			_, _ = r.readReadinessCensus(ctx, windowReadinessRepo{windowRepo: repo}, cost, windowReadinessIdentity, start, func([]windowGitHubPull, time.Time) error { return nil })
		}},
		{name: "readiness batch", variables: []string{numbered}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.readReadinessBatch(ctx, windowReadinessRepo{windowRepo: repo}, numbers, nil, cost)
		}},
		{name: "mergeability batch", variables: []string{numbered}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			targets := make([]windowMergeableTarget, len(numbers))
			for i, number := range numbers {
				targets[i] = windowMergeableTarget{repo: repo.full, number: number, head: "head"}
			}
			_ = r.readMergeableTargets(ctx, repo, targets, cost)
		}},
		{name: "queue pages", variables: []string{`{"cursor":null,"name":"widgets","owner":"acme"}`, `{"cursor":"next","name":"widgets","owner":"acme"}`}, first: `{"data":{"repository":{"nameWithOwner":"acme/widgets","defaultBranchRef":{"name":"main","target":{"oid":"base"}},"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[]}}}}}`, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.readWindowQueue(ctx, repo, cost)
		}},
		{name: "open pages", variables: []string{`{"cursor":null,"name":"widgets","owner":"acme"}`, `{"cursor":"next","name":"widgets","owner":"acme"}`}, first: `{"data":{"repository":{"nameWithOwner":"acme/widgets","pullRequests":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[]}}}}`, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.readOpen(ctx, repo, nil, false, cost, &windowRepairBatch{})
		}},
		{name: "direct batch", variables: []string{numbered}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_ = r.readDirect(ctx, repo, numbers, cost)
		}},
		{name: "review page", variables: []string{`{"cursor":"next","name":"widgets","number":7,"owner":"acme"}`}, call: func(ctx context.Context, r *WindowReconcile, cost *windowPassCost) {
			_, _ = r.nextWindowReviewPage(ctx, repo, 7, "next", "head", cost)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var bodies [][]byte
			fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					t.Error(err)
				}
				bodies = append(bodies, raw)
				answer := `{"data":{"repository":null}}`
				if len(bodies) == 1 && row.first != "" {
					answer = row.first
				}
				_, _ = io.WriteString(w, answer)
			})
			client := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP})
			r := NewWindowReconcile(pool, client, nil, []string{repo.full}, nil)
			r.clock = clocktest.New(windowTestStart)
			row.call(ctx, r, &windowPassCost{})
			if len(bodies) != len(row.variables) {
				t.Fatalf("sent %d GraphQL requests, want %d", len(bodies), len(row.variables))
			}
			for i, raw := range bodies {
				var sent struct {
					Query json.RawMessage `json:"query"`
				}
				if err := json.Unmarshal(raw, &sent); err != nil {
					t.Fatal(err)
				}
				want := `{"query":` + string(sent.Query) + `,"variables":` + row.variables[i] + `}`
				if string(raw) != want {
					t.Errorf("request %d bytes = %s, want %s", i, raw, want)
				}
			}
		})
	}
}

func TestLegacyWindowSettlementDecodedBytes(t *testing.T) {
	t.Parallel()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"check_runs":[],"check_runs_by_app":null,"generation":7,"snapshot":"snapshot","failed":{"count":1,"checks":["build"]},"cancelled":null,"statuses":[],"unknown":true}`), &fields); err != nil {
		t.Fatal(err)
	}
	settlement, err := decodeLegacyWindowSettlement(fields)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(settlement)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"kind":"","repo":"","number":"","sha":"","check_runs":[],"generation":7,"snapshot":"snapshot","failed":{"count":1,"checks":["build"]},"running":{"count":0,"checks":null},"passed":{"count":0,"checks":null},"queued":{"count":0,"checks":null},"cancelled":{"count":0,"checks":null},"skipped":{"count":0,"checks":null},"failing_checks":null}`
	if string(raw) != want {
		t.Errorf("decoded settlement = %s, want %s", raw, want)
	}
	for _, name := range []string{"check_runs", "check_runs_by_app", "generation", "snapshot", "failed", "cancelled", "statuses"} {
		_, err := decodeLegacyWindowSettlement(map[string]json.RawMessage{name: json.RawMessage(`true`)})
		if err == nil || !strings.HasPrefix(err.Error(), "window checks settlement's "+name+": ") {
			t.Errorf("invalid %s error = %v", name, err)
		}
	}
}
