-- 20270102064500_links_and_messages_copied.up.sql: this release goes on a database only after two copies have ended.
--
-- From here on no request reads the older link tables and nothing writes them, so nothing could copy their links into
-- text_links any more. The copy of the messages into comments (store.CopyMovedPosts) runs after the migrations and
-- writes the links of each new comment into those tables. The release before this one ends both copies in its migrate
-- step.
--
-- This file comes before each one that takes a right or a write from an older table, so a server that still needs them
-- goes on as before when the file refuses. A database without links and messages passes.
set local lock_timeout = '500ms';

do $$
begin
  if exists (select from public.table_copies where copy = 'text_links' and copied_at is null)
    and (exists (select from public.refs) or exists (select from public.block_refs)
      or exists (select from public.comment_block_refs) or exists (select from public.ask_block_refs)) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'text_links does not hold every link of refs, block_refs, comment_block_refs and ask_block_refs: their copy has not ended',
      hint = 'Run legion-envoy-vRELEASE-2 on this database, and migrate again once table_copies.copied_at holds a time for text_links.';
  end if;
end
$$;
