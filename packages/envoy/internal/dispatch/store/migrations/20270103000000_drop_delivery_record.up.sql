-- 20270103000000_drop_delivery_record.up.sql
--
-- Drops the settings of the removed delivery pages, their record of pull requests, CI runs and deploys, and the log of its
-- changes. delivery_pull_requests goes in the next file, because its key to issues locks that busy table too. It loses its
-- triggers here: the delete of an issue still updates it, and the triggers would write to tables that are gone.
--
-- A server of an earlier release named a step of the key fill for some of these tables. No server walks such a step any more,
-- so its row in key_fills stays as ended: while one is open, the fill does not count as done.
--
-- deploys, issue_facts and issue_filings stay. Each loses a key or a trigger, which is a change of the catalog alone. The
-- file takes every lock at once or none, and the runner tries again where another transaction holds one.
--
-- No .down.sql: no release at or above the rollback floor reads or writes these tables.
set local lock_timeout = '1s';
lock table public.deploys, public.issue_facts, public.issue_filings, public.delivery_pull_requests,
  public.pull_request_deploys, public.delivery_run_jobs, public.delivery_run_warnings, public.delivery_runs,
  public.delivery_session_group_members, public.delivery_session_groups, public.delivery_settings,
  public.delivery_reconcile_progress, public.delivery_changes, public.delivery_changes_pending
  in access exclusive mode nowait;

drop trigger issue_facts_changed on public.issue_facts;
drop trigger issue_filings_changed on public.issue_filings;
drop trigger delivery_pull_requests_item_claims_insert on public.delivery_pull_requests;
drop trigger delivery_pull_requests_item_claims_update on public.delivery_pull_requests;
drop trigger delivery_pull_requests_item_claims_delete on public.delivery_pull_requests;
drop trigger delivery_forget_title_only_keys on public.delivery_pull_requests;
drop trigger delivery_pull_requests_changed on public.delivery_pull_requests;
drop trigger delivery_pull_requests_mirror on public.delivery_pull_requests;
alter table public.delivery_pull_requests drop constraint delivery_pull_requests_deploy_id_fkey;

-- legion-envoy-vRECORD-CODE stopped using pull_request_deploys.
-- squawk-ignore ban-drop-table
drop table public.pull_request_deploys;

-- legion-envoy-vRECORD-CODE stopped using delivery_run_jobs.
-- squawk-ignore ban-drop-table
drop table public.delivery_run_jobs;

-- legion-envoy-vRECORD-CODE stopped using delivery_run_warnings.
-- squawk-ignore ban-drop-table
drop table public.delivery_run_warnings;

-- legion-envoy-vRECORD-CODE stopped using delivery_runs.
-- squawk-ignore ban-drop-table
drop table public.delivery_runs;

-- legion-envoy-vRECORD-CODE stopped using delivery_session_group_members.
-- squawk-ignore ban-drop-table
drop table public.delivery_session_group_members;

-- legion-envoy-vRECORD-CODE stopped using delivery_session_groups.
-- squawk-ignore ban-drop-table
drop table public.delivery_session_groups;

-- legion-envoy-vRECORD-CODE stopped using delivery_settings.
-- squawk-ignore ban-drop-table
drop table public.delivery_settings;

-- legion-envoy-vRECORD-CODE stopped using delivery_reconcile_progress.
-- squawk-ignore ban-drop-table
drop table public.delivery_reconcile_progress;

-- legion-envoy-vRECORD-CODE stopped using delivery_changes.
-- squawk-ignore ban-drop-table
drop table public.delivery_changes;

-- legion-envoy-vRECORD-CODE stopped using delivery_changes_pending.
-- squawk-ignore ban-drop-table
drop table public.delivery_changes_pending;

-- legion-envoy-vRECORD-CODE stopped using issue_facts_changed.
-- squawk-ignore ban-drop-function
drop function public.issue_facts_changed();

-- legion-envoy-vRECORD-CODE stopped using issue_filings_changed.
-- squawk-ignore ban-drop-function
drop function public.issue_filings_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_forget_title_only_keys.
-- squawk-ignore ban-drop-function
drop function public.delivery_forget_title_only_keys();

-- legion-envoy-vRECORD-CODE stopped using delivery_pull_requests_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_pull_requests_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_mirror_attribution.
-- squawk-ignore ban-drop-function
drop function public.delivery_mirror_attribution();

-- legion-envoy-vRECORD-CODE stopped using delivery_mirror_deploy.
-- squawk-ignore ban-drop-function
drop function public.delivery_mirror_deploy();

-- legion-envoy-vRECORD-CODE stopped using delivery_run_jobs_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_run_jobs_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_runs_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_runs_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_runs_invalidate_workflow_job_proof.
-- squawk-ignore ban-drop-function
drop function public.delivery_runs_invalidate_workflow_job_proof();

-- legion-envoy-vRECORD-CODE stopped using delivery_session_groups_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_session_groups_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_settings_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_settings_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_change_log.
-- squawk-ignore ban-drop-function
drop function public.delivery_change_log(text, text, text, text, timestamptz, timestamptz);

-- legion-envoy-vRECORD-CODE stopped using delivery_change_log_pending.
-- squawk-ignore ban-drop-function
drop function public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz);

-- legion-envoy-vRECORD-CODE stopped using delivery_changes_drain.
-- squawk-ignore ban-drop-function
drop function public.delivery_changes_drain(integer);

-- legion-envoy-vRECORD-CODE stopped using delivery_pull_requests_item_claims.
-- squawk-ignore ban-drop-function
drop function public.delivery_pull_requests_item_claims();

-- legion-envoy-vRECORD-CODE stopped using pull_request_item_pick.
-- squawk-ignore ban-drop-function
drop function public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]);

-- The claims of a pull request read the address and the head repository of its words for the record alone.
create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with norm as (
    select lower(p_repo) as repo
), heads as materialized (
    select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        h.commit_keys, h.commit_trailer_keys, coalesce(h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1, false) as commits_current
    from public.pull_request_heads h cross join norm n
    where regexp_replace(lower(h.repo), '\.git$', '') = n.repo and h.number = p_number
), saved as materialized (
    select s.own_inputs, s.item_claims_gone_since is not null as refused,
        not exists (select from heads h where (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')) as present
    from public.pull_request_items s cross join norm n
    where s.repo = n.repo and s.number = p_number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
), kept as materialized (
    select i.own_issue_keys, i.own_cited_issues, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = p_number
    union all
    select m.own_issue_keys, m.own_cited_issues, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = p_number
), words as materialized (
    select s.present, parsed."TitleKeys" as title_keys, parsed."CitedIssues" as cited_issues,
        parsed."BranchKeys" as branch_keys, parsed."CommitKeys" as commit_keys, parsed."BodyTrailerKeys" as body_trailer_keys,
        parsed."CommitTrailerKeys" as commit_trailer_keys, parsed."TitleOnlyKeys" as title_only_keys
    from saved s
    cross join lateral jsonb_to_record(s.own_inputs->'inputs') as parsed(
        "TitleKeys" text[], "CitedIssues" text[], "BranchKeys" text[], "CommitKeys" text[],
        "BodyTrailerKeys" text[], "CommitTrailerKeys" text[], "TitleOnlyKeys" text[])
), linked as materialized (
    select lk.issue_key
    from norm n
    cross join lateral (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(n.repo)::text || '.git/pull/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/pull/' || (p_number)::text end, (n.repo)::text || '.git/issues/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/issues/' || (p_number)::text end])) lk
    union
    select b.issue_key
    from public.workflow_task_pull_requests b cross join norm n
    where b.repo = n.repo and b.number = p_number
), cited as materialized (
    select k.issue_key, bool_and(w.late) as late
    from norm n
    cross join (
        select cited_issues, false as late from words
        union all
        select own_cited_issues, true from kept
    ) w
    cross join lateral unnest(public.pull_request_item_cited_keys(n.repo, w.cited_issues)) k(issue_key)
    group by k.issue_key
), stored as materialized (
    select
        exists (select from heads) as has_heads,
        exists (select from heads) or exists (select from kept where observed) as observed,
        exists (select from words where present) as words_present,
        exists (select from words where present) or exists (select from saved where not refused)
            and not exists (select from kept where kept.unread or kept.words_unread) as words_read,
        exists (select from kept where kept.unread) as kept_unread,
        exists (select from kept where kept.words_unread) as kept_words_unread,
        exists (select from kept where kept.words_unread is false) as kept_words_read,
        exists (select from heads where issue_key is not null and attribution_source in ('branch', 'title_body', 'title', 'commit_message')) as own_decided
), decision as materialized (
    -- The words that chose its issue can name others too. So until all of them were read, they lift neither a link nor a
    -- linked GitHub issue that the pull request cites.
    select s.*, exists (select from linked) or exists (select from cited)
        or exists (select from heads where attribution_source in ('external_link', 'github_issue_link', 'task_binding')) as is_linked
    from stored s
), claim_words as materialized (
    select * from words
), raw_own (issue_key) as (
    select k.key
    from claim_words w
    cross join lateral unnest(
        coalesce(w.title_keys, '{}'::text[]) || coalesce(w.branch_keys, '{}'::text[])
        || coalesce(w.commit_keys, '{}'::text[]) || coalesce(w.body_trailer_keys, '{}'::text[])
        || coalesce(w.commit_trailer_keys, '{}'::text[]) || coalesce(w.title_only_keys, '{}'::text[])
    ) k(key)
    union
    select k.key
    from heads h
    cross join decision dec
    cross join lateral public.pull_request_item_named_keys(h.head_ref, h.title) ak
    -- GitHub cuts a long list of commits off. So until the head that stands was read whole, a push takes back no key that an
    -- older commit named.
    cross join lateral unnest(
        coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])
        || coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[])
    ) k(key)
    where not dec.words_present
    union
    select k.key
    from kept
    cross join decision dec
    cross join lateral unnest(kept.own_issue_keys) k(key)
    where not dec.has_heads or not dec.words_present
), own_named (issue_key) as (
    select distinct i.key
    from raw_own r
    join public.issues i on i.key = r.issue_key
), claimed (issue_key) as (
    select issue_key from heads where issue_key is not null
    union
    select lk.issue_key from linked lk
    union
    select c.issue_key from cited c cross join decision dec
    where not dec.own_decided and not (c.late and dec.has_heads and dec.words_present)
    union
    select issue_key from own_named
)
select
    coalesce((select array_agg(distinct issue_key order by issue_key) from claimed where issue_key is not null), '{}'::text[]) as issue_keys,
    (not dec.words_read and dec.observed and dec.is_linked)
        or (not dec.has_heads and dec.kept_unread) as unread,
    dec.own_decided or exists (select from own_named) as own_claimed,
    case when dec.words_read then not dec.has_heads and dec.kept_words_unread
        else dec.observed and (dec.has_heads or dec.kept_words_unread or not dec.kept_words_read)
    end as words_unread,
    array(select r.issue_key from raw_own r
        where not exists (select from public.issues i where i.key = r.issue_key) order by r.issue_key) as unfound_issue_keys,
    array(select distinct regexp_replace(substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') from (
            select kept.own_cited_issues as urls from kept
            union all
            select array(select jsonb_array_elements_text(s.own_inputs->'inputs'->'CitedIssues')) from saved s
            where jsonb_typeof(s.own_inputs->'inputs'->'CitedIssues') = 'array'
        ) cited cross join lateral unnest(cited.urls) c(url) where substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null order by 1) as cited_addresses
from decision dec
$$;

update public.key_fills set started_at = coalesce(started_at, now()), done_at = coalesce(done_at, now())
where table_name in ('delivery_settings', 'delivery_pull_requests', 'delivery_runs', 'delivery_run_jobs', 'delivery_run_warnings',
    'delivery_reconcile_progress', 'delivery_session_groups', 'delivery_session_group_members', 'pull_request_deploys',
    'delivery_changes', 'delivery_changes_pending')
  and (started_at is null or done_at is null);
