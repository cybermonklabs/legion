-- A row of a conversation with an agent stores its owner, the persons who read it and its second projects in these tables too.
-- A constant default writes no stored row, and it is what the row of an issue or a document has, so none has to be filled again.
set local lock_timeout = '500ms';
lock table "public"."comment_deliveries",
  "public"."comment_fallback_copies",
  "public"."comment_mentions",
  "public"."comment_thread_follows",
  "public"."search_text_versions"
  in access exclusive mode nowait;
alter table "public"."comment_deliveries" add column "owner" text, add column "parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties") on "public"."comment_deliveries" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_fallback_copies" add column "owner" text, add column "parties" text[], add column "target_project_keys" text[] default '{}', add column "target_owner_required" boolean default false, add column "target_parties" text[] default '{}', add column "copied_project_keys" text[] default '{}', add column "copied_owner_required" boolean default false, add column "copied_parties" text[] default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_fallback_copies" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_mentions" add column "owner" text, add column "parties" text[], add column "target_project_keys" text[] default '{}', add column "target_owner_required" boolean default false, add column "target_parties" text[] default '{}', add column "copied_project_keys" text[] default '{}', add column "copied_owner_required" boolean default false, add column "copied_parties" text[] default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_mentions" to dispatch_reader;
  end if;
end
$$;
alter table "public"."comment_thread_follows" add column "owner" text, add column "parties" text[], add column "target_project_keys" text[] default '{}', add column "target_owner_required" boolean default false, add column "target_parties" text[] default '{}', add column "copied_project_keys" text[] default '{}', add column "copied_owner_required" boolean default false, add column "copied_parties" text[] default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_thread_follows" to dispatch_reader;
  end if;
end
$$;
alter table "public"."search_text_versions" add column "owner" text, add column "parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties") on "public"."search_text_versions" to dispatch_reader;
  end if;
end
$$;
