package sourcetest

import (
	"fmt"
	"testing"
)

func TestOrderedWritesDistinguishScalarKeysFromPerRowBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, sql string
		ordered   bool
	}{
		{"literal key", `update events set payload = '{}' where id = 42`, true},
		{"parameter key", `delete from events where id = $1`, true},
		{"scalar sequence value", `update events set payload = '{}' where id = (select currval(pg_get_serial_sequence('events', 'id')))`, true},
		{"scalar bound beside joined rows", `update events e set payload = review.payload from artifact_reviews review where review.id = $1 and e.id = (select currval(pg_get_serial_sequence('events', 'id')))`, true},
		{"reversed scalar equality", `delete from events e where (select $1::bigint) = e.id`, true},
		{"nested scalar expression", `update events e set payload = '{}' where e.id = (select coalesce((select $1::bigint), 42) + 1)`, true},
		{"scalar volatile call", `update events e set payload = '{}' where e.id = (select nextval('events_id_seq'))`, true},
		{"per-row volatile call", `update events e set payload = '{}' where e.id = nextval('events_id_seq')`, false},
		{"unknown per-row function", `delete from events where id = opaque($1)`, false},
		{"scalar constant filter", `delete from events where id = (select $1::bigint where $2::boolean)`, true},
		{"target correlation", `update events e set payload = '{}' where e.id = (select e.id)`, false},
		{"unqualified correlation", `delete from events where id = (select id)`, false},
		{"joined row correlation", `update events e set payload = '{}' from artifact_reviews review where e.id = (select review.event_id)`, false},
		{"nested correlation", `delete from events e where e.id = (select (select e.id))`, false},
		{"correlated scalar filter", `delete from events e where e.id = (select 42 where e.seq > 0)`, false},
		{"correlated scalar limit", `delete from events e where e.id = (select 42 limit e.seq)`, false},
		{"unproven row-reading scalar", `delete from events where id = (select max(id) from events)`, false},
		{"constant target with row reads", `delete from events where id = (select 42 from artifact_reviews limit 1)`, false},
		{"set operation", `delete from events where id = (select 41 union all select 42)`, false},
		{"values rows", `delete from events where id = (values (41), (42))`, false},
		{"CTE row source", `delete from events where id = (with chosen as (select 42) select * from chosen)`, false},
		{"per-row equality", `update events e set payload = '{}' from artifact_reviews review where e.id = review.event_id`, false},
		{"membership", `delete from events where id in (select 41 union all select 42)`, false},
		{"array membership", `delete from events where id = any($1::bigint[])`, false},
		{"scalar bound under OR", `delete from events where id = (select 42) or seq > 1`, false},
		{"unbounded update", `update events set payload = '{}'`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := ParseSQL(test.sql)
			if err != nil {
				t.Fatal(err)
			}
			if writes := Writes(tree); len(writes) != 1 || writes[0].Table != "events" {
				t.Fatalf("control must write events once, got %v", writes)
			}
			problems := OrderedWriteProblems(Statement{Path: "scalar_control.go", Function: "writeEvent", SQL: test.sql},
				map[string]bool{"events": true}, map[string][]string{"events": {"id"}})
			if got := len(problems) == 0; got != test.ordered {
				t.Errorf("ordered=%t, want %t: %v", got, test.ordered, problems)
			}
		})
	}
}

func TestOrderedWritesRequireEveryCompositeKeyScalar(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, where string
		ordered     bool
	}{
		{"complete scalar key", `from_kind = 'artifact' and from_id = (select $1::text) and to_kind = 'issue' and to_id = (select $2::text)`, true},
		{"missing key column", `from_kind = 'artifact' and from_id = (select $1::text) and to_kind = 'issue'`, false},
		{"one correlated key column", `from_kind = 'artifact' and from_id = (select $1::text) and to_kind = 'issue' and to_id = (select from_id)`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sql := `delete from refs where ` + test.where
			if _, err := ParseSQL(sql); err != nil {
				t.Fatal(err)
			}
			problems := OrderedWriteProblems(Statement{Path: "scalar_control.go", Function: "deleteRef", SQL: sql},
				map[string]bool{"refs": true}, map[string][]string{"refs": {"from_kind", "from_id", "to_kind", "to_id"}})
			if got := len(problems) == 0; got != test.ordered {
				t.Errorf("ordered=%t, want %t: %v", got, test.ordered, problems)
			}
		})
	}
}

func TestOrderedGraphNodeScansRequireExactCKeys(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, order string
		ordered     bool
	}{
		{"C keys", `n.kind collate "C", n.id collate "C"`, true},
		{"explicit ascending C keys", `n.kind collate "C" asc, n.id collate "C" asc`, true},
		{"default keys", `n.kind, n.id`, false},
		{"one default key", `n.kind collate "C", n.id`, false},
		{"another collation", `n.kind collate "C", n.id collate "default"`, false},
		{"expression key", `n.kind collate "C", (n.id || '') collate "C"`, false},
		{"nested collation", `n.kind collate "C", (n.id collate "default") collate "C"`, false},
		{"reversed keys", `n.id collate "C", n.kind collate "C"`, false},
		{"descending key", `n.kind collate "C", n.id collate "C" desc`, false},
		{"explicit null placement", `n.kind collate "C", n.id collate "C" nulls first`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sql := fmt.Sprintf(`with locked as materialized (
				select n.kind, n.id from graph_nodes n
				where n.state = 'gone' and dispatch_rule_project_writing()
				order by %s for no key update of n
			) update graph_nodes g set visibility = 'hidden'
			where g.state = 'gone' and (select count(*) from locked) >= 0`, test.order)
			if _, err := ParseSQL(sql); err != nil {
				t.Fatal(err)
			}
			problems := OrderedWriteProblems(Statement{Path: "ordered_control.go", Function: "hideNodes", SQL: sql},
				map[string]bool{"graph_nodes": true}, map[string][]string{"graph_nodes": {"kind", "id"}})
			if got := len(problems) == 0; got != test.ordered {
				t.Errorf("ordered=%t, want %t: %v", got, test.ordered, problems)
			}
		})
	}
}

func TestOrderedOtherTablesKeepTheirKeyComparators(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, table, key, order string
		ordered                 bool
	}{
		{"integer tuple sequence", "graph_tuples", "seq", "n.seq", true},
		{"tuple expression", "graph_tuples", "seq", "n.seq + 0", false},
		{"text table default", "issues", "key", "n.key", true},
		{"text table C is not an exemption", "issues", "key", `n.key collate "C"`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sql := fmt.Sprintf(`with locked as materialized (
				select n.%s from %s n where dispatch_rule_project_writing()
				order by %s for update of n
			) delete from %s where (select count(*) from locked) >= 0`, test.key, test.table, test.order, test.table)
			if _, err := ParseSQL(sql); err != nil {
				t.Fatal(err)
			}
			problems := OrderedWriteProblems(Statement{Path: "ordered_control.go", Function: "deleteRows", SQL: sql},
				map[string]bool{test.table: true}, map[string][]string{test.table: {test.key}})
			if got := len(problems) == 0; got != test.ordered {
				t.Errorf("ordered=%t, want %t: %v", got, test.ordered, problems)
			}
		})
	}
}
