-- An older build's write clears the proof; only an authenticated read may certify a legacy row.
set local lock_timeout = '3s';
alter table public.delivery_pull_requests
    add column attribution_keys_head text,
    add column attribution_keys_base text,
    add column attribution_keys_version bigint,
    add column attribution_keys_repository_id bigint,
    add column attribution_keys_pull_request_id bigint,
    add column attribution_keys_held_repository_id bigint;

create function public.delivery_pull_requests_whole_keys_follow() returns trigger
language plpgsql as $$
begin
    new.attribution_keys_head := null;
    new.attribution_keys_base := null;
    new.attribution_keys_version := null;
    new.attribution_keys_repository_id := null;
    new.attribution_keys_pull_request_id := null;
    new.attribution_keys_held_repository_id := null;
    return new;
end
$$;

create trigger delivery_pull_requests_whole_keys_follow
    before update of repo, number, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
        attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
        attribution_head_repo, attribution_title_only_keys on public.delivery_pull_requests
    for each row execute function public.delivery_pull_requests_whole_keys_follow();

create function public.delivery_pull_requests_whole_identity_follow() returns trigger
language plpgsql as $$
begin
    new.attribution_keys_repository_id := null;
    new.attribution_keys_pull_request_id := null;
    new.attribution_keys_held_repository_id := null;
    return new;
end
$$;

create trigger delivery_pull_requests_whole_identity_follow
    before update of attribution_keys_head, attribution_keys_base, attribution_keys_version on public.delivery_pull_requests
    for each row execute function public.delivery_pull_requests_whole_identity_follow();

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (attribution_keys_head, attribution_keys_base, attribution_keys_version,
            attribution_keys_repository_id, attribution_keys_pull_request_id, attribution_keys_held_repository_id) on public.delivery_pull_requests to dispatch_reader;
    end if;
end $$;
