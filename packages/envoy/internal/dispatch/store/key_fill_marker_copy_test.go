package store

import (
	"fmt"
	"testing"
)

func openMarkerCopyStore(t *testing.T, each bool) (*Store, RowSecurityList) {
	t.Helper()
	database := openTestStore(t)
	classes := RowSecurityList{
		"marker_copy_home":   {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		"marker_copy_source": {Class: RowSecurityOwned, Reader: true, KeyOrder: []string{"id"}, LockOrder: 200},
		"marker_copy_rows": {Class: RowSecurityLink, EachTarget: each, Reader: true, EveryProjectWhen: "t.every_project", KeyOrder: []string{"id"}, LockOrder: 300,
			Parents: from{rowOf("marker_copy_home", "p.id = t.home_id")},
			Targets: copiedRowsOf(from{rowOf("marker_copy_source", "p.id = t.source_id"), rowOf("marker_copy_source", "p.id = t.owner_id")})},
		"marker_copy_below": {Class: RowSecurityLink, EachTarget: each, Reader: true, KeyOrder: []string{"id"}, LockOrder: 400,
			Parents: from{rowOf("marker_copy_home", "p.id = t.home_id")},
			Targets: from{secondProjectOf(rowOf("marker_copy_rows", "p.id = t.source_id"))}},
	}
	changeRow(t, database, `create table marker_copy_home(id int primary key, project_key text);
		create table marker_copy_source(id int primary key, project_key text, owner text, parties text[], reader_person text);
		create table marker_copy_rows(id int primary key, home_id int, source_id int, owner_id int, every_project bool, project_key text);
		create table marker_copy_below(id int primary key, home_id int, source_id int, project_key text);
		insert into marker_copy_home values(1, 'HOME');
		insert into marker_copy_source(id) values(1), (2)`)
	statements, err := rowSecuritySQL(classes, []string{"marker_copy_home", "marker_copy_source", "marker_copy_rows", "marker_copy_below"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"marker_copy_home", "marker_copy_source", "marker_copy_rows", "marker_copy_below"} {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	changeRow(t, database, `insert into marker_copy_rows(id, home_id, source_id, owner_id, every_project,
		copied_project_keys, copied_owner_required, copied_parties, copied_reader_people)
		values(1, 1, 1, 2, true, '{HISTORY}', true, '{person:carol,person:dave}', '{carol}');
		insert into marker_copy_below(id, home_id, source_id) values(1, 1, 1)`)
	return database, classes
}

func markerCopyPass(t *testing.T, database *Store, statement string) int64 {
	t.Helper()
	var changed int64
	if err := database.Pool.QueryRow(t.Context(), statement, "(0,0)", "(4294967295,0)").Scan(&changed); err != nil {
		t.Fatal(err)
	}
	return changed
}

func TestAKeyFillRecapturesAPendingCopyBesideTheEveryProjectKey(t *testing.T) {
	t.Parallel()
	for _, each := range []bool{true, false} {
		for _, conflictingReader := range []bool{false, true} {
			t.Run(fmt.Sprintf("list=%t/conflicting-reader=%t", each, conflictingReader), func(t *testing.T) {
				database, classes := openMarkerCopyStore(t, each)
				statement, err := classes.fillStatement("marker_copy_rows")
				if err != nil {
					t.Fatal(err)
				}
				if changed := markerCopyPass(t, database, statement); changed != 0 {
					t.Fatalf("a marker row with the same still-pending source was rewritten %d times, want zero", changed)
				}
				reader := "carol"
				if conflictingReader {
					reader = "dave"
				}
				changeRow(t, database, `alter table marker_copy_source disable trigger user;
					update marker_copy_source set project_key = 'LATER' where id = 1`)
				changeRow(t, database, `update marker_copy_source set owner = 'person:carol', parties = '{person:carol}', reader_person = $1 where id = 2`, reader)
				if changed := markerCopyPass(t, database, statement); changed != 1 {
					t.Errorf("the first pass recaptured %d rows, want one", changed)
				}
				if changed := markerCopyPass(t, database, statement); changed != 0 {
					t.Fatalf("the second pass found %d stale rows, want none, or the fill never ends", changed)
				}
				want := `{"copied_project_keys":["HISTORY","LATER"],"copied_owner_required":true,"copied_parties":["person:carol"],"copied_reader_people":["carol"],"target_owner_required":true,"target_parties":["person:carol"],"reader_person":"carol"}`
				if conflictingReader {
					want = `{"copied_project_keys":["HISTORY","LATER"],"copied_owner_required":true,"copied_parties":[],"copied_reader_people":["carol","dave"],"target_owner_required":true,"target_parties":[],"reader_person":""}`
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from marker_copy_rows t`), want)
				for _, table := range []string{"marker_copy_rows", "marker_copy_below"} {
					if each {
						requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+table+` t`), `{"project_key":"HOME","target_project_keys":["*","HISTORY","LATER"]}`)
					} else {
						requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+table+` t`), `{"project_key":"HOME","target_project_key":"*"}`)
					}
				}
				keyRows(t, database, classes, "marker_copy_rows")
				if record := readKeyFill(t, database, "marker_copy_rows"); !record.done || record.filled != 0 {
					t.Errorf("the completed copy fill reads %+v, want no stale row", record)
				}
				changeRow(t, database, `update marker_copy_source set project_key='NEWER' where id=1`)
				if changed := markerCopyPass(t, database, statement); changed != 0 {
					t.Errorf("a captured marker row copied a later source change (%d rewrites), want its historical snapshot", changed)
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from marker_copy_rows t`), want)
			})
		}
	}
}

func TestAMarkerCopyFillKeepsItsBlockBoundary(t *testing.T) {
	t.Parallel()
	database, classes := openMarkerCopyStore(t, false)
	changeRow(t, database, `alter table marker_copy_source disable trigger user;
		update marker_copy_source set project_key='LATER' where id in (1,2)`)
	statement, err := classes.fillStatement("marker_copy_rows")
	if err != nil {
		t.Fatal(err)
	}
	var changed int64
	if err := database.Pool.QueryRow(t.Context(), statement, "(4294967294,0)", "(4294967295,0)").Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("a block beyond the row changed %d rows (%v), want zero", changed, err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from marker_copy_rows t`), `{"copied_project_keys":["HISTORY",null]}`)
}

func TestAKeyFillDoesNotRewriteADisconnectedTableForAnotherTablesMarker(t *testing.T) {
	t.Parallel()
	classes := RowSecurityList{
		"fill_marker_source": {Class: RowSecurityLink, EachTarget: true},
		"fill_disconnected":  {Class: RowSecurityLink, EachTarget: true},
	}
	before, err := classes.fillStatement("fill_disconnected")
	if err != nil {
		t.Fatal(err)
	}
	table := classes["fill_marker_source"]
	table.EveryProjectWhen = "t.every_project"
	classes["fill_marker_source"] = table
	after, err := classes.fillStatement("fill_disconnected")
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Error("the disconnected fill query changed when another table acquired an every-project condition")
	}
}
