-- The lens catalogue's current entries and sources, and their current words and relations, that limited members may read.
set local lock_timeout = '500ms';
create function public.dispatch_shared_catalogue() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with entries as materialized (
    select n.id from public.graph_nodes n
    where n.kind = 'lens_kind' and n.state <> 'gone' and n.owner = 'deployment' and n.subject_project is null
      and n.project_key is null and n.parties is null and n.visibility <> 'author' and n.reader_person is null
      and n.target_project_keys = '{}' and not n.target_owner_required
      and n.copied_project_keys = '{}' and not n.copied_owner_required and n.copied_reader_people = '{}'
  ), sources as (
    select distinct n.id from entries
    cross join lateral (
      select distinct on (t.to_id) t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'lens_kind' and t.from_id = entries.id and t.kind = 'constrained_by'
        and t.to_kind = 'constraint' and t.to_kind <> 'value'
      order by t.to_id, t.seq desc
    ) named
    join public.graph_nodes n on n.kind = 'constraint' and n.id = named.to_id
    where named.asserted and n.state <> 'gone' and n.owner = 'deployment' and n.subject_project is null
      and n.project_key is null and n.parties is null and n.visibility <> 'author' and n.reader_person is null
      and n.target_project_keys = '{}' and not n.target_owner_required
      and n.copied_project_keys = '{}' and not n.copied_owner_required and n.copied_reader_people = '{}'
  )
  select array(select 'lens_kind/' || id from entries union all select 'constraint/' || id from sources)
$$;
revoke all on function public.dispatch_shared_catalogue() from public;
grant execute on function public.dispatch_shared_catalogue() to dispatch_app;

create function public.dispatch_shared_catalogue_tuples() returns bigint[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with shared as materialized (
    select named.address, split_part(named.address, '/', 1) as kind, split_part(named.address, '/', 2) as id
    from unnest(public.dispatch_shared_catalogue()) as named(address)
  ), newest as (
    select word.* from shared
    cross join lateral (
      select distinct on (t.kind) t.*
      from public.graph_tuples t
      where t.from_kind = shared.kind and t.from_id = shared.id and t.to_kind = 'value'
      order by t.kind, t.seq desc
    ) word
    union all
    select named.* from shared
    cross join lateral (
      select distinct on (t.to_id) t.*
      from public.graph_tuples t
      where t.from_kind = shared.kind and t.from_id = shared.id and t.kind = 'constrained_by'
        and t.to_kind = 'constraint' and t.to_kind <> 'value'
      order by t.to_id, t.seq desc
    ) named
    where shared.kind = 'lens_kind' and exists (select from shared source where source.address = 'constraint/' || named.to_id)
  )
  select array(select newest.seq from newest where newest.asserted and newest.owner = 'deployment' and newest.project_key is null
    and newest.reader_person is null and newest.target_project_keys = '{}'
    and newest.copied_project_keys = '{}' and not newest.copied_owner_required and newest.copied_reader_people = '{}')
$$;
revoke all on function public.dispatch_shared_catalogue_tuples() from public;
grant execute on function public.dispatch_shared_catalogue_tuples() to dispatch_app;
