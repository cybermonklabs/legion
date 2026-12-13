package sourcetest

import "testing"

func TestCopyReadsDistinguishesCardinalityColumnsAndWholeRows(t *testing.T) {
	t.Parallel()
	class := map[string]bool{"definitions": true, "priority_members": true}
	columns := map[string]map[string]bool{
		"definitions":      {"id": true, "definitions": true},
		"priority_members": {"issue_key": true, "inherited": true},
	}
	for _, test := range []struct {
		name, sql string
		forbidden bool
	}{
		{"cardinality", `select count(*) over () from priority_members`, false},
		{"projected same-name column", `select id, definitions, count(*) over () from definitions`, false},
		{"whole row beside cardinality", `select m, count(*) over () from priority_members m`, true},
		{"qualified star", `select m.* from priority_members m`, true},
		{"unqualified star", `select * from priority_members`, true},
		{"JSON whole row", `select to_jsonb(m) from priority_members m`, true},
		{"JSON row conversion", `select row_to_json(m) from priority_members m`, true},
		{"opaque whole argument", `select opaque(m) from priority_members m`, true},
		{"nested whole row", `select row(row(m)) from priority_members m`, true},
		{"returned whole row", `update priority_members set own = true returning priority_members`, true},
		{"aggregate filter inherited", `select count(*) filter (where m.inherited) from priority_members m`, true},
		{"window order inherited", `select count(*) over (order by m.inherited) from priority_members m`, true},
		{"window partition inherited", `select count(*) over (partition by m.inherited) from priority_members m`, true},
		{"named window inherited", `select count(*) over w from priority_members m window w as (order by m.inherited)`, true},
		{"aggregate order inherited", `select array_agg(m.issue_key order by m.inherited) from priority_members m`, true},
		{"count whole argument", `select count(m) from priority_members m`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			problems, err := CopyReads(test.sql, class, columns, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(problems) > 0; got != test.forbidden {
				t.Errorf("copy reads = %v; forbidden=%t", problems, test.forbidden)
			}
		})
	}
}

func TestInheritedAllowanceKeepsOtherCopyRestrictions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		sql       string
		forbidden bool
	}{
		{`select m.inherited from priority_members m`, false},
		{`select m.inherited, m.rule_projects from priority_members m`, true},
		{`select m.* from priority_members m`, true},
		{`select to_jsonb(m) from priority_members m`, true},
		{`select opaque(m) from priority_members m`, true},
	} {
		problems, err := CopyReads(test.sql, map[string]bool{"priority_members": true}, nil,
			[]InheritedRead{{Scope: "$", Relation: "m", Clause: "select:inherited"}})
		if err != nil {
			t.Fatal(err)
		}
		if (len(problems) > 0) != test.forbidden {
			t.Errorf("%s: problems=%v, forbidden=%t", test.sql, problems, test.forbidden)
		}
	}
}

func TestInheritedAllowanceBelongsToOneRawSQLReadSite(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, sql string
		forbidden bool
	}{
		{"reviewed", `with held as (select m.inherited from priority_members m) select inherited from held`, false},
		{"case and whitespace", `WITH held AS (SELECT m.inherited FROM priority_members m) SELECT inherited FROM held`, false},
		{"extra CTE", `with extra as (select m.inherited from priority_members m), held as (select m.inherited from priority_members m) select inherited from held`, true},
		{"same expression twice", `with held as (select m.inherited, m.inherited from priority_members m) select inherited from held`, true},
		{"extra predicate", `with held as (select m.inherited from priority_members m where m.inherited) select inherited from held`, true},
		{"extra nested read", `with held as (select m.inherited, (select m.inherited from priority_members m) from priority_members m) select inherited from held`, true},
		{"wrong alias", `with held as (select x.inherited from priority_members x) select inherited from held`, true},
		{"unqualified", `with held as (select inherited from priority_members m) select inherited from held`, true},
		{"nested same CTE name", `with outer_read as (with held as (select m.inherited from priority_members m) select inherited from held) select inherited from outer_read`, true},
		{"copied column", `with held as (select m.inherited, m.rule_projects from priority_members m) select inherited from held`, true},
		{"whole row", `with held as (select m.inherited, to_jsonb(m) as whole from priority_members m) select whole from held`, true},
		{"second statement", `with held as (select m.inherited from priority_members m) select inherited from held; select m.inherited from priority_members m`, true},
		{"missing reviewed site", `select m.issue_key from priority_members m`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			problems, err := CopyReads(test.sql, map[string]bool{"priority_members": true}, nil,
				[]InheritedRead{{Scope: "$/cte:held", Relation: "m", Clause: "select:inherited"}})
			if err != nil {
				t.Fatal(err)
			}
			if (len(problems) != 0) != test.forbidden {
				t.Errorf("raw SQL %q: problems=%v, forbidden=%t", test.sql, problems, test.forbidden)
			}
		})
	}
}
