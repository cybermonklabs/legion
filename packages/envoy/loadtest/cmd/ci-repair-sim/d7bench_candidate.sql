-- The bounded-marks candidate for plan D7's repair query, installed by `ci-repair-sim d7bench` into
-- the seeded benchmark database only. It is not a migration: if the benchmark passes, the product
-- change is written red-first on its own.
--
-- ci_repair_dirty: one mark per transaction and head whose CI facts or pull-request membership a
-- statement changed, written by the statement triggers below in the writer's own transaction.
-- Marks of one transaction and head collapse on the unique (xact, repo_lower, head_sha); keys of two
-- transactions never collide, so no writer waits on another's mark.
create table ci_repair_dirty (
    id bigserial primary key,
    xact xid8 not null default pg_current_xact_id(),
    repo_lower text not null,
    head_sha text not null
);
create unique index ci_repair_dirty_once on ci_repair_dirty (xact, repo_lower, head_sha);
create index ci_repair_dirty_head on ci_repair_dirty (repo_lower, head_sha);

-- ci_repair_head_needs: ci_repair_needs' rows of each refreshed head, as of the snapshot that
-- refreshed it, with the head's key and its membership class: 1 for needs 1 to 8 (askable heads),
-- 2 for need 9 (quiet heads), 3 for need 10 (any head). Membership is checked again where the rows
-- are read, so a head that left it by time alone is never served.
create table ci_repair_head_needs as
select ''::text as repo_lower, 0::smallint as class, n.*
from ci_repair_needs n where false;
create index ci_repair_head_needs_head on ci_repair_head_needs (repo_lower, head_sha);
create index ci_repair_head_needs_live on ci_repair_head_needs (coalesce(gave_up_at, 'infinity'::timestamptz));

-- The view's askable and quiet sets, for one head.
create function ci_repair_askable(p_repo text, p_sha text) returns boolean language sql stable as $$
    select exists (
        select 1 from pull_request_heads h
        where lower(h.repo) = p_repo and h.head_sha = p_sha
            and (h.state = 'open'
                or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')))
    or exists (
        select 1 from pull_request_former_heads f
        join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
        where lower(f.repo) = p_repo and f.head_sha = p_sha)
$$;

create function ci_repair_quiet(p_repo text, p_sha text) returns boolean language sql stable as $$
    select (exists (
            select 1 from pull_request_heads h
            where lower(h.repo) = p_repo and h.head_sha = p_sha
                and (h.state = 'open'
                    or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')))
        or exists (
            select 1 from ci_workflow_runs w
            where lower(w.repo) = p_repo and w.head_sha = p_sha
                and (w.event = 'merge_group' or w.on_default_branch)
                and (w.event = 'merge_group' or w.event = 'push')
                and w.first_stored_at > now() - interval '30 days'
                and not w.stub))
        and not exists (
            select 1 from pull_request_former_heads f
            join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
            where lower(f.repo) = p_repo and f.head_sha = p_sha)
$$;

create function ci_repair_member(p_class smallint, p_repo text, p_sha text) returns boolean language sql stable as $$
    select case p_class
        when 3 then true
        when 1 then ci_repair_askable(p_repo, p_sha)
        when 2 then ci_repair_quiet(p_repo, p_sha)
        else false end
$$;

-- The marks. A CI row names its head; a pull request's row also marks each former head of the
-- pull request, whose membership its state decides.
create function ci_repair_mark_new() returns trigger language plpgsql as $$
begin
    insert into ci_repair_dirty (repo_lower, head_sha)
    select distinct lower(n.repo), n.head_sha from ci_repair_new n
    on conflict (xact, repo_lower, head_sha) do nothing;
    return null;
end
$$;

create function ci_repair_mark_old() returns trigger language plpgsql as $$
begin
    insert into ci_repair_dirty (repo_lower, head_sha)
    select distinct lower(o.repo), o.head_sha from ci_repair_old o
    on conflict (xact, repo_lower, head_sha) do nothing;
    return null;
end
$$;

create function ci_repair_mark_pr_new() returns trigger language plpgsql as $$
begin
    insert into ci_repair_dirty (repo_lower, head_sha)
    select distinct m.repo, m.head_sha from (
        select lower(n.repo) as repo, n.head_sha from ci_repair_new n
        union all
        select lower(f.repo), f.head_sha from ci_repair_new n
        join pull_request_former_heads f on f.repo = n.repo and f.number = n.number
    ) m
    on conflict (xact, repo_lower, head_sha) do nothing;
    return null;
end
$$;

create function ci_repair_mark_pr_old() returns trigger language plpgsql as $$
begin
    insert into ci_repair_dirty (repo_lower, head_sha)
    select distinct m.repo, m.head_sha from (
        select lower(o.repo) as repo, o.head_sha from ci_repair_old o
        union all
        select lower(f.repo), f.head_sha from ci_repair_old o
        join pull_request_former_heads f on f.repo = o.repo and f.number = o.number
    ) m
    on conflict (xact, repo_lower, head_sha) do nothing;
    return null;
end
$$;

do $$
declare
    t text;
    pr boolean;
begin
    foreach t in array array['ci_check_runs', 'ci_check_suites', 'ci_workflow_runs', 'ci_workflow_jobs',
        'ci_commit_statuses', 'pull_request_heads', 'pull_request_former_heads'] loop
        pr := t = 'pull_request_heads';
        execute format('create trigger ci_repair_mark_ins after insert on %I referencing new table as ci_repair_new
            for each statement execute function %s()', t, case when pr then 'ci_repair_mark_pr_new' else 'ci_repair_mark_new' end);
        execute format('create trigger ci_repair_mark_upd after update on %I referencing new table as ci_repair_new
            for each statement execute function %s()', t, case when pr then 'ci_repair_mark_pr_new' else 'ci_repair_mark_new' end);
        execute format('create trigger ci_repair_mark_del after delete on %I referencing old table as ci_repair_old
            for each statement execute function %s()', t, case when pr then 'ci_repair_mark_pr_old' else 'ci_repair_mark_old' end);
    end loop;
end
$$;
