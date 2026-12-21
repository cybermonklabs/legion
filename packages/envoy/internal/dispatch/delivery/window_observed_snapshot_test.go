package delivery

import (
	"context"
	"net/http"
	"slices"
	"strings"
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
	fake.readinessQueryTime = func(_ string, query string) {
		if strings.Contains(query, "latestOpinionatedReviews") || strings.Contains(query, "approvalCheck:") {
			t.Errorf("the observed route requested legacy approval evidence: %s", query)
		}
	}
	primeReadiness(t, r)

	// Validate the audit against the real legacy reader, not a synthetic SQL string.
	audit := &eligibilityAuditStore{windowStore: r.pool}
	tx, err := audit.BeginTx(ctx, windowSnapshotTx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWindow(ctx, tx, repo); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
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
	if len(audit.legacy) != 0 {
		t.Fatalf("admission loaded legacy eligibility facts: %v", audit.legacy)
	}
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
