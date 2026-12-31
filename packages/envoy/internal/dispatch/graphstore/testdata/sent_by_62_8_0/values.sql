with graph_values_appended as (
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select from_kind, from_id, kind, to_kind, to_id, at, who, (case when source_event = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else source_event end) as source_event, (case when legacy_source_seq = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else legacy_source_seq end) as legacy_source_seq, asserted
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::jsonb[], $8::bigint[], $9::bigint[], $10::boolean[])
		with ordinality as tuple(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted, position)
	order by position
	on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted)
		where to_kind = 'value' and source_event <> 0
	do nothing
)
select 1
