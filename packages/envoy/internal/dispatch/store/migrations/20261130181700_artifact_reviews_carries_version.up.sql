-- replaces: 20261130181700_artifact_reviews_carries_version.up.sql sha256:daac10551ff1047e0e1d3edd053584564244ce9e9fbf09fc7ceeec09b115d268
-- replaces: 20261130181700_artifact_reviews_carries_version.up.sql sha256:1a71e3774cac3e007ac0a781362270a6e7ae079e0f9b542a2b872569467d3846
-- replaces: 20261130181700_artifact_reviews_carries_version.up.sql sha256:662cfa3cbbcb91d849b7e375bec66dfe8e626709c6c87be1df3dc6b6d32b5c68
alter table artifact_reviews add column carries_version integer;
alter table artifact_reviews alter column carries_version set default 0;
alter table artifact_reviews add constraint artifact_reviews_carries_version_check
  check (carries_version is null or carries_version >= 1) not valid;

-- artifact_review_named_version is the version N a reason names when it is, whole, one of the
-- sentences above and N is below the review's own version, and null for every other reason. The
-- literal dot that ends each sentence is written `[.]`, not with a backslash, so the pattern reads
-- the same whatever standard_conforming_strings a session that calls the function has.
create function artifact_review_named_version(review_version integer, review_reason text)
returns integer language sql immutable as $$
  select named.version
  from (select (regexp_match(review_reason,
    '^Carried forward from the approval of version ([1-9][0-9]{0,8}): (?:the answer to a decision block was the whole change since it|this version''s text is that version''s, unchanged|this version''s text is that version''s, with the questions it showed resolved open again|this version''s text is version [1-9][0-9]{0,8}''s, unchanged, which that approval was carried to|.+, were the whole change since it|.+, were the whole change since version [1-9][0-9]{0,8}, which that approval was carried to)[.]$'))[1]::integer) named (version)
  where named.version < review_version
$$;

-- artifact_review_carried_version is the rule's answer for a review: `walk` is the review, then
-- each approval the walk reaches. From each row it steps to the same actor's approvals at the
-- version that row's reason names, taking first one that is no carry, one whose own reason names
-- no version holding an approval of that actor, and else the newest in docs.ReviewOrder. A row
-- that is no carry has nowhere to step, so the walk ends at it. The answer is the lowest version
-- the walk reached, the last, and null where it reached none below the review's own.
create function artifact_review_carried_version(
  review_artifact_id uuid, review_version integer, review_state text, review_actor jsonb, review_reason text
) returns integer language sql stable as $$
  with recursive walk (version, reason) as (
    select review_version, review_reason
    where review_state = 'approved'
    union all
    select step.version, step.reason
    from walk
    cross join lateral (
      select approval.version, approval.reason
      from artifact_reviews approval
      where approval.artifact_id = review_artifact_id
        and approval.version = artifact_review_named_version(walk.version, walk.reason)
        and approval.state = 'approved'
        and approval.actor->>'kind' = review_actor->>'kind'
        and approval.actor->>'id' = review_actor->>'id'
      order by
        exists (
          select 1
          from artifact_reviews carried
          where carried.artifact_id = review_artifact_id
            and carried.version = artifact_review_named_version(approval.version, approval.reason)
            and carried.state = 'approved'
            and carried.actor->>'kind' = review_actor->>'kind'
            and carried.actor->>'id' = review_actor->>'id'
        ),
        approval.event_seq desc nulls last, approval.created_at desc, approval.id desc
      limit 1
    ) step
  )
  select nullif(min(walk.version), review_version) from walk
$$;

create function artifact_reviews_carries_version() returns trigger language plpgsql as $$
begin
  new.carries_version := artifact_review_carried_version(new.artifact_id, new.version, new.state, new.actor, new.reason);
  return new;
end $$;

create trigger artifact_reviews_carries_version before insert on artifact_reviews
  for each row when (new.carries_version = 0)
  execute function artifact_reviews_carries_version();
