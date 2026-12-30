-- These tables store the projects of the sessions whose words their rows hold. No row is rewritten, and an earlier build writes none of them.
set local lock_timeout = '500ms';
lock table "public"."answer_agreements",
  "public"."artifact_version_counts",
  "public"."ask_block_state",
  "public"."ask_rewrites",
  "public"."comment_fallback_copies",
  "public"."comment_list_marks",
  "public"."comment_mentions",
  "public"."comment_thread_follows",
  "public"."comment_watermarks",
  "public"."decision_keeps",
  "public"."definitions",
  "public"."doc_ask_block_authors",
  "public"."doc_conditional_edit_queue",
  "public"."doc_guarded_ranges",
  "public"."doc_refused_clients",
  "public"."doc_retired_clients",
  "public"."doc_snapshots",
  "public"."document_edit_notices",
  "public"."file_text",
  "public"."push_waits",
  "public"."session_titles",
  "public"."user_ask_snooze",
  "public"."user_document_reads"
  in access exclusive mode nowait;
alter table "public"."answer_agreements" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."answer_agreements" to dispatch_reader;
  end if;
end
$$;
alter table "public"."artifact_version_counts" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."artifact_version_counts" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ask_block_state" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ask_block_state" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ask_rewrites" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ask_rewrites" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_fallback_copies" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_fallback_copies" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_list_marks" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_list_marks" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_mentions" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_mentions" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_thread_follows" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_thread_follows" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_watermarks" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_watermarks" to dispatch_reader;
  end if;
end
$$;
alter table "public"."decision_keeps" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."decision_keeps" to dispatch_reader;
  end if;
end
$$;
alter table "public"."definitions" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."definitions" to dispatch_reader;
  end if;
end
$$;
alter table "public"."doc_ask_block_authors" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."doc_ask_block_authors" to dispatch_reader;
  end if;
end
$$;
alter table "public"."doc_conditional_edit_queue" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."doc_conditional_edit_queue" to dispatch_reader;
  end if;
end
$$;
alter table "public"."doc_guarded_ranges" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."doc_guarded_ranges" to dispatch_reader;
  end if;
end
$$;
alter table "public"."doc_refused_clients" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."doc_refused_clients" to dispatch_reader;
  end if;
end
$$;
alter table "public"."doc_retired_clients" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."doc_retired_clients" to dispatch_reader;
  end if;
end
$$;
alter table "public"."doc_snapshots" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."doc_snapshots" to dispatch_reader;
  end if;
end
$$;
alter table "public"."document_edit_notices" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."document_edit_notices" to dispatch_reader;
  end if;
end
$$;
alter table "public"."file_text" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."file_text" to dispatch_reader;
  end if;
end
$$;
alter table "public"."push_waits" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."push_waits" to dispatch_reader;
  end if;
end
$$;
alter table "public"."session_titles" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."session_titles" to dispatch_reader;
  end if;
end
$$;
alter table "public"."user_ask_snooze" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."user_ask_snooze" to dispatch_reader;
  end if;
end
$$;
alter table "public"."user_document_reads" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."user_document_reads" to dispatch_reader;
  end if;
end
$$;
