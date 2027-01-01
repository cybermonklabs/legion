-- 20270101170008_check_states_owe_fork_heads.up.sql
--
-- check_states_owe_commit and ci_check_map_heads_owe as 20261231191500_check_states_owed_ci made
-- them (each owes through check_states_owe_ci_pull_request, so the mark says CI set it), with the
-- arms of a fork's head (INFRA-3663). check_states_owe_commit gains the arms of a row, or a former
-- head of a row, whose head_repo (20270101170006) is another repository than its key and names the
-- record's repository, so a CI fact of a fork at an installed parent's head (read_via null) owes the
-- issue. ci_check_map_heads_owe keeps its two arms and gains a third: the open rows whose head_repo
-- is another repository than their key and is the map's repository, which
-- pull_request_heads_cross_head (20270101170010) holds, so it scans few entries.
--
-- Its number is above every migration of the set it was merged into: the runner applies each file a
-- database has not recorded in version order (pgmigrate.PlanRun), so a file numbered below
-- 20261231191500 that replaced these functions would run after it on a database that recorded it,
-- and the CI marks would be lost.
--
-- ci_check_map_heads_owe runs as its owner, as 20261231191501_ci_mark_trigger_owners made it: a
-- create or replace sets the rights and the search_path that it names, so it names them again.
--
-- Both keep their signatures and every arm they had, so the release before, which calls them, reads
-- a superset. Rolling back past this migration is an image rollback
-- (internal/dispatch/store/README.md, "Rolling releases"); its down file puts back the two
-- functions of 20261231191500.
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
    select h.repo, h.number from pull_request_heads h
    where h.head_sha = p_sha and h.head_repo is not null and lower(h.head_repo) <> lower(h.repo)
      and lower(h.head_repo) = any(spellings) and h.state = 'open'
    union
    select f.repo, f.number from pull_request_former_heads f
    where f.head_sha = p_sha and lower(f.repo) = any(spellings)
    union
    select f.repo, f.number from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number
    where f.head_sha = p_sha and h.read_via is not null and lower(h.read_via) = any(spellings)
    union
    select f.repo, f.number from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number
    where f.head_sha = p_sha and h.head_repo is not null and lower(h.head_repo) <> lower(h.repo)
      and lower(h.head_repo) = any(spellings)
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
        where h.read_via is not null and lower(h.read_via) = new.repo and h.state = 'open'
        union
        select lower(h.repo), h.number from pull_request_heads h
        where h.head_repo is not null and lower(h.head_repo) <> lower(h.repo)
          and lower(h.head_repo) = new.repo and h.state = 'open') pr;
  return null;
end $$;
