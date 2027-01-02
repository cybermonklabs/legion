-- 20270102103243_workspace_group_set.up.sql
--
-- When the group set that the role front's feed told Dispatch last (PUT /api/internal/groups) was
-- read from Google Workspace. Dispatch keeps each group of that set in access_groups and
-- access_group_members, named workspace.<local part of its address>, and this one row says how old
-- those members are: the start of the Workspace read that gave them (as_of), when Dispatch stored
-- them (told_at) and who told them (told_by).
--
-- A set whose as_of is not after the stored one changes nothing. Once as_of is more than 15 minutes
-- old, Dispatch takes every member out of every workspace.* group until a newer set comes.
--
-- The table names no project. The release before this one neither reads nor writes it, so it serves
-- beside this one while the release rolls. The read role (dispatch_reader) reads the columns, which hold
-- no credential.
create table workspace_group_set (
    one boolean primary key default true check (one),
    as_of timestamptz not null,
    told_at timestamptz not null,
    told_by text not null
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (one, as_of, told_at, told_by) on public.workspace_group_set to dispatch_reader;
  end if;
end
$$;
