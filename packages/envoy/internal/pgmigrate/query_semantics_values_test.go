package pgmigrate

import "testing"

func TestQuerySemanticsIntegerExpressionsKeepSQLValueFunctions(t *testing.T) {
	t.Parallel()
	for _, keyword := range []string{
		"current_schema", "current_user", "session_user", "user", "current_role", "current_catalog",
		"current_date", "current_time", "current_timestamp", "localtime", "localtimestamp", "system_user",
	} {
		t.Run(keyword, func(t *testing.T) {
			for _, profile := range []string{"plain", "integers_null"} {
				t.Run(profile, func(t *testing.T) {
					template := "select " + keyword + " is not null and (%s + 1) > 0"
					source, literal, replacements := renderRelationSyntaxFormat(t, template, profile, "integer")
					assertRelationSyntax(t, literal, literal, nil, false, relationSyntaxRefusal{preserve: true})
					assertRelationSyntax(t, source, literal, replacements, true, relationSyntaxRefusal{preserve: true})
				})
			}
		})
	}
	for _, keyword := range []string{"current_time", "current_timestamp", "localtime", "localtimestamp"} {
		t.Run(keyword+"_precision", func(t *testing.T) {
			template := "select " + keyword + "(3) is not null and (%s + 1) > 0"
			source, literal, replacements := renderRelationSyntaxFormat(t, template, "plain", "integer")
			assertRelationSyntax(t, literal, literal, nil, false, relationSyntaxRefusal{preserve: true})
			assertRelationSyntax(t, source, literal, replacements, true, relationSyntaxRefusal{preserve: true})
		})
	}
}

func TestQuerySemanticsFailedIntegerProductionAdmitsNoPlaceholder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, template, literal string }{
		{"default_after_case", "alter table public.ib_sink add column preserved integer default case when true then %s end garbage", "alter table public.ib_sink add column preserved integer default case when true then 7 end garbage"},
		{"using_after_case", "alter table public.ib_sink alter column id type bigint using case when true then %s end garbage", "alter table public.ib_sink alter column id type bigint using case when true then 7 end garbage"},
		{"index_predicate", "create index ib_partial on public.ib_sink (id) where id > %s garbage", "create index ib_partial on public.ib_sink (id) where id > 7 garbage"},
		{"default_incomplete_cast", "alter table public.ib_sink add column preserved integer default %s ::", "alter table public.ib_sink add column preserved integer default 7 ::"},
		{"using_incomplete_operand", "alter table public.ib_sink alter column id type bigint using id + %s +", "alter table public.ib_sink alter column id type bigint using id + 7 +"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.literal); err == nil {
				t.Fatalf("PostgreSQL accepts the independently incomplete value production %q", row.literal)
			}
			source := "do $body$ declare value integer := 7; begin execute format('" + row.template + "', value); end $body$"
			reading, err := ReadPieces(source)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) != 1 {
				t.Fatalf("ReadPieces = %#v, %v; want a semantic template refusal", reading, err)
			}
			placed := reading.Pieces[0].Placed[0]
			if _, dynamic := placed.Statement.(DynamicSQL); !dynamic {
				if _, unknown := placed.Statement.(Unclassified); !unknown {
					t.Errorf("failed integer value production retained trusted facts: %#v", placed)
				}
			}
			if why, fix := AnySizeRefusal(placed); why == "" || fix == "" {
				t.Errorf("failed integer value production has no public refusal: %#v", placed)
			}
		})
	}
}
