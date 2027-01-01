create unique index graph_tuples_repeat_key
    on public.graph_tuples (source_event, (md5(octet_length(from_kind)::text || ' ' || octet_length(from_id)::text || ' ' || octet_length(kind)::text || ' ' || octet_length(to_kind)::text || ' ' || asserted::text || ' ' || from_kind || from_id || kind || to_kind || to_id)::uuid))
    where source_event <> 0;
drop index public.graph_tuples_once, public.graph_tuples_value_once;
