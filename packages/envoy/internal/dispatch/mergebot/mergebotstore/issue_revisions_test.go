package mergebotstore_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestIssueRevisionsReadsOnlyRequestedIssuesAndTheirHeads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, pool := openStore(t)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 1000 + g, 'step', 'unrelated-' || g, 'state', 'value', 'state', now(), '{}', 0 from generate_series(1, 50000) g`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `with heads as (
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
			select 'Acme/Widgets', g, 'sha-' || g, 'branch-' || g, 'main', 'closed', now() from generate_series(51, 15000) g
			returning repo, number, head_sha
		)
		insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		select repo, number, head_sha, false from heads`)
		return err
	}); err != nil {
		t.Fatalf("seed historical heads and unrelated steps: %v", err)
	}
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`,
		`insert into issues (key, project_key, number, title, rank, created_by)
		select 'ACME-' || g, 'ACME', g, 'Issue ' || g, lpad(g::text, 6, '0'), '{"kind":"system","id":"fixture"}'
		from generate_series(1, 52) g`,
		`insert into events (issue_key, seq, type, actor, payload, notify) values
		('ACME-1', 1, 'issue.updated', '{}', '{}', false), ('ACME-1', 19, 'future.event', '{}', '{}', false),
		('ACME-1', 20, 'comment.created', '{}', '{}', false), ('ACME-1', 21, 'user_preference', '{}', '{}', false)`,
		`insert into design_gate_changes (id, issue) overriding system value values (9, 'ACME-1'), (17, 'ACME-1')`,
		`insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'step', 'step-' || g, 'step', 'everyone', 'active', now(), '{}', 0 from generate_series(1, 50) g`,
		`insert into workflow_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select g, 'step', 'step-' || g, 'part_of', 'issue', 'ACME-' || g, now(), '{}'::jsonb, 0 from generate_series(1, 50) g
		union all select 100 + g, 'step', 'step-' || g, 'pull_request', 'value', 'pr', now(), '{}', 0 from generate_series(1, 50) g`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, checked_at)
		select 'Acme/Widgets', g, 'sha-' || g, 'branch-' || g, 'main', 'open', 'ACME-' || g, now()
		from generate_series(1, 50) g`,
		`insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		select repo, number, head_sha, false from pull_request_heads where state = 'open'`,
		`insert into issue_external_links (issue_key, url, kind) values ('ACME-1', 'https://github.com/acme/widgets/pull/2', 'pull_request')`,
		`analyze issues`, `analyze events`, `analyze workflow_tuples`, `analyze workflow_nodes`,
		`analyze pull_request_heads`, `analyze pull_request_window_facts`, `analyze issue_external_links`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("seed revisions: %v\n%s", err, sql)
		}
	}
	gate := storetest.NewStatementGate()
	var sent pgx.TraceQueryStartData
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		sent = data
		return true
	}, func(context.Context, *pgx.Conn) {})
	s := mergebotstore.New(storetest.Traced(t, pool, gate, map[string]string{"jit": "off"}))
	var keys []string
	for n := 1; n <= 51; n++ {
		keys = append(keys, fmt.Sprintf("ACME-%d", n))
	}
	keys = append(keys, "ACME-9999", "ACME-1")
	got, err := s.IssueRevisions(ctx, "acme/widgets", keys)
	if err != nil {
		t.Fatal(err)
	}
	_, foundMissing := got["ACME-9999"]
	_, foundUnrequested := got["ACME-52"]
	if len(got) != 51 || got["ACME-51"] != "0/0/0//" || foundMissing || foundUnrequested ||
		!strings.HasPrefix(got["ACME-1"], "19/17/101/") || !strings.HasSuffix(got["ACME-1"], "/") || len(got["ACME-1"]) != 43 {
		t.Fatalf("unexpected revision data: %v", got)
	}
	if sent.SQL == "" {
		t.Fatal("the revisions read sent no query to measure")
	}
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (analyze, buffers, timing off, format json) "+sent.SQL, sent.Args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	if len(nodes) == 0 || nodes[0].Rows != 51 {
		t.Fatalf("no executed query plan for the 51 known issues: %s", raw)
	}
	buffers := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
	if buffers <= 0 || buffers > 12000 {
		t.Fatalf("revisions used %.0f shared blocks for 51 issues with 50,000 unrelated workflow tuples and 14,950 unrelated PRs, want 1–12,000", buffers)
	}
	t.Logf("revisions used %.0f shared blocks for 51 issues", buffers)
}
