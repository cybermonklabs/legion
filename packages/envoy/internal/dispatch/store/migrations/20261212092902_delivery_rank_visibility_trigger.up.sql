set local lock_timeout = '500ms';

-- A project's visibility decides whether a delivery-rank decision sees its issues, so a change of
-- it advances the project's rank revision as a change of its rank order does.
create function delivery_rank_visibility_revision() returns trigger language plpgsql as $$
begin
  insert into delivery_rank_project_revisions (project_key, revision) values (new.key, 1)
  on conflict (project_key) do update set revision = delivery_rank_project_revisions.revision + 1;
  return new;
end $$;

create trigger delivery_rank_visibility_revision after update of visibility on projects
  for each row when (old.visibility is distinct from new.visibility)
  execute function delivery_rank_visibility_revision();
