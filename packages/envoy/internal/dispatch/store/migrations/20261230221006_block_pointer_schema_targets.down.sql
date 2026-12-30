set local lock_timeout = '500ms';

create or replace function public.block_pointer_targets(from_node text, attribute_name text)
returns text[]
language sql stable
as $$
  select case when attribute.attributes ? 'targets'
              then array(select jsonb_array_elements_text(attribute.attributes->'targets')) end
  from document_blocks source
  join graph_tuples held on held.kind = 'attribute_of' and held.to_kind = 'supertag'
                        and held.to_id = source.type and held.from_kind = 'attribute' and held.asserted
  join graph_nodes attribute on attribute.kind = held.from_kind and attribute.id = held.from_id
                            and attribute.state <> 'gone'
  where source.node_id = $1 and attribute.attributes->>'name' = $2
    and not exists (select 1 from graph_tuples later
                    where later.from_kind = held.from_kind and later.from_id = held.from_id
                      and later.kind = held.kind and later.to_kind = held.to_kind
                      and later.to_id = held.to_id and later.seq > held.seq)
  order by held.seq desc
  limit 1
$$;

do $kept_reader$
declare
  old_epoch constant text := $$select concat_ws(' ', 'epoch', epochs.epoch) from backlink_count_epochs epochs$$;
  new_epoch constant text := $$select concat_ws(' ', 'epoch', epochs.epoch, (
			select string_agg(concat_ws(' ', 'definition', p.proname, p.oid, p.xmin, md5(pg_get_functiondef(p.oid))), ',' order by p.proname, p.oid)
			from unnest(array['dispatch_block_type_pointer_targets(text[], text)', 'dispatch_block_type_pointer_targets_direct(text[], text)', 'dispatch_viewer_block_type_pointer_targets(text[], text)']) as kept(signature)
			join pg_proc p on p.oid = to_regprocedure(kept.signature)
		)) from backlink_count_epochs epochs$$;
  definition constant text := pg_get_functiondef('public.dispatch_kept_ask_counts_v1(text[], text, jsonb)'::regprocedure);
begin
  if length(definition) - length(replace(definition, new_epoch, '')) <> length(new_epoch) then
    raise exception 'dispatch_kept_ask_counts_v1 must name the schema-helper epoch part once';
  end if;
  execute replace(definition, new_epoch, old_epoch);
end
$kept_reader$;
alter function public.dispatch_kept_ask_counts_v1(text[], text, jsonb)
  set search_path = pg_catalog, public, pg_temp;

drop function public.dispatch_viewer_block_type_pointer_targets(text[], text);
drop function public.dispatch_block_type_pointer_targets(text[], text);
drop function public.dispatch_block_type_pointer_targets_direct(text[], text);

insert into public.backlink_pending (kind, key) values ('everything', '');
