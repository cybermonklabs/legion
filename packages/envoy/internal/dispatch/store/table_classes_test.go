package store

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type statedRelation struct {
	Name                        string
	View, ReadsAsker, Partition bool
}

func readStatedRelations(t *testing.T, database *Store) map[string]statedRelation {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select case when n.nspname = 'public' then '' else n.nspname || '.' end || c.relname, c.relkind in ('v', 'm'),
			coalesce((select bool_or(option_value::boolean) from pg_options_to_table(c.reloptions) where option_name = 'security_invoker'), false),
			c.relispartition
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_' and c.relkind in ('r', 'p', 'v', 'm', 'f')
			and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`)
	if err != nil {
		t.Fatalf("read the tables and views of the schema: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[statedRelation])
	if err != nil {
		t.Fatalf("read the tables and views of the schema: %v", err)
	}
	relations := make(map[string]statedRelation, len(read))
	for _, relation := range read {
		relations[relation.Name] = relation
	}
	return relations
}

func classProblems(stated string, relations map[string]statedRelation) []string {
	classes := []string{"project", "owned", "link", "server", "none", "asker", "open"}
	areas := []string{"issues", "content", "repositories", "operations"}
	var problems, names []string
	for line := range strings.Lines(stated) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		words := strings.Fields(line)
		if len(words) != 3 || !slices.Contains(classes, words[1]) || !slices.Contains(areas, words[2]) {
			problems = append(problems, fmt.Sprintf("table_classes.txt has the line %q: write a name, one of the classes %v and one of the areas %v", line, classes, areas))
			continue
		}
		name, class := words[0], words[1]
		names = append(names, name)
		relation, made := relations[name]
		switch {
		case !made:
			problems = append(problems, fmt.Sprintf("table_classes.txt names %s, which the schema does not have: take the line out", name))
		case class == "asker" && !relation.ReadsAsker:
			problems = append(problems, fmt.Sprintf("table_classes.txt says that %s reads as the asker, and it is no view with security_invoker: "+
				"set that in its migration, or write open", name))
		case relation.View && class != "asker" && class != "open":
			problems = append(problems, fmt.Sprintf("table_classes.txt gives the view %s the class %s: a view stores no rows, so write asker or open", name, class))
		}
	}
	if !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != len(names) {
		problems = append(problems, "table_classes.txt names a table twice or out of order: keep the lines sorted by name")
	}
	for _, name := range slices.Sorted(maps.Keys(relations)) {
		if !slices.Contains(names, name) {
			problems = append(problems, fmt.Sprintf("%[1]s has no line in packages/envoy/internal/dispatch/store/table_classes.txt. "+
				"A person will be able to make a project private, and everybody could still read that project's rows in %[1]s. "+
				"Add the line \"%[1]s <class> <area>\"; the head of the file says what the words mean. "+
				"If you do not know the class, write \"%[1]s open content\", which passes, and say so in a comment on #14294.", name))
		}
	}
	return problems
}

func withClassLines(stated string, lines ...string) string {
	byName := map[string]string{}
	for line := range strings.Lines(stated + "\n" + strings.Join(lines, "\n")) {
		if words := strings.Fields(line); len(words) != 0 && !strings.HasPrefix(words[0], "#") {
			byName[words[0]] = strings.Join(words, " ")
		}
	}
	var listed strings.Builder
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		listed.WriteString(byName[name] + "\n")
	}
	return listed.String()
}

func TestEveryTableStatesItsClass(t *testing.T) {
	t.Parallel()
	read, err := os.ReadFile("table_classes.txt")
	if err != nil {
		t.Fatal(err)
	}
	stated := string(read)
	database := openTestStore(t)
	for _, problem := range classProblems(stated, readStatedRelations(t, database)) {
		t.Error(problem)
	}
	if t.Failed() {
		return
	}

	if _, err := database.Pool.Exec(t.Context(), `create schema class_control;
		create table class_control.added (id bigint);
		create view class_control.viewed as select id from class_control.added`); err != nil {
		t.Fatal(err)
	}
	relations := readStatedRelations(t, database)
	relations["zzz_archive"] = statedRelation{Name: "zzz_archive"}
	stated = strings.TrimRight(stated, "\n") + "\nzzz_archive server content"
	for _, control := range []struct {
		name        string
		added, want []string
	}{
		{"a table and a view of another schema without a line", nil, []string{"class_control.added has no line", "class_control.viewed has no line"}},
		{"open passes", []string{"class_control.added open content", "class_control.viewed open content"}, nil},
		{"a line for a table that is gone", []string{"class_control.added none issues", "class_control.gone none issues", "class_control.viewed open content"}, []string{"names class_control.gone, which the schema does not have"}},
		{"a view that reads as its owner", []string{"class_control.added none issues", "class_control.viewed asker content"}, []string{"class_control.viewed reads as the asker, and it is no view with security_invoker"}},
		{"a word that is no class", []string{"class_control.added private content", "class_control.viewed open content"}, []string{`the line "class_control.added private content"`, "class_control.added has no line"}},
	} {
		problems := classProblems(withClassLines(stated, control.added...), relations)
		if len(problems) != len(control.want) {
			t.Errorf("control, %s: %d problems %q, want %d", control.name, len(problems), problems, len(control.want))
			continue
		}
		for index, want := range control.want {
			if !strings.Contains(problems[index], want) {
				t.Errorf("control, %s: the problem reads %q, want %q in it", control.name, problems[index], want)
			}
		}
	}
}
