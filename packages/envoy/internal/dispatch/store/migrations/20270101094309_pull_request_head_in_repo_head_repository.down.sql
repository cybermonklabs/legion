-- Run it once no process of this release serves, and before the down file of
-- 20270101094306_pull_request_head_repo, which drops the function and the column this body reads. It
-- puts back pull_request_head_in_repo as 20261222072730_pull_request_head_in_repo made it: without the
-- row's own answer.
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
        true)
$$;
