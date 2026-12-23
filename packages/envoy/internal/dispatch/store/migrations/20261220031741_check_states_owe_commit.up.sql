-- 20261220031741_check_states_owe_commit.up.sql
--
-- check_states_owe_commit(repo, sha) marks owed the check states of every issue that holds an open
-- pull request at a commit, as Dispatch's CI record keys a head: repo, owner/name in any case, and
-- the commit. The CI-lane intake and the replayer of parked CI messages call it for each head a
-- batch changed, in the batch's own transaction (cievents.MarkOwed), so the mark commits with the
-- change it marks and the settler reads the committed record. A pull request is at the commit where
--
--   - its open row's head is the commit, under any spelling of repo (check_states_repo_spellings),
--     or, for a pull request of a fork's parent, whose row is keyed under the parent while its head
--     is the fork's commit, where its read_via names repo;
--   - the commit is a former head of it (pull_request_former_heads), keyed under repo, or under the
--     parent of a row whose read_via names repo.
--
-- Each such pull request is marked through check_states_owe_pull_request, by its rules: only the
-- winning row of its spellings, only where that row is open, and the issues whose links name it.
-- A commit no open pull request is or was at marks nothing.
--
-- A new function and a new index: the release before this one calls neither, so it rolls beside
-- this one (internal/dispatch/store/README.md, "Rolling releases").
--
-- pull_request_former_heads_head serves the former heads' arm by commit. It is a plain `create
-- index`, since `concurrently` cannot run inside this unmarked migration's transaction: the build
-- holds SHARE on pull_request_former_heads, which holds off its writes and not its reads, while it
-- reads the table. The table holds the former heads of open pull requests alone, since a close
-- deletes them (pull_request_former_heads_close), so the build is short.
-- squawk-ignore require-concurrent-index-creation
create index pull_request_former_heads_head on pull_request_former_heads (head_sha);

create function check_states_owe_commit(p_repo text, p_sha text) returns void language plpgsql as $$
declare
  spellings text[] := check_states_repo_spellings(p_repo);
begin
  perform check_states_owe_pull_request(at_commit.repo, at_commit.number)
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
