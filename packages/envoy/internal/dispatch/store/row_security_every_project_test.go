//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

const (
	everyProjectKeys   = "every_project_keys"
	everyProjectSource = "every_project_source"
	everyProjectMiddle = "every_project_middle"
	everyProjectLeaf   = "every_project_leaf"
	everyProjectCopy   = "every_project_copy"
	everyProjectAfter  = "every_project_after_copy"
)

func openEveryProjectStore(t *testing.T, eachTarget bool) (*Store, RowSecurityList) {
	t.Helper()
	classes := RowSecurityList{
		everyProjectKeys: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		everyProjectSource: {Class: RowSecurityLink, EachTarget: true, EveryProjectWhen: "t.every_project", KeyOrder: []string{"id"}, LockOrder: 200,
			Targets: from{rowOf(everyProjectKeys, "p.id = t.project_id")}},
		everyProjectMiddle: {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 300,
			Targets: from{secondProjectOf(rowOf(everyProjectSource, "p.id = t.source_id"))}},
		everyProjectLeaf: {Class: RowSecurityLink, EachTarget: eachTarget, KeyOrder: []string{"id"}, LockOrder: 400,
			Targets: from{secondProjectOf(rowOf(everyProjectMiddle, "p.id = t.source_id")), rowOf(everyProjectKeys, "p.id = t.pending_id")}},
		everyProjectCopy: {Class: RowSecurityLink, EachTarget: eachTarget, CopyChanges: []string{"source_id", "pending_id"}, KeyOrder: []string{"id"}, LockOrder: 500,
			Targets: from{copiedRowOf(secondProjectOf(rowOf(everyProjectMiddle, "p.id = t.source_id"))), copiedRowOf(rowOf(everyProjectKeys, "p.id = t.pending_id"))}},
		everyProjectAfter: {Class: RowSecurityLink, EachTarget: eachTarget, KeyOrder: []string{"id"}, LockOrder: 600,
			Targets: from{secondProjectOf(rowOf(everyProjectCopy, "p.id = t.source_id")), rowOf(everyProjectKeys, "p.id = t.pending_id")}},
	}
	database := openTestStore(t)
	changeRow(t, database, `create table every_project_keys (id int primary key, project_key text);
		create table every_project_source (id int primary key, project_key text default 'HOME', project_id int, every_project boolean default false);
		create table every_project_middle (id int primary key, project_key text default 'HOME', source_id int);
		create table every_project_leaf (id int primary key, project_key text default 'HOME', source_id int, pending_id int);
		create table every_project_copy (id int primary key, project_key text default 'HOME', source_id int, pending_id int);
		create table every_project_after_copy (id int primary key, project_key text default 'HOME', source_id int, pending_id int)`)
	names := []string{everyProjectKeys, everyProjectSource, everyProjectMiddle, everyProjectLeaf, everyProjectCopy, everyProjectAfter}
	statements, err := rowSecuritySQL(classes, names)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	changeRow(t, database, `insert into every_project_keys values (1, '!EARLY'), (2, null), (3, 'LATER');
		insert into every_project_source (id, project_id, every_project) values (1, 1, false), (2, 1, true);
		insert into every_project_middle (id, source_id) values (1, 1), (2, 2);
		insert into every_project_leaf (id, source_id, pending_id) values (1, 1, 1), (2, 2, 1);
		insert into every_project_copy (id, source_id, pending_id) values (1, 1, 1), (2, 2, 1);
		insert into every_project_after_copy (id, source_id, pending_id) values (1, 1, 1), (2, 2, 1)`)
	return database, classes
}

func wantEveryProjectTargets(t *testing.T, database *Store, classes RowSecurityList, when, name string, id int, want []string) {
	t.Helper()
	table := classes[name]
	target := table.TargetColumn()
	if !table.EachTarget {
		target = "case when " + target + " is null then null::text[] when " + target + " = '' then '{}'::text[] else array[" + target + "] end"
	}
	var projects []string
	if err := database.Pool.QueryRow(t.Context(), "select "+target+" from public."+name+" where id = $1", id).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	slices.Sort(projects)
	if (projects == nil) != (want == nil) || !slices.Equal(projects, want) {
		t.Errorf("%s: %s row %d holds targets %#v, want %#v", when, name, id, projects, want)
	}
}

func wantEveryProjectSnapshot(t *testing.T, database *Store, when string, id int, want []string, wantPending bool) {
	t.Helper()
	var projects []string
	var pending bool
	if err := database.Pool.QueryRow(t.Context(), `select
		array(select project from unnest(copied_project_keys) project where project is not null order by project collate "C"),
		array_position(copied_project_keys, null) is not null
		from every_project_copy where id = $1`, id).Scan(&projects, &pending); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(projects, want) || pending != wantPending {
		t.Errorf("%s: copy row %d retained projects %v, pending=%t; want %v, pending=%t", when, id, projects, pending, want, wantPending)
	}
}

func exerciseEveryProjectTargets(t *testing.T, eachTarget bool) {
	t.Helper()
	database, classes := openEveryProjectStore(t, eachTarget)
	marked := []string{EveryProjectTarget}
	if eachTarget {
		marked = []string{"!EARLY", EveryProjectTarget}
	}
	for _, name := range []string{everyProjectSource, everyProjectMiddle, everyProjectLeaf, everyProjectCopy, everyProjectAfter} {
		wantEveryProjectTargets(t, database, classes, "marker off", name, 1, []string{"!EARLY"})
		want := marked
		if name == everyProjectSource || name == everyProjectMiddle {
			want = []string{"!EARLY", EveryProjectTarget}
		}
		wantEveryProjectTargets(t, database, classes, "marker on", name, 2, want)
	}
	wantEveryProjectSnapshot(t, database, "marker off", 1, []string{"!EARLY"}, false)
	wantEveryProjectSnapshot(t, database, "marker on", 2, []string{"!EARLY", EveryProjectTarget}, false)

	var conditionWatched bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (
		select from pg_trigger tr join pg_attribute a on a.attrelid = tr.tgrelid and a.attnum = any(tr.tgattr)
		where tr.tgrelid = 'every_project_source'::regclass and tr.tgname = 'zz_row_security_stamp' and a.attname = 'every_project'
	)`).Scan(&conditionWatched); err != nil {
		t.Fatal(err)
	}
	if !conditionWatched {
		t.Error("the stamp trigger does not watch the every_project condition column")
	}
	changeRow(t, database, `update every_project_source set every_project = true where id = 1`)
	wantEveryProjectTargets(t, database, classes, "condition enabled", everyProjectSource, 1, []string{"!EARLY", EveryProjectTarget})
	wantEveryProjectTargets(t, database, classes, "condition enabled", everyProjectMiddle, 1, []string{"!EARLY", EveryProjectTarget})
	wantEveryProjectTargets(t, database, classes, "condition enabled", everyProjectLeaf, 1, marked)
	wantEveryProjectTargets(t, database, classes, "existing copy does not acquire a later marker", everyProjectCopy, 1, []string{"!EARLY"})
	changeRow(t, database, `update every_project_source set every_project = null where id = 1`)
	for _, name := range []string{everyProjectSource, everyProjectMiddle, everyProjectLeaf} {
		wantEveryProjectTargets(t, database, classes, "null condition", name, 1, []string{"!EARLY"})
	}

	changeRow(t, database, `update every_project_leaf set pending_id = 2;
		update every_project_copy set pending_id = 2;
		update every_project_after_copy set pending_id = 2`)
	for _, name := range []string{everyProjectLeaf, everyProjectCopy, everyProjectAfter} {
		wantEveryProjectTargets(t, database, classes, "unfilled source without marker", name, 1, nil)
		wantEveryProjectTargets(t, database, classes, "marker precedes unfilled source", name, 2, marked)
	}
	wantEveryProjectSnapshot(t, database, "unfilled source without marker", 1, []string{"!EARLY"}, true)
	wantEveryProjectSnapshot(t, database, "marker and unfilled source", 2, []string{"!EARLY", EveryProjectTarget}, true)

	column := classes[everyProjectLeaf].TargetColumn()
	changeRow(t, database, "alter table every_project_leaf disable trigger user; update every_project_leaf set "+column+" = null where id = 2; alter table every_project_leaf enable trigger user")
	if err := classes.copyKeys(t.Context(), database.Pool, everyProjectMiddle, map[string]string{"id": "2"}); err != nil {
		t.Fatal(err)
	}
	wantEveryProjectTargets(t, database, classes, "copyKeys restores the marker", everyProjectLeaf, 2, marked)

	changeRow(t, database, `update every_project_source set every_project = false, project_id = 3 where id = 2`)
	wantEveryProjectTargets(t, database, classes, "source marker removed and project moved", everyProjectSource, 2, []string{"LATER"})
	wantEveryProjectTargets(t, database, classes, "live middle follows source move", everyProjectMiddle, 2, []string{"LATER"})
	wantEveryProjectTargets(t, database, classes, "live leaf stays pending without marker", everyProjectLeaf, 2, nil)
	wantEveryProjectTargets(t, database, classes, "copy retains removed marker", everyProjectCopy, 2, marked)
	wantEveryProjectTargets(t, database, classes, "copy descendant retains removed marker", everyProjectAfter, 2, marked)
	wantEveryProjectSnapshot(t, database, "source marker removed and project moved", 2, []string{"!EARLY", EveryProjectTarget}, true)

	column = classes[everyProjectCopy].TargetColumn()
	changeRow(t, database, "update every_project_copy set "+column+" = null where id = 2")
	wantEveryProjectTargets(t, database, classes, "restamp retains copied marker", everyProjectCopy, 2, marked)
	wantEveryProjectSnapshot(t, database, "restamp retains copied marker", 2, []string{"!EARLY", EveryProjectTarget}, true)
	changeRow(t, database, "alter table every_project_copy disable trigger user; update every_project_copy set "+column+" = null where id = 2; alter table every_project_copy enable trigger user")
	beginFillsOf(t, database, everyProjectAfter)
	fill, err := classes.fillStatement(everyProjectCopy)
	if err != nil {
		t.Fatal(err)
	}
	var filled int
	if err := database.Pool.QueryRow(t.Context(), fill, "(0,0)", "(4294967295,0)").Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != 1 {
		t.Errorf("the copy fill changed %d rows, want 1", filled)
	}
	filledTargets := marked
	if eachTarget {
		filledTargets = []string{"!EARLY", EveryProjectTarget, "LATER"}
	}
	wantEveryProjectTargets(t, database, classes, "fill retains copied marker", everyProjectCopy, 2, filledTargets)
	wantEveryProjectTargets(t, database, classes, "fill propagates copied marker", everyProjectAfter, 2, filledTargets)
	wantEveryProjectSnapshot(t, database, "fill retains copied marker", 2, []string{"!EARLY", EveryProjectTarget, "LATER"}, true)
}

func TestEveryProjectListTargetsSurvivePendingSourcesAndCopies(t *testing.T) {
	t.Parallel()
	exerciseEveryProjectTargets(t, true)
}

func TestEveryProjectScalarTargetsPreferMarkerThroughPendingCopies(t *testing.T) {
	t.Parallel()
	exerciseEveryProjectTargets(t, false)
}

func TestEveryProjectLeavesDisconnectedTablesByteIdenticalAndRefusesParentSecond(t *testing.T) {
	t.Parallel()
	if !(RowSecurityTable{Class: RowSecurityProject, EveryProjectWhen: "t.every_project"}).HasTargets() {
		t.Fatal("a table configuring EveryProjectWhen alone does not report HasTargets")
	}
	const (
		disconnectedList   = "every_project_disconnected_list"
		disconnectedScalar = "every_project_disconnected_scalar"
		leakingChild       = "every_project_parent_second"
	)
	base := RowSecurityList{
		everyProjectKeys: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		everyProjectSource: {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 200,
			Targets: from{rowOf(everyProjectKeys, "p.id = t.project_id")}},
		everyProjectMiddle: {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 300,
			Targets: from{secondProjectOf(rowOf(everyProjectSource, "p.id = t.source_id"))}},
		disconnectedList: {Class: RowSecurityLink, EachTarget: true,
			Targets: from{rowOf(everyProjectKeys, "p.id = t.project_id"), copiedRowOf(rowOf(everyProjectKeys, "p.id = t.copy_id"))}},
		disconnectedScalar: {Class: RowSecurityLink,
			Targets: from{rowOf(everyProjectKeys, "p.id = t.project_id"), copiedRowOf(rowOf(everyProjectKeys, "p.id = t.copy_id"))}},
	}
	configured := maps.Clone(base)
	producer := configured[everyProjectSource]
	producer.EveryProjectWhen = "t.every_project"
	configured[everyProjectSource] = producer

	for _, name := range []string{disconnectedList, disconnectedScalar} {
		for _, copying := range []bool{false, true} {
			before, err := base.keysOfRow(name, copying)
			if err != nil {
				t.Fatalf("base keysOfRow(%s, %t): %v", name, copying, err)
			}
			after, err := configured.keysOfRow(name, copying)
			if err != nil {
				t.Fatalf("configured keysOfRow(%s, %t): %v", name, copying, err)
			}
			if after != before {
				t.Errorf("%s keysOfRow(copying=%t) changed when an unrelated table configured EveryProjectWhen", name, copying)
			}
		}
		beforeStamp, err := base.stampSQL(name)
		if err != nil {
			t.Fatalf("base stampSQL(%s): %v", name, err)
		}
		afterStamp, err := configured.stampSQL(name)
		if err != nil {
			t.Fatalf("configured stampSQL(%s): %v", name, err)
		}
		if afterStamp != beforeStamp {
			t.Errorf("%s stampSQL changed when an unrelated table configured EveryProjectWhen", name)
		}
	}

	configured[leakingChild] = RowSecurityTable{
		Class:   RowSecurityProject,
		Parents: from{secondProjectOf(rowOf(everyProjectMiddle, "p.id = t.middle_id"))},
	}
	for _, copying := range []bool{false, true} {
		if _, err := configured.keysOfRow(leakingChild, copying); err == nil || !strings.Contains(err.Error(), "whose target can be a marker (*)") {
			t.Errorf("keysOfRow(%s, %t) answered %v, want the refusal of a target that can be a marker", leakingChild, copying, err)
		}
	}
	if _, err := configured.stampSQL(leakingChild); err == nil || !strings.Contains(err.Error(), "whose target can be a marker (*)") {
		t.Errorf("stampSQL(%s) answered %v, want the refusal of a target that can be a marker", leakingChild, err)
	}
}
