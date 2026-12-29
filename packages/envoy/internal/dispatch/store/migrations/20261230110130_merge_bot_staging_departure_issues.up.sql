-- The issue each member's notice tells after an unknown or stalled ending, keyed by the member's
-- pull request number, where it is not the claim the member was staged with: the claim the
-- latest evaluation knew at the staged head when the staging ended. An empty value tells no
-- issue. A member with no entry tells its staged claim. mergebotstore.Store.EndUnknownStaging and
-- EndStalledStaging write it with the verdict, and the untold-notice query reads it.
-- Rollout: a column with a constant default, which rewrites no row and keeps every insert and
-- update of the release before this one valid; that release never reads it, and its notices tell
-- the staged claims. The catalog change holds merge_bot_stagings ACCESS EXCLUSIVE for its catalog
-- write.
alter table merge_bot_stagings add column departure_issues jsonb not null default '{}'::jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (departure_issues) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
