package main

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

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
	check := func(production map[string]derivedRowCount) error {
		t.Helper()
		return checkDerivedRows(t.Context(), database.Pool, production, io.Discard)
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
	withoutVectors := lacking(`insert into embeddings (kind, id, text_snapshot, content_hash, project_key, embedding, model)
		select 'issue', key, title, md5(title), project_key, array_fill(0.5::real, array[1536])::vector, 'made-up' from issues`)
	if err := check(withoutVectors); err == nil || !strings.Contains(err.Error(), derivedRowsFilledByTheCopy) {
		t.Errorf("a copy without the vectors that it fills itself answers %v, want a refusal that names %s, though production lacks %d of %d", err, derivedRowsFilledByTheCopy, withoutVectors[derivedRowsFilledByTheCopy].Lacking, withoutVectors[derivedRowsFilledByTheCopy].SourceRows)
	}
	var recorded map[string]derivedRowCount
	if err := json.Unmarshal(derivedRowsProduction, &recorded); err != nil {
		t.Fatal(err)
	}
	if held, want := slices.Sorted(maps.Keys(short)), slices.Sorted(maps.Keys(recorded)); !slices.Equal(held, want) {
		t.Errorf("the counts are of %v, and production's file holds %v", held, want)
	}
}
