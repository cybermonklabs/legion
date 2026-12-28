-- 20261227064953_text_tree_partition_access.up.sql - each partition of text_trees refuses requests as text_trees does.
--
-- PostgreSQL applies the policies and rights of a partitioned table only to a statement that names
-- that table. A detached partition counts too, because a repair can attach it again.
--
-- The comment on dispatch_row_security holds what the partition had before, because the down file
-- must give back that and no more.
--
-- Row security and a policy take ACCESS EXCLUSIVE. The lock on text_trees takes its partitions with it, and a detached one
-- is locked alone. Neither lock waits, since a wait would hold the tables that are locked already.
set local lock_timeout = '500ms';
lock table public.text_trees in access exclusive mode nowait;

do $partitions$
declare
  part record;
begin
  for part in
    select * from (
      select c.oid::regclass as name, c.relname, c.relrowsecurity as secured,
             closed.oid is not null as closed, others.oid is not null as others,
             pg_catalog.obj_description(closed.oid, 'pg_policy') as comment,
             (select coalesce(jsonb_object_agg(role, privileges), '{}')
                from (select held.grantee::regrole::text as role, jsonb_agg(lower(held.privilege_type) order by held.privilege_type) as privileges
                        from pg_catalog.aclexplode(c.relacl) held
                       where held.grantee in ('dispatch_app'::regrole, 'dispatch_open'::regrole)
                         and held.privilege_type in ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
                       group by held.grantee) given) as rights
        from pg_catalog.pg_class c
        left join pg_catalog.pg_policy closed on closed.polrelid = c.oid and closed.polname = 'dispatch_row_security'
        left join pg_catalog.pg_policy others on others.polrelid = c.oid and others.polname = 'dispatch_other_roles'
       where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
         and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$'
           or exists (select from pg_catalog.pg_inherits i
                       where i.inhrelid = c.oid and i.inhparent = 'public.text_trees'::regclass))
    ) standing
    where not (secured and closed and others) or rights <> '{}'
    order by relname
  loop
    execute format('lock table only %s in access exclusive mode nowait', part.name);
    if not part.secured then
      execute format('alter table only %s enable row level security', part.name);
    end if;
    if not part.closed then
      execute format('create policy dispatch_row_security on %s to dispatch_app using (false) with check (false)', part.name);
    end if;
    if not part.others then
      execute format('create policy dispatch_other_roles on %s using (not (select public.dispatch_request_role() or current_user = ''dispatch_open''))', part.name);
    end if;
    execute format('revoke select, insert, update, delete on %s from dispatch_app, dispatch_open', part.name);
    execute format('comment on policy dispatch_row_security on %s is %L', part.name,
      jsonb_build_object('text_tree_partition_access', jsonb_build_object('secured', part.secured,
        'closed', part.closed, 'others', part.others, 'comment', part.comment, 'rights', part.rights)));
  end loop;
end
$partitions$;
