package main

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMendTimes(t *testing.T) {
	statements, err := os.ReadFile("replica-issue-hashes.sql")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, n := range []int{1000, 4000, 12000} {
		database := storetest.Open(t)
		called := database.Pool.Config().ConnConfig.Copy()
		called.RuntimeParams["options"] = "-c statement_timeout=0 -c lock_timeout=10s"
		conn, err := pgx.ConnectConfig(ctx, called)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		for _, sql := range []string{
			`set session_replication_role = replica`,
			`drop index if exists embeddings_cosine, embeddings_cosine_issue, embeddings_cosine_ask_part, embeddings_cosine_message_block, embeddings_cosine_document_block`,
			`insert into projects (key, name, default_assignee, visibility, next_number) select 'VEC', 'V', 'a@example.invalid', 'public', $1::integer + 1`,
			`insert into issues (key, project_key, number, title, created_by, rank)
				select 'VEC-' || i, 'VEC', i, 'Follow VEC-' || i, '{"kind":"user","id":"a@example.invalid"}', lpad(i::text, 8, '0') from generate_series(1, 3 * $1::integer) i`,
			`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select key, 'VEC', 'spec', 'spec.md', 'doc', true, created_by from issues where $1::integer > 0`,
			`insert into artifact_versions (artifact_id, number, markdown)
				select a.id, 1, 'See ' || a.issue_key || '. ' || (select string_agg(md5(x || a.issue_key), ' ') from generate_series(1, 240) x) from artifacts a where $1::integer > 0`,
			`with v as materialized (select array_agg(random() - 0.5)::vector as v from generate_series(1, 1536))
				insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
				select 'issue', i.key, 'VEC', issue_embedding_text(s.title, issue_embedding_spec(s.key)), h.hash, h.hash, 'm', v.v, now()
				from issues i join issues s on s.number = (i.number - 1) % $1::integer + 1 cross join v
				cross join lateral (select encode(sha256(convert_to(issue_embedding_text(s.title, issue_embedding_spec(s.key)), 'UTF8')), 'hex') as hash) h`,
			`create schema loadtest_copy`,
			`create table loadtest_copy.issue_map as select 'VEC-' || i as old_key, r, 'VEC-' || i + r * $1::integer as new_key from generate_series(1, $1::integer) i, generate_series(1, 2) r`,
			`alter table loadtest_copy.issue_map add primary key (old_key, r)`,
			`create table public.loadtest_copy_progress (copy_id text, step text, table_name text, replica integer, record jsonb)`,
			`insert into public.loadtest_copy_progress values ('c', 'census', '', 0, '{"multiple": 3}')`,
			`set session_replication_role = origin`,
			`select count(search_coverage_issue_refresh(key)) from issues where $1::integer > 0`,
			`analyze issues, artifacts, artifact_versions, embeddings, search_coverage_issues`,
		} {
			args := []any{n}
			if !contains(sql, "$1") {
				args = nil
			}
			if _, err := conn.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		filled := time.Since(began)
		var matched int
		if err := conn.QueryRow(ctx, `select count(*) from search_coverage_issues where matched`).Scan(&matched); err != nil {
			t.Fatal(err)
		}
		for run := 1; run <= 2; run++ {
			began = time.Now()
			results, err := conn.PgConn().Exec(ctx, string(statements)).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(began)
			var mended string
			for _, r := range results {
				for _, row := range r.Rows {
					mended = string(row[0])
				}
			}
			var after int
			if err := conn.QueryRow(ctx, `select count(*) from search_coverage_issues where matched`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			t.Errorf("TIMES issues %d, replicas %d, run %d: mended %s in %s, %.3f ms a replica; coverage matched %d, then %d (filled in %s)",
				n, 2*n, run, mended, took.Round(time.Millisecond), float64(took.Microseconds())/1000/float64(2*n), matched, after, filled.Round(time.Second))
		}
		_ = conn.Close(ctx)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
