import re,os
root=os.environ['LEGION_WORKSPACE']+'/packages/envoy/internal/dispatch/store/migrations/'
base=open(root+'20261231211518_baseline.up.sql').read()
def fn(name):
    m=re.search(r'CREATE FUNCTION public\.'+name+r'\(.*?\n(?:end \$\$|\$\$);\n',base,re.S); assert m,name
    return m.group(0).replace('CREATE FUNCTION','create or replace function',1)
names=['priority_members_lock','priority_members_lock_shared','priority_members_trigger_lock','priority_members_recompute','issue_resolved_recompute','issues_priority_members_recompute','issues_issue_resolved']
was={n:fn(n) for n in names}
new=dict(was)
def sub(n,a,b):
    assert new[n].count(a)==1,(n,a,new[n].count(a)); new[n]=new[n].replace(a,b)
SHARED="perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);"
MARK="pg_catalog.current_setting('dispatch.dependency_locks', true) in ('tree', 'created')"
sub('priority_members_lock',"  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);\n",
"  if "+MARK+" then\n    "+SHARED+"\n  else\n    perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);\n  end if;\n")
RESULT='''  -- The key orders this recompute after each writer that holds no tree lock, and the trees order it
  -- after each that does: every read below sees all that they committed.
'''
sub('priority_members_recompute','''  -- Serialize all writers of priority_members (triggers and fill batches) before any read so each
  -- recompute reads a state strictly after every writer that held this lock before it.
  perform public.priority_members_trigger_lock('priority_members_recompute', true);
''',RESULT+'''  perform public.priority_members_trigger_lock('priority_members_recompute', true);
  perform public.dependency_trees_hold(p_root_keys);
''')
sub('priority_members_recompute','''  if p_priority_id is not null then
    delete from''','''  -- A writer of a target's stored fields holds its issues row and waits for no tree. One in flight
  -- would copy its fields onto the rows that this deletes, so a marked write runs again. It does not
  -- wait for the row: that writer can wait for the key, which this transaction holds.
  if '''+MARK+''' then
    begin
      perform from public.issues where key = any(v_targets) order by key for share nowait;
    exception when lock_not_available then
      raise exception 'priority_members_recompute: another write holds the row of an issue whose members it computes'
        using errcode = 'serialization_failure';
    end;
  end if;

  if p_priority_id is not null then
    delete from''')
sub('issue_resolved_recompute','''  -- Serialize every writer of issue_resolved and priority_members (both tables' triggers and fill
  -- batches) before any read, so each recompute reads a state strictly after every writer that
  -- held this lock before it.
  perform public.priority_members_lock();
''',RESULT+'''  perform public.priority_members_lock();
  perform public.dependency_trees_hold(p_root_keys);
''')

sub('issues_priority_members_recompute',"begin\n  perform","begin\n  if tg_op = 'UPDATE' then\n    perform public.dependency_trees_hold(array[old.parent_key], case when old.parent_key is null then old.key end);\n  end if;\n  perform")
sub('issues_issue_resolved',"begin\n  perform","begin\n  if tg_op = 'UPDATE' and old.parent_key is distinct from new.parent_key then\n    perform public.dependency_trees_hold(array[old.parent_key], case when old.parent_key is null then old.key end);\n  end if;\n  perform")
sub('priority_members_lock_shared',"  if pg_catalog.current_setting('dispatch.priority_members_exclusive', true) = 'on' then","  if pg_catalog.current_setting('dispatch.priority_members_exclusive', true) = 'on' then")
HOLD="""create function public.dependency_trees_hold(p_issue_keys text[], p_former_root text default null) returns void
    language plpgsql security definer
    set search_path to 'pg_catalog', 'public', 'pg_temp'
    as $$
declare
  v_marker text := pg_catalog.current_setting('dispatch.dependency_locks', true);
  v_roots text[];
  v_before text[];
  v_root text;
  v_held boolean;
begin
  if v_marker is null or v_marker not in ('tree', 'created') then
    return;
  end if;
  """+SHARED+"""
  for v_reading in 1..2 loop
    with recursive up (at, above) as (
      select i.key, i.parent_key from public.issues i where i.key = any(p_issue_keys)
      union
      select parent.key, parent.parent_key from up join public.issues parent on parent.key = up.above
    )
    select coalesce(pg_catalog.array_agg(up.at order by up.at), '{}') into v_roots from up where up.above is null;
    if v_reading = 2 then
      if v_roots is distinct from v_before then
        raise exception 'the issue trees % of a write changed to % while it took them', v_before, v_roots
          using errcode = 'serialization_failure';
      end if;
      return;
    end if;
    v_before := v_roots;
    foreach v_root in array pg_catalog.array_remove(v_roots || p_former_root, null) loop
      if v_marker = 'tree' then
        v_held := pg_catalog.pg_try_advisory_xact_lock(x'54524545'::int, pg_catalog.hashtext(v_root));
      else
        v_held := pg_catalog.pg_try_advisory_xact_lock_shared(x'54524545'::int, pg_catalog.hashtext(v_root));
      end if;
      if not v_held then
        raise exception 'a write does not hold the tree of %, which another write holds', v_root
          using errcode = 'serialization_failure';
      end if;
    end loop;
  end loop;
end $$;

revoke all on function public.dependency_trees_hold(text[], text) from public;
grant execute on function public.dependency_trees_hold(text[], text) to dispatch_app;
"""
NAME='20270102050000_marked_writes_share_the_priority_members_key'
up="""-- """+NAME+""".up.sql
--
-- A graph write that holds the locks of its issue trees marks its transaction (dispatch.dependency_locks), and takes the
-- key of priority_members and issue_resolved shared. So writes on unrelated trees compute those rows side by side. Each
-- other transaction keeps today's modes: a recompute takes the key exclusive, and so waits for each marked write.
--
-- The marker is 'created' for a create, which adds its issue to a tree that it holds shared, and 'tree' for each other
-- write, which holds the trees that it changes exclusive. The recomputes do not trust it: dependency_trees_hold tries the
-- lock of each tree that they read, in the mode that the marker promises, and a write that missed one ends with 40001,
-- stores nothing and runs again. It tries and never waits, since it takes them after the key and a write's own rounds
-- (treelocks.Lock) take them before it.

set local lock_timeout = '3s';

"""+HOLD+"\n"+"\n\n".join(new[n].rstrip() for n in names if new[n]!=was[n])+"\n"
down="""-- """+NAME+""".down.sql
--
-- Each recompute takes the key of priority_members and issue_resolved exclusive again, and reads no tree lock.

"""+"\n\n".join(was[n].rstrip() for n in names if new[n]!=was[n])+"\n\ndrop function public.dependency_trees_hold(text[], text);\n"
out=os.environ['TMPDIR']+'/new/p2/'
open(out+NAME+'.up.sql','w').write(up); open(out+NAME+'.down.sql','w').write(down)
print([n for n in names if new[n]!=was[n]])
