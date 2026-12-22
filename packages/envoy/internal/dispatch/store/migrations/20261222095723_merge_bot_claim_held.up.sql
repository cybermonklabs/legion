-- A pull request's body claim names its issue only where that issue resolves to the pull
-- request's repository, by the server's one repository-resolution rule: the issue's own
-- repository, else that of the nearest issue above it in its project, else its project's
-- default, and none for a chain deeper than 32 links (refs.IssueRepoTerms, which
-- check_states_issue_repo of 20261206090012 states in SQL). A claim of a key that names no issue
-- and a claim of an issue of another repository both answer '', the answer of a complete read that
-- found no claim the pull request can take. The merge window's check is public, and each
-- statement that reads a claim reads it through merge_bot_claimed_issue, so neither the check nor
-- the merge bot's gate tells the two keys apart. An issue's exact external link to the pull
-- request still answers that issue, whatever repository it resolves to.
--
-- This replaces one function's body; it reads, writes and locks no row. The answer moves at once
-- for every stored claim, and the merge window's next pass judges each repository again with it.
-- An image rollback can leave it in place: the build before reads '' as a pull request with no
-- claim, for both keys alike. Running 20261221220000's `create function merge_bot_claimed_issue`
-- statement as `create or replace function` restores the earlier answer.
create or replace function merge_bot_claimed_issue(p_head pull_request_heads, p_updated_at timestamptz default null)
returns text language sql stable as $$
    select coalesce(merge_bot_linked_issue((p_head).url), (
        select case when coalesce(not r.too_deep and lower(r.repo) = lower((p_head).repo), false) then c.body_issue_key else '' end
        from merge_bot_pull_request_claims c
        cross join lateral check_states_issue_repo(c.body_issue_key) r
        where c.repo = (p_head).repo and c.number = (p_head).number and c.head_sha = (p_head).head_sha
            and c.updated_at is not distinct from (p_head).event_at
            and (p_updated_at is null or c.updated_at >= p_updated_at)
    ))
$$;
