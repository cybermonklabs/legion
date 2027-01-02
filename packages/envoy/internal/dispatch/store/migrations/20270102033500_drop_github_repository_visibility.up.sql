-- Deletes github_repository_visibility. Each decision that it holds stands in github_repository_generations since the
-- release before, which names the old table nowhere.
--
-- Both places are compared once more under the lock, and a difference stops the release with nothing changed.
-- The old table can keep the id 0 where the new place keeps the id that stood: a build before wrote an answer that named
-- no repository and changed nothing else. That is no difference.
--
-- A name is confirmed for the repository whose decision it holds, or it is in doubt. A build that wrote the old table could
-- confirm it for another one, when its answer came too late to be stored. Such a name goes back into doubt, where an event of
-- any repository ends its evidence, and from here on the database refuses two ids that differ.
--
-- No .down.sql: no release at or above the rollback floor reads the old table.
set local lock_timeout = '3s';
lock table public.github_repository_generations, public.github_repository_visibility in access exclusive mode nowait;

do $$
begin
  if exists (
    select from public.github_repository_visibility v
    full join (select * from public.github_repository_generations where visibility is not null) g using (repository)
    where (coalesce(nullif(v.repository_id, 0), g.visibility_repository_id), v.visibility, v.generation, v.validated_at)
      is distinct from (g.visibility_repository_id, g.visibility, g.visibility_generation, g.visibility_checked_at)
  ) then
    raise exception 'a decision on access differs between the two tables';
  end if;
end
$$;

update public.github_repository_generations set repository_id = null where repository_id <> visibility_repository_id;
-- The check is valid at once: the statement before made it true, under the same lock.
-- squawk-ignore constraint-missing-not-valid
alter table public.github_repository_generations add constraint github_repository_generations_confirmed_check
  check (repository_id = visibility_repository_id);

drop trigger github_repository_decision_to_old on public.github_repository_generations;
-- legion-envoy-vX.Y.Z stopped reading and writing github_repository_visibility.
-- squawk-ignore ban-drop-table
drop table public.github_repository_visibility;
-- squawk-ignore ban-drop-function
drop function public.github_repository_decision_to_old();
-- squawk-ignore ban-drop-function
drop function public.github_repository_decision_from_old();
