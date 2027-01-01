-- A row of pull_request_window_check_first_reads stores the projects of the pull requests that it is about, whether the source rule of its repository protects it, and whether some of those pull requests have words that are not read. The columns have no default: an earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."pull_request_window_check_first_reads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_window_check_first_reads" to dispatch_reader;
  end if;
end
$$;
