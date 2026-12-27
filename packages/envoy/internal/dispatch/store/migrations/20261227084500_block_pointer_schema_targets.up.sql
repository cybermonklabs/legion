set local lock_timeout = '500ms';

create or replace function public.dispatch_block_type_pointer_targets_direct(p_block_type text, p_attribute_name text)
returns text[]
language sql stable parallel safe
as $$
  select case when attribute.attributes ? 'targets'
              then array(select pg_catalog.jsonb_array_elements_text(attribute.attributes->'targets')) end
  from public.graph_tuples held
  join public.graph_nodes attribute on attribute.kind = held.from_kind and attribute.id = held.from_id
                                   and attribute.state <> 'gone'
  where held.kind = 'attribute_of' and held.to_kind = 'supertag'
    and held.to_id = $1 and held.from_kind = 'attribute' and held.asserted
    and attribute.attributes->>'name' = $2
    and not exists (select 1 from public.graph_tuples later
                    where later.from_kind = held.from_kind and later.from_id = held.from_id
                      and later.kind = held.kind and later.to_kind = held.to_kind
                      and later.to_id = held.to_id and later.seq > held.seq)
  order by held.seq desc
  limit 1
$$;
grant execute on function public.dispatch_block_type_pointer_targets_direct(text, text) to public;

create or replace function public.dispatch_block_type_pointer_targets(p_block_type text, p_attribute_name text)
returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select case when attribute.attributes ? 'targets'
              then array(select pg_catalog.jsonb_array_elements_text(attribute.attributes->'targets')) end
  from public.graph_nodes supertag
  join public.graph_tuples held on held.kind = 'attribute_of' and held.to_kind = 'supertag'
                               and held.to_id = supertag.id and held.from_kind = 'attribute' and held.asserted
  join public.graph_nodes attribute on attribute.kind = held.from_kind and attribute.id = held.from_id
  where supertag.kind = 'supertag' and supertag.id = $1
    and supertag.state <> 'gone' and supertag.owner = 'deployment' and supertag.subject_project is null
    and supertag.project_key is null and supertag.parties is null and supertag.subject_parties = '{}'
    and supertag.visibility <> 'author' and supertag.reader_person is null
    and supertag.target_project_keys = '{}' and not supertag.target_owner_required
    and supertag.copied_project_keys = '{}' and not supertag.copied_owner_required and supertag.copied_reader_people = '{}'
    and held.owner = 'deployment' and held.project_key is null and held.parties = '{}'
    and held.reader_person is null and held.target_project_keys = '{}'
    and held.copied_project_keys = '{}' and not held.copied_owner_required and held.copied_reader_people = '{}'
    and attribute.state <> 'gone' and attribute.owner = 'deployment' and attribute.subject_project is null
    and attribute.project_key is null and attribute.parties is null and attribute.subject_parties = '{}'
    and attribute.visibility <> 'author' and attribute.reader_person is null
    and attribute.target_project_keys = '{}' and not attribute.target_owner_required
    and attribute.copied_project_keys = '{}' and not attribute.copied_owner_required and attribute.copied_reader_people = '{}'
    and attribute.attributes->>'name' = $2
    and not exists (select 1 from public.graph_tuples later
                    where later.from_kind = held.from_kind and later.from_id = held.from_id
                      and later.kind = held.kind and later.to_kind = held.to_kind
                      and later.to_id = held.to_id and later.seq > held.seq)
  order by held.seq desc
  limit 1
$$;
revoke all on function public.dispatch_block_type_pointer_targets(text, text) from public, dispatch_row_limited;
grant execute on function public.dispatch_block_type_pointer_targets(text, text) to dispatch_app;
do $reader_grant$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_block_type_pointer_targets(text, text) from dispatch_reader;
  end if;
end
$reader_grant$;

create or replace function public.dispatch_viewer_block_type_pointer_targets(p_block_type text, p_attribute_name text)
returns text[]
language sql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
  select public.dispatch_block_type_pointer_targets($1, $2)
$$;
grant execute on function public.dispatch_viewer_block_type_pointer_targets(text, text) to public;

create or replace function public.block_pointer_targets(from_node text, attribute_name text)
returns text[]
language sql stable
as $$
  select case
    when current_user = 'dispatch_app' and not public.dispatch_viewer_open()
      then public.dispatch_viewer_block_type_pointer_targets(source.type, $2)
    else public.dispatch_block_type_pointer_targets_direct(source.type, $2)
  end
  from public.document_blocks source
  where source.node_id = $1
  limit 1
$$;

do $kept_reader$
declare
  old_epoch constant text := $$select concat_ws(' ', 'epoch', epochs.epoch) from backlink_count_epochs epochs$$;
  new_epoch constant text := $$select concat_ws(' ', 'epoch', epochs.epoch, (
			select string_agg(concat_ws(' ', 'definition', p.proname, p.oid, p.xmin, md5(pg_get_functiondef(p.oid))), ',' order by p.proname, p.oid)
			from unnest(array['dispatch_block_type_pointer_targets(text, text)', 'dispatch_block_type_pointer_targets_direct(text, text)', 'dispatch_viewer_block_type_pointer_targets(text, text)']) as kept(signature)
			join pg_proc p on p.oid = to_regprocedure(kept.signature)
		)) from backlink_count_epochs epochs$$;
  definition constant text := pg_get_functiondef('public.dispatch_kept_ask_counts_v1(text[], text, jsonb)'::regprocedure);
begin
  if length(definition) - length(replace(definition, old_epoch, '')) <> length(old_epoch) then
    raise exception 'dispatch_kept_ask_counts_v1 must name the epoch part once';
  end if;
  execute replace(definition, old_epoch, new_epoch);
end
$kept_reader$;
alter function public.dispatch_kept_ask_counts_v1(text[], text, jsonb)
  set search_path = pg_catalog, public, pg_temp;

insert into public.backlink_pending (kind, key) values ('everything', '');
