-- Deletes github_repository_visibility. Each decision that it holds stands in github_repository_generations since the
-- release before, which names the old table nowhere.
--
-- Both places are compared once more under the lock, and a difference stops the release with nothing changed.
-- github_repository_decision_keeps_id served only the builds that wrote the old table, so it goes too.
--
-- No .down.sql: no release at or above the rollback floor reads the old table.
set local lock_timeout = '3s';
lock table public.github_repository_generations, public.github_repository_visibility in access exclusive mode nowait;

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

drop trigger github_repository_decision_to_old on public.github_repository_generations;
drop trigger github_repository_decision_keeps_id on public.github_repository_generations;
-- legion-envoy-vX.Y.Z stopped reading and writing github_repository_visibility.
-- squawk-ignore ban-drop-table
drop table public.github_repository_visibility;
-- squawk-ignore ban-drop-function
drop function public.github_repository_decision_to_old();
-- squawk-ignore ban-drop-function
drop function public.github_repository_decision_from_old();
-- squawk-ignore ban-drop-function
drop function public.github_repository_decision_keeps_id();
