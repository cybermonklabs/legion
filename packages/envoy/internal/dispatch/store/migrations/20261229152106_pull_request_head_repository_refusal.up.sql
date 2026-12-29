-- Store the different repository ID that a head observation refused (INFRA-3663).
-- The verified hold target stays in head_repo and head_repo_id. The stored attribution pass
-- must not use that target to credit inputs without a later matching observation.
-- A nullable column without a default only changes the catalog. Older writers name their
-- columns and leave the refusal alone. Rollback needs only the older image.
alter table pull_request_heads add column head_repository_refused_id bigint;
