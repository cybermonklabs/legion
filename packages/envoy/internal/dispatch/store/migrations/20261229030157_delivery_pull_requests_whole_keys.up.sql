-- A whole-history read records its head, base and key version beside the immutable GitHub identity
-- that qualified the read. An unheaded delivery row uses that identity; any matching head row,
-- including one with missing ids, supplies its own identity instead. Missing ids qualify nothing.
-- No row is backfilled. The nullable columns have no default and rewrite no stored row.
-- Writers name their columns, so an earlier build can continue to write beside this one.
-- Key changes without replacement proof and changes of the row's key clear the proof and identity.
-- A proof change clears identity before markWholeKeys replaces it in the same transaction.
-- dispatch_reader may read these public ids and commit references; none holds a credential.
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
    if (new.repo, new.number) is distinct from (old.repo, old.number)
        or ((new.attribution_commit_keys, new.attribution_commit_trailer_keys)
            is distinct from (old.attribution_commit_keys, old.attribution_commit_trailer_keys)
        and (new.attribution_keys_head, new.attribution_keys_base, new.attribution_keys_version)
            is not distinct from (old.attribution_keys_head, old.attribution_keys_base, old.attribution_keys_version)) then
        new.attribution_keys_head := null;
        new.attribution_keys_base := null;
        new.attribution_keys_version := null;
    end if;
    if (new.repo, new.number, new.attribution_keys_head, new.attribution_keys_base, new.attribution_keys_version)
            is distinct from (old.repo, old.number, old.attribution_keys_head, old.attribution_keys_base, old.attribution_keys_version)
        or new.attribution_keys_head is null or new.attribution_keys_base is null or new.attribution_keys_version is null then
        new.attribution_keys_repository_id := null;
        new.attribution_keys_pull_request_id := null;
        new.attribution_keys_held_repository_id := null;
    end if;
    return new;
end
$$;

create trigger delivery_pull_requests_whole_keys_follow
    before update of repo, number, attribution_commit_keys, attribution_commit_trailer_keys,
        attribution_keys_head, attribution_keys_base, attribution_keys_version on delivery_pull_requests
    for each row execute function delivery_pull_requests_whole_keys_follow();

grant select (attribution_keys_head, attribution_keys_base, attribution_keys_version,
    attribution_keys_repository_id, attribution_keys_pull_request_id, attribution_keys_held_repository_id)
    on public.delivery_pull_requests to dispatch_reader;
