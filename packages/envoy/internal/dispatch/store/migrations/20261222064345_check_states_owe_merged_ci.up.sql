-- Marks issued by the durable write of a merged pull request's final-head CI are separate from
-- the open-head marks: a former-head write cannot stand for a merge. The board status can lag
-- the merge, so active statuses are eligible; the daemon checks its own phase before reading.
--
-- Image rollback leaves this overload unused. For a schema rollback after the image rollback:
-- drop function check_states_owe_pull_request(text, integer, text);
-- drop function check_states_merged_ci_active(text);
-- delete from schema_migrations where version = 20261222064345;

create function check_states_merged_ci_active(p_issue text) returns boolean language sql stable as $$
  select exists (
    select from issues where key = p_issue and status in ('in_progress', 'testing', 'needs_review', 'retro')
  )
$$;

create function check_states_owe_pull_request(p_repo text, p_number integer, p_merged_head text) returns void language plpgsql as $$
begin
  perform check_states_owe(h.issue_key)
  from (
    with spellings as (select check_states_repo_spellings(p_repo) as repos), winner as (
      select h.state, h.head_sha, h.issue_key
      from pull_request_heads h cross join spellings s
      where lower(h.repo) = any(s.repos) and h.number = p_number
      order by case when lower(h.repo) = s.repos[1] then 0 else 1 end, h.repo
      limit 1
    ), holders as (
      select issue_key from winner
      union
      select holder from spellings s cross join lateral check_states_link_holders(s.repos, p_number) holder
    )
    select h.issue_key
    from holders h cross join winner w
    where w.state = 'merged' and w.head_sha = p_merged_head and check_states_merged_ci_active(h.issue_key)
  ) h;
end $$;
