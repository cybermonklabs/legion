-- A server of the release that reads this column fails without it, so run this only once none is left.
-- It clears the keys that belong to one base commit, because without the column they would answer for
-- every commit of the base branch. The next event of each such head asks GitHub again.
begin;

update public.pull_request_heads
set commit_keys_head = null, commit_keys_base = null, commit_keys = null, commit_trailer_keys = null, commit_keys_version = null
where commit_keys_base_sha is not null;

alter table public.pull_request_heads
  drop column if exists commit_keys_base_sha;

delete from schema_migrations where version = 20261230104500;

commit;
