package mergebotstore_test

import (
	"context"
	"fmt"
	"slices"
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
		_, err := tx.Exec(ctx, `with heads as (
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
			select 'Acme/Widgets', g, 'sha-' || g, 'branch-' || g, 'main', 'closed', now() from generate_series(51, 15000) g
			returning repo, number, head_sha
		)
		insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		select repo, number, head_sha, false from heads;
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		select 'Acme/Widgets', g, 'sha-' || g, 'branch-' || g, 'main', 'open', now() from generate_series(15001, 19000) g`)
		return err
	}); err != nil {
		t.Fatalf("seed unrelated heads: %v", err)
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
		union all select 100 + g, 'step', 'step-' || g, 'pull_request', 'value', 'pr', now(), '{}', 0 from generate_series(1, 50) g
		union all select 1000 + g, 'step', 'unrelated-' || g, 'state', 'value', 'state', now(), '{}', 0 from generate_series(1, 50000) g`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, checked_at)
		select 'Acme/Widgets', g, 'sha-' || g, 'branch-' || g, 'main', 'open', 'ACME-' || g, now()
		from generate_series(1, 50) g`,
		`insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		select repo, number, head_sha, false from pull_request_heads where state = 'open' and issue_key is not null`,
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
	if err := pool.QueryRow(ctx, "explain (analyze, buffers, timing off, verbose, format json) "+sent.SQL, sent.Args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	if len(nodes) == 0 || nodes[0].Rows != 51 {
		t.Fatalf("no executed query plan for the 51 known issues: %s", raw)
	}
	buffers := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
	if buffers <= 0 || buffers > 12000 {
		t.Fatalf("revisions used %.0f shared blocks for 51 issues with 50,000 unrelated workflow tuples, 14,950 closed PRs and 4,000 unrelated open PRs, want 1–12,000", buffers)
	}
	t.Logf("revisions used %.0f shared blocks for 51 issues", buffers)
	var indexedHeads bool
	for _, node := range nodes {
		if node.Loops > 1 && (node.FunctionName == "merge_bot_claimed_heads" ||
			node.Relation == "pull_request_heads" && node.Subplan != "") {
			t.Fatalf("revision placement read heads inside a repeated per-issue subplan (%.0f loops, %s):\n%s", node.Loops, node, raw)
		}
		if node.Loops > 0 && node.Relation == "pull_request_heads" {
			condition := node.IndexCond + node.RecheckCond
			indexedHeads = indexedHeads || strings.Contains(condition, "issue_key") || strings.Contains(condition, "number")
		}
	}
	if !indexedHeads {
		t.Fatalf("revision placement used no executed head index lookup by issue key or pull request number:\n%s", raw)
	}
}

func TestIssueRevisionsPlacementMatchesTheGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, pool := openStore(t)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			set local session_replication_role = replica;
			insert into projects (key, name, default_assignee, default_repo, gated_steps)
			values ('ACME', 'Acme', 'alice', 'acme/widgets', array['spec']);
			insert into issues (key, project_key, number, title, rank, created_by, repo)
			select 'ACME-' || n, 'ACME', n, 'Issue ' || n, lpad(n::text, 6, '0'), '{"kind":"system","id":"fixture"}',
				case when n = 4 then 'other/widgets' end
			from generate_series(1, 6) n;
			insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, url, checked_at, event_at)
			select repo, n, case when n in (2, 10) then 'shared-sha' else 'sha-' || n end, 'branch-' || n,
				case when n = 20 then 'closed' else 'open' end, issue,
				'https://github.com/' || repo || '/pull/' || n || case when n = 28 then '?x=1' else '' end,
				case when n not in (14, 26) then now() end, case when n <> 24 then now() end
			from (values
				('Acme/Widgets', 2, 'ACME-1'), ('Acme/Widgets', 4, 'ACME-1'), ('Acme/Widgets', 6, 'ACME-1'),
				('Acme/Widgets', 8, 'ACME-1'), ('Acme/Widgets', 10, 'ACME-1'), ('Acme/Widgets', 12, 'ACME-1'),
				('Acme/Widgets', 14, 'ACME-1'), ('Acme/Widgets', 16, 'ACME-1'), ('Acme/Widgets', 18, 'ACME-1'),
				('Acme/Widgets', 20, 'ACME-1'), ('Acme/Widgets', 22, 'ACME-6'), ('Acme/Widgets', 24, null),
				('Acme/Widgets', 26, 'ACME-1'), ('Acme/Widgets', 28, null), ('Acme/Widgets', 30, 'ACME-1'),
				('Acme/Widgets', 32, 'ACME-1'), ('Other/Widgets', 36, 'ACME-1')
			) as head(repo, n, issue) order by n desc;
			insert into issue_external_links (issue_key, url, kind) values
				('ACME-1', 'https://github.com/acme/widgets/pull/2', 'pull_request'),
				('ACME-3', 'https://github.com/ACME/widgets/pull/2', 'pull_request'),
				('ACME-2', 'https://github.com/acme/widgets/pull/12', 'pull_request'),
				('ACME-5', 'https://github.com/acme/widgets/pull/20', 'pull_request'),
				('ACME-3', 'https://github.com/acme/widgets/pull/28?x=1', 'pull_request'),
				('ACME-3', 'https://github.com/acme/widgets/pull/2147483648', 'pull_request'),
				('ACME-1', 'https://github.com/acme/widgets/pull/30', 'pull_request');
			insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
			select h.repo, h.number, case when h.number = 8 then 'former-sha' else h.head_sha end,
				case when h.number = 10 then h.event_at - interval '1 second' else h.event_at end, issue, in_repo
			from pull_request_heads h join (values
				(2, 'ACME-2', true), (4, 'ACME-2', true), (6, '', true), (8, 'ACME-2', true), (10, 'ACME-2', true),
				(12, '', false), (14, '', false), (16, 'ACME-1', true), (18, 'ACME-4', true), (24, 'ACME-2', true),
				(26, 'ACME-2', true)
			) as claim(number, issue, in_repo) using (number);
			insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/widgets', 4, nextval('pull_request_link_read_generations'), now());
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('Acme/Widgets', 'main', 'base', '{}', now()), ('acme/widgets', 'main', 'base', '{}', now());
			insert into pull_request_window_facts (repo, number, head_sha, cross_repository) values
				('Acme/Widgets', 12, 'sha-12', false), ('Acme/Widgets', 14, 'sha-14', false),
				('Acme/Widgets', 16, 'sha-16', true), ('Acme/Widgets', 30, 'sha-30', true),
				('acme/widgets', 30, 'sha-30', false), ('acme/widgets', 32, 'sha-32', true)`)
		return err
	}); err != nil {
		t.Fatalf("seed mixed placement: %v", err)
	}

	const repo = "acme/widgets"
	keys := []string{"ACME-5", "ACME-3", "ACME-2", "ACME-1", "ACME-4", "ACME-1", "ACME-9999"}
	wantNumbers := map[string][]int32{
		"ACME-1": {2, 4, 8, 10, 16, 26, 30},
		"ACME-2": {4, 8, 10, 12, 24, 26},
		"ACME-3": nil,
		"ACME-4": nil,
		"ACME-5": nil,
	}
	got, err := s.IssueRevisions(ctx, repo, keys)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `
		select i.key, '0/0/0/' || coalesce(md5(string_agg(
			format('%s %s %s %s %L %s', h.number, h.head_sha, h.head_ref, h.in_repo, h.issue_key, h.unread),
			';' order by h.number) filter (where h.number is not null)), '') || '/spec',
			coalesce(array_agg(h.number order by h.number) filter (where h.number is not null), '{}')
		from issues i left join lateral merge_bot_claimed_heads($1, i.key, array(
			select b.number from pull_request_heads b where lower(b.repo) = lower($1) and b.issue_key = i.key and b.state = 'open'
		), 0) h on true
		where i.key = any($2::text[])
		group by i.key`, repo, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var compared int
	for rows.Next() {
		var key, want string
		var numbers []int32
		if err := rows.Scan(&key, &want, &numbers); err != nil {
			t.Fatal(err)
		}
		if expected, ok := wantNumbers[key]; !ok || !slices.Equal(numbers, expected) {
			t.Fatalf("gate fixture placed pull requests %v for %s, want %v", numbers, key, expected)
		}
		if got[key] != want {
			t.Errorf("%s revision = %q, want %q from the gate for pull requests %v", key, got[key], want, numbers)
		}
		compared++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if compared != len(wantNumbers) || len(got) != len(wantNumbers) {
		t.Fatalf("compared %d gate revisions and got %v, want exactly the %d requested issues that exist", compared, got, len(wantNumbers))
	}
}
