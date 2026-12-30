-- Which evidence certified the credit of a head row; null is unknown. A write of the credit, its inputs or its coordinates clears it, an older build's included.
set local lock_timeout = '3s';
alter table public.pull_request_heads add column credit_origin bigint;

create function public.pull_request_heads_credit_origin_follow() returns trigger
language plpgsql as $$
begin
    new.credit_origin := null;
    if old.repo is distinct from new.repo or old.number is distinct from new.number
        or old.pull_repository_id is distinct from new.pull_repository_id
        or old.pull_request_id is distinct from new.pull_request_id
        or old.held_repository_id is distinct from new.held_repository_id then
        new.commit_keys_head := null;
        new.commit_keys_base := null;
        new.commit_keys_version := null;
    end if;
    return new;
end
$$;

create trigger pull_request_heads_credit_origin_follow
    before update of repo, number, head_sha, base_ref, state, issue_key, attribution_source, attribution_complete,
        title, url, head_ref, read_via, pull_repository_id, pull_request_id, held_repository_id, read_inputs_digest,
        commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version on public.pull_request_heads
    for each row execute function public.pull_request_heads_credit_origin_follow();

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (credit_origin) on public.pull_request_heads to dispatch_reader;
    end if;
end $$;
