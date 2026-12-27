package pgmigrate

import (
	"slices"
	"testing"
)

func TestReadStatementsKeepsConflictTargetsAfterOutputExpressions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, table, target string
	}{
		{name: "within_group", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "is_not_distinct_from", sql: "insert into public.ib_tb (a, b) select 1 is not distinct from 1, 2 case on conflict (a, b) do nothing returning b end", table: "ib_tb", target: "(a, b)"},
		{name: "zone_column", sql: "insert into public.ib_t (a, b) select zone case, 2 from public.ib_z on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "timestamp_with_time_zone", sql: "insert into public.ib_tz (a, b) select '2026-01-01'::timestamp with time zone case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "bare_label_without_later_end", sql: "insert into public.ib_t (a, b) select 1 is distinct from 2, 2 case on conflict (b, a) do nothing", table: "ib_t", target: "(b, a)"},
		{name: "distinct_from_nested_case_operand", sql: "insert into public.ib_t (a, b) select 1 is not distinct from case when true then case when false then 2 else 1 end else 3 end case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "real_at_time_zone", sql: "insert into public.ib_tz (a, b) select timestamp '2026-01-01' at time zone case when true then 'UTC' else 'Europe/Paris' end case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "explicit_labels", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1) as case, 2 as end on conflict (b, a) do nothing returning a as end", table: "ib_t", target: "(b, a)"},
		{name: "quoted_labels", sql: `insert into public.ib_t (a, b) select 1 is distinct from 2 "case", 2 "end" on conflict (a, b) do nothing returning a "end"`, table: "ib_t", target: "(a, b)"},
		{name: "no_conflict", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case returning a end", table: "ib_t"},
		{name: "case_subquery_join_on_conflict_column", sql: "insert into public.ib_t (a, b) select case when (select l.conflict from (select true as conflict) l join (select 1) r on conflict) then 1 else 2 end case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "case_keyword_identifiers", sql: "insert into public.ib_t (a, b) select case when q.on then q.into else q.returning end case, 2 from (select true as on, 1 as into, 2 as returning) q on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_collate_label", sql: "insert into public.ib_t (a, b) select 1 collate, 2 on conflict (a, b) do nothing returning a collate", table: "ib_t", target: "(a, b)"},
		{name: "explicit_collate_label", sql: "insert into public.ib_t (a, b) select 1 as collate, 2 on conflict (a, b) do nothing returning a as collate", table: "ib_t", target: "(a, b)"},
		{name: "real_collation", sql: `insert into public.ib_t (a, b) select 'a' collate "C" case, 2 on conflict (b, a) do nothing returning a end`, table: "ib_t", target: "(b, a)"},
		{name: "bare_like_label", sql: "insert into public.ib_t (a, b) select 1 like, 2 on conflict (a, b) do nothing returning a like", table: "ib_t", target: "(a, b)"},
		{name: "real_like", sql: "insert into public.ib_t (a, b) select 'a' like 'b' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_ilike_label", sql: "insert into public.ib_t (a, b) select 1 ilike, 2 on conflict (a, b) do nothing returning a ilike", table: "ib_t", target: "(a, b)"},
		{name: "real_ilike", sql: "insert into public.ib_t (a, b) select 'a' ilike 'b' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_and_label", sql: "insert into public.ib_t (a, b) select 1 and, 2 on conflict (a, b) do nothing returning a and", table: "ib_t", target: "(a, b)"},
		{name: "real_and", sql: "insert into public.ib_t (a, b) select true and false case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_or_label", sql: "insert into public.ib_t (a, b) select 1 or, 2 on conflict (a, b) do nothing returning a or", table: "ib_t", target: "(a, b)"},
		{name: "real_or", sql: "insert into public.ib_t (a, b) select true or false case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_is_label", sql: "insert into public.ib_t (a, b) select 1 is, 2 on conflict (a, b) do nothing returning a is", table: "ib_t", target: "(a, b)"},
		{name: "real_is_predicate", sql: "insert into public.ib_t (a, b) select 1 is null case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_in_label", sql: "insert into public.ib_t (a, b) select 1 in, 2 on conflict (a, b) do nothing returning a in", table: "ib_t", target: "(a, b)"},
		{name: "real_in", sql: "insert into public.ib_t (a, b) select 1 in (1, 2) case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_between_label", sql: "insert into public.ib_t (a, b) select 1 between, 2 on conflict (a, b) do nothing returning a between", table: "ib_t", target: "(a, b)"},
		{name: "real_between", sql: "insert into public.ib_t (a, b) select 1 between 0 and 2 case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "is_null_cast", sql: "insert into public.ib_t (a, b) select 1 is null::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "parenthesized_is_null_cast", sql: "insert into public.ib_t (a, b) select (1 is null)::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "at_local_cast", sql: "insert into public.ib_tz (a, b) select timestamp '2026-01-01' at local::date case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "parenthesized_at_local_cast", sql: "insert into public.ib_tz (a, b) select (timestamp '2026-01-01' at local)::date case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "any_cast", sql: "insert into public.ib_t (a, b) select 1 = any(array[2])::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "parenthesized_any_cast", sql: "insert into public.ib_t (a, b) select (1 = any(array[2]))::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "some_cast", sql: "insert into public.ib_tb (a, b) select 1 = some(array[2])::int case, 2 on conflict (b, a) do nothing returning b end", table: "ib_tb", target: "(b, a)"},
		{name: "parenthesized_some_cast", sql: "insert into public.ib_tb (a, b) select (1 = some(array[2]))::int case, 2 on conflict (b, a) do nothing returning b end", table: "ib_tb", target: "(b, a)"},
		{name: "all_cast", sql: "insert into public.ib_t (a, b) select 1 = all(array[2])::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "parenthesized_all_cast", sql: "insert into public.ib_t (a, b) select (1 = all(array[2]))::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "unicode_uescape", sql: "insert into public.ib_t (a, b) select U&'a!0062' uescape '!' case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "unicode_default_escape", sql: `insert into public.ib_t (a, b) select U&'a\0062' case, 2 on conflict (a, b) do nothing returning a end`, table: "ib_t", target: "(a, b)"},
		{name: "ordinary_string_control", sql: "insert into public.ib_t (a, b) select 'ab' case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "dollar_quoted_typed_constant", sql: "insert into public.ib_t (a, b) select date $$2000-01-01$$ case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "single_quoted_typed_constant_control", sql: "insert into public.ib_t (a, b) select date '2000-01-01' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "national_like_column", sql: "insert into public.ib_t (a, b) select national like $$a$$ escape '!', 2 from public.probe on conflict (a, b) do nothing", table: "ib_t", target: "(a, b)"},
		{name: "national_character_typed_constant_control", sql: "insert into public.ib_t (a, b) select national character 'a' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "as_distinct_join_predicate_before_tail", sql: "insert into public.ib_t select 9 as distinct from public.ib_a p join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "as_distinct_join_predicate_without_tail", sql: "insert into public.ib_t select 9 as distinct from public.ib_a p join public.ib_b q on conflict", table: "ib_t"},
		{name: "qualified_cross_join_predicate_before_tail", sql: "insert into public.ib_t select 9 from public.cross p join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "qualified_natural_join_predicate_before_tail", sql: "insert into public.ib_t select 9 from public.natural p join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "qualified_cross_without_alias_before_tail", sql: "insert into public.ib_t select 9 from public.cross join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "qualified_natural_without_alias_before_tail", sql: "insert into public.ib_t select 9 from public.natural join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "parenthesized_left_join_operand", sql: "insert into public.ib_t select 9 from (public.ib_a p join public.ib_b q on conflict) join public.ib_c r on true on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "parenthesized_right_join_operand", sql: "insert into public.ib_t select 9 from public.ib_a p join (public.ib_b q cross join public.ib_c r) on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "nested_parenthesized_join_operands", sql: "insert into public.ib_t select 9 from (public.ib_a p join (public.ib_b q join public.ib_c r using (id)) on conflict) join public.ib_d s on true on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "parenthesized_join_with_alias", sql: "insert into public.ib_t select 9 from (public.ib_a p join public.ib_b q on conflict) as joined on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_on_chain", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id on p.id = q.id on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_using_chain", sql: "insert into public.ib_t select id from public.ib_a p join public.ib_b q join public.ib_c r using (id) using (id) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_on_using_chain", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id using (conflict) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_using_on_chain", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r using (id) on p.id = q.id on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_outer_on_chain", sql: "insert into public.ib_t select p.id from public.ib_a p left join public.ib_b q right join public.ib_c r on q.id = r.id on p.id = q.id on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_four_relations", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r join public.ib_d s on r.id = s.id on q.id = r.id on p.id = q.id on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_on_keyword_predicates", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on conflict on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_using_keyword_columns", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r using (conflict) using (conflict) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_on_independent_key", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id on p.id = q.id on conflict (independent_id) do nothing", table: "ib_t", target: "(independent_id)"},
		{name: "right_nested_using_independent_key", sql: "insert into public.ib_t select id from public.ib_a p join public.ib_b q join public.ib_c r using (id) using (id) on conflict (independent_id) do nothing", table: "ib_t", target: "(independent_id)"},
		{name: "right_nested_on_without_tail", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id on p.id = q.id", table: "ib_t"},
		{name: "right_nested_using_without_tail", sql: "insert into public.ib_t select id from public.ib_a p join public.ib_b q join public.ib_c r using (id) using (id)", table: "ib_t"},
		{name: "typed_record_columns_without_alias", sql: `insert into public.ib_t select id from json_to_record('{"id":1}') as (id int) on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_columns_with_alias", sql: `insert into public.ib_t select payload.id from pg_catalog.json_to_record('{"id":1}') as payload(id integer) on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_columns_implicit_alias", sql: `insert into public.ib_t select payload.id from json_to_record('{"id":1}') payload(id integer) on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_columns_complete_types", sql: `insert into public.ib_t select id from json_to_record('{"id":1,"label":"value","at":"2026-01-01"}') as (id int, label varchar(20), at timestamp with time zone) on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_keyword_columns", sql: `insert into public.ib_t select payload."on" from json_to_record('{"on":1,"conflict":2}') as payload("on" int, conflict int) on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_rows_from", sql: `insert into public.ib_t select payload.id from rows from (json_to_record('{"id":1}') as (id int)) as payload on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_rows_from_ordinality", sql: `insert into public.ib_t select payload.id from rows from (json_to_record('{"id":1}') as (id int)) with ordinality as payload(id, n) on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_lateral_join", sql: "insert into public.ib_t select p.id from public.ib_a p join lateral json_to_record(p.payload) as x(id int) on p.id = x.id on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "typed_record_independent_key", sql: `insert into public.ib_t select id from json_to_record('{"id":1}') as (id int) on conflict (independent_id) do nothing`, table: "ib_t", target: "(independent_id)"},
		{name: "typed_record_without_tail", sql: `insert into public.ib_t select id from json_to_record('{"id":1}') as (id int)`, table: "ib_t"},
		{name: "right_nested_subquery_operand", sql: "insert into public.ib_t select p.id from public.ib_a p join (select id from public.ib_b) q join public.ib_c r on q.id = r.id on p.id = q.id on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_order_limit", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id on p.id = q.id order by p.id limit 2 on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_nested_union_source", sql: "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id on p.id = q.id union all select 9 on conflict (independent_id) do nothing", table: "ib_t", target: "(independent_id)"},
		{name: "typed_record_subquery_source", sql: `insert into public.ib_t select payload.id from (select id from json_to_record('{"id":1}') as (id int)) payload on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_order_limit", sql: `insert into public.ib_t select id from json_to_record('{"id":1}') as (id int) order by id limit 1 on conflict (id) do nothing`, table: "ib_t", target: "(id)"},
		{name: "typed_record_union_source", sql: `insert into public.ib_t select id from json_to_record('{"id":1}') as (id int) union all select 9 on conflict (independent_id) do nothing`, table: "ib_t", target: "(independent_id)"},
		{name: "natural_join_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p natural join public.ib_b q on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "natural_inner_join_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p natural inner join public.ib_b q on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "natural_left_outer_join_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p natural left outer join public.ib_b q on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "cross_join_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p cross join public.ib_b q on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "inner_join_predicate_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p inner join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "left_join_predicate_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p left join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_join_predicate_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p right join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "full_join_predicate_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p full join public.ib_b q on conflict on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "left_outer_join_using_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p left outer join public.ib_b q using (id) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "right_outer_join_using_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p right outer join public.ib_b q using (id) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "full_outer_join_using_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p full outer join public.ib_b q using (id) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "join_using_conflict_column_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p join public.ib_b q using (conflict) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "join_predicate_conflict_call_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a p join public.ib_b q on conflict(p.id) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "no_from_source_before_tail", sql: "insert into public.ib_t select 9 on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "parenthesized_no_from_source_before_tail", sql: "insert into public.ib_t (select 9) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "default_values_before_tail", sql: "insert into public.ib_t default values on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "values_before_tail", sql: "insert into public.ib_t values (9), (10) on conflict (id) do nothing", table: "ib_t", target: "(id)"},
		{name: "default_values_without_tail", sql: "insert into public.ib_t default values", table: "ib_t"},
		{name: "values_without_tail", sql: "insert into public.ib_t values (9), (10)", table: "ib_t"},
		{name: "for_read_only_before_tail", sql: "insert into public.ib_t select 9 for read only on conflict (id) do nothing returning id", table: "ib_t", target: "(id)"},
		{name: "for_read_only_independent_key", sql: "insert into public.ib_t (select 9 for read only) on conflict (independent_id) do nothing returning id", table: "ib_t", target: "(independent_id)"},
		{name: "for_read_only_without_tail", sql: "insert into public.ib_t select 9 for read only", table: "ib_t"},
		{name: "tablesample_repeatable_before_tail", sql: "insert into public.ib_t select 9 from public.ib_a tablesample system (10) repeatable (7) on conflict (id) do nothing returning id", table: "ib_t", target: "(id)"},
		{name: "tablesample_independent_key", sql: "insert into public.ib_t select 9 from public.ib_a tablesample bernoulli (10) on conflict (independent_id) do nothing returning id", table: "ib_t", target: "(independent_id)"},
		{name: "tablesample_without_tail", sql: "insert into public.ib_t select 9 from public.ib_a tablesample system (10)", table: "ib_t"},
		{name: "overriding_system_before_tail", sql: "insert into public.ib_t (id) overriding system value values (9) on conflict (id) do nothing returning id", table: "ib_t", target: "(id)"},
		{name: "overriding_user_independent_key", sql: "insert into public.ib_t overriding user value select 9 on conflict (independent_id) do nothing returning id", table: "ib_t", target: "(independent_id)"},
		{name: "overriding_without_tail", sql: "insert into public.ib_t overriding user value select 9", table: "ib_t"},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := DML{Writes: []RelationName{{Name: row.table}}}
			if row.target != "" {
				want.Conflicts = []Conflict{{Table: RelationName{Name: row.table}, Target: row.target}}
			}
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsIntoAfterOutputExpressions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, schema string
		refused           bool
	}{
		{name: "distinct_from_label_union", sql: "select 1 is distinct from 2 case into ib_other.created union all select false end", schema: "ib_other", refused: true},
		{name: "ordinary_into_union", sql: "select true into ib_other.created union all select false", schema: "ib_other", refused: true},
		{name: "leftmost_into_nested_set_operations", sql: "select true into ib_other.created union all select false union all select true", schema: "ib_other", refused: true},
		{name: "public_timestamp_label_union", sql: "select '2026-01-01'::timestamp with time zone case into public.created union all select '2026-01-02'::timestamp with time zone end"},
		{name: "public_zone_label", sql: "select zone case into public.created from public.ib_z"},
		{name: "bare_collate_unqualified_into", sql: "select 1 collate into created"},
		{name: "explicit_collate_unqualified_into", sql: "select 1 as collate into created"},
		{name: "real_collation_unqualified_into", sql: `select 'a' collate "C" into created`},
		{name: "bare_collate_public_into", sql: "select 1 collate into public.created"},
		{name: "explicit_collate_public_into", sql: "select 1 as collate into public.created"},
		{name: "real_collation_public_into", sql: `select 'a' collate "C" into public.created`},
		{name: "bare_collate_nonpublic_into", sql: "select 1 collate into ib_other.created", schema: "ib_other", refused: true},
		{name: "explicit_collate_nonpublic_into", sql: "select 1 as collate into ib_other.created", schema: "ib_other", refused: true},
		{name: "real_collation_nonpublic_into", sql: `select 'a' collate "C" into ib_other.created`, schema: "ib_other", refused: true},
		{name: "bare_like_into", sql: "select 1 like into created"},
		{name: "bare_ilike_into", sql: "select 1 ilike into created"},
		{name: "bare_and_into", sql: "select 1 and into created"},
		{name: "bare_or_into", sql: "select 1 or into created"},
		{name: "bare_is_into", sql: "select 1 is into created"},
		{name: "bare_in_into", sql: "select 1 in into created"},
		{name: "bare_between_into", sql: "select 1 between into created"},
		{name: "is_null_cast_into", sql: "select 1 is null::int case into created"},
		{name: "at_local_cast_into", sql: "select timestamp '2026-01-01' at local::date case into public.created"},
		{name: "any_cast_into", sql: "select 1 = any(array[2])::int case into created"},
		{name: "some_cast_nonpublic_into", sql: "select 1 = some(array[2])::int case into ib_other.created", schema: "ib_other", refused: true},
		{name: "all_cast_into", sql: "select 1 = all(array[2])::int case into public.created"},
		{name: "unicode_uescape_into", sql: "select U&'a!0062' uescape '!' case into created"},
		{name: "ordinary_string_into_control", sql: "select 'ab' case into created"},
		{name: "dollar_quoted_typed_constant_into", sql: "select date $$2000-01-01$$ case into created"},
		{name: "single_quoted_typed_constant_into_control", sql: "select date '2000-01-01' case into created"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			want := CreateTable{Table: RelationName{Schema: row.schema, Name: "created"}}
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}, refused: row.refused}, after})
		})
	}
}

func TestReadStatementsKeepsIntoAfterNationalOperands(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"national_like_dollar_quoted_escape", "select national like $$abc$$ escape '!' into public.was_readable from public.probe"},
		{"national_like_unicode_uescape", "select national like U&'a!0062' uescape '!' into public.was_readable from public.probe"},
		{"national_like_unicode_uescape_escape", "select national like U&'a!0062' uescape '!' escape '#' into public.was_readable from public.probe"},
		{"national_like_single_quoted_escape", "select national like 'abc' escape '!' into public.was_readable from public.probe"},
		{"national_char_typed_constant_control", "select national char 'a' into public.was_readable"},
		{"national_character_varying_typed_constant_control", "select national character varying 'a' into public.was_readable"},
		{"nchar_typed_constant_control", "select nchar 'a' into public.was_readable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			want := CreateTable{Table: RelationName{Name: "was_readable"}}
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsPersistenceWordIntoTargets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		want      CreateTable
		refused   bool
	}{
		{name: "bare_collate_label_into_local", sql: "select 1 collate into local", want: CreateTable{Table: RelationName{Name: "local"}}},
		{name: "into_local", sql: "select 1 into local", want: CreateTable{Table: RelationName{Name: "local"}}},
		{name: "into_global", sql: "select 1 into global", want: CreateTable{Table: RelationName{Name: "global"}}},
		{name: "into_temp", sql: "select 1 into temp", want: CreateTable{Table: RelationName{Name: "temp"}}},
		{name: "into_temporary", sql: "select 1 into temporary", want: CreateTable{Table: RelationName{Name: "temporary"}}},
		{name: "into_unlogged", sql: "select 1 into unlogged", want: CreateTable{Table: RelationName{Name: "unlogged"}}},
		{name: "into_temp_before_from", sql: "select 1 into temp from public.probe", want: CreateTable{Table: RelationName{Name: "temp"}}},
		{name: "into_local_schema", sql: "select 1 into local.zz", want: CreateTable{Table: RelationName{Schema: "local", Name: "zz"}}, refused: true},
		{name: "into_temp_schema", sql: "select 1 into temp.zz", want: CreateTable{Table: RelationName{Schema: "temp", Name: "zz"}}, refused: true},
		{name: "temp_control", sql: "select 1 into temp created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}, refused: true},
		{name: "temporary_control", sql: "select 1 into temporary created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}, refused: true},
		{name: "local_temp_control", sql: "select 1 into local temp created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}, refused: true},
		{name: "unlogged_control", sql: "select 1 into unlogged created", want: CreateTable{Table: RelationName{Name: "created"}}},
		{name: "temp_table_control", sql: "select 1 into temp table created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}, refused: true},
		{name: "local_temp_table_control", sql: "select 1 into local temp table created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}, refused: true},
		{name: "table_control", sql: "select 1 into table created", want: CreateTable{Table: RelationName{Name: "created"}}},
		{name: "into_local_before_from", sql: "select 1 into local from public.probe", want: CreateTable{Table: RelationName{Name: "local"}}},
		{name: "into_unlogged_before_from", sql: "select 1 into unlogged from public.probe", want: CreateTable{Table: RelationName{Name: "unlogged"}}},
		{name: "into_local_before_where", sql: "select 1 into local where true", want: CreateTable{Table: RelationName{Name: "local"}}},
		{name: "into_temp_before_union", sql: "select 1 into temp union all select 2", want: CreateTable{Table: RelationName{Name: "temp"}}},
		{name: "into_unlogged_before_order", sql: "select 1 into unlogged order by 1", want: CreateTable{Table: RelationName{Name: "unlogged"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: row.want}}, refused: row.refused}, after})
		})
	}
}

func TestReadStatementsKeepsReturningWithOutputAliases(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, control, target string
		writes                     []RelationName
	}{
		{
			name:    "insert_conflict_old_and_new",
			sql:     "insert into public.ib_t (a, b) values (1, 2) on conflict (b, a) do update set b = excluded.b returning with (old as o, new as n) o.a case, n.b end",
			control: "insert into public.ib_t (a, b) values (1, 2) on conflict (b, a) do update set b = excluded.b returning a case, b end",
			target:  "(b, a)",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "insert_new_only",
			sql:     "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning with (new as n) n.a collate",
			control: "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning a as collate",
			target:  "(a, b)",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "update_old_and_new",
			sql:     "update public.ib_t set b = 2 returning with (old as o, new as n) o.a case, n.b end",
			control: "update public.ib_t set b = 2 returning a case, b end",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "delete_old_only",
			sql:     "delete from public.ib_t where a = 1 returning with (old as o) o.a case",
			control: "delete from public.ib_t where a = 1 returning a case",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "modifying_with_keeps_outer_conflict",
			sql:     "with d as (update public.ib_source set b = 2 returning with (old as o, new as n) n.a case) insert into public.ib_t (a, b) select 1, 2 on conflict (a, b) do nothing returning a end",
			control: "with d as (update public.ib_source set b = 2 returning a case) insert into public.ib_t (a, b) select 1, 2 on conflict (a, b) do nothing returning a end",
			target:  "(a, b)",
			writes:  []RelationName{{Name: "ib_source"}, {Name: "ib_t"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := DML{Writes: row.writes}
			if row.target != "" {
				want.Conflicts = []Conflict{{Table: RelationName{Name: "ib_t"}, Target: row.target}}
			}
			after := unsafeFollowingAlter()
			control := " \n\t" + row.control + ";\n\t" + after.text + ";"
			requireRolePieces(t, control, []rolePieceWant{{text: row.control, placed: []Placed{{Statement: want}}}, after})
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePiecesFacts(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsOutputExpressionsInsideAtomicBodies(t *testing.T) {
	t.Parallel()
	const insert = "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case on conflict (a, b) do nothing returning a end"
	after := unsafeFollowingAlter()
	body := insert + "; " + after.text + ";"
	definition := "create function public.ib_output() returns void language sql begin atomic " + body + " end"
	function := CreateFunction{Name: RelationName{Name: "ib_output"}, Language: "sql", Body: body}
	placed := []Placed{
		{Statement: function},
		{Statement: DML{Writes: []RelationName{{Name: "ib_t"}}, Conflicts: []Conflict{{Table: RelationName{Name: "ib_t"}, Target: "(a, b)"}}}, InBody: true, Function: true, At: -1},
		{Statement: after.placed[0].Statement, InBody: true, Function: true, At: -1},
	}
	requireRolePieces(t, " \n"+definition+";\n"+after.text+";", []rolePieceWant{{text: definition, placed: placed, refused: true}, after})
}

func TestReadStatementsRefusesCaseSwallowingOuterQueryClauses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"on_conflict", "insert into public.ib_t (a, b) select case when true then 1 on conflict (a, b) do nothing returning a end, 2"},
		{"returning", "insert into public.ib_t (a, b) select case when true then 1 returning a end, 2"},
		{"into", "select case when true then 1 into ib_other.created end"},
		{"into_unqualified", "select case when true then 1 into created end"},
		{"into_public", "select case when true then 1 into public.created end"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			sql := " \n" + row.sql + ";\n" + after.text + ";"
			if _, err := parseTree(sql); err == nil {
				t.Fatal("libpg_query accepts the fixture intended to put an outer clause inside CASE")
			}
			requireRoleRejection(t, sql, row.sql, after, func(reader string, statements []Statement) {
				requireOutputClassificationRefusal(t, reader, statements)
			})
		})
	}
}

func TestReadStatementsRefusesIncompleteOutputProductions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"is_not_missing_predicate", "select 1 is not into created"},
		{"is_distinct_missing_from", "select 1 is distinct into created"},
		{"is_distinct_from_missing_operand", "select 1 is distinct from into created"},
		{"not_like_missing_operand", "select 'a' not like into created"},
		{"not_ilike_missing_operand", "select 'a' not ilike into created"},
		{"not_in_missing_list", "select 1 not in into created"},
		{"between_missing_upper_bound", "select 1 between 0 and"},
		{"collate_missing_qualified_name", `select 'a' collate "C".`},
		{"at_time_zone_missing_operand", "select timestamp '2026-01-01' at time zone"},
		{"is_predicate_missing_cast_type", "select 1 is null::"},
		{"at_local_missing_cast_type", "select timestamp '2026-01-01' at local::"},
		{"any_missing_operand", "select 1 = any()"},
		{"some_missing_operand", "select 1 = some()"},
		{"all_missing_operand", "select 1 = all()"},
		{"is_predicate_missing_cast_type_before_into", "select 1 is null:: into created"},
		{"missing_cast_type_before_into", "select 1:: into created"},
		{"at_local_missing_cast_type_before_into", "select timestamp '2026-01-01' at local:: into created"},
		{"at_local_missing_cast_type_before_public_into", "select timestamp '2026-01-01' at local:: into public.created"},
		{"reserved_word_cast_type", "select 1::select"},
		{"reserved_word_cast_type_before_relation", "select 1::from public.probe"},
		{"into_local_temp_missing_destination", "select 1 into local temp"},
		{"into_local_temporary_missing_destination", "select 1 into local temporary"},
		{"into_global_temp_missing_destination", "select 1 into global temp"},
		{"into_temp_table_missing_destination", "select 1 into temp table"},
		{"into_temporary_table_missing_destination", "select 1 into temporary table"},
		{"into_local_temp_table_missing_destination", "select 1 into local temp table"},
		{"into_unlogged_table_missing_destination", "select 1 into unlogged table"},
		{"into_table_missing_destination", "select 1 into table"},
		{"into_local_temp_before_from", "select 1 into local temp from public.probe"},
		{"into_temp_table_before_from", "select 1 into temp table from public.probe"},
		{"into_unlogged_table_before_where", "select 1 into unlogged table where true"},
		{"right_nested_missing_outer_on", "insert into public.ib_t select p.id from public.ib_a p join public.ib_b q join public.ib_c r on q.id = r.id on conflict (id) do nothing"},
		{"right_nested_missing_outer_using", "insert into public.ib_t select id from public.ib_a p join public.ib_b q join public.ib_c r using (id) on conflict (id) do nothing"},
		{"typed_record_missing_column_type", `insert into public.ib_t select id from json_to_record('{"id":1}') as (id) on conflict (id) do nothing`},
		{"typed_record_incomplete_column_type", `insert into public.ib_t select id from json_to_record('{"id":1}') as (id timestamp with time) on conflict (id) do nothing`},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			if _, err := parseTree(sql); err == nil {
				t.Fatal("libpg_query accepts the fixture intended to have an incomplete mandatory output production")
			}
			requireRoleRejection(t, sql, row.sql, after, func(reader string, statements []Statement) {
				requireOutputClassificationRefusal(t, reader, statements)
			})
		})
	}
}

func TestReadStatementsAsOnlyOutputLabelsMatchTheServersNonBareLabels(t *testing.T) {
	t.Parallel()
	server := serverKeywords(t, "not barelabel")
	var reader []string
	for word := range asOnlyOutputLabels {
		reader = append(reader, word)
	}
	slices.Sort(reader)
	if !slices.Equal(reader, server) {
		t.Fatalf("the reader's AS-only output labels %q, the server's labels that need AS %q", reader, server)
	}
}

func requireOutputClassificationRefusal(t *testing.T, reader string, statements []Statement) {
	t.Helper()
	if len(statements) != 1 {
		t.Errorf("%s = %#v, want one mandatory classification refusal", reader, statements)
		return
	}
	if _, ok := statements[0].(Unclassified); !ok {
		t.Errorf("%s = %#v, want Unclassified rather than an admitted incomplete reading", reader, statements[0])
		return
	}
	if why, fix := AnySizeRefusal(Placed{Statement: statements[0]}); why == "" || fix == "" {
		t.Errorf("%s refusal = %q, fix %q; want a classification refusal with a remedy", reader, why, fix)
	}
}
