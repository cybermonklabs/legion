-- A hand write only appends debt. No index, sequence or external value is read by that insert.
-- Cursor values belong to the drain and retain TOAST storage so every legal member key fits.
set local lock_timeout = '500ms';

create table public.priority_member_projects_owed (
    id uuid not null default gen_random_uuid(),
    issue_key text storage plain,
    cursor_priority text,
    cursor_issue text,
    owed_at timestamptz not null default clock_timestamp()
);

alter table public.priority_member_projects_owed enable row level security;
create policy viewer on public.priority_member_projects_owed for all to public
    using ((select not dispatch_request_role()))
    with check ((select not dispatch_request_role()));

create function public.priority_members_key_same(a text, b text) returns boolean
language plpgsql security invoker set search_path = pg_catalog, public as $$
begin
    if a is null or b is null then
        return a is null and b is null;
    end if;
    if pg_column_toast_chunk_id(a) is not null or pg_column_toast_chunk_id(b) is not null then
        return false;
    end if;
    if octet_length(a) <> octet_length(b) then
        return false;
    end if;
    return a = b;
end $$;

-- Custom plans detoast parameter constants before the header checks can reject external keys.
create function public.priority_members_owe(p_key text) returns void
language plpgsql security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan as $$
begin
    insert into public.priority_member_projects_owed (issue_key)
    values (case when pg_column_toast_chunk_id(p_key) is null and octet_length(p_key) <= 1000 then p_key end);
end $$;

create function public.issues_priority_members_owe() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan as $$
begin
    if tg_op = 'TRUNCATE' then
        perform public.priority_members_owe(null);
    elsif tg_op = 'DELETE' then
        perform public.priority_members_owe(old.key);
    elsif tg_op = 'UPDATE' then
        perform public.priority_members_owe(old.key);
        if tg_name = 'issues_priority_members_key' then
            perform public.priority_members_owe(new.key);
        end if;
    else
        perform public.priority_members_owe(new.key);
    end if;
    return null;
end $$;

create trigger issues_priority_members_project after update of project_key on public.issues
    for each row when (not public.priority_members_key_same(old.project_key, new.project_key))
    execute function public.issues_priority_members_owe();
create trigger issues_priority_members_key after update of key on public.issues
    for each row when (not public.priority_members_key_same(old.key, new.key))
    execute function public.issues_priority_members_owe();
create trigger issues_priority_members_deleted after delete on public.issues
    for each row execute function public.issues_priority_members_owe();
create trigger issues_priority_members_truncated after truncate on public.issues
    for each statement execute function public.issues_priority_members_owe();
create trigger issues_priority_members_inserted after insert on public.issues
    for each row when (new.parent_key is null)
    execute function public.issues_priority_members_owe();
