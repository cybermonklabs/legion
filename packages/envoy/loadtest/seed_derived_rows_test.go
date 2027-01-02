package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func derivedRows(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	for table, query := range map[string]string{
		"document_search":    `select to_jsonb(d) from document_search d order by artifact_id`,
		"issue_sessions":     `select to_jsonb(s) from issue_sessions s order by issue_key, session_id`,
		"session_titles":     `select to_jsonb(s) from session_titles s order by session_id`,
		"embeddings":         `select jsonb_build_array(kind, id, project_key) from embeddings order by kind, id`,
		"embedding_queue":    `select jsonb_build_array(kind, id, project_key) from embedding_queue order by kind, id`,
		"graph_nodes":        `select to_jsonb(n) from graph_nodes n order by kind, id`,
		"graph_tuples":       `select to_jsonb(g) - 'seq' from graph_tuples g order by from_kind, from_id, kind, to_kind, to_id`,
		"comments":           `select jsonb_build_array(id, node_kind, node_address) from comments order by id`,
		"comment_watermarks": `select jsonb_build_array(issue_key, artifact_id) from comment_watermarks order by issue_key, artifact_id`,
	} {
		rows, err := database.Pool.Query(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		out[table] = strings.Join(lines, "\n")
	}
	return out
}

// TestTheSeedStepWritesTheRowsThatTheTriggersWrote has one session comment until its first comment is not the one with the
// smallest id, since the ids are random and a step that goes by them would pass by chance.
func TestTheSeedStepWritesTheRowsThatTheTriggersWrote(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 3)
	titled := func(title string) map[string]any {
		return map[string]any{"kind": "session", "id": "ses-older", "origin": map[string]any{"session_title": title}}
	}
	for i, content := range []string{"# Notes\n\nFirst.\n", "# Notes\n\nSecond.\n", "# Notes\n\nThird.\n"} {
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+keys[0]+"/artifacts", "", map[string]any{"name": "notes.md", "content": content, "actor": titled([]string{"One", "Two", "Three"}[i])})
	}
	comment := func(person string, body map[string]any) {
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+keys[1]+"/comments", person, body)
	}
	commenter := map[string]any{"kind": "session", "id": "ses-commenter"}
	var spec string
	if err := database.Pool.QueryRow(t.Context(), `select id from artifacts where issue_key = $1`, keys[1]).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	comment("", map[string]any{"body": "On the issue.", "actor": commenter})
	comment("", map[string]any{"body": "On its words.", "actor": commenter, "anchor": map[string]any{"artifact": spec, "quote": "Text."}})
	for byID := true; byID; {
		comment("", map[string]any{"body": "Once more.", "actor": commenter})
		if err := database.Pool.QueryRow(t.Context(), `select (array_agg(id order by created_at))[1] = (array_agg(id order by id))[1]
			from comments where author->>'id' = 'ses-commenter'`).Scan(&byID); err != nil {
			t.Fatal(err)
		}
	}
	comment("alice", map[string]any{"body": "Of a person."})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"embeddings", "embedding_queue"} {
		exec(`insert into ` + table + ` (kind, id, text_snapshot, content_hash, project_key) select 'issue', key, title, md5(title), project_key from issues on conflict do nothing`)
	}
	source, err := json.Marshal(copySource{Kind: copySourceSeed, SnapshotTime: time.Now().UTC(), SeedManifest: "replay-2026-12-31.json"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`create schema loadtest_restore`)
	exec(`create table loadtest_restore.source (record jsonb not null)`)
	exec(`insert into loadtest_restore.source values ($1)`, string(source))
	triggers := func() string {
		t.Helper()
		var modes string
		if err := database.Pool.QueryRow(t.Context(), `select string_agg(concat_ws(' ', tgrelid::regclass, tgname, tgenabled), e'\n' order by tgrelid::regclass::text, tgname) from pg_trigger where not tgisinternal`).Scan(&modes); err != nil {
			t.Fatal(err)
		}
		return modes
	}
	want, modes := derivedRows(t, database), strings.Split(triggers(), "\n")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
			delete from document_search d using artifacts a where a.id = d.artifact_id and a.issue_key is not null;
			delete from issue_sessions; delete from session_titles;
			delete from graph_tuples where from_kind = 'comment' or from_id = 'ses-commenter';
			delete from graph_nodes where kind = 'comment' or id = 'ses-commenter';
			alter table comments disable trigger comments_watermark; update comments set node_kind = null, node_address = null;
			set constraints all immediate; alter table comments enable always trigger comments_watermark;
			alter table comment_watermarks disable trigger comment_watermarks_guard; delete from comment_watermarks;
			alter table comment_watermarks enable always trigger comment_watermarks_guard;
			alter table comment_list_marks disable trigger comment_list_marks_guard; delete from comment_list_marks;
			alter table comment_list_marks enable always trigger comment_list_marks_guard;
			delete from question_version_revisions; delete from question_owner_revisions;
			update embeddings set project_key = null; update embedding_queue set project_key = null`, pgx.QueryExecModeSimpleProtocol)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for table, rows := range derivedRows(t, database) {
		if rows == want[table] {
			t.Fatalf("the older rows lack nothing of %s before the step, so the test proves nothing of it", table)
		}
	}
	conn, err := pgx.Connect(t.Context(), isolatedTestDatabaseURL(t, t.Context(), database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.PgConn().Exec(t.Context(), seedDerivedRowsSQL).ReadAll(); err != nil {
		t.Fatal(err)
	}
	if got := derivedRows(t, database); !maps.Equal(got, want) {
		for table, rows := range got {
			if rows != want[table] {
				t.Errorf("after the step %s holds\n%s\nwant what the server's triggers wrote:\n%s", table, rows, want[table])
			}
		}
	}
	if changed := slices.DeleteFunc(strings.Split(triggers(), "\n"), func(mode string) bool { return slices.Contains(modes, mode) }); len(changed) != 0 {
		t.Errorf("the step leaves triggers in another mode than it found them: %v", changed)
	}
	for _, partly := range []struct {
		table, rows string
		share       float64
	}{
		{"question_version_revisions", `select v.created_at, exists (select from question_version_revisions r where (r.artifact_id, r.number) = (v.artifact_id, v.number)) as held
			from artifact_versions v where v.markdown is not null`, 0.4446},
		{"comment_list_marks", `select c.created_at, exists (select from comment_list_marks m where m.comment_id = c.id) as held from comments c`, 0.2856},
		{"question_owner_revisions", `select i.created_at, exists (select from question_owner_revisions r where r.issue_key = i.key) as held
			from issues i where exists (select from artifacts a where a.issue_key = i.key)`, 0.2512},
	} {
		var held, whole int
		var newest bool
		if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where held), count(*),
			min(created_at) filter (where held) > max(created_at) filter (where not held) from (`+partly.rows+`) source`).Scan(&held, &whole, &newest); err != nil {
			t.Fatalf("read which rows of %s the step wrote: %v", partly.table, err)
		}
		if share := float64(held) / float64(whole); !newest || share < partly.share || share > partly.share+1/float64(whole) {
			t.Errorf("after the step %d of %d source rows hold their row of %s, the newest ones: %t; want the newest %.2f%%", held, whole, partly.table, newest, 100*partly.share)
		}
	}
	var repaired copySource
	var record []byte
	if err := database.Pool.QueryRow(t.Context(), `select record from loadtest_restore.source`).Scan(&record); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(record, &repaired); err != nil {
		t.Fatal(err)
	}
	asDumped := repaired
	asDumped.SeedName = ""
	for name, src := range map[string]copySource{"replay-2026-12-31+rows1": repaired, "replay-2026-12-31": asDumped} {
		step := t.TempDir()
		raw, err := json.Marshal(copyRecord{Multiple: 1, Source: src})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(step, copyRecordFile), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		facts, err := readStepCopyFacts(step)
		if err != nil {
			t.Fatal(err)
		}
		rep := reportOf(judgeInput{Copy: facts}, reportRun{}, nil)
		if md := renderReportMarkdown(rep); rep.Seed != name || !strings.Contains(md, "\n\nThe copy is of the seed "+name+".\n\n") {
			t.Errorf("a run on the copy names the seed %q in report.json, and REPORT.md starts with %.200q; want %q in both", rep.Seed, md, name)
		}
	}
}
