//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const stampGuardCandidateRows = `select row_number() over () as fixture_id, kinds.kind, ids.id, numbers.n, flags.flag, row_values.row, source_states.source_present
	from (values ('comment'::text), ('a'), ('b'), ('session'), ('a and b'), ('c''d'), ('case and end or between ''x'''), ('other'), (null)) kinds(kind)
	cross join (values ('1'::text), ('2'), ('missing'), (null)) ids(id)
	cross join (values (null::integer), (-1), (0), (1), (3), (4), (5)) numbers(n)
	cross join (values (true), (false), (null::boolean)) flags(flag)
	cross join (values (null::integer), (1), (2)) row_values(row)
	cross join (values (true), (false)) source_states(source_present)`

func TestStampSourceGuardsKeepTheirPredicate(t *testing.T) {
	database := openTestStore(t)
	for _, test := range []struct {
		name, on, guard string
	}{
		{"kind", "t.kind = 'comment' and p.id::text = t.id", "t.kind = 'comment'"},
		{"quoted strings", "t.kind in ('a and b', 'c''d') and (p.id = t.id or p.other = t.id)", "t.kind in ('a and b', 'c''d')"},
		{"quoted keywords", "t.kind = 'case and end or between ''x''' and p.id = t.id", "t.kind = 'case and end or between ''x'''"},
		{"between", "t.n between 1 and 4 and p.id = t.id", "t.n between 1 and 4"},
		{"case", "case when t.flag then t.n > 0 and t.n < 4 else false end and p.id = t.id", "case when t.flag then t.n > 0 and t.n < 4 else false end"},
		{"outer or", "t.kind = 'a' or t.kind = 'b' and p.id = t.id", "true"},
		{"nested mixed and", "t.kind = 'comment' and (t.flag and (p.id = t.id or p.other = t.id))", "t.kind = 'comment'"},
		{"nested child and", "(t.flag and (t.n between 1 and 4)) and p.id = t.id", "t.flag and (t.n between 1 and 4)"},
		{"subquery", "t.kind = 'session' and p.id = t.id and not exists (select from source_nodes node where node.id = t.id)", "t.kind = 'session'"},
		{"column named row", "p.row = t.row and t.flag", "t.flag"},
	} {
		t.Run(test.name, func(t *testing.T) {
			when, join, err := splitStampSource(test.on)
			if err != nil {
				t.Fatal(err)
			}
			var wrongGuards, acceptedGuards int
			if err := database.Pool.QueryRow(t.Context(), "with t as ("+stampGuardCandidateRows+") select count(*) filter (where ("+when+") is distinct from ("+test.guard+")), count(*) filter (where ("+when+") is true) from t").Scan(&wrongGuards, &acceptedGuards); err != nil {
				t.Fatalf("evaluate the child guard without a source relation: %v", err)
			}
			if wrongGuards != 0 || acceptedGuards == 0 {
				t.Errorf("child-only guard differs on %d rows and accepts %d rows", wrongGuards, acceptedGuards)
			}
			counts := stampPredicateDifferences(t, database, test.on, when, join)
			if counts.truth != 0 || counts.matches != 0 {
				t.Errorf("original and decomposed predicates differ on %d truth values and %d source-row sets", counts.truth, counts.matches)
			}
			if counts.trueRows == 0 || counts.falseRows == 0 || counts.nullRows == 0 || counts.absent == 0 || counts.present == 0 {
				t.Errorf("incomplete truth table: %+v", counts)
			}
			missing := stampPredicateDifferences(t, database, test.on, when, "true")
			if missing.truth == 0 || missing.matches == 0 {
				t.Errorf("discarding the source conjunction was not detected: %+v", missing)
			}
		})
	}
	for _, on := range []string{`p."id" = t.id`, "p.id = t.id -- tail", "p.id = $tag$x$tag$", "p.id = t.id /* tail */", "p.id = t.id; select 1", "p.id = (t.id", "p.id = 'unterminated"} {
		if _, _, err := splitStampSource(on); err == nil {
			t.Errorf("unsupported condition %q was accepted", on)
		}
	}
}

func TestAStampReadsASourceOnlyWhereItsRowNamesOne(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ on, when string }{
		{"p.id = t.ask_id", "(t.ask_id) is not null"},
		{"p.id = t.artifact_id and p.session_id is null", "(t.artifact_id) is not null"},
		{"t.kind = 'comment' and p.id::text = t.item_id", "(t.kind = 'comment') and (t.item_id) is not null"},
		{"p.key = t.recovery -> 'answer' ->> 'project'", "(t.recovery -> 'answer' ->> 'project') is not null"},
		{"p.id = (t.payload ->> 'session_id')", "((t.payload ->> 'session_id')) is not null"},
		{"p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')", "(coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) is not null"},
		{"p.repo = t.repo and p.run_id = t.run_id", "(t.repo) is not null and (t.run_id) is not null"},
		{"p.ref_key = t.item_id or p.id::text = t.item_id", "true"},
		{"p.key = any(t.issues)", "true"},
		{"p.number = (select max(newest.number) from artifact_versions newest where newest.artifact_id = t.id)", "true"},
	} {
		when, join, err := splitStampSource(test.on)
		if err != nil {
			t.Fatal(err)
		}
		if got := namesSource(when, join); got != test.when {
			t.Errorf("a source on %q is read where %s, want %s", test.on, got, test.when)
		}
	}
}

type stampPredicateCounts struct {
	truth, matches, trueRows, falseRows, nullRows, absent, present int
}

func stampPredicateDifferences(t *testing.T, database *Store, original, when, join string) stampPredicateCounts {
	t.Helper()
	query := `with t as (` + stampGuardCandidateRows + `),
	candidate_sources(slot,id,other,row) as (values (1,'1'::text,'2'::text,1),(2,'2','1',2),(3,null,null,null)),
	source_nodes(id) as (values ('1'::text)),
	truth as (
		select (` + original + `) as original_value, ((` + when + `) and (` + join + `)) as split_value
		from t left join lateral (select * from candidate_sources where t.source_present) p on true
	), selected as (
		select t.source_present,
			array(select p.slot from candidate_sources p where t.source_present and (` + original + `) order by p.slot) as original_rows,
			case when (` + when + `) then array(select p.slot from candidate_sources p where t.source_present and (` + join + `) order by p.slot)
				else '{}'::integer[] end as split_rows
		from t
	)
	select (select count(*) from truth where original_value is distinct from split_value),
		count(*) filter (where original_rows is distinct from split_rows),
		(select count(*) from truth where original_value is true),
		(select count(*) from truth where original_value is false),
		(select count(*) from truth where original_value is null),
		count(*) filter (where not source_present and cardinality(original_rows)=0),
		count(*) filter (where source_present and cardinality(original_rows)>0)
	from selected`
	var result stampPredicateCounts
	if err := database.Pool.QueryRow(t.Context(), query).Scan(&result.truth, &result.matches, &result.trueRows, &result.falseRows, &result.nullRows, &result.absent, &result.present); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestEveryRegisteredStampSourceGuardReadsOnlyItsChild(t *testing.T) {
	classes := withGraphTables()
	count := 0
	for name := range classes {
		for _, source := range classes.stampSources(name) {
			when, join, err := splitStampSource(source.On)
			if err != nil {
				t.Fatalf("%s -> %s: %v", name, source.Table, err)
			}
			if _, err := pgquery.Parse("select 1 where (" + when + ") and (" + join + ")"); err != nil {
				t.Fatalf("%s -> %s guard %s join %s: %v", name, source.Table, when, join, err)
			}
			guard, err := pgquery.Parse("select 1 where " + when)
			if err != nil {
				t.Fatal(err)
			}
			relations := map[string]bool{}
			addRelations(guard.ProtoReflect(), relations)
			if len(relations) != 0 {
				t.Errorf("%s -> %s child guard reads relations %v", name, source.Table, relations)
			}
			if columns, err := columnsRead(when, "p"); err != nil || len(columns) != 0 || strings.Contains(strings.ToLower(when), "select ") {
				t.Errorf("%s -> %s child guard reads a source: %s (%v)", name, source.Table, when, err)
			}
			count++
		}
	}
	if count == 0 {
		t.Fatal("the registry has no stamp sources")
	}
}

func TestInsertSourcesUseOneNativeOrderAndOwnTheirColumns(t *testing.T) {
	classes := RowSecurityList{
		"projects":    {Class: RowSecurityProject, FixedKeys: "immutable", KeyOrder: []string{"key"}, LockOrder: 20},
		"comments":    {Class: RowSecurityOwned, KeyOrder: []string{"created_at", "id"}, LockOrder: 500},
		"graph_nodes": {Class: RowSecurityOwned, KeyOrder: []string{"kind", "id"}, LockOrder: 10000},
		"child": {Class: RowSecurityLink, Parents: from{rowOf("graph_nodes", "p.kind = t.kind and p.id = t.id")}, Targets: from{
			rowOf("projects", "p.key = t.project"), copiedRowOf(rowOf("comments", "t.kind = 'comment' and p.id = t.id")), secondProjectOf(rowOf("comments", "t.kind = 'comment' and p.id = t.id")),
		}},
	}
	sources, err := RowSecurityInsertSources(classes, "child")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 || sources[0].Table != "comments" || sources[1].Table != "graph_nodes" || !slices.Equal(sources[0].KeyColumns, []string{"created_at", "id"}) {
		t.Fatalf("insert sources: %#v", sources)
	}
	if sources[0].LockOrder != 500 {
		t.Errorf("comment source rank %d, want 500", sources[0].LockOrder)
	}
	sources[0].KeyColumns[0] = "changed"
	if classes["comments"].KeyOrder[0] != "created_at" {
		t.Fatal("the caller changed the registry's ordering columns")
	}
	for _, missing := range []string{"table", "order", "rank"} {
		broken := maps.Clone(classes)
		name := "child"
		switch missing {
		case "table":
			name = "absent"
		case "order":
			table := broken["comments"]
			table.KeyOrder = nil
			broken["comments"] = table
		case "rank":
			table := broken["comments"]
			table.LockOrder = 0
			broken["comments"] = table
		}
		if _, err := RowSecurityInsertSources(broken, name); err == nil {
			t.Errorf("missing %s metadata was accepted", missing)
		}
	}
}

func TestNamedSessionKeepsTextPayloadAndFallbackConditions(t *testing.T) {
	for _, test := range []struct{ table, on, id string }{
		{"agent_sessions", "p.id = t.session_id", "t.session_id"},
		{"agent_sessions", "t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')", "(t.payload ->> 'session_id')"},
		{"graph_nodes", "p.kind = case t.kind when 'lens_block' then 'block' else t.kind end and p.id = t.id", "t.id"},
		{"agent_sessions", "t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)", "t.from_id"},
	} {
		named, id, err := namedSession(rowOf(test.table, test.on))
		if err != nil {
			t.Fatal(err)
		}
		if id != test.id || !strings.Contains(named, test.id+" is not null") {
			t.Errorf("session %q under %q, want %q", id, named, test.id)
		}
		if _, err := pgquery.Parse("select 1 where " + named); err != nil {
			t.Fatal(err)
		}
	}
	for _, on := range []string{"p.id = lower(t.session_id)", "p.id = t.session_id::text", "p.id = t.a || t.b", "p.id = t.session_id and p.other = t.other"} {
		if _, _, err := namedSession(rowOf("agent_sessions", on)); err == nil {
			t.Errorf("unsupported session identity %q was accepted", on)
		}
	}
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
