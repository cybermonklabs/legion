package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	targetSource = "target_only_source"
	targetMiddle = "target_only_middle"
	targetLeaf   = "target_only_leaf"
)

func targetOnlyClasses() RowSecurityList {
	return RowSecurityList{
		targetSource: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		targetMiddle: {Class: RowSecurityLink, Unkeyed: true, TargetOnly: true, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 200,
			Parents: from{rowOf(targetSource, "p.id = t.source_id")},
			Targets: from{rowOf(targetSource, "p.id = t.parent_id")}},
		targetLeaf: {Class: RowSecurityLink, Unkeyed: true, TargetOnly: true, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 300,
			Parents: from{rowOf(targetMiddle, "p.id = t.source_id")},
			Targets: from{secondProjectOf(rowOf(targetMiddle, "p.id = t.parent_id"))}},
	}
}

func openTargetOnlyStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), targetOnlyClasses()
	changeRow(t, database, `create table target_only_source (id int primary key, project_key text);
		create table target_only_middle (id int primary key, parent_id int, source_id int, project_key text, owner text, parties text[]);
		create table target_only_leaf (id int primary key, parent_id int, source_id int)`)
	names := []string{targetSource, targetMiddle, targetLeaf}
	statements, err := rowSecuritySQL(classes, names)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	for _, name := range names[1:] {
		if statements.Policies[name] != "" {
			t.Errorf("target-only %s takes the policy %q", name, statements.Policies[name])
		}
	}
	changeRow(t, database, `insert into target_only_source values (1, 'ALPHA'), (2, 'OTHER');
		insert into target_only_middle (id, parent_id, source_id, project_key, owner, parties)
			values (1, 1, 2, 'OLD', 'old-owner', '{old-party}'), (2, 2, 1, 'OLD', 'old-owner', '{old-party}');
		insert into target_only_leaf (id, parent_id, source_id) values (1, 1, 2), (2, 2, 1)`)
	return database, classes
}

// targetOnlySource answers each row without the columns that a target-only table keeps.
func targetOnlySource(t *testing.T, q Queryer, classes RowSecurityList, name string) string {
	t.Helper()
	var kept []string
	for _, column := range rowSecurityStoredColumns(classes, name) {
		kept = append(kept, column.Name)
	}
	var held string
	if err := q.QueryRow(t.Context(), "select jsonb_agg(to_jsonb(t) - $1::text[] order by id)::text from "+name+" t", kept).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// targetOnlyProblems compares the stored targets with the expected ones, and every other column with what before holds.
func targetOnlyProblems(t *testing.T, q Queryer, classes RowSecurityList, before map[string]string, project string) []string {
	t.Helper()
	var problems []string
	for _, name := range []string{targetMiddle, targetLeaf} {
		keys, err := RowSecurityExpectedKeys(targetOnlyClasses(), name)
		if err != nil {
			t.Fatal(err)
		}
		var mismatched int
		var targets string
		if err := q.QueryRow(t.Context(), "select count(*) filter (where (t.target_project_keys, t.target_owner_required, t.target_parties) is distinct from "+
			"(k.key_target_project_keys, k.key_target_owner_required, k.key_target_parties)), coalesce(string_agg(coalesce(t.target_project_keys::text, '-'), ' ' order by t.id), '') from "+
			name+" t cross join lateral ("+keys+") k").Scan(&mismatched, &targets); err != nil {
			t.Fatal(err)
		}
		if want := "{" + project + "} {OTHER}"; mismatched != 0 || targets != want {
			problems = append(problems, fmt.Sprintf("%s holds the targets %s, %d of them unexpected, want %s", name, targets, mismatched, want))
		}
		if held := targetOnlySource(t, q, classes, name); held != before[name] {
			problems = append(problems, fmt.Sprintf("%s changed outside its targets: %s, before %s", name, held, before[name]))
		}
	}
	return problems
}

func targetOnlySources(t *testing.T, database *Store, classes RowSecurityList) map[string]string {
	t.Helper()
	return map[string]string{
		targetMiddle: targetOnlySource(t, database.Pool, classes, targetMiddle),
		targetLeaf:   targetOnlySource(t, database.Pool, classes, targetLeaf),
	}
}

func TestTargetOnlyKeysMoveThroughThreeTablesWithoutChangingSource(t *testing.T) {
	t.Parallel()
	database, classes := openTargetOnlyStore(t)
	before := targetOnlySources(t, database, classes)
	require := func(when string, q Queryer, project string) {
		t.Helper()
		for _, problem := range targetOnlyProblems(t, q, classes, before, project) {
			t.Errorf("%s: %s", when, problem)
		}
	}
	require("after the inserts", database.Pool, "ALPHA")

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `update target_only_source set project_key = 'BETA' where id = 1`); err != nil {
		t.Fatal(err)
	}
	require("inside the moving transaction", tx, "BETA")
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	require("after the move rolls back", database.Pool, "ALPHA")
	changeRow(t, database, `update target_only_source set project_key = 'BETA' where id = 1`)
	require("after the move commits", database.Pool, "BETA")

	changeRow(t, database, `alter table target_only_source disable trigger user; update target_only_source set project_key = 'GAMMA' where id = 1`)
	if err := classes.copyKeys(t.Context(), database.Pool, targetSource, map[string]any{"id": 1}); err != nil {
		t.Fatal(err)
	}
	require("after CopyKeys", database.Pool, "GAMMA")

	for _, name := range []string{targetMiddle, targetLeaf} {
		changeRow(t, database, "alter table "+name+" disable trigger user; update "+name+" set target_project_keys = null; alter table "+name+" enable trigger user")
		fill, err := classes.fillStatement(name)
		if err != nil {
			t.Fatal(err)
		}
		var filled int
		if err := database.Pool.QueryRow(t.Context(), fill, "(0,0)", "(4294967295,0)").Scan(&filled); err != nil || filled != 2 {
			t.Errorf("the fill of %s changed %d rows (%v), want 2", name, filled, err)
		}
	}
	require("after the fills", database.Pool, "GAMMA")
}

func TestATargetOnlyTableIsStillUnfinished(t *testing.T) {
	t.Parallel()
	database, classes := openTargetOnlyStore(t)
	for _, name := range []string{targetMiddle, targetLeaf} {
		if !classes[name].Unkeyed {
			t.Errorf("target-only %s counts as keyed", name)
		}
		if _, _, complete := RowSecurityKeyCheck(classes, name); complete {
			t.Errorf("target-only %s has a complete-key check", name)
		}
		if _, err := RowSecurityMetadataFor(classes, name); err == nil {
			t.Errorf("target-only %s has the metadata that activation reads", name)
		}
		var secured bool
		if err := database.Pool.QueryRow(t.Context(), `select c.relrowsecurity or exists (select from pg_policy p where p.polrelid = c.oid)
			from pg_class c where c.oid = $1::regclass`, name).Scan(&secured); err != nil || secured {
			t.Errorf("target-only %s has row security (%v)", name, err)
		}
	}
	middle := classes[targetMiddle]
	middle.Targets = from{rowOf(targetSource, "p.id = t.parent_id and t.owner is not null")}
	classes[targetMiddle] = middle
	if _, err := classes.stampSQL(targetMiddle); err == nil || !strings.Contains(err.Error(), "uses its source column owner") {
		t.Errorf("a target-only stamp that reads its row's owner answers %v", err)
	}
}

func TestTargetOnlyProofDetectsAMissingMiddleAndSourceWrites(t *testing.T) {
	t.Parallel()
	for _, control := range []struct{ name, want string }{
		{"middle without its target state", targetLeaf + " holds the targets {ALPHA}"},
		{"stamp that writes the source", targetMiddle + " changed outside its targets"},
		{"copy that writes the source", targetMiddle + " changed outside its targets"},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			database, classes := openTargetOnlyStore(t)
			before := targetOnlySources(t, database, classes)
			if strings.HasPrefix(control.name, "middle") {
				middle := classes[targetMiddle]
				middle.TargetOnly = false
				classes[targetMiddle] = middle
				changeRow(t, database, `drop trigger zz_row_security_propagate on target_only_source; drop trigger zz_row_security_propagate on target_only_middle`)
				for _, parent := range []string{targetSource, targetMiddle} {
					propagation, err := classes.propagateSQL(parent, []string{targetSource, targetLeaf})
					if err != nil {
						t.Fatal(err)
					}
					if propagation != "" {
						changeRow(t, database, propagation)
					}
				}
			} else {
				stamp, err := classes.stampSQL(targetMiddle)
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, strings.Replace(stamp, "return new;", "new.project_key := 'FORGED'; return new;", 1))
			}
			if strings.HasPrefix(control.name, "copy") {
				changeRow(t, database, `alter table target_only_source disable trigger user; update target_only_source set project_key = 'BETA' where id = 1`)
				if err := classes.copyKeys(t.Context(), database.Pool, targetSource, map[string]any{"id": 1}); err != nil {
					t.Fatal(err)
				}
			} else {
				changeRow(t, database, `update target_only_source set project_key = 'BETA' where id = 1`)
			}
			problems := targetOnlyProblems(t, database.Pool, targetOnlyClasses(), before, "BETA")
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, control.want) }) {
				t.Errorf("the comparison finds %v, want %q", problems, control.want)
			}
		})
	}
}
