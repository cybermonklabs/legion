-- Match each base observation to the head, base branch and event time that supplied it.
-- The observation head also records a completed read when no base SHA was available.
-- Clear an unchanged observation when an earlier writer moves the subject.
alter table pull_request_heads
    add column base_sha text,
    add column base_sha_head text,
    add column base_sha_ref text,
    add column base_sha_event_at timestamptz,
    add column base_sha_unordered boolean not null default false;

create function forget_pull_request_base_observation() returns trigger language plpgsql as $$
begin
    new.base_sha := null;
    new.base_sha_head := null;
    new.base_sha_ref := null;
    new.base_sha_event_at := null;
    new.base_sha_unordered := false;
    return new;
end $$;

create trigger pull_request_heads_base_observation
    before update of head_sha, base_ref, event_at on pull_request_heads
    for each row when (
        (new.base_sha_head is not null or new.base_sha_unordered)
        and (new.head_sha, new.base_ref, new.event_at)
            is distinct from (old.head_sha, old.base_ref, old.event_at)
        and (new.base_sha, new.base_sha_head, new.base_sha_ref, new.base_sha_event_at)
            is not distinct from (old.base_sha, old.base_sha_head, old.base_sha_ref, old.base_sha_event_at)
    )
    execute function forget_pull_request_base_observation();
