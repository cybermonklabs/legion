-- 20270102082900_text_editions_copied.up.sql: the next files go on a database only after text_editions holds each edition.
--
-- From this release on, each read of the parts of a comment or a question takes them from text_editions alone, and the
-- old tables of the parts get the keys of a text only from its present row there. So a text without that row shows none
-- of its parts, and a server of the release before that runs beside this one can show them to the readers of the
-- project that the text left. The servers of the release before copy each text.
--
-- That every edition stands in text_editions, with its own number, is known only from a comparison of both places. The
-- servers of the release before begin one once no older server runs beside them: place ->> 'stage' is edition-numbers
-- from then on, and compared_at holds a time only while the newest comparison found no difference. So this file asks for
-- both. It also refuses each text that stands open in table_copy_open as failed or differs, because somebody has to
-- repair that one.
--
-- A text that stands open as to_build stops nothing here. The job of the copy goes on after this file and builds its
-- editions. A save of the text builds them too.
--
-- A server that still needs the old tables goes on as before when this file refuses. A database without parts passes.
set local lock_timeout = '500ms';

do $$
begin
  if (exists (select from public.table_copies where copy = 'text_editions' and ended_at is null
        and (copied_at is null or compared_at is null or place ->> 'stage' is distinct from 'edition-numbers'))
      or exists (select from public.table_copy_open where copy = 'text_editions' and why in ('failed', 'differs')))
    and (exists (select from public.comment_block_state) or exists (select from public.ask_block_state)) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'nothing shows that text_editions holds every edition of the comments and the questions',
      hint = 'Let the servers of legion-envoy-vRELEASE-2 run on this database, with no older one beside them, and read select copied_at, compared_at, place ->> ''stage'' from table_copies where copy = ''text_editions'', until both times stand there and the stage is edition-numbers. Then read select kind, id, why, detail from table_copy_open where copy = ''text_editions'' and why in (''failed'', ''differs''): each row names a text that somebody has to repair, and its detail says what the copy found. Migrate again once that answer is empty.';
  end if;
end
$$;
