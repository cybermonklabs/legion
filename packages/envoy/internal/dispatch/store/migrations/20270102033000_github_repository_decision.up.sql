-- Moves the decision on who can see a GitHub repository into the repository's row of github_repository_generations.
-- github_repository_visibility goes on for the release before, which keeps the decision in that table alone.
--
-- Two triggers carry each decision to the other place. They take no lock out of order, because both builds lock the
-- repository's row of github_repository_generations before they write a decision.
--
-- The decision brings its own repository id. visibility_repository_id says whose decision and stored files a name holds.
-- repository_id says for which repository that is confirmed, and is null while it is in doubt: then an event of any
-- repository ends the evidence. So the two can differ, and neither replaces the other.
--
-- A build of the older form stores the id 0 where GitHub names no repository. The trigger keeps the id that stands, as this
-- release does: with 0 the next answer would count as one of another repository, and the stored files would go.
--
-- A change of a repository that an earlier release stores clears its files and ends its evidence, as this release's does.
-- The evidence ends at the write, and the files go at the commit, also the one that came with that answer: a publisher takes
-- the lock of the files last, after the proofs of its reader. A trigger that took it at the write would make two publishers
-- wait for each other. Inside a trigger only such a change moves a generation, so that move tells the trigger at the commit
-- whose files go.
--
-- A table and not a view keeps the old name: the release before writes with `on conflict ... where v.generation <
-- excluded.generation`, and for a repository with no decision yet a view would show null there and drop the write.
--
-- No .down.sql: the release before works on this schema, so a rollback is the image alone.
set local lock_timeout = '3s';
lock table public.github_repository_generations, public.github_repository_visibility in access exclusive mode nowait;

-- The two checks are valid at once: they read only the columns that this statement adds, and its lock is held already.
alter table public.github_repository_generations
  add column visibility_repository_id bigint,
  add column visibility text,
  add column visibility_generation bigint,
  add column visibility_checked_at timestamptz,
  -- squawk-ignore constraint-missing-not-valid
  add constraint github_repository_generations_visibility_check
    check (visibility in ('', 'PUBLIC', 'PRIVATE', 'INTERNAL')),
  -- squawk-ignore constraint-missing-not-valid
  add constraint github_repository_generations_decision_check
    check (num_nulls(visibility_repository_id, visibility, visibility_generation, visibility_checked_at) in (0, 4));

insert into public.github_repository_generations as g
  (repository, visibility_repository_id, visibility, visibility_generation, visibility_checked_at)
select repository, repository_id, visibility, generation, validated_at
from public.github_repository_visibility
on conflict (repository) do update
set visibility_repository_id = excluded.visibility_repository_id, visibility = excluded.visibility,
    visibility_generation = excluded.visibility_generation, visibility_checked_at = excluded.visibility_checked_at;

do $$
begin
  if exists (
    select from public.github_repository_visibility v
    full join (select * from public.github_repository_generations where visibility is not null) g using (repository)
    where (v.repository_id, v.visibility, v.generation, v.validated_at)
      is distinct from (g.visibility_repository_id, g.visibility, g.visibility_generation, g.visibility_checked_at)
  ) then
    raise exception 'a decision on access differs between the two tables';
  end if;
end
$$;

create function public.github_repository_decision_from_old() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
begin
  if new.repository_id <> 0 and coalesce(
    (select visibility_repository_id <> new.repository_id from github_repository_generations where repository = new.repository),
    exists (select from github_snippet_files where repository = new.repository))
  then
    update github_repository_generations set generation = generation + 1 where repository = new.repository;
    perform pg_notify('dispatch_github_authority', '');
  end if;
  insert into github_repository_generations as g
    (repository, visibility_repository_id, visibility, visibility_generation, visibility_checked_at)
  values (new.repository, new.repository_id, new.visibility, new.generation, new.validated_at)
  on conflict (repository) do update
  set visibility_repository_id = coalesce(nullif(excluded.visibility_repository_id, 0), g.visibility_repository_id, 0),
      visibility = excluded.visibility, visibility_generation = excluded.visibility_generation,
      visibility_checked_at = excluded.visibility_checked_at
  where (g.visibility_repository_id, g.visibility, g.visibility_generation, g.visibility_checked_at)
    is distinct from (coalesce(nullif(excluded.visibility_repository_id, 0), g.visibility_repository_id, 0),
      excluded.visibility, excluded.visibility_generation, excluded.visibility_checked_at);
  return null;
end
$$;

create function public.github_repository_files_clear() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
begin
  perform pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0);
  delete from github_snippet_refs where repository = new.repository;
  delete from github_snippet_files where repository = new.repository;
  return null;
end
$$;

create function public.github_repository_decision_to_old() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
begin
  insert into github_repository_visibility as v (repository, repository_id, visibility, generation, validated_at)
  values (new.repository, new.visibility_repository_id, new.visibility, new.visibility_generation, new.visibility_checked_at)
  on conflict (repository) do update
  set repository_id = excluded.repository_id, visibility = excluded.visibility,
      generation = excluded.generation, validated_at = excluded.validated_at
  where (v.repository_id, v.visibility, v.generation, v.validated_at)
    is distinct from (excluded.repository_id, excluded.visibility, excluded.generation, excluded.validated_at);
  return null;
end
$$;

revoke execute on function public.github_repository_decision_from_old() from public;
create trigger github_repository_decision_from_old
  after insert or update of repository_id, visibility, generation, validated_at on public.github_repository_visibility
  for each row execute function public.github_repository_decision_from_old();

revoke execute on function public.github_repository_files_clear() from public;
create constraint trigger github_repository_files_clear
  after update of generation on public.github_repository_generations
  deferrable initially deferred
  for each row when (pg_trigger_depth() > 0) execute function public.github_repository_files_clear();

revoke execute on function public.github_repository_decision_to_old() from public;
create trigger github_repository_decision_to_old
  after insert or update of visibility_repository_id, visibility, visibility_generation, visibility_checked_at
  on public.github_repository_generations
  for each row when (new.visibility is not null) execute function public.github_repository_decision_to_old();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (visibility_repository_id, visibility, visibility_generation, visibility_checked_at)
      on public.github_repository_generations to dispatch_reader;
  end if;
end
$$;
