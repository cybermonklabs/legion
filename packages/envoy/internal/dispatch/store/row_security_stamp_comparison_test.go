//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	stampCompareProject    = "stamp_compare_project_source"
	stampCompareOwned      = "stamp_compare_owned_source"
	stampCompareLink       = "stamp_compare_link_source"
	stampCompareIndex      = "stamp_compare_index_source"
	stampCompareScalar     = "stamp_compare_scalar"
	stampCompareList       = "stamp_compare_list"
	stampCompareCopy       = "stamp_compare_copy"
	stampCompareCopiedHome = "stamp_compare_copied_home"
	stampCompareWriter     = "stamp_compare_writer"
	stampCompareDirect     = "stamp_compare_direct"
)

func openStampComparisonStore(t *testing.T) (*Store, RowSecurityList, []string) {
	t.Helper()
	classes := RowSecurityList{
		stampCompareProject: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		stampCompareOwned:   {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 200},
		stampCompareLink:    {Class: RowSecurityLink, Owner: "'deployment'", EachTarget: true, EveryProjectWhen: "t.every_project", KeyOrder: []string{"id"}, LockOrder: 300},
		stampCompareIndex:   {Class: RowSecurityServer, Source: true, Owner: "'deployment'", EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 400},
		stampCompareScalar: {Class: RowSecurityLink, KeyOrder: []string{"id"}, LockOrder: 900,
			Parents: from{rowOf(stampCompareProject, "p.id = t.source_id")},
			Targets: from{secondProjectOf(rowOf(stampCompareLink, "p.id = t.target_id")), rowOf(stampCompareProject, "p.id = t.second_target_id")}},
		stampCompareList: {Class: RowSecurityLink, EachTarget: true, EveryProjectWhen: "t.every_project", KeyOrder: []string{"id"}, LockOrder: 1000,
			Parents: from{rowOf(stampCompareProject, "p.id = t.source_id")},
			Targets: from{rowOf(stampCompareOwned, "p.id = t.target_id"), rowOf(stampCompareOwned, "p.id = t.second_target_id")}},
		stampCompareCopy: {Class: RowSecurityLink, EachTarget: true, CopyChanges: []string{"copied_id"}, KeyOrder: []string{"id"}, LockOrder: 1100,
			Parents: from{rowOf(stampCompareProject, "p.id = t.source_id")},
			Targets: from{copiedRowOf(rowOf(stampCompareOwned, "p.id = t.copied_id"))}},
		stampCompareCopiedHome: {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 1200,
			Parents: from{copiedRowOf(rowOf(stampCompareOwned, "p.id = t.source_id"))}},
		stampCompareWriter: {Class: RowSecurityOwned, Writer: true, Owner: actorOwner("author"), KeyOrder: []string{"id"}, LockOrder: 1400,
			Parents: from{rowOf(stampCompareOwned, "p.id = t.source_id")}},
		stampCompareDirect: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 1500,
			Parents: from{requiredRowOf(stampCompareProject, "p.id = t.source_id", "t.source_id is not null")}},
	}
	var subjects []string
	for _, source := range []struct {
		name      string
		class     RowSecurityClass
		owner     string
		index     bool
		lockOrder int
	}{
		{stampCompareProject, RowSecurityProject, "", false, 500},
		{stampCompareOwned, RowSecurityOwned, "'person:fallback'", false, 600},
		{stampCompareLink, RowSecurityLink, "'person:fallback'", false, 700},
		{stampCompareIndex, RowSecurityServer, "'deployment'", true, 800},
	} {
		name := source.name + "_home"
		classes[name] = RowSecurityTable{Class: source.class, Source: source.index, Owner: source.owner,
			EachTarget: source.index, KeyOrder: []string{"id"}, LockOrder: source.lockOrder,
			Parents: from{rowOf(source.name, "p.id = t.source_id"), rowOf(source.name, "p.id = t.fallback_id")}}
		subjects = append(subjects, name)
	}
	subjects = append(subjects, stampCompareScalar, stampCompareList, stampCompareCopy, stampCompareCopiedHome, stampCompareWriter, stampCompareDirect)
	for _, name := range subjects {
		table := classes[name]
		table.primaryKeyRead = true
		classes[name] = table
	}
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility)
		values ('STAMPPUB', 'stamp public', 'carol', 'public'), ('STAMPPRIV', 'stamp private', 'carol', 'private')`)
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		changeRow(t, database, "create table public."+name+` (
			id integer primary key, source_id integer, fallback_id integer, target_id integer,
			second_target_id integer, copied_id integer, every_project boolean default false,
			author jsonb default '{"kind":"user","id":"carol"}', body text,
			project_key text, owner text, parties text[])`)
	}
	statements, err := rowSecuritySQL(classes, names)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		changeRow(t, database, statements.Columns[name])
	}
	for _, name := range subjects {
		stamp, err := classes.stampSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, stamp)
	}
	for _, name := range names {
		propagation, err := classes.propagateSQL(name, names)
		if err != nil {
			t.Fatal(err)
		}
		if propagation != "" {
			changeRow(t, database, propagation)
		}
	}
	for _, source := range []string{stampCompareProject, stampCompareOwned, stampCompareLink, stampCompareIndex} {
		changeRow(t, database, "insert into public."+source+` (id, project_key, owner, parties) values
			(1, 'STAMPPUB', null, null), (2, 'STAMPPRIV', null, null),
			(3, null, 'person:carol', '{person:carol,person:shared}'),
			(4, null, null, null), (5, null, 'person:dave', '{person:dave,person:shared}'),
			(6, 'STAMPPUB', null, null), (8, null, 'person:erin', '{}')`)
		if classes[source].HasTargets() {
			changeRow(t, database, "update public."+source+` set
				target_project_keys = case when id = 4 then null else '{}'::text[] end,
				target_owner_required = case when id = 4 then null else false end,
				target_parties = case when id = 4 then null else '{}'::text[] end,
				copied_project_keys = case when id = 4 then null else '{}'::text[] end,
				copied_owner_required = case when id = 4 then null else false end,
				copied_parties = case when id = 4 then null else '{}'::text[] end`)
		}
	}
	return database, classes, subjects
}

func TestInstalledStampAndPredecessorAgreeWithQuery(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"installed", "predecessor"} {
		t.Run(stage, func(t *testing.T) {
			version, classes := latestVersion, RowSecurityClasses
			if stage == "predecessor" {
				version, classes = migrationBefore(t, deletedCopiesStand), beforeDirectPosts(classes)
			}
			database := openMigratedTestStore(t, version)
			facts.LoadHandWrittenRows(t, database.Pool)
			seedRacedChildren(t, database)
			if stage == "predecessor" {
				down, err := RowSecurityPrimaryKeyReadDownSQL()
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, down)
			}
			for _, child := range []struct{ table, insert string }{
				{"comment_blocks", insertRacedBlock},
				{"comment_block_texts", insertRacedText},
			} {
				changeRow(t, database, child.insert, racedComment)
				requireStampComparison(t, database, classes, child.table, "true", 1, 0)
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from public."+child.table+" t where comment_id = $1", racedComment), `{"project_key":"ALPHA"}`)
			}
		})
	}
}

func requireStampComparison(t *testing.T, database *Store, classes RowSecurityList, table, where string, rows, incomplete int) {
	t.Helper()
	expected, err := RowSecurityExpectedKeys(classes, table)
	if err != nil {
		t.Fatal(err)
	}
	metadata := RowSecurityMetadata{Columns: RowSecurityColumns(classes, table), ExpectedKeys: expected}
	_, complete, found := RowSecurityKeyCheck(classes, table)
	if !found {
		t.Fatalf("%s has no completeness rule", table)
	}
	var gotRows, wrong, pending int
	statement := "select count(*), count(*) filter (where " + rowSecurityExpectedKeyDifferenceSQL(metadata) +
		"), count(*) filter (where (" + complete + ") is not true) from public." + table + " t where " + where
	if err := database.Pool.QueryRow(t.Context(), statement).Scan(&gotRows, &wrong, &pending); err != nil {
		t.Fatal(err)
	}
	if gotRows != rows || wrong != 0 || pending != incomplete {
		t.Errorf("%s where %s: rows=%d differing=%d incomplete=%d, want %d/0/%d", table, where, gotRows, wrong, pending, rows, incomplete)
	}
}

func requireStampComparisonFields(t *testing.T, database *Store, table string, id int, want string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from public."+table+" t where id = $1", id), want)
}

func writeStampComparisonRow(t *testing.T, database *Store, table, operation string, id int, columns, values string) {
	t.Helper()
	if operation == "insert" {
		changeRow(t, database, fmt.Sprintf("insert into public.%s (id, %s) values (%d, %s)", table, columns, id, values))
		return
	}
	if operation == "changed-source" {
		changeRow(t, database, fmt.Sprintf("insert into public.%s (id, source_id, target_id) values (%d, 2, 2)", table, id))
	} else {
		changeRow(t, database, "alter table public."+table+" disable trigger user")
		changeRow(t, database, fmt.Sprintf("insert into public.%s (id) values (%d)", table, id))
		changeRow(t, database, "alter table public."+table+" enable trigger user")
	}
	changeRow(t, database, fmt.Sprintf("update public.%s set (%s) = row(%s) where id = %d", table, columns, values, id))
}

func TestStampAndQueryAgreeOnSourceExistence(t *testing.T) {
	database, classes, _ := openStampComparisonStore(t)
	for _, source := range []string{stampCompareProject, stampCompareOwned, stampCompareLink, stampCompareIndex} {
		t.Run(strings.TrimPrefix(source, "stamp_compare_"), func(t *testing.T) {
			table := source + "_home"
			for caseIndex, state := range []struct {
				name    string
				id      int
				want    string
				pending int
			}{
				{"public", 1, `{"project_key":"STAMPPUB","owner":null,"parties":null}`, 0},
				{"private", 2, `{"project_key":"STAMPPRIV","owner":null,"parties":null}`, 0},
				{"no-project", 3, `{"project_key":null,"owner":"person:carol","parties":["person:carol","person:shared"]}`, 0},
				{"absent", 99, `{"project_key":"STAMPPRIV","owner":null,"parties":null}`, 0},
				{"present-without-keys", 4, `{"project_key":null,"owner":null,"parties":null}`, 1},
			} {
				for operationIndex, operation := range []string{"insert", "changed-source", "old-row-first-keys"} {
					t.Run(state.name+"/"+operation, func(t *testing.T) {
						id := caseIndex*10 + operationIndex + 1
						writeStampComparisonRow(t, database, table, operation, id, "source_id, fallback_id", fmt.Sprintf("%d, 2", state.id))
						pending := state.pending
						want := state.want
						if source == stampCompareProject && state.name == "no-project" {
							pending, want = 1, `{"project_key":null}`
						}
						requireStampComparison(t, database, classes, table, fmt.Sprintf("id = %d", id), 1, pending)
						requireStampComparisonFields(t, database, table, id, want)
					})
				}
			}
		})
	}
}

func TestStampAndQueryAgreeOnTheDirectKey(t *testing.T) {
	database, classes, _ := openStampComparisonStore(t)
	stamp, err := classes.stampSQL(stampCompareDirect)
	if err != nil {
		t.Fatal(err)
	}
	if assignment := "new.project_key := case when "; !strings.Contains(stamp, assignment) {
		t.Fatalf("the stamp of %s does not set its key directly with %q:\n%s", stampCompareDirect, assignment, stamp)
	}
	for caseIndex, state := range []struct {
		name    string
		source  string
		want    string
		pending int
	}{
		{"public", "1", `{"project_key":"STAMPPUB"}`, 0},
		{"private", "2", `{"project_key":"STAMPPRIV"}`, 0},
		{"no-project", "3", `{"project_key":null}`, 1},
		{"absent", "99", `{"project_key":"!"}`, 0},
		{"present-without-keys", "4", `{"project_key":null}`, 1},
		{"unnamed", "null", `{"project_key":null}`, 1},
	} {
		for operationIndex, operation := range []string{"insert", "changed-source", "old-row-first-keys"} {
			t.Run(state.name+"/"+operation, func(t *testing.T) {
				id := caseIndex*10 + operationIndex + 1
				writeStampComparisonRow(t, database, stampCompareDirect, operation, id, "source_id", state.source)
				requireStampComparison(t, database, classes, stampCompareDirect, fmt.Sprintf("id = %d", id), 1, state.pending)
				requireStampComparisonFields(t, database, stampCompareDirect, id, state.want)
			})
		}
	}
}

func TestStampAndQueryAgreeOnTargetsAndCopies(t *testing.T) {
	database, classes, _ := openStampComparisonStore(t)
	for caseIndex, state := range []struct {
		name    string
		table   string
		columns string
		values  string
		want    string
		pending int
	}{
		{"one-target", stampCompareList, "source_id, target_id", "1, 1", `{"target_project_keys":["STAMPPUB"],"target_owner_required":false,"target_parties":[]}`, 0},
		{"two-targets", stampCompareList, "source_id, target_id, second_target_id", "1, 1, 2", `{"target_project_keys":["STAMPPRIV","STAMPPUB"],"target_owner_required":false,"target_parties":[]}`, 0},
		{"absent-target", stampCompareList, "source_id, target_id", "1, 99", `{"target_project_keys":[],"target_owner_required":false,"target_parties":[]}`, 0},
		{"pending-target", stampCompareList, "source_id, target_id", "1, 4", `{"target_project_keys":null}`, 1},
		{"no-project-target", stampCompareList, "source_id, target_id", "1, 3", `{"target_project_keys":[],"target_owner_required":true,"target_parties":["person:carol","person:shared"]}`, 0},
		{"parties-intersect", stampCompareList, "source_id, target_id, second_target_id", "1, 3, 5", `{"target_project_keys":[],"target_owner_required":true,"target_parties":["person:shared"]}`, 0},
		{"empty-required-parties", stampCompareList, "source_id, target_id, second_target_id", "1, 3, 8", `{"target_project_keys":[],"target_owner_required":true,"target_parties":[]}`, 0},
		{"marker-beats-pending", stampCompareList, "source_id, target_id, second_target_id, every_project", "1, 1, 4, true", `{"target_project_keys":["*","STAMPPUB"]}`, 0},
		{"copied-public", stampCompareCopy, "source_id, copied_id", "1, 1", `{"target_project_keys":["STAMPPUB"],"copied_project_keys":["STAMPPUB"]}`, 0},
		{"copied-private", stampCompareCopy, "source_id, copied_id", "1, 2", `{"target_project_keys":["STAMPPRIV"],"copied_project_keys":["STAMPPRIV"]}`, 0},
		{"absent-copy", stampCompareCopy, "source_id, copied_id", "1, 99", `{"target_project_keys":[],"copied_project_keys":[]}`, 0},
		{"pending-copy", stampCompareCopy, "source_id, copied_id", "1, 4", `{"target_project_keys":null,"copied_project_keys":[null]}`, 1},
		{"copied-owner", stampCompareCopy, "source_id, copied_id", "1, 3", `{"target_project_keys":[],"target_owner_required":true,"target_parties":["person:carol","person:shared"],"copied_owner_required":true}`, 0},
	} {
		for operationIndex, operation := range []string{"insert", "changed-source", "old-row-first-keys"} {
			t.Run(state.name+"/"+operation, func(t *testing.T) {
				id := caseIndex*10 + operationIndex + 1
				writeStampComparisonRow(t, database, state.table, operation, id, state.columns, state.values)
				requireStampComparison(t, database, classes, state.table, fmt.Sprintf("id = %d", id), 1, state.pending)
				requireStampComparisonFields(t, database, state.table, id, state.want)
			})
		}
	}
}

func TestStampAndQueryPreferEveryProjectInScalarTargets(t *testing.T) {
	database, classes, _ := openStampComparisonStore(t)
	changeRow(t, database, "update public."+stampCompareLink+` set target_project_keys = '{!EARLY,*}' where id = 1`)
	for index, operation := range []string{"insert", "changed-source", "old-row-first-keys"} {
		t.Run(operation, func(t *testing.T) {
			id := index + 1
			writeStampComparisonRow(t, database, stampCompareScalar, operation, id, "source_id, target_id, second_target_id", "1, 1, 4")
			requireStampComparison(t, database, classes, stampCompareScalar, fmt.Sprintf("id = %d", id), 1, 0)
			requireStampComparisonFields(t, database, stampCompareScalar, id, `{"target_project_key":"*"}`)
		})
	}
}

func TestStampAndQueryKeepRetainedSourceProtection(t *testing.T) {
	database, classes, _ := openStampComparisonStore(t)
	changeRow(t, database, "insert into public."+stampCompareCopy+" (id, source_id, copied_id) values (1, 1, 6)")
	changeRow(t, database, "insert into public."+stampCompareCopiedHome+" (id, source_id) values (1, 3)")
	for _, table := range []string{stampCompareCopy, stampCompareCopiedHome} {
		requireStampComparison(t, database, classes, table, "id = 1", 1, 0)
	}
	changeRow(t, database, "update public."+stampCompareOwned+` set project_key = 'STAMPPRIV' where id = 6`)
	changeRow(t, database, "update public."+stampCompareOwned+` set owner = 'person:erin', parties = '{person:erin}' where id = 3`)
	changeRow(t, database, "update public."+stampCompareCopy+" set target_project_keys = null where id = 1")
	changeRow(t, database, "update public."+stampCompareCopiedHome+" set source_id = source_id where id = 1")
	requireStampComparison(t, database, classes, stampCompareCopy, "id = 1", 1, 0)
	requireStampComparison(t, database, classes, stampCompareCopiedHome, "id = 1", 1, 0)
	requireStampComparisonFields(t, database, stampCompareCopy, 1, `{"target_project_keys":["STAMPPUB"],"copied_project_keys":["STAMPPUB"]}`)
	requireStampComparisonFields(t, database, stampCompareCopiedHome, 1, `{"project_key":null,"owner":"person:carol","parties":["person:carol","person:shared"]}`)
}

func TestStampAndQueryFillOldRowsOnUnrelatedWrites(t *testing.T) {
	database, classes, subjects := openStampComparisonStore(t)
	for _, table := range subjects {
		t.Run(strings.TrimPrefix(table, "stamp_compare_"), func(t *testing.T) {
			changeRow(t, database, "alter table public."+table+" disable trigger user")
			changeRow(t, database, "insert into public."+table+" (id, source_id, target_id, copied_id) values (1, 1, 1, 1)")
			changeRow(t, database, "alter table public."+table+" enable trigger user")
			requireStampComparisonFields(t, database, table, 1, `{"project_key":null}`)
			changeRow(t, database, "update public."+table+" set body = 'older writer update' where id = 1")
			requireStampComparison(t, database, classes, table, "id = 1", 1, 0)
			requireStampComparisonFields(t, database, table, 1, `{"project_key":"STAMPPUB"}`)
		})
	}
}

func TestStampAndQueryKeepWriterPlacement(t *testing.T) {
	database, classes, _ := openStampComparisonStore(t)
	for index, state := range []struct {
		name    string
		values  string
		want    string
		pending int
	}{
		{"parent-wins", `1, '{"kind":"user","id":"carol","project":"STAMPPRIV"}'`, `{"project_key":"STAMPPUB","writer_decides":false,"writer_origin":"parent"}`, 0},
		{"missing-parent-uses-writer", `99, '{"kind":"user","id":"carol","project":"STAMPPRIV"}'`, `{"project_key":"STAMPPRIV","writer_decides":true,"writer_origin":"legacy-actor"}`, 0},
		{"existing-unfilled-parent-blocks-writer", `4, '{"kind":"user","id":"carol","project":"STAMPPRIV"}'`, `{"project_key":null,"owner":null,"writer_decides":null,"writer_origin":"unknown"}`, 1},
		{"projectless-writer", `99, '{"kind":"user","id":"carol"}'`, `{"project_key":null,"owner":"person:carol","parties":["person:carol"],"writer_decides":true,"writer_origin":"owner"}`, 0},
	} {
		t.Run(state.name, func(t *testing.T) {
			writeStampComparisonRow(t, database, stampCompareWriter, "insert", index+1, "source_id, author", state.values)
			requireStampComparison(t, database, classes, stampCompareWriter, fmt.Sprintf("id = %d", index+1), 1, state.pending)
			requireStampComparisonFields(t, database, stampCompareWriter, index+1, state.want)
		})
	}
}
