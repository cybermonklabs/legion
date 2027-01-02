-- 20270102032002_component_facts_compared.up.sql
--
-- components holds the times and the digest of each component, and triggers still copy each write to and from component_facts,
-- which no release at or above the rollback floor names. 20270102032003 takes the triggers off and 20270102032004 drops the
-- table.
--
-- If the two tables hold different values for one component, this migration fails, and the triggers and the table stay. It is
-- a file of its own, because the next one locks components, and a migration that stops the reads of components may touch no
-- other table. The triggers keep the two tables equal until then. Facts of a component that is gone go with their table.
--
-- No .down.sql: it changes nothing.
do $$
declare
  compared bigint;
  gone bigint;
  differing bigint;
begin
  select count(*), count(*) filter (where c.id is null),
    count(*) filter (where c.id is not null
      and (c.made_at, c.changed_at, c.digest) is distinct from (f.made_at, f.changed_at, f.digest))
  into compared, gone, differing
  from public.component_facts f
  left join public.components c on c.project_key = f.project_key and c.id = f.id;
  if differing > 0 then
    raise exception 'components and component_facts differ in % of % rows', differing, compared;
  end if;
  if compared > 0 then
    raise warning 'compared % rows of component_facts with components: % of no component', compared, gone;
  end if;
end
$$;
