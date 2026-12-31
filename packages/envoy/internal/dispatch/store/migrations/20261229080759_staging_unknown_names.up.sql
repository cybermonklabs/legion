-- unknown_names_only_members is whether the unknown_reason of a staging of verdict unknown names no pull request but its
-- members. It is false for a reason that copies the name of a job, the label of a target or the text of a file. Null says
-- that this is not known, as in a row written without the column.
set local lock_timeout = '500ms';
alter table public.merge_bot_stagings add column unknown_names_only_members boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (unknown_names_only_members) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
