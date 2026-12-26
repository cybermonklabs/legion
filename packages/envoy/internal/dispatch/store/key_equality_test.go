package store

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestKeyEqualityCountsEachCorruptionAndKeepsMissingParents(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	_, err := database.Pool.Exec(ctx, `
		create table public.equality_parent (id integer primary key, project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean default false, target_parties text[] default '{}');
		create table public.equality_child (id integer primary key, parent_id integer, project_key text, owner text, parties text[], target_project_keys text[], writer_decides boolean, writer_project text, writer_project_known boolean default true, recipient_project text, target_owner_required boolean default false, target_parties text[] default '{}');
		insert into public.equality_parent (id, project_key, owner, parties, target_project_keys) values (1, 'A', null, null, '{B,C}'), (2, null, 'person:owner', '{owner}', '{}');
		insert into public.equality_child (id, parent_id, project_key, owner, parties, target_project_keys, writer_decides, writer_project) values
			(1, 1, 'A', null, null, '{B,C}', false, null),
			(2, 1, 'WRONG', null, null, '{B,C}', false, null),
			(3, 2, null, 'person:other', '{owner}', '{}', false, null),
			(4, 1, 'A', null, null, '{C,B}', false, null),
			(5, 999, 'A', null, null, '{}', false, null),
			(6, 1, 'B', null, null, '{}', true, 'A'),
			(7, 1, null, 'person:owner', '{owner}', '{}', true, null),
			(8, 1, 'A', null, null, '{}', true, null),
			(9, 1, 'A', null, null, '{}', true, 'A'),
			(10, 1, 'A', null, null, '{}', true, 'B');
		update public.equality_child set recipient_project = 'B' where id in (6, 8);
		update public.equality_child set recipient_project = 'B' where id = 9;
		update public.equality_child set writer_project_known = false where id = 1;
		update public.equality_child set writer_project_known = null where id = 2;
	`)
	if err != nil {
		t.Fatal(err)
	}
	classes := equalityFixtureClasses()
	classes["equality_custom"] = RowSecurityTable{Class: RowSecurityLink, CustomKeyColumns: []RowSecurityColumn{
		{Name: "filter_project_keys", Type: "text[]"},
		{Name: "filter_projects_truncated", Type: "boolean"},
		{Name: "maker_key", Type: "text"},
		{Name: "maker_project_key", Type: "text"},
	}}
	classes["equality_source"] = RowSecurityTable{
		Class: RowSecurityServer, Source: true, Key: "subject_project", EachTarget: true,
		Parents: []RowSecurityParent{{Table: "equality_parent", On: "p.id = t.parent_id"}},
	}
	if _, err := database.Pool.Exec(ctx, `
		create table public.equality_custom (id integer, parent_id integer, filter_project_keys text[], filter_projects_truncated boolean, maker_key text, maker_project_key text);
		insert into public.equality_custom values
			(1, 1, '{B,C}', false, 'person:maker', 'A'),
			(2, 1, '{B,C}', true, 'person:maker', 'A');
		create table public.equality_source (id integer, parent_id integer, subject_project text, owner text, parties text[], target_project_keys text[], target_owner_required boolean, target_parties text[]);
		insert into public.equality_source values
			(1, 1, 'A', null, null, '{B,C}', false, '{}'),
			(2, 1, 'A', null, null, '{B,C}', true, '{}');
	`); err != nil {
		t.Fatal(err)
	}
	statement, err := equalityFixtureSQL(classes, "equality_child")
	if err != nil {
		t.Fatal(err)
	}
	var parentRows, parentBad, writerRows, writerBad, unknown int64
	if err := database.Pool.QueryRow(ctx, statement).Scan(&parentRows, &parentBad, &writerRows, &writerBad, &unknown); err != nil {
		t.Fatal(err)
	}
	if got, want := []int64{parentRows, parentBad, writerRows, writerBad, unknown}, []int64{5, 4, 5, 2, 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
	for _, control := range []struct {
		id       int
		category KeyEqualityCategory
		bad      int64
	}{
		{2, KeyEqualityParent, 1},
		{3, KeyEqualityParent, 1},
		{4, KeyEqualityParent, 1},
		{5, KeyEqualityParent, 1},
		{6, KeyEqualityWriter, 1},
		{7, KeyEqualityWriter, 0},
		{8, KeyEqualityWriter, 0},
		{9, KeyEqualityWriter, 0},
		{10, KeyEqualityWriter, 1},
	} {
		t.Run(string(control.category)+"/"+strconv.Itoa(control.id), func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `delete from public.equality_child where id <> $1`, control.id); err != nil {
				t.Fatal(err)
			}
			var parents, parentMismatch, writers, writerMismatch, unknown int64
			if err := tx.QueryRow(ctx, statement).Scan(&parents, &parentMismatch, &writers, &writerMismatch, &unknown); err != nil {
				t.Fatal(err)
			}
			if control.category == KeyEqualityParent && (parents != 1 || parentMismatch != control.bad || writers != 0 || writerMismatch != 0) ||
				control.category == KeyEqualityWriter && (parents != 0 || parentMismatch != 0 || writers != 1 || writerMismatch != control.bad) || unknown != 0 {
				t.Fatalf("row %d: counts = %d/%d parent, %d/%d writer, %d unknown", control.id, parentMismatch, parents, writerMismatch, writers, unknown)
			}
		})
	}
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	observed, err := readKeyEquality(ctx, tx, classes, equalityFixtureSQL)
	if err != nil {
		t.Fatal(err)
	}
	want := []KeyEqualityCount{
		{Table: "equality_child", Category: KeyEqualityParent, Rows: 5, Mismatches: 4},
		{Table: "equality_child", Category: KeyEqualityWriter, Rows: 5, Mismatches: 2},
		{Table: "equality_custom", Category: KeyEqualityParent, Rows: 2, Mismatches: 1},
		{Table: "equality_custom", Category: KeyEqualityWriter},
		{Table: "equality_parent", Category: KeyEqualityParent, Rows: 2},
		{Table: "equality_parent", Category: KeyEqualityWriter},
		{Table: "equality_source", Category: KeyEqualityParent, Rows: 2, Mismatches: 1},
		{Table: "equality_source", Category: KeyEqualityWriter},
	}
	if !reflect.DeepEqual(observed.Counts, want) {
		t.Fatalf("named counts = %+v, want %+v", observed.Counts, want)
	}
}

func TestKeyEqualitySnapshotIncludesZeroCountsAndPartitionCoverage(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.equality_parent (id integer, project_key text) partition by range (id);
		create table public.equality_partition partition of public.equality_parent for values from (0) to (100) partition by range (id);
		create table public.equality_leaf_a partition of public.equality_partition for values from (0) to (50);
		create table public.equality_leaf_b partition of public.equality_partition for values from (50) to (100);
		create table public.equality_partition_late partition of public.equality_parent for values from (100) to (200);
		create table public.equality_system (id integer) partition by range (id);
		create table public.equality_system_partition partition of public.equality_system for values from (0) to (100);
		insert into public.equality_system values (1);
		create table public.equality_child (id integer, project_key text);
		create view public.equality_view as select * from public.equality_parent;
		create view public.events_reader with (security_barrier = true, security_invoker = false) as select id, project_key from public.equality_parent;
		create table public.equality_extension_member (id integer);
		alter table public.equality_extension_member owner to pg_database_owner;
		alter extension plpgsql add table public.equality_extension_member;
		insert into public.equality_parent values (1, 'A'), (60, 'B'), (101, 'C');
	`); err != nil {
		t.Fatal(err)
	}
	classes := RowSecurityList{
		"equality_parent":    {Class: RowSecurityProject},
		"equality_partition": {Class: RowSecurityProject, PartitionOf: "equality_parent"},
		"equality_child":     {Class: RowSecurityProject},
		"equality_view":      {Class: RowSecurityProject, View: true},
		"equality_system":    {Class: RowSecurityServer},
	}
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	got, err := readKeyEquality(ctx, tx, classes, KeyEqualitySQL)
	if err != nil {
		t.Fatal(err)
	}
	want := []KeyEqualityCount{
		{Table: "equality_child", Category: KeyEqualityParent},
		{Table: "equality_child", Category: KeyEqualityWriter},
		{Table: "equality_parent", Category: KeyEqualityParent, Rows: 3},
		{Table: "equality_parent", Category: KeyEqualityWriter},
	}
	if !reflect.DeepEqual(got.Counts, want) || got.ObservedAt.IsZero() || got.Snapshot == "" {
		t.Fatalf("snapshot = %+v, want counts %+v and database observation", got, want)
	}
	if want := []KeyEqualityPartition{
		{Table: "equality_leaf_a", CountedThrough: "equality_parent"},
		{Table: "equality_leaf_b", CountedThrough: "equality_parent"},
		{Table: "equality_partition", CountedThrough: "equality_parent"},
		{Table: "equality_partition_late", CountedThrough: "equality_parent"},
		{Table: "equality_system_partition"},
	}; !reflect.DeepEqual(got.Partitions, want) {
		t.Fatalf("partition coverage = %+v, want %+v", got.Partitions, want)
	}
}

func TestKeyEqualityRefusesUnsafeSnapshotAndIncompleteCensus(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	classes := equalityFixtureClasses()
	if _, err := ReadKeyEquality(ctx, database.Pool); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("nontransactional queryer = %v, want ErrKeysNotHeld", err)
	}
	for _, options := range []pgx.TxOptions{
		{},
		{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		{IsoLevel: pgx.RepeatableRead},
	} {
		tx, err := database.Pool.BeginTx(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := ReadKeyEquality(ctx, tx)
		_ = tx.Rollback(ctx)
		if !errors.Is(readErr, ErrKeysNotHeld) {
			t.Fatalf("options %+v: %v, want ErrKeysNotHeld", options, readErr)
		}
	}
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := readKeyEquality(ctx, tx, classes, equalityFixtureSQL); !errors.Is(err, ErrKeysNotHeld) || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("missing relation = %v, want absent relation refusal", err)
	}
}

func TestKeyEqualityRendererRefusesUnclassifiedOrUnexpandedTables(t *testing.T) {
	for _, classes := range []RowSecurityList{
		{},
		{"equality_child": {Class: RowSecurityClass("unknown")}},
		{"equality_child": {Class: RowSecurityOwned, Unkeyed: true}},
		{"equality_child": {Class: RowSecurityOwned, View: true}},
		{"equality_child": {Class: RowSecurityOwned, PartitionOf: "absent"}},
	} {
		if _, err := KeyEqualitySQL(classes, "equality_child"); !errors.Is(err, ErrKeysNotHeld) {
			t.Fatalf("classes %+v: %v, want ErrKeysNotHeld", classes, err)
		}
	}
	for _, missing := range []string{"columns", "omitted_column", "column_name", "column_type", "expected", "complete", "writer_decides", "writer_project", "writer_project_known", "row_project"} {
		metadata := equalityFixtureMetadata(equalityFixtureClasses(), "equality_child")
		switch missing {
		case "columns":
			metadata.Columns = nil
		case "omitted_column":
			metadata.Columns = metadata.Columns[:len(metadata.Columns)-1]
		case "column_name":
			metadata.Columns[0].Name = ""
		case "column_type":
			metadata.Columns[0].Type = ""
		case "expected":
			metadata.ExpectedKeys = ""
		case "complete":
			metadata.Complete = ""
		case "writer_decides":
			metadata.Placement.WriterDecides = ""
		case "writer_project":
			metadata.Placement.WriterProject = ""
		case "writer_project_known":
			metadata.Placement.WriterProjectKnown = ""
		case "row_project":
			metadata.Placement.RowProject = ""
		}
		if _, err := keyEqualityTableSQL(equalityFixtureClasses(), "equality_child", metadata); !errors.Is(err, ErrKeysNotHeld) {
			t.Fatalf("missing %s: %v, want ErrKeysNotHeld", missing, err)
		}
	}
}

func TestKeyEqualitySnapshotRefusesCatalogDrift(t *testing.T) {
	for _, control := range []struct {
		name      string
		statement string
	}{
		{"complete", ``},
		{"known_null_writer_project", `insert into public.equality_child (id, project_key, writer_decides, writer_project_known) values (1, 'A', true, true)`},
		{"missing_column", `alter table public.equality_child drop column owner`},
		{"wrong_column_type", `alter table public.equality_child alter column project_key type varchar`},
		{"unknown_relation", `create table public.equality_unclassified (id integer)`},
		{"unknown_view", `create view public.equality_unclassified as select project_key from public.equality_parent`},
		{"unknown_source", `insert into public.equality_child (id, writer_decides) values (1, null)`},
		{"unknown_writer_project", `insert into public.equality_child (id, writer_decides, writer_project_known) values (1, true, false)`},
		{"null_writer_project_known", `insert into public.equality_child (id, writer_decides, writer_project_known) values (1, true, null)`},
		{"wrong_target_guard_type", `alter table public.equality_child alter column target_owner_required type text using target_owner_required::text`},
		{"not_owner", `alter table public.equality_child owner to pg_database_owner`},
	} {
		t.Run(control.name, func(t *testing.T) {
			database := openEmptyTestStore(t)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `
				create table public.equality_parent (id integer, project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean default false, target_parties text[] default '{}');
				create table public.equality_child (id integer, parent_id integer, project_key text, owner text, parties text[], target_project_keys text[], writer_decides boolean, writer_project text, writer_project_known boolean default true, target_owner_required boolean default false, target_parties text[] default '{}');
			`); err != nil {
				t.Fatal(err)
			}
			if control.statement != "" {
				if _, err := database.Pool.Exec(ctx, control.statement); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			observed, err := readKeyEquality(ctx, tx, equalityFixtureClasses(), equalityFixtureSQL)
			if control.name == "complete" || control.name == "known_null_writer_project" {
				if err != nil || len(observed.Counts) != 4 {
					t.Fatalf("classified census = %+v, %v, want both populations for each table", observed, err)
				}
				for _, count := range observed.Counts {
					if count.Mismatches != 0 {
						t.Fatalf("classified census = %+v, want no mismatch", observed)
					}
				}
				return
			}
			if !errors.Is(err, ErrKeysNotHeld) || len(observed.Counts) != 0 {
				t.Fatalf("unsafe census = %+v, %v, want no observation and ErrKeysNotHeld", observed, err)
			}
		})
	}
}

func TestKeyEqualityPartitionCoverageRefusesCyclesAndMismatchedRoots(t *testing.T) {
	for _, classes := range []RowSecurityList{
		{"child": {Class: RowSecurityProject, PartitionOf: "absent"}},
		{"child": {Class: RowSecurityProject, PartitionOf: "child"}},
		{"child": {Class: RowSecurityProject, PartitionOf: "parent"}, "parent": {Class: RowSecurityOwned}},
		{"child": {Class: RowSecurityProject, PartitionOf: "parent"}, "parent": {Class: RowSecurityProject, Key: "other"}},
	} {
		if _, err := keyEqualityTables(classes); !errors.Is(err, ErrKeysNotHeld) {
			t.Fatalf("partition inventory %+v: %v, want ErrKeysNotHeld", classes, err)
		}
	}
}

func TestKeyEqualityClassifiesUnknownSourcesWithoutDroppingRows(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.equality_parent (id integer, project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean default false, target_parties text[] default '{}');
		create table public.equality_child (id integer, parent_id integer, project_key text, owner text, parties text[], target_project_keys text[], writer_decides boolean, writer_project text, writer_project_known boolean default true, target_owner_required boolean default false, target_parties text[] default '{}');
		insert into public.equality_parent (id, project_key, target_project_keys) values (1, 'A', '{}');
		insert into public.equality_child (id, parent_id, project_key, target_project_keys, writer_decides, writer_project, writer_project_known) values
			(1, 1, 'A', '{}', null, null, true),
			(2, 1, 'A', '{}', true, null, false),
			(3, 1, 'A', '{}', true, null, null),
			(4, 1, 'A', '{}', true, null, true),
			(5, 1, 'A', '{}', false, null, null);
	`); err != nil {
		t.Fatal(err)
	}
	statement, err := equalityFixtureSQL(equalityFixtureClasses(), "equality_child")
	if err != nil {
		t.Fatal(err)
	}
	var parentRows, parentBad, writerRows, writerBad, unknown int64
	if err := database.Pool.QueryRow(ctx, statement).Scan(&parentRows, &parentBad, &writerRows, &writerBad, &unknown); err != nil {
		t.Fatal(err)
	}
	if got, want := []int64{parentRows, parentBad, writerRows, writerBad, unknown}, []int64{1, 0, 3, 0, 3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unclassified counts = %v, want %v", got, want)
	}
	classes := RowSecurityList{"equality_custom": {Class: RowSecurityLink, CustomKeyColumns: []RowSecurityColumn{{Name: "maker_project", Type: "text"}}}}
	if _, err := database.Pool.Exec(ctx, `
		create table public.equality_custom (maker_project text);
		insert into public.equality_custom values ('B');
	`); err != nil {
		t.Fatal(err)
	}
	metadata := RowSecurityMetadata{
		Columns: RowSecurityColumns(classes, "equality_custom"), Complete: "true",
		ExpectedKeys: `select t.maker_project as key_maker_project`,
		Placement:    RowSecurityPlacement{WriterDecides: "true", WriterProject: "'A'", WriterProjectKnown: "true", RowProject: "t.maker_project"},
	}
	statement, err = keyEqualityTableSQL(classes, "equality_custom", metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, statement).Scan(&parentRows, &parentBad, &writerRows, &writerBad, &unknown); err != nil {
		t.Fatal(err)
	}
	if got, want := []int64{parentRows, parentBad, writerRows, writerBad, unknown}, []int64{0, 0, 1, 1, 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical custom row project = %v, want %v", got, want)
	}
}

func TestKeyEqualityMissingExpectedRowCannotPassWithNullKeys(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.equality_parent (id integer, project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean default false, target_parties text[] default '{}');
		create table public.equality_child (id integer, parent_id integer, project_key text, owner text, parties text[], target_project_keys text[], writer_decides boolean, writer_project text, writer_project_known boolean default true, target_owner_required boolean default false, target_parties text[] default '{}');
		insert into public.equality_child (id, parent_id, writer_decides) values (1, 999, false);
	`); err != nil {
		t.Fatal(err)
	}
	statement, err := equalityFixtureSQL(equalityFixtureClasses(), "equality_child")
	if err != nil {
		t.Fatal(err)
	}
	var parentRows, parentBad, writerRows, writerBad, unknown int64
	if err := database.Pool.QueryRow(ctx, statement).Scan(&parentRows, &parentBad, &writerRows, &writerBad, &unknown); err != nil {
		t.Fatal(err)
	}
	if got, want := []int64{parentRows, parentBad, writerRows, writerBad, unknown}, []int64{1, 1, 0, 0, 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("missing-parent counts = %v, want %v", got, want)
	}
	if _, err := database.Pool.Exec(ctx, `update public.equality_child set target_owner_required = null, target_parties = null`); err != nil {
		t.Fatal(err)
	}
	metadata := equalityFixtureMetadata(equalityFixtureClasses(), "equality_child")
	metadata.Complete = "project_key is not null or owner is not null"
	metadata.ExpectedKeys = `select null::text as key_project_key, null::text as key_owner, null::text[] as key_parties, null::text[] as key_target_project_keys, null::boolean as key_target_owner_required, null::text[] as key_target_parties`
	statement, err = keyEqualityTableSQL(equalityFixtureClasses(), "equality_child", metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, statement).Scan(&parentRows, &parentBad, &writerRows, &writerBad, &unknown); err != nil {
		t.Fatal(err)
	}
	if got, want := []int64{parentRows, parentBad, writerRows, writerBad, unknown}, []int64{1, 1, 0, 0, 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("incomplete expected-key counts = %v, want %v", got, want)
	}
}

func TestKeyEqualityPlanPreservesRendererRefusals(t *testing.T) {
	refused := errors.New("canonical writer provenance unavailable")
	statements, err := keyEqualityPlanSQL(equalityFixtureClasses(), func(RowSecurityList, string) (string, error) {
		return "", refused
	})
	if !errors.Is(err, refused) || statements != nil {
		t.Fatalf("refused plan = %+v, %v, want no plan and canonical refusal", statements, err)
	}
}

const equalityFixtureExpected = `select p.project_key as key_project_key, p.owner as key_owner, p.parties as key_parties, p.target_project_keys as key_target_project_keys, p.target_owner_required as key_target_owner_required, p.target_parties as key_target_parties from public.equality_parent p where p.id = t.parent_id`

func equalityFixtureClasses() RowSecurityList {
	return RowSecurityList{
		"equality_parent": {Class: RowSecurityLink, Owner: "'deployment'", EachTarget: true},
		"equality_child":  {Class: RowSecurityLink, Owner: "'deployment'", EachTarget: true, Parents: []RowSecurityParent{{Table: "equality_parent", On: "p.id = t.parent_id"}}},
	}
}

func equalityFixtureSQL(classes RowSecurityList, name string) (string, error) {
	return keyEqualityTableSQL(classes, name, equalityFixtureMetadata(classes, name))
}

func equalityFixtureMetadata(classes RowSecurityList, name string) RowSecurityMetadata {
	metadata := RowSecurityMetadata{
		Columns:      RowSecurityColumns(classes, name),
		Complete:     "true",
		ExpectedKeys: `select t.project_key as key_project_key, t.owner as key_owner, t.parties as key_parties, t.target_project_keys as key_target_project_keys, t.target_owner_required as key_target_owner_required, t.target_parties as key_target_parties`,
		Placement: RowSecurityPlacement{
			WriterDecides:      "false",
			WriterProject:      "null::text",
			WriterProjectKnown: "true",
			WriterOrigin:       "'parent'",
			RecipientProject:   "null::text",
			RowProject:         "t." + classes[name].KeyColumn(),
		},
	}
	switch name {
	case "equality_child":
		metadata.ExpectedKeys = equalityFixtureExpected
		metadata.Placement.WriterDecides = "t.writer_decides"
		metadata.Placement.WriterProject = "t.writer_project"
		metadata.Placement.WriterProjectKnown = "t.writer_project_known"
		metadata.Placement.RecipientProject = "t.recipient_project"
	case "equality_custom":
		metadata.Placement.RowProject = "null::text"
		metadata.ExpectedKeys = `select p.target_project_keys as key_filter_project_keys, false as key_filter_projects_truncated, 'person:maker'::text as key_maker_key, p.project_key as key_maker_project_key from public.equality_parent p where p.id = t.parent_id`
	case "equality_source":
		metadata.ExpectedKeys = `select p.project_key as key_subject_project, p.owner as key_owner, p.parties as key_parties, p.target_project_keys as key_target_project_keys, p.target_owner_required as key_target_owner_required, p.target_parties as key_target_parties from public.equality_parent p where p.id = t.parent_id`
	}
	return metadata
}
