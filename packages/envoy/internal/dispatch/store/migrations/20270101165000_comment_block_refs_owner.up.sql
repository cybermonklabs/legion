-- 20270101165000_comment_block_refs_owner.up.sql: a comment of a conversation with an agent can have an owner and no project.
-- A reference in it then stores the same owner and the persons who read it. The columns have no default: an earlier build
-- writes without them. No stored row has any key yet: the rule of this table is not installed, and the step of the key fill that
-- comes with it writes all of them.
set local lock_timeout = '500ms';
alter table "public"."comment_block_refs" add column "owner" text, add column "parties" text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties") on "public"."comment_block_refs" to dispatch_reader;
  end if;
end
$$;
