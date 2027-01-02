-- 20270102083000_links_and_messages_copied.up.sql: the next files go on a database only after two copies have ended.
--
-- They take the rights on the older link tables away. A database whose links do not all stand in text_links still
-- needs these tables: the copy of the links reads them, and the copy of the messages into comments
-- (store.CopyMovedPosts), which runs after the migrations, writes the links of each new comment into them. The release
-- before this one ends both copies in its migrate step.
--
-- That every link stands in text_links is known only from a comparison of both places. The servers of the release
-- before compare once no older server runs beside them: place ->> 'stage' is both-ways from then on, and compared_at
-- holds a time only while the newest comparison found no difference. So this file asks for both. A text that stands
-- open as failed or to_build stops nothing here, because the job of the copy goes on after this file and does it again.
--
-- This file comes first, so a server that still needs the tables goes on as before when it refuses. A database without
-- links and messages passes.
set local lock_timeout = '500ms';

do $$
begin
  if (exists (select from public.table_copies where copy = 'text_links' and ended_at is null
        and (copied_at is null or compared_at is null or place ->> 'stage' is distinct from 'both-ways'))
      or exists (select from public.table_copy_open where copy = 'text_links' and why = 'differs')
      or exists (select from public.text_links where to_kind in ('ask_block', 'comment_block', 'lens_block')))
    and (exists (select from public.refs) or exists (select from public.block_refs)
      or exists (select from public.comment_block_refs) or exists (select from public.ask_block_refs)) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'nothing shows that text_links holds every link of refs, block_refs, comment_block_refs and ask_block_refs',
      hint = 'Let the servers of legion-envoy-vRELEASE-2 run on this database, with no older one beside them, until table_copies.compared_at holds a time for text_links and its place names the stage both-ways. Where table_copy_open holds a text_links item as differs, find out why the two places differ. Then migrate again.';
  end if;
  if exists (select from public.messages) and not exists (select from public.moved_posts_copy where done) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'comments does not hold every message yet: their copy has not ended',
      hint = 'Run the migrate command of legion-envoy-vRELEASE-2 on this database until moved_posts_copy.done is true. Then migrate again.';
  end if;
end
$$;
