package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const questionMapRevisionsVersion = 20261203165018

var questionMapTriggerTables = []string{
	"artifact_versions", "artifacts", "asks", "comments", "document_blocks",
	"graph_nodes", "graph_tuples", "project_access", "projects",
}

func questionMapTriggerVersion(i int) int {
	return questionMapRevisionsVersion + 1 + i
}

const questionMapRevisionsFirstTextFile = "storetest/testdata/20261203165018_question_map_revisions.e46dcf5c.up.sql"

func upFileOf(set fs.FS, version int) (string, bool) {
	names, err := fs.Glob(set, fmt.Sprintf("migrations/%d_*.up.sql", version))
	if err != nil || len(names) != 1 {
		return "", false
	}
	return strings.TrimPrefix(names[0], "migrations/"), true
}

func questionMapUpFile(t *testing.T, version int) string {
	t.Helper()
	name, ok := upFileOf(migrationFiles, version)
	if !ok {
		t.Fatalf("the embedded migrations hold no single forward migration of version %d", version)
	}
	return name
}

type questionMapTrigger struct {
	table, definition string
}

func parsedStatements(sql string) ([]*pg_query.RawStmt, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	return tree.GetStmts(), nil
}

func triggerDefinition(s *pg_query.CreateTrigStmt) (string, error) {
	plain := proto.Clone(s).(*pg_query.CreateTrigStmt)
	plain.Replace = false
	return pgquery.Deparse(&pg_query.ParseResult{Stmts: []*pg_query.RawStmt{
		{Stmt: &pg_query.Node{Node: &pg_query.Node_CreateTrigStmt{CreateTrigStmt: plain}}},
	}})
}

func questionMapTriggersOfFirstText(first string) (map[string]questionMapTrigger, error) {
	statements, err := parsedStatements(first)
	if err != nil {
		return nil, fmt.Errorf("parse e46dcf5c's text: %w", err)
	}
	triggers := map[string]questionMapTrigger{}
	for _, statement := range statements {
		created := statement.GetStmt().GetCreateTrigStmt()
		if created == nil || !slices.Contains(questionMapTriggerTables, created.GetRelation().GetRelname()) {
			continue
		}
		definition, err := triggerDefinition(created)
		if err != nil {
			return nil, fmt.Errorf("deparse e46dcf5c's trigger %s: %w", created.GetTrigname(), err)
		}
		triggers[created.GetTrigname()] = questionMapTrigger{table: created.GetRelation().GetRelname(), definition: definition}
	}
	return triggers, nil
}

func triggerChange(node *pg_query.Node) string {
	switch {
	case node.GetCreateTrigStmt() != nil:
		created := node.GetCreateTrigStmt()
		return fmt.Sprintf("creates or replaces the trigger %s on %s", created.GetTrigname(), created.GetRelation().GetRelname())
	case node.GetDropStmt().GetRemoveType() == pg_query.ObjectType_OBJECT_TRIGGER:
		return "drops a trigger"
	case node.GetRenameStmt().GetRenameType() == pg_query.ObjectType_OBJECT_TRIGGER:
		renamed := node.GetRenameStmt()
		return fmt.Sprintf("renames the trigger %s on %s", renamed.GetSubname(), renamed.GetRelation().GetRelname())
	case node.GetAlterObjectDependsStmt().GetObjectType() == pg_query.ObjectType_OBJECT_TRIGGER:
		return "ties a trigger to an extension"
	}
	for _, command := range node.GetAlterTableStmt().GetCmds() {
		switch command.GetAlterTableCmd().GetSubtype() {
		case pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig,
			pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_DisableTrig,
			pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll,
			pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser:
			return fmt.Sprintf("enables or disables a trigger of %s", node.GetAlterTableStmt().GetRelation().GetRelname())
		}
	}
	return ""
}

func addRelations(m protoreflect.Message, into map[string]bool) {
	if relation, ok := m.Interface().(*pg_query.RangeVar); ok {
		into[relation.GetRelname()] = true
	}
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.IsList() && field.Message() != nil:
			for i := range value.List().Len() {
				addRelations(value.List().Get(i).Message(), into)
			}
		case field.Message() != nil && !field.IsMap():
			addRelations(value.Message(), into)
		}
		return true
	})
}

func amongTheNine(names []string) []string {
	var among []string
	for _, table := range questionMapTriggerTables {
		if slices.Contains(names, table) {
			among = append(among, table)
		}
	}
	return among
}

func questionMapTriggerSplitProblems(set fs.FS, first string) []string {
	var problems []string
	read := func(version int, holds string) (string, string, []*pg_query.RawStmt, bool) {
		name, ok := upFileOf(set, version)
		if !ok {
			problems = append(problems, fmt.Sprintf("the set holds no single forward migration of version %d, which must hold %s", version, holds))
			return "", "", nil, false
		}
		text, err := fs.ReadFile(set, "migrations/"+name)
		if err != nil {
			problems = append(problems, fmt.Sprintf("read %s: %v", name, err))
			return "", "", nil, false
		}
		statements, err := parsedStatements(string(text))
		if err != nil {
			problems = append(problems, fmt.Sprintf("parse %s: %v", name, err))
			return "", "", nil, false
		}
		return name, string(text), statements, true
	}

	if name, _, statements, ok := read(questionMapRevisionsVersion, "the question map's revision tables and functions"); ok {
		for _, statement := range statements {
			if change := triggerChange(statement.GetStmt()); change != "" {
				problems = append(problems, fmt.Sprintf("%s %s, and it must leave every trigger to the migrations of their own tables", name, change))
			}
		}
	}

	wanted, err := questionMapTriggersOfFirstText(first)
	if err != nil {
		return append(problems, err.Error())
	}
	created := map[string]questionMapTrigger{}
	createdBy := map[string]string{}
	for i, table := range questionMapTriggerTables {
		version := questionMapTriggerVersion(i)
		name, text, statements, ok := read(version, "the triggers of "+table)
		if !ok {
			continue
		}
		relations := map[string]bool{}
		for _, statement := range statements {
			addRelations(statement.GetStmt().ProtoReflect(), relations)
		}
		if named := amongTheNine(slices.Collect(maps.Keys(relations))); !slices.Equal(named, []string{table}) {
			problems = append(problems, fmt.Sprintf("%s names %s of the nine tables, want %s alone", name, strings.Join(named, " and "), table))
		}
		if touched := amongTheNine(pgmigrate.TouchedTables(text)); !slices.Equal(touched, []string{table}) {
			problems = append(problems, fmt.Sprintf("%s locks %s of the nine tables (pgmigrate.TouchedTables), want %s alone", name, strings.Join(touched, " and "), table))
		}
		for _, statement := range statements {
			trigger := statement.GetStmt().GetCreateTrigStmt()
			if trigger == nil {
				continue
			}
			if !trigger.GetReplace() {
				problems = append(problems, fmt.Sprintf("%s creates the trigger %s without `or replace`, which a database that ran e46dcf5c's text, holding it, refuses", name, trigger.GetTrigname()))
			}
			if earlier, twice := createdBy[trigger.GetTrigname()]; twice {
				problems = append(problems, fmt.Sprintf("%s and %s both create the trigger %s", earlier, name, trigger.GetTrigname()))
			}
			definition, err := triggerDefinition(trigger)
			if err != nil {
				problems = append(problems, fmt.Sprintf("deparse %s's trigger %s: %v", name, trigger.GetTrigname(), err))
				continue
			}
			created[trigger.GetTrigname()] = questionMapTrigger{table: trigger.GetRelation().GetRelname(), definition: definition}
			createdBy[trigger.GetTrigname()] = name
		}
	}

	for _, trigger := range slices.Sorted(maps.Keys(wanted)) {
		want := wanted[trigger]
		got, ok := created[trigger]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("no trigger migration creates the trigger %s on %s, which e46dcf5c's text creates", trigger, want.table))
		case got != want:
			problems = append(problems, fmt.Sprintf("%s creates the trigger %s as %q, and e46dcf5c's text as %q", createdBy[trigger], trigger, got.definition, want.definition))
		}
	}
	for _, trigger := range slices.Sorted(maps.Keys(created)) {
		if _, ok := wanted[trigger]; !ok {
			problems = append(problems, fmt.Sprintf("%s creates the trigger %s on %s, which e46dcf5c's text does not create", createdBy[trigger], trigger, created[trigger].table))
		}
	}
	return problems
}

func requireAProblemNaming(t *testing.T, problems []string, words ...string) {
	t.Helper()
	for _, problem := range problems {
		holdsAll := true
		for _, word := range words {
			holdsAll = holdsAll && strings.Contains(problem, word)
		}
		if holdsAll {
			t.Logf("the check fails as it must: %s", problem)
			return
		}
	}
	t.Errorf("no problem names %q; the check answered:\n%s", words, strings.Join(problems, "\n"))
}

type questionMapStoredTrigger struct {
	table, definition, enabled string
}

func questionMapStoredTriggers(t *testing.T, ctx context.Context, database *Store, names []string) map[string]questionMapStoredTrigger {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select t.tgname::text, c.relname::text, pg_get_triggerdef(t.oid), t.tgenabled::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace and t.tgname = any($1)`, names)
	if err != nil {
		t.Fatalf("read the question map's triggers: %v", err)
	}
	defer rows.Close()
	stored := map[string]questionMapStoredTrigger{}
	for rows.Next() {
		var name string
		var trigger questionMapStoredTrigger
		if err := rows.Scan(&name, &trigger.table, &trigger.definition, &trigger.enabled); err != nil {
			t.Fatalf("read a question map trigger: %v", err)
		}
		stored[name] = trigger
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the question map's triggers: %v", err)
	}
	return stored
}

func requireTheTriggersOf(t *testing.T, which string, database map[string]questionMapStoredTrigger, whose string, want map[string]questionMapStoredTrigger) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		got, ok := database[name]
		switch {
		case !ok:
			t.Errorf("%s holds no trigger %s, which %s holds as %q", which, name, whose, want[name].definition)
		case got != want[name]:
			t.Errorf("%s holds the trigger %s as %+v, and %s as %+v", which, name, got, whose, want[name])
		}
	}
}

func questionMapFirstText(t *testing.T) (string, map[string]questionMapTrigger) {
	t.Helper()
	first, err := os.ReadFile(questionMapRevisionsFirstTextFile)
	if err != nil {
		t.Fatalf("read e46dcf5c's text: %v", err)
	}
	wanted, err := questionMapTriggersOfFirstText(string(first))
	if err != nil {
		t.Fatal(err)
	}
	if len(wanted) != 21 {
		t.Fatalf("e46dcf5c's text creates %d triggers on the nine tables, want the twenty-one its header names", len(wanted))
	}
	return string(first), wanted
}

// TestTheQuestionMapRevisionTriggersAreOneMigrationForEachTable checks that each of the nine tables gets the question
// map's triggers in a migration of its own, and that a set that merges two of them, drops one of the twenty-one triggers
// or creates one in 20261203165018 fails naming it.
func TestTheQuestionMapRevisionTriggersAreOneMigrationForEachTable(t *testing.T) {
	t.Parallel()
	first, _ := questionMapFirstText(t)

	if problems := questionMapTriggerSplitProblems(migrationFiles, first); len(problems) != 0 {
		t.Errorf("the embedded migrations break the split of the question map's triggers:\n%s", strings.Join(problems, "\n"))
	}

	lastTriggerVersion := questionMapTriggerVersion(len(questionMapTriggerTables) - 1)
	t.Run("a set whose one migration creates the triggers of project_access and projects fails naming both", func(t *testing.T) {
		set := migrationsThrough(t, lastTriggerVersion)
		access := questionMapUpFile(t, questionMapTriggerVersion(slices.Index(questionMapTriggerTables, "project_access")))
		projects := questionMapUpFile(t, questionMapTriggerVersion(slices.Index(questionMapTriggerTables, "projects")))
		merged := string(set["migrations/"+access].Data) + "\n" + string(set["migrations/"+projects].Data)
		set["migrations/"+access] = &fstest.MapFile{Data: []byte(merged)}
		stem := strings.TrimSuffix(projects, ".up.sql")
		for _, suffix := range []string{".up.sql", ".down.sql"} {
			delete(set, "migrations/"+stem+suffix)
		}
		requireAProblemNaming(t, questionMapTriggerSplitProblems(set, first), access, "project_access and projects")
	})
	t.Run("a set from which one of the twenty-one triggers is missing fails naming it", func(t *testing.T) {
		set := migrationsThrough(t, lastTriggerVersion)
		tuples := "migrations/" + questionMapUpFile(t, questionMapTriggerVersion(slices.Index(questionMapTriggerTables, "graph_tuples")))
		text := string(set[tuples].Data)
		start := strings.Index(text, "create or replace trigger graph_tuples_question_revisions_changed ")
		end := strings.Index(text[max(start, 0):], ";\n")
		if start < 0 || end < 0 {
			t.Fatalf("%s holds no statement creating graph_tuples_question_revisions_changed to take out", tuples)
		}
		set[tuples] = &fstest.MapFile{Data: []byte(text[:start] + text[start+end+2:])}
		requireAProblemNaming(t, questionMapTriggerSplitProblems(set, first), "graph_tuples_question_revisions_changed", "no trigger migration creates")
	})
	t.Run("a set whose 20261203165018 creates a trigger fails naming it", func(t *testing.T) {
		set := migrationsThrough(t, lastTriggerVersion)
		revisions := questionMapUpFile(t, questionMapRevisionsVersion)
		text := string(set["migrations/"+revisions].Data) + "\ncreate trigger projects_question_revisions_changed after update on projects\n  for each row execute function projects_question_revisions();\n"
		set["migrations/"+revisions] = &fstest.MapFile{Data: []byte(text)}
		requireAProblemNaming(t, questionMapTriggerSplitProblems(set, first), revisions, "projects_question_revisions_changed on projects")
	})
}

// TestADatabaseThatRanTheFirstQuestionMapTextHoldsTheHeadsTriggers checks that a database that ran e46dcf5c's text of
// 20261203165018 holds the head's question map triggers, each on its table, before and after it is migrated to the head.
func TestADatabaseThatRanTheFirstQuestionMapTextHoldsTheHeadsTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, wanted := questionMapFirstText(t)
	names := slices.Sorted(maps.Keys(wanted))
	firstText := openMigratedTestStore(t, migrationBefore(t, questionMapRevisionsVersion))
	firstSet := migrationsThrough(t, questionMapRevisionsVersion)
	firstSet["migrations/"+questionMapUpFile(t, questionMapRevisionsVersion)] = &fstest.MapFile{Data: []byte(first)}
	if err := firstText.MigrateSet(ctx, firstSet); err != nil {
		t.Fatalf("migrate through 20261203165018 with e46dcf5c's text: %v", err)
	}
	head := questionMapStoredTriggers(t, ctx, OpenLatestMigratedTestStore(t), names)
	for _, name := range names {
		if got, ok := head[name]; !ok || got.table != wanted[name].table {
			t.Errorf("the head's database holds the trigger %s on %q, want it on %s", name, got.table, wanted[name].table)
		}
	}
	split := questionMapStoredTriggers(t, ctx, openMigratedTestStore(t, questionMapTriggerVersion(len(questionMapTriggerTables)-1)), names)
	requireTheTriggersOf(t, "a database that ran e46dcf5c's text", questionMapStoredTriggers(t, ctx, firstText, names), "a database that ran the nine migrations", split)
	if err := firstText.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database that ran e46dcf5c's text as the next release's boot does: %v", err)
	}
	requireTheTriggersOf(t, "that database migrated to the head", questionMapStoredTriggers(t, ctx, firstText, names), "the head's database", head)
}

// TestEachQuestionMapTriggerMigrationLocksItsOwnTableAlone checks that each of the nine trigger migrations, applied in
// order on a database at 20261203165018, holds just before its commit ShareRowExclusiveLock on its own table and no
// relation lock on the other eight.
func TestEachQuestionMapTriggerMigrationLocksItsOwnTableAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	locks := openMigratedTestStore(t, questionMapRevisionsVersion)
	for i, table := range questionMapTriggerTables {
		name := questionMapUpFile(t, questionMapTriggerVersion(i))
		text, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		tx, err := locks.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", name, err)
		}
		if _, err := tx.Exec(ctx, string(text)); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %s: %v", name, err)
		}
		rows, err := tx.Query(ctx, `
			select c.relname::text, l.mode from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = pg_backend_pid() and l.locktype = 'relation'
			  and c.relnamespace = current_schema()::regnamespace and c.relname = any($1)
			order by 1, 2`, questionMapTriggerTables)
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("read %s's locks: %v", name, err)
		}
		held := map[string][]string{}
		for rows.Next() {
			var relation, mode string
			if err := rows.Scan(&relation, &mode); err != nil {
				rows.Close()
				_ = tx.Rollback(ctx)
				t.Fatalf("read a lock of %s: %v", name, err)
			}
			held[relation] = append(held[relation], mode)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("read %s's locks: %v", name, err)
		}
		if tables := slices.Sorted(maps.Keys(held)); !slices.Equal(tables, []string{table}) || !slices.Contains(held[table], "ShareRowExclusiveLock") {
			t.Errorf("%s holds, just before its commit, the relation locks %v on the nine tables, want ShareRowExclusiveLock on %s alone", name, held, table)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
}
