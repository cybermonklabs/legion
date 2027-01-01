-- 20270101170009_pull_request_head_in_repo_head_repository.up.sql
--
-- pull_request_head_in_repo (20261222072730) answers whether a pull request's head branch is in
-- its own repository: a merge-bot claim's read, else the merge window's fact, else true. A pull
-- request of a fork's parent whose head Dispatch records as the fork's
-- (pull_request_heads.head_repo, 20270101170006, or read_via) has neither a claim nor a window fact
-- where the App is not installed on the parent, so it answered true, and a check's unqualified
-- branch rule matched the fork's branch as if it were the parent's (INFRA-3663). The function
-- gains, before the final true, the row's own answer: its head is in its repository where
-- pull_request_head_repository(repo, head_repo, read_via) is the row's key.
--
-- It reads the stored table only. A read-only caller's laid answers live in its own query, which
-- this body cannot see, so delivery's headsAttributedQuery also tests its own row.
--
-- Same signature; the claim and the window still decide first, and a row of a repository's own head
-- still answers true, so the release before, which calls it, reads a superset of the answers it
-- gave for every head that is its own repository's. Rolling back past this migration is an image
-- rollback alone (internal/dispatch/store/README.md, "Rolling releases"). Its down file puts back
-- 20261222072730's body, and runs before the down file of 20270101170006, whose function and column
-- this body reads.
create or replace function pull_request_head_in_repo(p_repo text, p_number integer)
returns boolean language sql stable as $$
    select coalesce(
        (select c.head_in_repo from merge_bot_pull_request_claims c
         where c.repo = p_repo and c.number = p_number),
        (select not f.cross_repository
         from merge_window_repositories w
         join pull_request_window_facts f on f.repo = w.repo and f.number = p_number
         where lower(w.repo) = lower(p_repo) and f.cross_repository is not null
         order by (w.repo = p_repo) desc, w.repo collate "C" limit 1),
        (select lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)) = lower(h.repo)
         from pull_request_heads h where h.repo = p_repo and h.number = p_number),
        true)
$$;
