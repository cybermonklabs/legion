-- 20261229080400_open_role.up.sql - the role of a request while row security is off and nobody's access is limited, for a
-- build of step 2 (dispatch_role_for_build).
--
-- dispatch_open has the rights of dispatch_app, given to it by name, and on each table with row security that requests
-- use a policy that admits it to every row. It must not be a member of dispatch_app: the policies of a role reach its
-- members too, and PostgreSQL would then plan each of them for every read.
--
-- A migration names dispatch_app alone. The runner calls dispatch_equal_request_roles() at the end of each run. Once this
-- file is recorded it also calls it after each file that names a right or a policy, in the file's transaction, so a
-- server that works as dispatch_open never meets a table or a function that only dispatch_app may use. The default
-- rights serve a new table, also one that a server makes between two runs.
--
-- It comes before each file that closes a table: a login that may not make the role or end its membership stops here.
do $$
declare
  held record;
  steps text[] := '{}';
begin
  begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_open') then
      create role dispatch_open nologin noinherit nobypassrls;
    end if;
  exception when duplicate_object or unique_violation then null;
  end;
  for held in
    select grantor::regrole as grantor from pg_catalog.pg_auth_members
    where roleid = 'dispatch_app'::regrole and member = 'dispatch_open'::regrole
  loop
    execute pg_catalog.format('revoke dispatch_app from dispatch_open granted by %s', held.grantor);
  end loop;
  if pg_catalog.pg_has_role('dispatch_open', 'dispatch_app', 'MEMBER') then
    raise insufficient_privilege;
  end if;
  begin
    if not pg_catalog.pg_has_role(current_user, 'dispatch_open', 'SET') then
      grant dispatch_open to current_user with set true, inherit false;
    end if;
  exception when unique_violation then null;
  end;
exception when insufficient_privilege then
  if to_regrole('dispatch_open') is null then
    steps := steps || '"create role dispatch_open nologin noinherit"'::text;
  end if;
  for held in
    select roleid::regrole as role, grantor::regrole as grantor from pg_catalog.pg_auth_members
    where member = to_regrole('dispatch_open') and pg_catalog.pg_has_role(roleid, 'dispatch_app', 'MEMBER')
  loop
    steps := steps || pg_catalog.format('"revoke %s from dispatch_open granted by %s"', held.role, held.grantor);
  end loop;
  steps := steps || pg_catalog.format('"grant dispatch_open to %I with set true, inherit false"', current_user);
  raise exception using errcode = 'insufficient_privilege', message = pg_catalog.format(
    'the login %I may not make the role dispatch_open, take it or end its membership in dispatch_app, so the migration stopped '
    'before it changed anything. A database administrator runs %s. Then run the migration again.',
    current_user, pg_catalog.array_to_string(steps, ', then '));
end
$$;

alter default privileges in schema public grant select, insert, update, delete on tables to dispatch_open;
alter default privileges in schema public grant usage, select, update on sequences to dispatch_open;

-- Whether the rule of a policy, as pg_policy stores it, is the constant false. pg_get_expr would answer that too, but it opens
-- the policy's table, so the end of each run would wait for a table that somebody holds. PostgreSQL stores the default of
-- known in the same form as a rule, except for the location, which some versions keep.
create function public.dispatch_rule_is_false(rule pg_node_tree, known boolean default false) returns boolean
language sql stable parallel safe
set search_path = pg_catalog, pg_temp
as $$
  select '(' || regexp_replace(rule::text, ':location -?\d+', '') || ')' = regexp_replace(p.proargdefaults::text, ':location -?\d+', '')
    from pg_proc p where p.oid = 'public.dispatch_rule_is_false(pg_node_tree, boolean)'::regprocedure
$$;
revoke all on function public.dispatch_rule_is_false(pg_node_tree, boolean) from public;

-- It compares the rights that each role was given itself. has_table_privilege would also count what a role inherits, and
-- would find nothing to give to a member. The policy of dispatch_open shows every row, so it stands only where a policy
-- for dispatch_app has a rule other than false. Where dispatch_app has policies and each is false, dispatch_open gets no
-- right either, also where dispatch_app still has one.
create function public.dispatch_equal_request_roles() returns void
language plpgsql
set search_path = pg_catalog, pg_temp
as $$
declare
  change text;
begin
  for change in
    with served as materialized (
      select p.polrelid as id from pg_policy p
       where p.polpermissive and 'dispatch_app'::regrole = any(p.polroles)
         and false = any(array[public.dispatch_rule_is_false(p.polqual), public.dispatch_rule_is_false(p.polwithcheck)])
    ), closed as materialized (
      select c.oid as id from pg_class c
       where c.relrowsecurity and c.oid not in (select id from served)
         and exists (select from pg_policy p where p.polrelid = c.oid and p.polpermissive and 'dispatch_app'::regrole = any(p.polroles))
    ), held as materialized (
      select named.kind, named.id, acl.grantee, acl.privilege_type || named.part as privilege
        from (
          select 'schema', n.oid, '', n.nspacl from pg_namespace n where n.nspname = 'public'
          union all
          select case c.relkind when 'S' then 'sequence' else 'table' end, c.oid, '', c.relacl
            from pg_class c where c.relacl is not null and c.relnamespace = 'public'::regnamespace
          union all
          select 'table', c.oid, format(' (%I)', a.attname), a.attacl
            from pg_attribute a join pg_class c on c.oid = a.attrelid
           where a.attacl is not null and c.relnamespace = 'public'::regnamespace
          union all
          select 'routine', p.oid, '', p.proacl from pg_proc p where p.proacl is not null and p.pronamespace = 'public'::regnamespace
          union all
          select 'type', t.oid, '', t.typacl from pg_type t where t.typacl is not null and t.typnamespace = 'public'::regnamespace
        ) named(kind, id, part, rights)
        cross join lateral aclexplode(named.rights) acl
       where acl.grantee = 'dispatch_open'::regrole
          or acl.grantee = 'dispatch_app'::regrole and not (named.kind = 'table' and named.id in (select id from closed))
    ), differs as (
      select kind, id, array_agg(distinct privilege) filter (where grantee = 'dispatch_app'::regrole) as given
        from held group by kind, id
      having array_agg(distinct privilege) filter (where grantee = 'dispatch_app'::regrole)
          is distinct from array_agg(distinct privilege) filter (where grantee = 'dispatch_open'::regrole)
    ), named as (
      select given, kind || ' ' || case kind
               when 'schema' then id::regnamespace::text
               when 'routine' then id::regprocedure::text
               when 'type' then id::regtype::text
               else id::regclass::text end as object
        from differs
    )
    select format('revoke all on %s from dispatch_open', object)
           || case when given is null then '' else format('; grant %s on %s to dispatch_open', array_to_string(given, ', '), object) end
      from named
    union all
    select format('create policy dispatch_open_role on %s to dispatch_open using (true) with check (true)', c.oid::regclass)
      from pg_class c
     where c.relrowsecurity and c.oid in (select id from served)
       and c.oid in (select id from held where kind = 'table' and grantee = 'dispatch_app'::regrole)
       and not exists (select from pg_policy p where p.polrelid = c.oid and p.polname = 'dispatch_open_role')
    union all
    select format('drop policy dispatch_open_role on %s', p.polrelid::regclass)
      from pg_policy p join pg_class c on c.oid = p.polrelid
     where p.polname = 'dispatch_open_role' and c.relnamespace = 'public'::regnamespace and c.oid not in (select id from served)
  loop
    execute change;
  end loop;
end
$$;
revoke all on function public.dispatch_equal_request_roles() from public;
