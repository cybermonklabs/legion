-- Deferred event maintenance cannot create a pair after its live issue has disappeared.
create or replace function public.recompute_issue_session(p_issue_key text, p_session_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  earliest timestamptz;
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  select issue.key, p_session_id, 'infinity'::timestamptz
    from public.issues issue
   where issue.key = p_issue_key
     for key share of issue
  on conflict (issue_key, session_id) do update
     set first_at = public.issue_sessions.first_at;

  select min(e.created_at)
    into earliest
    from public.events e
   where e.issue_key = p_issue_key
     and e.actor->>'kind' = 'session'
     and e.actor->>'id' = p_session_id;

  if earliest is null then
    delete from public.issue_sessions s
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  else
    update public.issue_sessions s
       set first_at = earliest
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  end if;
end;
$$;
revoke all on function public.recompute_issue_session(text, text) from public;
create or replace function public.events_issue_sessions_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  select new.issue_key, new.actor->>'id', new.created_at
    from public.issues issue
   where issue.key = new.issue_key
     and exists (select from public.events event where event.id = new.id)
     for key share of issue
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;
revoke all on function public.events_issue_sessions_inserted() from public;
create or replace function public.issue_sessions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.issue_sessions; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key); copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or (new.issue_key is distinct from old.issue_key) then
  perform 1 from public.issues p where p.key = t.issue_key for key share;
  if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not found then
    raise exception 'the named parent of issue_sessions is missing' using errcode = 'foreign_key_violation';
  end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.issue_sessions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_sessions for each row execute function public.issue_sessions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_sessions for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_sessions_row_security_stamp();
