-- Moves the decision on who can see a GitHub repository into the repository's row of github_repository_generations.
-- github_repository_visibility goes on for the release before, which reads and writes that table alone.
--
-- Two triggers carry each decision to the other place. They take no lock out of order, because both builds lock the
-- repository's row of github_repository_generations before they write a decision.
--
-- github_repository_decision_keeps_id is for the release before too. It refuses an answer that is older than the stored
-- decision, and still writes that answer's repository id into github_repository_generations. The id now belongs to the
-- decision beside it, so it changes only with one.
--
-- A table and not a view keeps the old name: the release before writes with `on conflict ... where v.generation <
-- excluded.generation`, and for a repository with no decision yet a view would show null there and drop the write.
--
-- No .down.sql: the release before works on this schema, so a rollback is the image alone.
set local lock_timeout = '3s';
lock table public.github_repository_generations, public.github_repository_visibility in access exclusive mode nowait;

-- The two checks are valid at once: they read only the columns that this statement adds, and its lock is held already.
alter table public.github_repository_generations
  add column visibility text,
  add column visibility_generation bigint,
  add column visibility_checked_at timestamptz,
  -- squawk-ignore constraint-missing-not-valid
  add constraint github_repository_generations_visibility_check
    check (visibility in ('', 'PUBLIC', 'PRIVATE', 'INTERNAL')),
  -- squawk-ignore constraint-missing-not-valid
  add constraint github_repository_generations_decision_check
    check (num_nulls(visibility, visibility_generation, visibility_checked_at) in (0, 3));

insert into public.github_repository_generations as g
  (repository, repository_id, visibility, visibility_generation, visibility_checked_at)
select v.repository, nullif(v.repository_id, 0), v.visibility, v.generation, v.validated_at
from public.github_repository_visibility v
on conflict (repository) do update
set repository_id = excluded.repository_id, visibility = excluded.visibility,
    visibility_generation = excluded.visibility_generation, visibility_checked_at = excluded.visibility_checked_at;

do $$
begin
  if exists (
    select from public.github_repository_visibility v
    full join (select * from public.github_repository_generations where visibility is not null) g using (repository)
    where (v.repository_id, v.visibility, v.generation, v.validated_at)
      is distinct from (coalesce(g.repository_id, 0), g.visibility, g.visibility_generation, g.visibility_checked_at)
  ) then
    raise exception 'a decision on access differs between the two tables';
  end if;
end
$$;

create function public.github_repository_decision_from_old() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
begin
  insert into github_repository_generations as g
    (repository, repository_id, visibility, visibility_generation, visibility_checked_at)
  values (new.repository, nullif(new.repository_id, 0), new.visibility, new.generation, new.validated_at)
  on conflict (repository) do update
  set repository_id = excluded.repository_id, visibility = excluded.visibility,
      visibility_generation = excluded.visibility_generation, visibility_checked_at = excluded.visibility_checked_at
  where (g.repository_id, g.visibility, g.visibility_generation, g.visibility_checked_at)
    is distinct from (excluded.repository_id, excluded.visibility, excluded.visibility_generation, excluded.visibility_checked_at);
  return null;
end
$$;

create function public.github_repository_decision_to_old() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
begin
  insert into github_repository_visibility as v (repository, repository_id, visibility, generation, validated_at)
  values (new.repository, coalesce(new.repository_id, 0), new.visibility, new.visibility_generation, new.visibility_checked_at)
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

revoke execute on function public.github_repository_decision_to_old() from public;
create trigger github_repository_decision_to_old
  after insert or update of repository_id, visibility, visibility_generation, visibility_checked_at on public.github_repository_generations
  for each row when (new.visibility is not null) execute function public.github_repository_decision_to_old();

create function public.github_repository_decision_keeps_id() returns trigger language plpgsql as $$
begin
  new.repository_id := old.repository_id;
  return new;
end
$$;
revoke execute on function public.github_repository_decision_keeps_id() from public;
create trigger github_repository_decision_keeps_id
  before update of repository_id on public.github_repository_generations
  for each row when (old.visibility is not null and (new.visibility, new.visibility_generation, new.visibility_checked_at)
    is not distinct from (old.visibility, old.visibility_generation, old.visibility_checked_at))
  execute function public.github_repository_decision_keeps_id();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (visibility, visibility_generation, visibility_checked_at) on public.github_repository_generations to dispatch_reader;
  end if;
end
$$;
