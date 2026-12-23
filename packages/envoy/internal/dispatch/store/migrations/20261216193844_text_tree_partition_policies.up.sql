-- Install the class-W policies of one display-tree relation. The parent has its own migration;
-- this function also restores those policies if the recovery command recreates the parent.
-- It runs with the caller's rights, locks only the named relation, and changes no rows.
create function public.dispatch_secure_text_tree_relation(table_name text) returns void
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  target text := format('%I.%I', 'public', table_name);
  enabled boolean;
  policies text[];
begin
  if table_name not in ('text_trees', 'text_trees_legacy') and table_name !~ '^text_trees_v-?[0-9]+$'
     and not exists (select from pg_inherits where inhparent = to_regclass('public.text_trees')
                     and inhrelid = to_regclass(target)) then
    return;
  end if;
  -- The function can precede the parent policy on a historical migration cut.
  if not exists (select from pg_class where oid = to_regclass('public.text_trees')
                 and relkind = 'p' and (table_name = 'text_trees' or relrowsecurity)) then
    return;
  end if;
  begin
    execute format('lock table only %s in access exclusive mode', target);
  exception when undefined_table then
    -- Retention may have retired the legacy partition or dropped a listed child.
    return;
  end;
  select c.relrowsecurity, array(select p.polname::text from pg_policy p where p.polrelid = c.oid)
    into strict enabled, policies from pg_class c where c.oid = target::regclass;
  if not enabled then
    execute format('alter table only %s enable row level security', target);
  end if;
  if not ('viewer' = any(policies)) then
    execute format('create policy viewer on %s for all to dispatch_app
      using (public.dispatch_rule_w()) with check (public.dispatch_rule_w())', target);
  end if;
  if not ('other_roles' = any(policies)) then
    execute format('create policy other_roles on %s for all to public
      using (not public.dispatch_request_role()) with check (not public.dispatch_request_role())', target);
  end if;
  if not ('limited_reader' = any(policies)) then
    execute format('create policy limited_reader on %s as restrictive for select to dispatch_row_limited
      using (public.dispatch_limited_rule_w())', target);
  end if;
end;
$$;
revoke execute on function public.dispatch_secure_text_tree_relation(text) from public;
