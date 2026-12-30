package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheCopySettlesWhatTheServersPassesWouldWrite copies at multiple 3 a source with a retired
// document, replaced issue versions that the keyword pass narrowed, and Legion facts of another
// build. Then it takes from the copy the display trees and the version counts, has the server's own
// passes write them again, and compares: they are the same rows, byte for byte. The keyword pass
// finds nothing to narrow, a narrowed row reads back as its whole vector, no retired document is
// owed again, and the cursors and the facts' build are the copy's.
func TestTheCopySettlesWhatTheServersPassesWouldWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	writeSmallCopySource(t, database, "SET", 2)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	text := func(query string, args ...any) string {
		t.Helper()
		var out *string
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&out); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		if out == nil {
			return ""
		}
		return *out
	}
	handler, stop := newStoppableCopyTestServer(t, database)
	t.Cleanup(stop)
	for _, title := range []string{"A second title for SET-2", "A third title"} {
		copyTestSend(t, handler, "PATCH", "/api/v1/issues/SET-1", `{"title":"`+title+`"}`)
	}
	stopBeforePlanting(t, ctx, database, stop)
	exec(`insert into comments (issue_key, author, body) values ('SET-1', '{"kind":"user","id":"alice"}', 'It waits for **SET-2**, see dispatch://SET-2.')`)
	exec(`insert into artifact_versions (artifact_id, number, markdown, summary, authors)
		select a.id, v.number + g, '# Part ' || g || e'\n\nIt waits for SET-2.', '', v.authors
		from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1, generate_series(1, 3) g where a.issue_key = 'SET-2' and a.is_primary`)
	exec(`insert into artifact_retirements (artifact_id, versions_through) select id, 4 from artifacts where issue_key = 'SET-2' and is_primary`)
	exec(`insert into issue_facts (project_key, issue_key, written_build) select project_key, key, repeat('a', 40) from issues`)
	exec(`insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build) values ('SET', now() - interval '1 day', 2, repeat('a', 40))`)
	exec(`insert into issue_facts_cursor (name, position) values ('events', 1), ('legion_observations', 0)`)
	if err := runCopyKeywordFill(t, ctx, database); err != nil {
		t.Fatalf("the source's keyword fill: %v", err)
	}
	if swept, err := textversions.SweepToEnd(ctx, database); err != nil {
		t.Fatalf("the source's keyword narrowing: %+v, %v", swept, err)
	}
	marked := text(`select count(*)::text from search_text_versions_spec where spec_vector = 'version'`)
	if marked == "0" {
		t.Fatal("the source holds no narrowed keyword row, so the test reads nothing")
	}

	const server = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "settle", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), ServerCommit: server,
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	const trees = `select string_agg(concat_ws(' ', encode(sum, 'hex'), mode, version, encode(tree, 'hex')), e'\n' order by sum, mode, version) from text_trees`
	wrote := text(trees)
	exec(`truncate text_trees`)
	exec(`delete from text_tree_rebuild`)
	if err := runCopyDisplayTreeFill(t, ctx, database); err != nil {
		t.Fatalf("the server's display tree fill: %v", err)
	}
	if filled := text(trees); wrote == "" || wrote != filled {
		t.Errorf("the copy's display trees are\n%s\nthe server's fill writes\n%s", wrote, filled)
	}

	const counts = `select string_agg(artifact_id || ' ' || version_count, e'\n' order by artifact_id) from artifact_version_counts`
	wrote = text(counts)
	exec(`truncate artifact_version_counts`)
	if _, err := store.FillVersionCounts(ctx, database.Pool); err != nil {
		t.Fatalf("the server's version count fill: %v", err)
	}
	if filled := text(counts); wrote == "" || wrote != filled {
		t.Errorf("the copy's version counts are\n%s\nthe server's fill writes\n%s", wrote, filled)
	}

	if got, want := text(`select count(*) filter (where spec_vector = 'version')::text || ' of ' || count(distinct id) from search_text_versions_spec`), text(`select ($1::integer * 3)::text || ' of ' || 3`, marked); got != want {
		t.Errorf("the copy marks %s narrowed keyword rows, want %s", got, want)
	}
	if swept, err := textversions.SweepToEnd(ctx, database); err != nil || swept.Narrowed != 0 || swept.Changed != 0 {
		t.Errorf("the keyword narrowing of the copy: %+v, %v, want none narrowed and none changed", swept, err)
	}
	if differ := text(`select string_agg(v.id || ' ' || v.event_seq, ', ') from search_text_versions v
		join search_text_versions_spec m on m.id = v.id and m.event_seq = v.event_seq and m.spec_vector = 'version'
		join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
		where ` + store.TextVersionPartsOf("v.search", "av.search").Whole() + ` <> issue_search_vector(v.id, v.body, av.markdown) or v.search = issue_search_vector(v.id, v.body, av.markdown)`); differ != "" {
		t.Errorf("the narrowed keyword rows %s do not read back as their whole vector, or are not narrowed", differ)
	}

	if got := text(`select count(*) || ' retired, ' || count(*) filter (where ` + refs.RetiredOwedAgain + `) || ' owed again' from artifact_retirements r`); got != "3 retired, 0 owed again" {
		t.Errorf("the copy holds %s, want 3 retired, 0 owed again", got)
	}
	if got := text(`select string_agg(distinct written_build, ',') || ' ' || (select string_agg(distinct computed_build, ',') from issue_facts_computed) from issue_facts`); got != server+" "+server {
		t.Errorf("the builds of the copy's Legion facts are %s, want %s", got, server)
	}
	if got := text(`select (position = (select max(id) from events))::text from issue_facts_cursor where name = 'events'`); got != "true" {
		t.Errorf("the Legion facts cursor stands at the copy's newest event: %s, want true", got)
	}
}
