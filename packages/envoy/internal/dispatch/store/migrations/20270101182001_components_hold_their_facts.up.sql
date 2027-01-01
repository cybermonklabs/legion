-- 20270101182001_components_hold_their_facts.up.sql: a component's own row holds when it was made, when it last changed and the
-- digest that tells a change. Until this release component_facts held the three values beside the row, since an import deleted
-- each component and added it again.
--
-- The release before this one deletes and adds each component of a source at every import, and reads and writes
-- component_facts. This release changes the row of components and names component_facts nowhere. Between the two:
--
--   - A component that is added with none of the three values takes them from component_facts, so a component that the older
--     release deletes and adds again keeps its times.
--   - A change of a value in either table is made in the other one.
--   - The facts of a deleted component go at the commit, and only if no component has its key then. At the delete itself
--     nobody can tell a component that the older release adds again from one that is gone.
--
-- Every writer of either table, in both releases, locks the source's row of architecture_sources before it writes, and an import
-- locks the rows of all the project's sources. So no two transactions write the facts of one component at a time.
--
-- The triggers end in the release whose rollback floor is this one. component_facts goes in the release after it.
--
-- Locks, to the commit: SHARE ROW EXCLUSIVE on both tables, taken together at once or not at all. Reads go on. Production held
-- 166 components on 1 January 2027.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

lock table public.component_facts, public.components in share row exclusive mode nowait;

update public.components c
set made_at = f.made_at, changed_at = f.changed_at, digest = f.digest
from public.component_facts f
where f.project_key = c.project_key and f.id = c.id;

do $$
declare
  compared bigint;
  missing bigint;
  differing bigint;
begin
  select count(*), count(*) filter (where c.id is null),
    count(*) filter (where c.id is not null
      and (c.made_at, c.changed_at, c.digest) is distinct from (f.made_at, f.changed_at, f.digest))
  into compared, missing, differing
  from public.component_facts f
  left join public.components c on c.project_key = f.project_key and c.id = f.id;
  if differing > 0 then
    raise exception 'components and component_facts differ in % of % rows after the copy', differing, compared;
  end if;
  if compared > 0 then
    raise warning 'compared % rows of component_facts with components: % of no component, % with other values',
      compared, missing, differing;
  end if;
end
$$;

create function public.components_take_facts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  select f.made_at, f.changed_at, f.digest into new.made_at, new.changed_at, new.digest
  from public.component_facts f where f.project_key = new.project_key and f.id = new.id;
  return new;
end
$$;

create function public.components_mirror_facts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if num_nonnulls(new.made_at, new.changed_at, new.digest) = 0 then
    update public.component_facts f set made_at = null, changed_at = null, digest = null
    where f.project_key = new.project_key and f.id = new.id
      and num_nonnulls(f.made_at, f.changed_at, f.digest) > 0;
    return null;
  end if;
  insert into public.component_facts as f (project_key, id, made_at, changed_at, digest)
  values (new.project_key, new.id, new.made_at, new.changed_at, new.digest)
  on conflict (project_key, id) do update
  set made_at = excluded.made_at, changed_at = excluded.changed_at, digest = excluded.digest
  where (f.made_at, f.changed_at, f.digest) is distinct from (excluded.made_at, excluded.changed_at, excluded.digest);
  return null;
end
$$;

create function public.component_facts_mirror() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    update public.components c set made_at = null, changed_at = null, digest = null
    where c.project_key = old.project_key and c.id = old.id
      and num_nonnulls(c.made_at, c.changed_at, c.digest) > 0;
    return null;
  end if;
  update public.components c set made_at = new.made_at, changed_at = new.changed_at, digest = new.digest
  where c.project_key = new.project_key and c.id = new.id
    and (c.made_at, c.changed_at, c.digest) is distinct from (new.made_at, new.changed_at, new.digest);
  return null;
end
$$;

create function public.components_drop_facts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.component_facts f
  where f.project_key = old.project_key and f.id = old.id
    and not exists (select 1 from public.components c where c.project_key = old.project_key and c.id = old.id);
  return null;
end
$$;

revoke execute on function public.components_take_facts(), public.components_mirror_facts(),
  public.component_facts_mirror(), public.components_drop_facts() from public;

create trigger components_take_facts before insert on public.components
  for each row when (num_nonnulls(new.made_at, new.changed_at, new.digest) = 0)
  execute function public.components_take_facts();
create trigger components_mirror_facts after insert or update of made_at, changed_at, digest on public.components
  for each row execute function public.components_mirror_facts();
create constraint trigger components_drop_facts after delete on public.components
  deferrable initially deferred
  for each row execute function public.components_drop_facts();
create trigger component_facts_mirror after insert or update of made_at, changed_at, digest or delete
  on public.component_facts
  for each row execute function public.component_facts_mirror();
