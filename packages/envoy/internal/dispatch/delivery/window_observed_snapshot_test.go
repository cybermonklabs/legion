package delivery

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type eligibilityAuditStore struct {
	windowStore
	legacy []string
}

func (s *eligibilityAuditStore) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := s.windowStore.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return eligibilityAuditTx{Tx: tx, queries: &s.legacy}, nil
}

type eligibilityAuditTx struct {
	pgx.Tx
	queries *[]string
}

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

	// Inspect the real rollback tables through the same transaction wrapper.
	audit := &eligibilityAuditStore{windowStore: r.pool}
	tx, err := audit.BeginTx(ctx, windowSnapshotTx)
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

	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, audit, repo, r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	graphql, rest := strings.Join(queries, "\n"), strings.Join(urls, "\n")
	mu.Unlock()
	if !strings.Contains(graphql, "reviewDecision") || !strings.Contains(graphql, "statusCheckRollup") ||
		!strings.Contains(rest, "/rules/branches/main") {
		t.Fatal("the probe did not observe GitHub's rules, review and check reads")
	}
	t.Run("no_review_records", func(t *testing.T) {
		if slices.Contains(audit.legacy, "pull_request_reviews") || slices.Contains(audit.legacy, "approval_check_name") ||
			strings.Contains(graphql, "latestOpinionatedReviews") || strings.Contains(graphql, "approvalCheck:") {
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
	if got := mergewindow.GitHubAdmission(p, s.BaseSHA, mergewindow.AdmissionProducer{}); !got.Ready {
		t.Fatalf("the observed approval did not pass without local votes: %+v", got)
	}
}
