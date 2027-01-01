-- Run it once no process of this release serves, and before the down file of
-- 20270101170006_pull_request_head_repo. It puts back check_states_owe_commit and
-- ci_check_map_heads_owe as 20261231191500_check_states_owed_ci made them: without the arms of a
-- fork's head. ci_check_map_heads_owe runs as its owner, as 20261231191501_ci_mark_trigger_owners
-- made it.
create or replace function check_states_owe_commit(p_repo text, p_sha text) returns void language plpgsql as $$
declare
  spellings text[] := check_states_repo_spellings(p_repo);
begin
  perform check_states_owe_ci_pull_request(at_commit.repo, at_commit.number)
  from (
    select h.repo, h.number from pull_request_heads h
    where lower(h.repo) = any(spellings) and h.head_sha = p_sha and h.state = 'open'
    union
    select h.repo, h.number from pull_request_heads h
    where h.head_sha = p_sha and h.read_via is not null and lower(h.read_via) = any(spellings) and h.state = 'open'
    union
    select f.repo, f.number from pull_request_former_heads f
    where f.head_sha = p_sha and lower(f.repo) = any(spellings)
    union
    select f.repo, f.number from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number
    where f.head_sha = p_sha and h.read_via is not null and lower(h.read_via) = any(spellings)
  ) at_commit;
end $$;

create or replace function ci_check_map_heads_owe() returns trigger language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
begin
  perform check_states_owe_ci_pull_request(pr.repo, pr.number)
  from (select lower(h.repo) as repo, h.number from pull_request_heads h
        where lower(h.repo) = new.repo and h.state = 'open'
        union
        select lower(h.repo), h.number from pull_request_heads h
        where h.read_via is not null and lower(h.read_via) = new.repo and h.state = 'open') pr;
  return null;
end $$;
