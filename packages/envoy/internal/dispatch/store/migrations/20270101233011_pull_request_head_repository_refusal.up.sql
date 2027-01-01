-- Store the different repository ID that a head observation refused (INFRA-3663).
-- The verified hold target stays in head_repo and head_repo_id. The stored attribution pass
-- must not use that target to credit inputs without a later matching observation.
-- A nullable column without a default only changes the catalog. Older writers name their
-- columns and leave the refusal alone. Rollback needs only the older image.
alter table pull_request_heads add column head_repository_refused_id bigint;

-- Both the head row and the delivery inputs can identify a fork. An ID recorded
-- for the pull request's own repository cannot hold that fork's attribution.
create function pull_request_held_repository_id(
  p_repo text, p_head_repo text, p_attribution_head_repo text,
  p_held_id bigint, p_head_id bigint, p_pull_id bigint
) returns bigint language sql immutable parallel safe as $$
  select case
    when lower(p_head_repo) <> lower(p_repo)
      or lower(nullif(p_attribution_head_repo, '')) <> lower(p_repo)
    then coalesce(
      nullif(p_held_id, p_pull_id),
      case when p_head_repo is null or lower(p_head_repo) <> lower(p_repo)
        then nullif(p_head_id, p_pull_id) end
    )
    else coalesce(p_held_id, p_pull_id)
  end
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (head_repository_refused_id) on public.pull_request_heads to dispatch_reader;
  end if;
end
$$;
