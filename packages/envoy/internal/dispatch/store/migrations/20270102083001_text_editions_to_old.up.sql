-- 20270102083001_text_editions_to_old.up.sql — the old tables follow each write of text_editions.
--
-- This release writes the editions of a comment or a question to text_editions alone. The release before
-- reads comment_blocks, comment_block_state, comment_block_texts, post_body_history and the three of ask_, and
-- serves beside this one while it rolls out and after a rollback. So each write of text_editions writes what
-- that release would have written there, in the same statement.
--
-- A new present row writes the state row, the rows of the parts that this edition made, changed, moved or
-- removed, and their texts. It reads the words from the comment or the question, which a save writes before
-- its edition, and refuses the save where the sum of text_sha256 is not that of those words: a trigger in
-- this direction can leave nothing for the job that copies, since that job makes the new rows from the old
-- ones and would undo the save. Where the state row names the edition already, the old rows are where the new
-- ones came from, and it writes nothing. A row that gets a correction_id writes the row of post_body_history
-- with that id. text_editions_next_correction gives the id, from the numbers of that table, so the rows of
-- both releases have one order.
--
-- text_editions_open says why a text stands in table_copy_open. A save builds the editions of such a text
-- before its own one, since the numbers would not fit those of the old tables otherwise.
--
-- text_editions_close_ask ends the present edition of a question. Its words are those of the first later event
-- whose parts have the same sum, and where no event has them they stay in the row. It is given the words as the
-- question had them before the save, or none where the question had other words by then.
--
-- An excerpt is the first 480 characters of the part. The release before cuts a part that is longer before a
-- link or a piece of code that the cut would part, and makes it so again when it next indexes the text. A
-- comment that is deleted keeps no excerpt and no text of a part, as in that release.
--
-- The created_at of a part is the time of the edition that made it, and not that of the write, so that these
-- rows hold nothing that text_editions does not say.
--
-- dispatch.copy_mirrors is 'on' while a function of either direction writes, and no trigger of the other one
-- fires then. So a write never comes back. Each such function sets the old value back at its end, because a
-- later write of the same transaction has to be copied again. It is not in the definition of the functions,
-- where only a superuser may put a setting of our own. text_editions_follow keeps its name and what it
-- returns, and calls text_editions_follow_rows for what it did before.
--
-- text_editions_keys_to_old gives the old rows their keys again where those of the present edition change. No other
-- table passes its keys on to the old ones any more, and the policies of the release before read them there, so a
-- comment that goes to a private project would still show its parts to each reader of the project before.
--
-- The release before writes no row of text_editions itself, except in the job that copies and in the
-- functions that follow the old tables. So a rollback is an image rollback.
set local lock_timeout = '500ms';

create function public.text_editions_next_correction() returns bigint
language sql volatile security definer set search_path = pg_catalog, public, pg_temp
as $$ select nextval('public.post_body_history_id_seq') $$;

create function public.text_editions_open(of_kind text, of_id uuid) returns text
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$ select o.why from public.table_copy_open o where o.copy = 'text_editions' and o.kind = of_kind and o.id = of_id::text $$;

create function public.text_editions_close_ask(of_ask uuid, said text[], said_by text) returns void
language plpgsql
as $$
declare
  last_event bigint;
  event bigint;
begin
  select coalesce(max(e.words_event), 0) into last_event from public.text_editions e where e.ask_id = of_ask;
  select v.id into event
    from public.text_editions e
    join public.events v on v.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and v.payload ->> 'id' = of_ask::text and v.id > last_event
    where e.ask_id = of_ask and e.words_in = 'item' and e.text_sha256 = public.text_edition_sum(array_to_string(public.text_edition_ask_sums(
      public.text_edition_ask_words(v.payload ->> 'question', v.payload -> 'options', v.payload -> 'answer'), e.part_types, v.payload -> 'answer' ->> 'user'), E'\n'))
    order by v.id limit 1;
  update public.text_editions e set next_part = null, words_event = event,
    words_in = case when event is not null then 'event' when said is not null then 'here' else 'lost' end,
    text_sha256 = case when event is not null or said is not null then e.text_sha256 end,
    part_words = case when event is null then said end, answered_by = case when event is null and said is not null then said_by end
  where e.ask_id = of_ask and e.words_in = 'item';
end;
$$;

create function public.text_editions_to_comment_blocks(edition public.text_editions) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set enable_seqscan = off
as $$
declare
  whole text;
begin
  if exists (select from public.comment_block_state s where s.comment_id = edition.comment_id
      and s.revision = edition.number and s.next_block = edition.next_part and s.body_sha256 = edition.text_sha256) then
    return;
  end if;
  select c.body into whole from public.comments c where c.id = edition.comment_id;
  if public.text_edition_sum(whole) is distinct from edition.text_sha256 then
    raise exception 'edition % of comment % does not have the words of the comment', edition.number, edition.comment_id;
  end if;
  insert into public.comment_block_state as held (comment_id, revision, next_block, body_sha256, windows_owed_at)
  values (edition.comment_id, edition.number, edition.next_part, edition.text_sha256, now())
  on conflict (comment_id) do update set revision = excluded.revision, next_block = excluded.next_block, body_sha256 = excluded.body_sha256,
    owed_at = null, windows_owed_at = coalesce(held.windows_owed_at, excluded.windows_owed_at);
  with gone as (
    update public.comment_blocks b set position = null, removed_at = edition.at
    where b.comment_id = edition.comment_id and b.position is not null and b.block_id <> all (edition.part_ids)
    returning b.block_id
  )
  insert into public.comment_block_texts (comment_id, block_id, revision, text)
  select edition.comment_id, gone.block_id, edition.number, null from gone
  on conflict (comment_id, block_id, revision) do update set text = excluded.text;
  update public.comment_blocks b set position = part.step - 1, type = part.type
  from unnest(edition.part_ids, edition.part_types, edition.part_changed) with ordinality as part (id, type, changed, step)
  where b.comment_id = edition.comment_id and b.block_id = part.id and part.changed <> edition.number
    and (b.position, b.type) is distinct from (part.step - 1, part.type);
  with part as (
    select part.id, part.type, part.made, part.step, substr(whole, part.place + 1, part.ends - part.place) as words
    from unnest(edition.part_ids, edition.part_types, edition.part_made, edition.part_changed, edition.part_from, edition.part_to)
      with ordinality as part (id, type, made, changed, place, ends, step)
    where part.changed = edition.number
  ), written as (
    insert into public.comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at, created_at)
    select edition.comment_id, part.id, 'comment/' || edition.comment_id || '#' || part.id, part.step - 1, part.type,
      public.text_edition_sum(replace(part.words, E'\r\n', E'\n')), left(part.words, 480), case when part.made > 0 then edition.at end, edition.number, edition.at, edition.at
    from part
    on conflict (comment_id, block_id) do update set position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
      excerpt = excluded.excerpt, changed_revision = excluded.changed_revision, changed_at = excluded.changed_at, removed_at = null
  )
  insert into public.comment_block_texts (comment_id, block_id, revision, text)
  select edition.comment_id, part.id, edition.number, part.words from part
  on conflict (comment_id, block_id, revision) do update set text = excluded.text;
end;
$$;

create function public.text_editions_to_ask_blocks(edition public.text_editions) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set enable_seqscan = off
as $$
declare
  words text[];
  sums text[];
  answered_by text;
begin
  if exists (select from public.ask_block_state s where s.ask_id = edition.ask_id
      and s.revision = edition.number and s.next_block = edition.next_part and s.body_sha256 = edition.text_sha256) then
    return;
  end if;
  select public.text_edition_ask_words(a.question, a.options, a.answer), a.answer ->> 'user' into words, answered_by
  from public.asks a where a.id = edition.ask_id;
  sums := public.text_edition_ask_sums(words, edition.part_types, answered_by);
  if public.text_edition_sum(array_to_string(sums, E'\n')) is distinct from edition.text_sha256 then
    raise exception 'edition % of question % does not have the words of the question', edition.number, edition.ask_id;
  end if;
  insert into public.ask_block_state as held (ask_id, revision, next_block, body_sha256, windows_owed_at)
  values (edition.ask_id, edition.number, edition.next_part, edition.text_sha256, now())
  on conflict (ask_id) do update set revision = excluded.revision, next_block = excluded.next_block, body_sha256 = excluded.body_sha256,
    owed_at = null, windows_owed_at = coalesce(held.windows_owed_at, excluded.windows_owed_at);
  with gone as (
    update public.ask_blocks b set position = null, removed_at = edition.at
    where b.ask_id = edition.ask_id and b.position is not null and b.block_id <> all (edition.part_ids)
    returning b.block_id
  )
  insert into public.ask_block_texts (ask_id, block_id, revision, text)
  select edition.ask_id, gone.block_id, edition.number, null from gone
  on conflict (ask_id, block_id, revision) do update set text = excluded.text;
  update public.ask_blocks b set position = part.step - 1, type = part.type
  from unnest(edition.part_ids, edition.part_types, edition.part_changed) with ordinality as part (id, type, changed, step)
  where b.ask_id = edition.ask_id and b.block_id = part.id and part.changed <> edition.number
    and (b.position, b.type) is distinct from (part.step - 1, part.type);
  with part as (
    select part.id, part.type, part.made, part.step, words[part.step] as words
    from unnest(edition.part_ids, edition.part_types, edition.part_made, edition.part_changed) with ordinality as part (id, type, made, changed, step)
    where part.changed = edition.number
  ), written as (
    insert into public.ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, made_by, changed_revision, changed_at, created_at)
    select edition.ask_id, part.id, 'ask/' || edition.ask_id || '#' || part.id, part.step - 1, part.type,
      sums[part.step], left(part.words, 480), case when part.made > 0 then edition.at end,
      case when part.type = 'answer' then jsonb_build_object('kind', 'user', 'id', answered_by) end, edition.number, edition.at, edition.at
    from part
    on conflict (ask_id, block_id) do update set position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
      excerpt = excluded.excerpt, made_by = excluded.made_by, changed_revision = excluded.changed_revision, changed_at = excluded.changed_at, removed_at = null
  )
  insert into public.ask_block_texts (ask_id, block_id, revision, text)
  select edition.ask_id, part.id, edition.number, part.words from part
  on conflict (ask_id, block_id, revision) do update set text = excluded.text;
end;
$$;

create function public.text_editions_to_old() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  mirrors text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
begin
  perform set_config('dispatch.copy_mirrors', 'on', true);
  if new.correction_id is not null then
    insert into public.post_body_history (id, comment_id, body, edited_by, edited_at) overriding system value
    values (new.correction_id, new.comment_id, case when new.words_in = 'here' then new.words else (select c.body from public.comments c where c.id = new.comment_id) end,
      new.replaced_by, new.replaced_at)
    on conflict (id) do nothing;
    if exists (select from public.comments c where c.id = new.comment_id and c.deleted_at is not null) then
      update public.comment_blocks b set excerpt = '' where b.comment_id = new.comment_id and b.excerpt <> '';
      update public.comment_block_texts t set text = null where t.comment_id = new.comment_id and t.text is not null;
    end if;
  end if;
  if new.words_in = 'item' and new.comment_id is not null then
    perform public.text_editions_to_comment_blocks(new);
  elsif new.words_in = 'item' then
    perform public.text_editions_to_ask_blocks(new);
  end if;
  perform set_config('dispatch.copy_mirrors', mirrors, true);
  return null;
end;
$$;

create trigger text_editions_to_old
  after insert or update of number, next_part, text_sha256, correction_id
  on public.text_editions for each row when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.text_editions_to_old();
alter table public.text_editions enable always trigger text_editions_to_old;

create function public.text_editions_keys_to_old() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if new.comment_id is not null then
    update public.comment_block_state s set project_key = s.project_key where s.comment_id = new.comment_id;
    update public.comment_blocks b set project_key = b.project_key where b.comment_id = new.comment_id;
    update public.comment_block_texts t set project_key = t.project_key where t.comment_id = new.comment_id;
    update public.post_body_history h set project_key = h.project_key where h.comment_id = new.comment_id;
  else
    update public.ask_block_state s set project_key = s.project_key where s.ask_id = new.ask_id;
    update public.ask_blocks b set project_key = b.project_key where b.ask_id = new.ask_id;
    update public.ask_block_texts t set project_key = t.project_key where t.ask_id = new.ask_id;
  end if;
  return null;
end;
$$;

create trigger text_editions_keys_to_old
  after update of project_key on public.text_editions
  for each row when (new.words_in = 'item' and coalesce(current_setting('dispatch.key_fill', true), '') = ''
    and (old.project_key, old.owner, old.parties, old.target_project_keys, old.target_owner_required, old.target_parties)
      is distinct from (new.project_key, new.owner, new.parties, new.target_project_keys, new.target_owner_required, new.target_parties))
  execute function public.text_editions_keys_to_old();

alter function public.text_editions_follow(text, uuid, boolean) rename to text_editions_follow_rows;
create function public.text_editions_follow(of_kind text, of_id uuid, whole boolean default false) returns text
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  mirrors text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
  outcome text;
begin
  perform set_config('dispatch.copy_mirrors', 'on', true);
  outcome := public.text_editions_follow_rows(of_kind, of_id, whole);
  perform set_config('dispatch.copy_mirrors', mirrors, true);
  return outcome;
end;
$$;

revoke execute on function public.text_editions_next_correction(), public.text_editions_open(text, uuid), public.text_editions_close_ask(uuid, text[], text), public.text_editions_to_comment_blocks(public.text_editions),
  public.text_editions_to_ask_blocks(public.text_editions), public.text_editions_to_old(), public.text_editions_keys_to_old(), public.text_editions_follow(text, uuid, boolean) from public;
grant execute on function public.text_editions_next_correction(), public.text_editions_open(text, uuid), public.text_editions_close_ask(uuid, text[], text) to dispatch_app;
