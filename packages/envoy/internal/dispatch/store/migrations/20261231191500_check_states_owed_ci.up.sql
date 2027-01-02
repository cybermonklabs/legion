-- 20261231191500_check_states_owed_ci.up.sql
--
-- check_states_owed.ci is true of a mark that a CI fact at a pull request's head set and nothing
-- else, so the settler can drop it where no check of the issue rests on CI. A mark of any other
-- write keeps the default and is settled whole.
-- The release before reads neither the column nor the new functions, so it settles each mark whole,
-- and a CI mark that its own statement sets through check_states_owe_pull_request is one of those.
alter table check_states_owed add column ci boolean not null default false;
grant select (ci) on check_states_owed to dispatch_reader;

create function check_states_owe_ci(p_issue text) returns void language plpgsql as $$
begin
  if p_issue is null then
    return;
  end if;
  insert into check_states_owed (issue_key, ci) values (p_issue, true);
  perform pg_notify('dispatch_check_states_owed', '');
end $$;

-- The issues of an open pull request: its winning row's and each that holds it by a link.
create function check_states_pull_request_issues(p_repo text, p_number integer) returns setof text
language plpgsql stable as $$
declare
  spellings text[] := check_states_repo_spellings(p_repo);
  winner_state text;
  winner_issue text;
begin
  select w.state, w.issue_key into winner_state, winner_issue
  from pull_request_heads w
  where lower(w.repo) = any(spellings) and w.number = p_number
  order by case when lower(w.repo) = spellings[1] then 0 else 1 end, w.repo
  limit 1;
  if not found or winner_state <> 'open' then
    return;
  end if;
  return query
    select owed.issue_key
    from (
      select winner_issue as issue_key
      union
      select holder from check_states_link_holders(spellings, p_number) holder
    ) owed
    where owed.issue_key is not null;
end $$;

create or replace function check_states_owe_pull_request(p_repo text, p_number integer) returns void language plpgsql as $$
begin
  perform check_states_owe(issue) from check_states_pull_request_issues(p_repo, p_number) issue;
end $$;

create function check_states_owe_ci_pull_request(p_repo text, p_number integer) returns void language plpgsql as $$
begin
  perform check_states_owe_ci(issue) from check_states_pull_request_issues(p_repo, p_number) issue;
end $$;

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

create or replace function ci_check_map_heads_owe() returns trigger language plpgsql as $$
begin
  perform check_states_owe_ci_pull_request(pr.repo, pr.number)
  from (select lower(h.repo) as repo, h.number from pull_request_heads h
        where lower(h.repo) = new.repo and h.state = 'open'
        union
        select lower(h.repo), h.number from pull_request_heads h
        where h.read_via is not null and lower(h.read_via) = new.repo and h.state = 'open') pr;
  return null;
end $$;
