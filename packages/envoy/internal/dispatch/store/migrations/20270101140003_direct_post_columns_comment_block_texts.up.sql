-- A row of comment_block_texts that a conversation with an agent holds stores its owner, the persons who read it and its second projects.
-- A constant default writes no stored row, and it is what the row of an issue or a document has, so none has to be filled again.
set local lock_timeout = '500ms';
alter table "public"."comment_block_texts" add column "owner" text, add column "parties" text[], add column "target_project_keys" text[] default '{}', add column "target_owner_required" boolean default false, add column "target_parties" text[] default '{}', add column "copied_project_keys" text[] default '{}', add column "copied_owner_required" boolean default false, add column "copied_parties" text[] default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."comment_block_texts" to dispatch_reader;
  end if;
end
$$;
