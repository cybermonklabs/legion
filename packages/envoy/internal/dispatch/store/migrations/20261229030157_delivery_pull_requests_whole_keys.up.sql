-- Whole-history delivery proof and accepted head-credit provenance remain nullable for legacy rows.
alter table delivery_pull_requests
    add column attribution_keys_head text,
    add column attribution_keys_base text,
    add column attribution_keys_version integer,
    add column attribution_keys_repository_id bigint,
    add column attribution_keys_pull_request_id bigint,
    add column attribution_keys_held_repository_id bigint;

create function delivery_pull_requests_whole_keys_follow() returns trigger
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
        attribution_head_repo, attribution_title_only_keys on delivery_pull_requests
    for each row execute function delivery_pull_requests_whole_keys_follow();

create function delivery_pull_requests_whole_identity_follow() returns trigger
language plpgsql as $$
begin
    new.attribution_keys_repository_id := null;
    new.attribution_keys_pull_request_id := null;
    new.attribution_keys_held_repository_id := null;
    return new;
end
$$;

create trigger delivery_pull_requests_whole_identity_follow
    before update of attribution_keys_head, attribution_keys_base, attribution_keys_version on delivery_pull_requests
    for each row execute function delivery_pull_requests_whole_identity_follow();

alter table pull_request_heads add column credit_origin smallint;

create function pull_request_heads_credit_origin_follow() returns trigger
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
        commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version on pull_request_heads
    for each row execute function pull_request_heads_credit_origin_follow();

grant select (credit_origin) on public.pull_request_heads to dispatch_reader;

grant select (attribution_keys_head, attribution_keys_base, attribution_keys_version,
    attribution_keys_repository_id, attribution_keys_pull_request_id, attribution_keys_held_repository_id)
    on public.delivery_pull_requests to dispatch_reader;
