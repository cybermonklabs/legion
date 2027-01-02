package main

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestNoLoadStartsOnACopyThatLacksMoreDerivedRowsThanProduction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'alice', 'public');
		insert into issues (key, project_key, number, title, created_by, rank) select 'ACME-'||n, 'ACME', n, 'Issue '||n, '{"kind":"person","id":"alice"}', lpad(n::text, 4, '0') from generate_series(1, 4) n;
		insert into events (issue_key, seq, type, actor, payload, notify) select 'ACME-'||n, 900+n, 'issue.updated', '{"kind":"session","id":"ses-one"}', '{}', false from generate_series(1, 4) n`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	dump := time.Date(2026, 12, 31, 8, 54, 11, 0, time.UTC)
	check := func(production map[string]derivedRowCount) error {
		t.Helper()
		return checkDerivedRows(t.Context(), database.Pool, &derivedRowShares{Dump: dump, Tables: production}, io.Discard)
	}
	lacking := func(query string) map[string]derivedRowCount {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `set local session_replication_role = replica; `+query, pgx.QueryExecModeSimpleProtocol)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		counts, err := countDerivedRows(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return counts
	}
	asProduction := lacking(`delete from issue_sessions where issue_key = (select min(issue_key) from issue_sessions)`)
	const table = "issue_sessions"
	if asProduction[table].Lacking == 0 || asProduction[table].percent() >= 100 {
		t.Fatalf("production's part of the test lacks %+v of %s, want some of them and not all", asProduction[table], table)
	}
	if err := check(asProduction); err != nil {
		t.Errorf("a copy that lacks the same share as production is refused: %v", err)
	}
	short := lacking(`delete from issue_sessions`)
	err := check(asProduction)
	if err == nil {
		t.Fatalf("a copy that lacks %+v of %s is taken, where production lacks %+v", short[table], table, asProduction[table])
	}
	for _, want := range []string{table + ": 100.0%", "25.0% in production's data"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if err := check(short); err != nil {
		t.Errorf("a copy that lacks the same larger share as production is refused: %v", err)
	}
	withoutVectors := lacking(`update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, model = 'made-up', embedded_hash = content_hash`)
	if err := check(withoutVectors); err == nil || !strings.Contains(err.Error(), derivedRowsFilledByTheCopy) {
		t.Errorf("a copy without the vectors that it fills itself answers %v, want a refusal that names %s, though production lacks %d of %d", err, derivedRowsFilledByTheCopy, withoutVectors[derivedRowsFilledByTheCopy+"issue"].Lacking, withoutVectors[derivedRowsFilledByTheCopy+"issue"].SourceRows)
	}
	sourceless := maps.Clone(withoutVectors)
	sourceless["priority_members"] = derivedRowCount{SourceRows: 5}
	if _, err := database.Pool.Exec(t.Context(), `insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select project_key, kind, id, id, model, embedding::halfvec(1536) from embeddings`); err != nil {
		t.Fatal(err)
	}
	if err := check(sourceless); err == nil || !strings.Contains(err.Error(), "priority_members: no source row here, and 5 in production's data") {
		t.Errorf("a copy of production's data without one source row of priority_members answers %v, want a refusal that names the table", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `create schema loadtest_restore; create table loadtest_restore.source (record jsonb not null);
		insert into loadtest_restore.source values ('{"kind":"seed"}')`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	if err := checkDerivedRows(t.Context(), database.Pool, &derivedRowShares{Dump: dump, Tables: sourceless}, &said); err != nil || !strings.Contains(said.String(), "no source row of them: priority_members\n") {
		t.Errorf("a seed without one source row of priority_members answers %v and says %q, want no refusal and the table's name", err, said.String())
	}
	const otherDump = "the shares of production are those of its dump of 2026-12-31T08:54:11Z, and this copy's source is the dump of 2027-01-02T08:54:11Z"
	for snapshot, want := range map[string]bool{"2026-12-31T08:54:11Z": false, "2027-01-02T08:54:11Z": true} {
		if _, err := database.Pool.Exec(t.Context(), `update loadtest_restore.source set record = jsonb_build_object('kind', 'dump', 'snapshot_time', $1::text)`, snapshot); err != nil {
			t.Fatal(err)
		}
		said.Reset()
		err := checkDerivedRows(t.Context(), database.Pool, &derivedRowShares{Dump: dump, Tables: sourceless}, &said)
		if err == nil || strings.Contains(err.Error(), otherDump) != want || strings.Contains(said.String(), otherDump) != want {
			t.Errorf("a refused copy of the dump of %s answers %v and says %q; want the other dump named in both: %t", snapshot, err, said.String(), want)
		}
	}
	projectless := lacking(`delete from meaning_vectors where id = (select min(id) from embeddings);
		update embeddings set project_key = null where id = (select min(id) from embeddings)`)
	if got, before := projectless[derivedRowsFilledByTheCopy+"issue"], withoutVectors[derivedRowsFilledByTheCopy+"issue"]; got.Lacking != 0 || got.SourceRows != before.SourceRows-1 {
		t.Errorf("with one vector of no project, which meaning_vectors cannot hold, %d of %d lack their row; want none of %d", got.Lacking, got.SourceRows, before.SourceRows-1)
	}
	var recorded derivedRowShares
	if err := json.Unmarshal(derivedRowsProduction, &recorded); err != nil {
		t.Fatal(err)
	}
	maps.DeleteFunc(short, func(name string, _ derivedRowCount) bool { return strings.HasPrefix(name, derivedRowsFilledByTheCopy) })
	if held, want := slices.Sorted(maps.Keys(short)), slices.Sorted(maps.Keys(recorded.Tables)); !slices.Equal(held, want) {
		t.Errorf("the counts are of %v, and production's file holds %v", held, want)
	}
}
