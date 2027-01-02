//go:build testhooks

package delivery

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type eligibilityAuditStore struct {
	store.Snapshots
	legacy []string
}

func (s *eligibilityAuditStore) Snapshot(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.Snapshots.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return eligibilityAuditTx{Tx: tx, queries: &s.legacy}, nil
}

type eligibilityAuditTx struct {
	pgx.Tx
	queries *[]string
}

func (tx eligibilityAuditTx) Unwrapped() pgx.Tx { return tx.Tx }

func (tx eligibilityAuditTx) audit(sql string) {
	for _, legacy := range []string{"pull_request_reviews", "approval_check_name", "merge_window_code_owners", "pull_request_window_files"} {
		if strings.Contains(sql, legacy) {
			*tx.queries = append(*tx.queries, legacy)
		}
	}
}

func (tx eligibilityAuditTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.audit(sql)
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx eligibilityAuditTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.audit(sql)
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestObservedWindowSnapshotSkipsLegacyEligibilityReads(t *testing.T) {
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"type": "pull_request", "parameters": map[string]any{
				"required_approving_review_count": 1, "require_code_owner_review": true,
			},
		}})
	})
	var mu sync.Mutex
	var queries, urls []string
	fake.readinessQueryTime = func(_ string, query string) {
		mu.Lock()
		defer mu.Unlock()
		queries = append(queries, query)
	}
	fake.recordRequest = func(req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		urls = append(urls, req.URL.Path)
	}
	primeReadiness(t, r)

	audit := &eligibilityAuditStore{Snapshots: r.pool}
	tx, err := audit.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`select count(*) from pull_request_reviews where repo=$1`,
		`select count(approval_check_name) from pull_request_window_facts where repo=$1`,
		`select count(*) from merge_window_code_owners where repo=$1`,
		`select count(*) from pull_request_window_files where repo=$1`,
	} {
		var rows int
		if err := tx.QueryRow(ctx, query, repo).Scan(&rows); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"pull_request_reviews", "approval_check_name", "merge_window_code_owners", "pull_request_window_files"} {
		if !slices.Contains(audit.legacy, legacy) {
			t.Fatalf("legacy control did not detect %s: %v", legacy, audit.legacy)
		}
	}
	audit.legacy = nil

	now := r.clock.Now()
	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, audit, repo, now)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	graphql, rest := strings.Join(queries, "\n"), strings.Join(urls, "\n")
	mu.Unlock()
	if !strings.Contains(graphql, "reviewDecision") || !strings.Contains(graphql, "potentialMergeCommit") ||
		!strings.Contains(rest, "/rules/branches/main") {
		t.Fatal("the probe did not observe GitHub's rules, review and conflict reads")
	}
	if strings.Contains(graphql, "statusCheckRollup") || strings.Contains(rest, "/check-runs") {
		t.Fatalf("admission asked GitHub for checks: GraphQL=%s REST=%s", graphql, rest)
	}
	t.Run("no_review_records", func(t *testing.T) {
		if slices.Contains(audit.legacy, "pull_request_reviews") || slices.Contains(audit.legacy, "approval_check_name") ||
			strings.Contains(graphql, "approvalCheck:") {
			t.Fatalf("admission read legacy approval evidence: SQL=%v GraphQL=%s", audit.legacy, graphql)
		}
	})
	t.Run("no_owner_lookup", func(t *testing.T) {
		if slices.Contains(audit.legacy, "merge_window_code_owners") || slices.Contains(audit.legacy, "pull_request_window_files") ||
			strings.Contains(graphql, "root:object(") || strings.Contains(rest, "/files") || strings.Contains(rest, "CODEOWNERS") {
			t.Fatalf("admission looked up code owners: SQL=%v REST=%s GraphQL=%s", audit.legacy, rest, graphql)
		}
	})
	t.Run("no_team_lookup", func(t *testing.T) {
		if strings.Contains(rest, "/teams") || strings.Contains(graphql, "team(") || strings.Contains(graphql, "teams(") {
			t.Fatalf("admission looked up GitHub teams: REST=%s GraphQL=%s", rest, graphql)
		}
	})
	if len(s.PullRequests) != 1 || s.GitHubReadinessCompleteAt == nil || s.Unread != "" {
		t.Fatalf("did not read complete readiness coverage for #7: %+v", s)
	}
	p := s.PullRequests[0]
	if p.Number != 7 || p.Head != "head-7" || s.BaseSHA != "base" {
		t.Fatalf("observed the wrong pull request or base: %+v, base=%q", p, s.BaseSHA)
	}
	if got := mergewindow.GitHubAdmission(p, s.BaseSHA, mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission); !got.Ready {
		t.Fatalf("the observed approval did not pass without local votes: %+v", got)
	}
	t.Run("retained_rows_do_not_change_snapshot", func(t *testing.T) {
		result, err := r.pool.Exec(ctx, `
			update pull_request_window_facts
			set conflicting_head = head_sha, conflicting_base_ref = 'main',
				approval_check_head = 'old-head', approval_check_name = 'dispatch-approval',
				approval_check_run_id = 41, approval_check_app_id = 7,
				approval_check_conclusion = 'success', approval_check_completed_at = $2
			where repo = $1 and number = 7 and head_sha = 'head-7'`, repo, now)
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("plant retained conflict and approval check: %v, %v", result, err)
		}
		if _, err := r.pool.Exec(ctx, `
			insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
			values ($1, 7, 'alice', 1, 'APPROVED', 'old-head', $2, true),
			       ($1, 7, 'bob', 2, 'CHANGES_REQUESTED', 'head-7', $2, true)`, repo, now); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `
			insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
			values ($1, 'base', '.github/CODEOWNERS', '', 'unread', $2)`, repo, now); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `
			insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
			values ($1, 7, 'head-7', 'main', '{docs/x.md}', '', $2)`, repo, now); err != nil {
			t.Fatal(err)
		}
		if got := windowConflictRecord(t, ctx, r.pool, repo, 7); got != mergewindow.MergeableConflicting {
			t.Fatalf("rollback conflict record of #7 = %q, want CONFLICTING", got)
		}
		after, err := NewAttributor().LoadEveryWindowSnapshot(ctx, audit, repo, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(after.PullRequests) != 1 || !reflect.DeepEqual(p, after.PullRequests[0]) {
			t.Fatalf("rollback rows changed the pull request sent to the evaluator: before %+v, after %+v", p, after.PullRequests)
		}
		if got := mergewindow.GitHubAdmission(after.PullRequests[0], after.BaseSHA, mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission); !got.Ready || !got.Since.IsZero() {
			t.Fatalf("rollback rows changed readiness or supplied an approval time: %+v", got)
		}
	})
}
