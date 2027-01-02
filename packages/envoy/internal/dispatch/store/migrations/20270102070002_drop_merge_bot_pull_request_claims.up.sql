-- Drops the claims of the merge bot, with the triggers that kept them and the facts of the merge window equal to the row of
-- each pull request. It stops, and names the pull requests, if the row lacks an issue or a fork that a claim has.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '500ms';
lock table public.pull_request_heads in access exclusive mode;
lock table public.merge_bot_pull_request_claims in access exclusive mode nowait;

do $$
declare
    apart text;
begin
    select string_agg(c.repo || '#' || c.number, ', ' order by c.repo, c.number) into apart
    from public.merge_bot_pull_request_claims c
    left join public.pull_request_heads h on h.repo = c.repo and h.number = c.number
    where (h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) is distinct from (c.body_issue_key, c.head_sha, c.updated_at)
        or not c.head_in_repo and lower(h.verified_head_repository) <> lower(h.repo) is not true;
    if apart is not null then
        raise exception 'the record lacks an issue, or a fork, that the claims have: %', apart;
    end if;
end
$$;

drop trigger pull_request_heads_to_claims on public.pull_request_heads;
drop trigger pull_request_heads_to_window_facts_insert on public.pull_request_heads;
drop trigger pull_request_heads_to_window_facts_update on public.pull_request_heads;
drop trigger pull_request_heads_take_window_sight on public.pull_request_heads;
-- No release at or above the rollback floor reads or writes it.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_pull_request_claims;
-- squawk-ignore ban-drop-function
drop function public.pull_request_claims_to_head();
-- squawk-ignore ban-drop-function
drop function public.pull_request_heads_to_claims();
-- squawk-ignore ban-drop-function
drop function public.pull_request_heads_to_window_facts();
-- squawk-ignore ban-drop-function
drop function public.pull_request_heads_take_window_sight();
