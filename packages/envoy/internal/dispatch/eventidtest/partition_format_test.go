package eventidtest

import (
	"strings"
	"testing"
)

func TestAnalyzeReadsPartitionDDLFormats(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, query, body string
		want              FindingKind
	}{
		{"catalog regclass through subselect", `select * from (select c.oid::regclass as name, c.relname from pg_catalog.pg_class c) standing order by relname`, `execute format('alter table only %s enable row level security', part.name); execute format('create policy protected on %s using (false) with check (false)', part.name); execute format('revoke select, insert, update, delete on %s from dispatch_app', part.name); execute format('comment on policy protected on %s is %L', part.name, jsonb_build_object('name', part.relname));`, ""},
		{"qualified regclass", `select c.oid::pg_catalog.regclass as name from pg_catalog.pg_class c`, `execute pg_catalog.format('create policy protected on %s using (true)', part.name);`, ""},
		{"text cannot be spliced", `select c.relname as name from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"cast to text loses provenance", `select c.oid::regclass::text as name from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"another schemas regclass is not proven", `select c.oid::other.regclass as name from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"event draw in policy expression", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('create policy protected on %s using (nextval(''events_id_seq'') > 0)', part.name);`, SequenceCall},
		{"draw with unknown quoted sequence is not proven", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('create policy protected on %s using (nextval(%L) > 0)', part.name, part.name);`, DynamicSQL},
		{"event write is not DDL", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('insert into events (id) select 1 from %s', part.name);`, DynamicSQL},
		{"dynamic event target is not DDL", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('insert into %s (id) values (1)', part.name);`, DynamicSQL},
		{"dynamic default is not policy DDL", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('alter table %s alter column id set default 0', part.name);`, DynamicSQL},
		{"regclass is not a function name", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('create policy protected on public.t using (%s (1) > 0)', part.name);`, DynamicSQL},
		{"argument expressions are read", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('comment on policy protected on %s is %L', part.name, nextval(1));`, SequenceCall},
		{"record field overwrite loses provenance", `select c.oid::regclass as name from pg_catalog.pg_class c`, `part.name := 'injected'; execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"record replacement loses provenance", `select c.oid::regclass as name from pg_catalog.pg_class c`, `select 'injected' as name into part; execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"computed setting name is not proven", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('create policy protected on %s using (set_config(%L, ''off'', true) is not null)', part.name, part.name);`, DynamicSQL},
		{"implicit output name is not proven", `select c.oid::regclass as name, c.relname::name from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"execute into loses provenance", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute 'select ''injected'' as name' into part; execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"duplicate output name is not proven", `select c.oid::regclass as name, c.relname as name from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security', part.name);`, DynamicSQL},
		{"only the proven field is accepted", `select c.oid::regclass as name, c.relname from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security', part.relname);`, DynamicSQL},
		{"second statement is not DDL", `select c.oid::regclass as name from pg_catalog.pg_class c`, `execute format('alter table only %s enable row level security; insert into events (id) values (1)', part.name);`, DynamicSQL},
	} {
		t.Run(row.name, func(t *testing.T) {
			sql := "do $$ declare part record; begin for part in " + row.query + " loop " + row.body + " end loop; end $$"
			assertPartitionFinding(t, sql, row.want)
		})
	}
	for _, row := range []struct {
		name, sql string
		want      FindingKind
	}{
		{"explicit regclass", `do $$ begin execute format('alter table only %s enable row level security', 'public.t'::regclass); end $$`, ""},
		{"quoted identifier", `do $$ declare name text; begin execute format('alter table only %s enable row level security', pg_catalog.quote_ident(name)); end $$`, ""},
		{"plain identifier text", `do $$ declare name text; begin execute format('alter table only %s enable row level security', name); end $$`, DynamicSQL},
		{"unqualified quoting function is not proven", `do $$ declare name text; begin execute format('alter table only %s enable row level security', quote_ident(name)); end $$`, DynamicSQL},
		{"provenance does not escape loop", `do $$ declare part record; begin for part in select c.oid::regclass as name from pg_catalog.pg_class c loop null; end loop; execute format('alter table only %s enable row level security', part.name); end $$`, DynamicSQL},
		{"shadowed record is not proven", `do $$ declare part record; begin for part in select c.oid::regclass as name from pg_catalog.pg_class c loop declare part record; begin execute format('alter table only %s enable row level security', part.name); end; end loop; end $$`, DynamicSQL},
	} {
		t.Run(row.name, func(t *testing.T) { assertPartitionFinding(t, row.sql, row.want) })
	}
}

func assertPartitionFinding(t *testing.T, sql string, want FindingKind) {
	t.Helper()
	analysis, err := Analyze(sql)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" {
		if len(analysis.Findings) != 0 {
			t.Fatalf("findings = %#v, want none", analysis.Findings)
		}
		return
	}
	for _, finding := range analysis.Findings {
		if finding.Kind == want && !finding.Safe {
			if !strings.Contains(finding.Statement, "do $$") {
				t.Fatalf("finding lost its enclosing statement: %#v", finding)
			}
			return
		}
	}
	t.Fatalf("findings = %#v, want unsafe %s", analysis.Findings, want)
}
