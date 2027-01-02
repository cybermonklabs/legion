-- 20270102062100_text_editions.up.sql — one row for each wording that a comment or a question ever had.
--
-- Today the parts of a comment or a question stand in three tables (comment_blocks,
-- comment_block_state, comment_block_texts, and the same three of ask_), which hold the parts of each
-- edition and no words of the whole text. The earlier words of a comment stand in post_body_history,
-- which names no edition. text_editions holds both in one row: the words, the edition that they were,
-- and the parts of that edition with their places.
--
-- place is the order of the wordings of one text, and the present one has the highest. number is the
-- edition, and is empty for words that never were one. at is the time of the edition. words_in says
-- where the words stand: in the comment or question itself ('item'), in the next row ('next'), in this
-- row ('here'), in the event words_event ('event'), or nowhere any more ('lost'). words holds those of
-- a comment. part_words holds those of the parts of a question, and answered_by then who answered.
-- text_sha256 and next_part are body_sha256 and next_block of the state row. correction_id, replaced_by
-- and replaced_at are the row of post_body_history that took the words over.
--
-- The lists of parts all have the order of the parts. part_made and part_changed are the editions in
-- which a part was made and got its present text, and part_made is 0 where nobody recorded the first.
-- part_from and part_to are the places of a comment's part in its words, in characters. They are empty
-- for a part without a recorded text, for each part of an edition whose words are lost or do not hold
-- its parts, and always for a question. An edition is an integer, as in the tables that it comes from,
-- and so is each place, since none passes the length of a text.
--
-- text_editions_follow makes the rows of one text right again. The triggers of the old tables call it
-- at the commit (the four migrations text_editions_follow_*), and so does the job that copies the rows
-- from before the triggers. Where it cannot tell which words an edition had, it leaves the rows as they
-- are and marks the text 'to_build' in table_copy_open, for the job. An error in it refuses no save: it
-- marks the text 'failed' with the code of the error. It lets through the errors of a server that is
-- short of something or ends a statement, and those that end a transaction for good.
--
-- A comment can have words that no index has read. It is 'behind' then, and needs no mark while the newest
-- edition here is the one that the old tables have.
--
-- A save holds the lock of its issue while the commit calls text_editions_follow, and so does the fill of
-- the job. So the function leaves each text to the job whose step could take seconds, before it writes a row.
-- That is a comment with more than 2,000 rows in comment_blocks, where the parts that are gone stand too,
-- with more than 20 wordings that are not here yet, or with a part that comes back, since its part_made
-- can stand in any earlier edition. It is also a question that lacks more than 20 editions, with more than
-- 300 events, since each event has the whole question, or with more than 100 parts, those that are gone
-- among them. The job builds a comment itself. For a question it calls the function with whole, and then no
-- limit of a question counts.
--
-- A save writes one row for each part, and each one calls the trigger at the commit, while the save holds
-- the lock of its issue. So a transaction remembers in dispatch.text_editions_followed which texts it has
-- followed, whatever came of it, and forgets them at each later write that calls the trigger. It also
-- forgets them after each 80 texts, so that the list stays short, and can then follow one a second time.
--
-- The limits above are for one text, and one save can change many, such as each question of a document. So
-- all follows of one commit together get half a second, and each text after that is only marked ('commit').
-- The commit then takes at most that long and one more text. dispatch.table_copies_spent holds the time in
-- milliseconds. The triggers of text_links add to the same setting, since a save waits for both.
--
-- text_editions_comment_parts finds the places of the parts from the last one to the first: each ends
-- where the one behind it begins, less the white space between them. It looks for them in the bytes of the
-- body, since PostgreSQL counts the characters of a text from its start each time, and a byte has its place.
-- So each part costs as much as its own words, however long the body is. Most parts stand in the edition
-- before in the same order, so it looks for each one there beside the last one that it found, and in the
-- whole list only where it is not there. A question has no such places.
-- A connection keeps the plan that it made for a statement, and can have made it while a table was empty.
-- Each part would then read the whole table, so text_editions_follow and what it calls read by an index.
-- That can still be the index of another column, which max(correction_id) would read from its end up to a
-- row of the same comment. With + 0 it cannot.
-- text_editions_follow_ask finds the words of each earlier edition in the events of the question: the
-- first one behind that of the edition before with the same parts and the same person, and with another
-- order or another person than that edition had. It takes each event apart once and compares the sums of the
-- parts, and then that of each earlier edition once more for its parts.
--
-- No answer reads the table in this release. It has no foreign key to comments or asks, since making
-- one waits for every writer of them, and no primary key, since a row belongs to one of two texts: the
-- unique indexes give each text one row for a place, for an edition and for the present words.
--
-- The table is new, and the release before names it nowhere, so a rollback is an image rollback. The
-- triggers go on then.
set local lock_timeout = '500ms';

create table public.text_editions (
  comment_id uuid,
  ask_id uuid,
  -- squawk-ignore prefer-bigint-over-int
  place integer not null check (place > 0),
  -- squawk-ignore prefer-bigint-over-int
  number integer check (number > 0),
  at timestamptz,
  text_sha256 text,
  -- squawk-ignore prefer-bigint-over-int
  next_part integer,
  words_in text not null check (words_in in ('item', 'next', 'here', 'event', 'lost')),
  words text,
  part_words text[],
  words_event bigint,
  answered_by text,
  correction_id bigint,
  replaced_by jsonb,
  replaced_at timestamptz,
  part_ids text[],
  part_types text[],
  -- squawk-ignore prefer-bigint-over-int
  part_made integer[],
  -- squawk-ignore prefer-bigint-over-int
  part_changed integer[],
  -- squawk-ignore prefer-bigint-over-int
  part_from integer[],
  -- squawk-ignore prefer-bigint-over-int
  part_to integer[],
  constraint text_editions_one_text check (num_nonnulls(comment_id, ask_id) = 1),
  constraint text_editions_words check (
    num_nonnulls(words, part_words) = (words_in = 'here')::int
    and (words is null or comment_id is not null) and (part_words is null or ask_id is not null)
    and (words_event is not null) = (words_in = 'event')
    and (text_sha256 is null) = (words_in = 'lost')
    and (answered_by is null or part_words is not null)),
  constraint text_editions_present check (
    (next_part is not null) = (words_in = 'item')
    and (words_in <> 'item' or (number is not null and correction_id is null))),
  constraint text_editions_correction_whole check (
    num_nonnulls(correction_id, replaced_by, replaced_at) in (0, 3) and (correction_id is null or comment_id is not null)),
  constraint text_editions_parts check (
    num_nonnulls(part_ids, part_types, part_made, part_changed) = case when number is null then 0 else 4 end
    and num_nonnulls(part_from, part_to) = case when number is null or ask_id is not null then 0 else 2 end
    and (number is null or cardinality(part_ids) = all (array[cardinality(part_types), cardinality(part_made), cardinality(part_changed),
      coalesce(cardinality(part_from), cardinality(part_ids)), coalesce(cardinality(part_to), cardinality(part_ids)),
      coalesce(cardinality(part_words), cardinality(part_ids))])))
);

create unique index text_editions_comment_place on public.text_editions (comment_id, place) where comment_id is not null;
create unique index text_editions_comment_number on public.text_editions (comment_id, number) where comment_id is not null and number is not null;
create unique index text_editions_comment_present on public.text_editions (comment_id) where comment_id is not null and words_in = 'item';
create unique index text_editions_ask_place on public.text_editions (ask_id, place) where ask_id is not null;
create unique index text_editions_ask_number on public.text_editions (ask_id, number) where ask_id is not null and number is not null;
create unique index text_editions_ask_present on public.text_editions (ask_id) where ask_id is not null and words_in = 'item';
create unique index text_editions_correction on public.text_editions (correction_id) where correction_id is not null;

insert into public.table_copies (copy) values ('text_editions');

create function public.text_edition_sum(words text) returns text
language sql immutable strict parallel safe
return encode(sha256(convert_to(words, 'UTF8')), 'hex');

create function public.text_editions_comment_parts(of_comment uuid, body text, revision integer, before public.text_editions,
  out ids text[], out types text[], out made integer[], out changed integer[], out places_from integer[], out places_to integer[],
  out changed_at timestamptz, out refused text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  part record;
  words text;
  bare text;
  feeds_only boolean := position(E'\r' in body) = 0;
  whole bytea := convert_to(body, 'UTF8');
  ends integer := octet_length(whole);
  place integer := length(body);
  piece integer;
  kept integer;
  starts integer;
  found bytea;
  before_ids text[] := before.part_ids;
  before_made integer[] := before.part_made;
  stood integer;
  next_stood integer := cardinality(before.part_ids);
begin
  ids := '{}'; types := '{}'; made := '{}'; changed := '{}'; places_from := '{}'; places_to := '{}';
  for part in
    select b.block_id, b.type, b.text_sha256, b.changed_revision, b.made_at, b.changed_at,
      first.revision as first_revision, first.text is null as came_without, newest.text
    from public.comment_blocks b
    left join lateral (select t.revision, t.text from public.comment_block_texts t
      where t.comment_id = b.comment_id and t.block_id = b.block_id order by t.revision limit 1) first on true
    left join lateral (select t.text from public.comment_block_texts t
      where t.comment_id = b.comment_id and t.block_id = b.block_id order by t.revision desc limit 1) newest on true
    where b.comment_id = of_comment and b.position is not null
    order by b.position desc
  loop
    if part.text is null then
      refused := 'text';
      return;
    end if;
    words := case when feeds_only then replace(part.text, E'\r\n', E'\n') else part.text end;
    bare := rtrim(words, E' \t\r\n');
    piece := 64;
    loop
      piece := least(piece, ends);
      kept := octet_length(rtrim(substr(whole, ends - piece + 1, piece), '\x20090d0a'::bytea));
      exit when kept > 0 or piece = ends;
      piece := piece * 16;
    end loop;
    starts := ends - piece + kept - octet_length(bare);
    if starts < 0 or not feeds_only and starts < octet_length(whole) and get_byte(whole, starts) & 192 = 128 then
      refused := 'text_sha256';
      return;
    end if;
    found := substr(whole, starts + 1, least(ends - starts, octet_length(words)));
    if encode(sha256(case when feeds_only then found else convert_to(replace(convert_from(found, 'UTF8'), E'\r\n', E'\n'), 'UTF8') end), 'hex') <> part.text_sha256 then
      refused := 'text_sha256';
      return;
    end if;
    ends := starts;
    place := place - piece + kept - length(bare);
    places_from := place || places_from;
    places_to := (place + length(words)) || places_to;
    ids := part.block_id || ids;
    types := part.type || types;
    changed := part.changed_revision || changed;
    stood := case when before_ids[next_stood] = part.block_id then next_stood else array_position(before_ids, part.block_id) end;
    next_stood := coalesce(stood - 1, next_stood);
    if stood is null and part.first_revision < revision then
      refused := 'part_made';
      return;
    end if;
    made := coalesce(before_made[stood],
      case when part.came_without then 1 when part.made_at is null then 0 else part.first_revision end) || made;
    if part.changed_revision = revision then
      changed_at := greatest(changed_at, part.changed_at);
    end if;
  end loop;
  changed_at := greatest(changed_at, (
    select max(b.removed_at) from public.comment_blocks b
    where b.comment_id = of_comment and b.position is null and exists (
      select from public.comment_block_texts t
      where t.comment_id = b.comment_id and t.block_id = b.block_id and t.revision = text_editions_comment_parts.revision)));
end;
$$;

create function public.text_editions_follow_comment(of_comment uuid) returns text
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  state public.comment_block_state;
  present public.text_editions;
  item record;
  parts record;
  last_correction bigint;
  fresh_ids bigint[];
  fresh_sums text[];
  fresh integer;
  owed boolean;
  closes boolean;
  first_place integer;
  unread text;
begin
  select * into state from public.comment_block_state s where s.comment_id = of_comment;
  if not found then
    delete from public.text_editions e where e.comment_id = of_comment;
    return 'right';
  end if;
  select * into present from public.text_editions e where e.comment_id = of_comment and e.words_in = 'item';
  unread := case when coalesce(present.number, 0) = state.revision then 'behind' else 'revision' end;
  if state.revision = 0 or state.body_sha256 is null then
    return unread;
  end if;
  select coalesce(max(e.correction_id + 0), 0) into last_correction from public.text_editions e where e.comment_id = of_comment;
  if present.number = state.revision and present.next_part = state.next_block and present.text_sha256 = state.body_sha256
    and not exists (select from public.post_body_history h where h.comment_id = of_comment and h.id > last_correction) then
    return case when array_position(present.part_from, null) is not null and exists (
        select from unnest(present.part_ids, present.part_from) as part (id, place)
        join public.comment_block_texts t on t.comment_id = of_comment and t.block_id = part.id
        where part.place is null and t.text is not null)
      then 'part_from' else 'right' end;
  end if;

  select c.body, c.created_at, c.edited_at, c.deleted_at into item from public.comments c where c.id = of_comment;
  if not found or public.text_edition_sum(item.body) <> state.body_sha256 then
    return unread;
  end if;
  if to_regclass('public.comment_block_texts_owed') is not null then
    execute 'select exists (select from public.comment_block_texts_owed o where o.comment_id = $1)' into owed using of_comment;
    if owed then
      return 'comment_block_texts_owed';
    end if;
  end if;
  if (select count(*) from (select from public.comment_blocks b where b.comment_id = of_comment limit 2001) part) > 2000 then
    return 'parts';
  end if;
  if (select count(*) from (select from public.post_body_history h where h.comment_id = of_comment and h.id > last_correction limit 21) correction) > 20 then
    return 'correction_id';
  end if;

  select * into present from public.text_editions e where e.comment_id = of_comment and e.words_in = 'item' for update;
  if present.place is null and state.revision > 1 or present.number not in (state.revision, state.revision - 1) then
    return 'revision';
  end if;
  select coalesce(array_agg(h.id order by h.edited_at, h.id), '{}'), array_agg(public.text_edition_sum(h.body) order by h.edited_at, h.id)
    into fresh_ids, fresh_sums
    from public.post_body_history h where h.comment_id = of_comment and h.id > last_correction;
  fresh := cardinality(fresh_ids);
  if present.place is null then
    closes := false;
  else
    closes := present.number < state.revision;
    if present.text_sha256 <> coalesce(fresh_sums[1], state.body_sha256) then
      return case when fresh = 0 then 'body_sha256' else 'correction_id' end;
    end if;
    if not closes and present.text_sha256 <> state.body_sha256 then
      return 'body_sha256';
    end if;
  end if;
  parts := public.text_editions_comment_parts(of_comment, item.body, state.revision, present);
  if parts.refused is not null then
    return parts.refused;
  end if;
  if not closes and parts.ids <> present.part_ids then
    return 'part_ids';
  end if;

  first_place := coalesce(present.place, 1);
  if closes then
    update public.text_editions e set next_part = null,
      words_in = case when closing.same then 'next' else 'here' end,
      words = case when closing.same then null else closing.body end,
      correction_id = closing.id, replaced_by = closing.edited_by, replaced_at = closing.edited_at
    from (select fresh = 0 or fresh_sums[1] = coalesce(fresh_sums[2], state.body_sha256) as same, h.id, h.body, h.edited_by, h.edited_at
      from (select) one left join public.post_body_history h on h.id = fresh_ids[1]) closing
    where e.comment_id = of_comment and e.words_in = 'item';
  elsif fresh > 0 and present.place is not null then
    update public.text_editions e set place = present.place + fresh where e.comment_id = of_comment and e.words_in = 'item';
  end if;
  insert into public.text_editions (comment_id, place, text_sha256, words_in, words, correction_id, replaced_by, replaced_at)
  select of_comment, first_place + step - 1, fresh_sums[step],
    case when wording.same then 'next' else 'here' end, case when wording.same then null else h.body end,
    h.id, h.edited_by, h.edited_at
  from generate_series(case when closes then 2 else 1 end, fresh) step
  join public.post_body_history h on h.id = fresh_ids[step]
  cross join lateral (select fresh_sums[step] = coalesce(fresh_sums[step + 1], state.body_sha256) as same) wording;
  if closes or present.place is null then
    insert into public.text_editions (comment_id, place, number, at, text_sha256, next_part, words_in,
      part_ids, part_types, part_made, part_changed, part_from, part_to)
    values (of_comment, first_place + case when closes then greatest(fresh, 1) else fresh end, state.revision,
      coalesce(parts.changed_at, item.deleted_at, item.edited_at, item.created_at), state.body_sha256, state.next_block, 'item',
      parts.ids, parts.types, parts.made, parts.changed, parts.places_from, parts.places_to);
  else
    update public.text_editions e set next_part = state.next_block,
      part_types = parts.types, part_from = parts.places_from, part_to = parts.places_to
    where e.comment_id = of_comment and e.words_in = 'item'
      and (e.next_part, e.part_types, e.part_from, e.part_to) is distinct from (state.next_block, parts.types, parts.places_from, parts.places_to);
  end if;
  return 'right';
end;
$$;

create function public.text_editions_ask_event(payload jsonb, out keys text[], out keys_sum text, out sorted_sum text, out answered_by text)
language sql stable parallel safe set search_path = pg_catalog, public, pg_temp
as $$
  select array_agg(part.key order by part.step), public.text_edition_sum(array_agg(part.key order by part.step)::text),
    public.text_edition_sum(array_agg(part.key order by part.key collate "C")::text), payload -> 'answer' ->> 'user'
  from (
    select said.step, replace(said.type || E'\n' || said.words, E'\r\n', E'\n') as key
    from (
      select 0 as step, 'question' as type, coalesce(payload ->> 'question', '') as words
      union all
      select option.step, 'option', coalesce(option.said ->> 'label', '') || coalesce(' — ' || nullif(option.said ->> 'description', ''), '')
      from jsonb_array_elements(case when jsonb_typeof(payload -> 'options') = 'array' then payload -> 'options' else '[]' end)
        with ordinality as option (said, step)
      union all
      select 2147483647, 'answer', concat_ws(' - ', nullif(selected.labels, ''), nullif(payload -> 'answer' ->> 'text', ''))
      from (select string_agg(label.said, ', ' order by label.step) as labels
        from jsonb_array_elements_text(case when jsonb_typeof(payload -> 'answer' -> 'selected') = 'array'
          then payload -> 'answer' -> 'selected' else '[]' end) with ordinality as label (said, step)) selected
      where jsonb_typeof(payload -> 'answer') = 'object'
    ) said
  ) part
$$;

create function public.text_editions_ask_parts(of_ask uuid, edition integer, in_order text[],
  out ids text[], out types text[], out texts text[], out made integer[], out changed integer[],
  out keys text[], out keys_sum text, out sorted_sum text, out answered_by text, out changed_at timestamptz)
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  with part as (
    select b.block_id, b.type, newest.text, newest.revision as changed, case when b.made_at is null then 0 else first.revision end as made,
      replace(b.type || E'\n' || newest.text, E'\r\n', E'\n') as key, case when b.type = 'answer' then b.made_by ->> 'id' end as answered_by,
      row_number() over (order by array_position(in_order, b.block_id), array_position(array['question', 'option', 'answer'], b.type),
        substr(b.block_id, 2)::integer) as step
    from public.ask_blocks b
    cross join lateral (select t.revision, t.text from public.ask_block_texts t
      where t.ask_id = b.ask_id and t.block_id = b.block_id and t.revision <= edition order by t.revision desc limit 1) newest
    cross join lateral (select min(t.revision) as revision from public.ask_block_texts t
      where t.ask_id = b.ask_id and t.block_id = b.block_id) first
    where b.ask_id = of_ask and newest.text is not null
  )
  select coalesce(array_agg(part.block_id order by part.step), '{}'), coalesce(array_agg(part.type order by part.step), '{}'),
    coalesce(array_agg(part.text order by part.step), '{}'), coalesce(array_agg(part.made order by part.step), '{}'),
    coalesce(array_agg(part.changed order by part.step), '{}'), coalesce(array_agg(part.key order by part.step), '{}'),
    public.text_edition_sum(array_agg(part.key order by part.step)::text),
    public.text_edition_sum(array_agg(part.key order by part.key collate "C")::text), max(part.answered_by),
    (select greatest(max(b.changed_at) filter (where b.changed_revision = edition),
        max(b.made_at) filter (where held.first = edition), max(b.removed_at) filter (where held.last = edition))
      from public.ask_blocks b
      cross join lateral (select min(t.revision) as first, max(t.revision) as last from public.ask_block_texts t
        where t.ask_id = b.ask_id and t.block_id = b.block_id) held
      where b.ask_id = of_ask)
  from part
$$;

create function public.text_editions_follow_ask(of_ask uuid, whole boolean) returns text
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  state public.ask_block_state;
  present public.text_editions;
  item record;
  parts record;
  events record;
  event record;
  event_keys text[];
  before_sum text;
  before_user text;
  last_event bigint;
  edition integer;
begin
  select * into state from public.ask_block_state s where s.ask_id = of_ask;
  if not found then
    delete from public.text_editions e where e.ask_id = of_ask;
    return 'right';
  end if;
  select * into present from public.text_editions e where e.ask_id = of_ask and e.words_in = 'item' for update;
  if state.revision = 0 or state.body_sha256 is null then
    return 'behind';
  end if;
  if present.number = state.revision and present.text_sha256 = state.body_sha256 then
    update public.text_editions e set next_part = state.next_block
    where e.ask_id = of_ask and e.words_in = 'item' and e.next_part <> state.next_block;
    return 'right';
  end if;
  select a.created_at, a.edited_at into item from public.asks a where a.id = of_ask;
  if not found then
    return 'behind';
  end if;
  if present.number >= state.revision then
    present := null;
  end if;
  if not whole then
    if state.revision - coalesce(present.number, 0) > 20 then
      return 'revision';
    end if;
    if (select count(*) from (select from public.events v
        where v.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and v.payload ->> 'id' = of_ask::text limit 301) said) > 300 then
      return 'words_event';
    end if;
    if (select count(*) from (select from public.ask_blocks b where b.ask_id = of_ask limit 101) part) > 100 then
      return 'parts';
    end if;
  end if;
  if present.number is null then
    delete from public.text_editions e where e.ask_id = of_ask;
  end if;

  if state.revision > 1 then
    select coalesce(max(e.words_event), 0) into last_event from public.text_editions e where e.ask_id = of_ask;
    select array_agg(v.id) as ids, array_agg(said.keys_sum) as keys_sums, array_agg(said.sorted_sum) as sorted_sums, array_agg(said.answered_by) as users,
        array_agg(case v.type when 'ask.answered' then coalesce((v.payload -> 'answer' ->> 'at')::timestamptz, v.created_at)
          when 'ask.edited' then coalesce((v.payload ->> 'edited_at')::timestamptz, v.created_at) else v.created_at end) as times
      into events
      from public.events v
      cross join lateral public.text_editions_ask_event(v.payload) said
      where v.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and v.payload ->> 'id' = of_ask::text;
    select said.keys_sum, said.answered_by into before_sum, before_user
      from public.text_editions e
      join unnest(events.ids, events.keys_sums, events.users) as said (id, keys_sum, answered_by) on said.id = e.words_event
      where e.ask_id = of_ask and e.number = present.number - 1;
  end if;

  for edition in coalesce(present.number, 1)..state.revision - 1 loop
    parts := public.text_editions_ask_parts(of_ask, edition, case when edition = present.number then present.part_ids end);
    select said.id, said.id > last_event as later, said.at, said.keys_sum, said.answered_by into event
      from unnest(events.ids, events.times, events.keys_sums, events.sorted_sums, events.users) as said (id, at, keys_sum, sorted_sum, answered_by)
      where case when edition = present.number then said.keys_sum = parts.keys_sum else said.sorted_sum = parts.sorted_sum end
        and (parts.answered_by is null or said.answered_by = parts.answered_by)
        and (said.id <= last_event or (said.keys_sum, said.answered_by) is distinct from (before_sum, before_user))
      order by said.id > last_event desc, case when said.id > last_event then said.id else -said.id end
      limit 1;
    before_sum := event.keys_sum;
    before_user := event.answered_by;
    last_event := greatest(last_event, event.id);
    if edition = present.number then
      update public.text_editions e set next_part = null, words_in = case when event.id is null then 'here' else 'event' end, words_event = event.id,
        part_words = case when event.id is null then parts.texts end, answered_by = case when event.id is null then parts.answered_by end
      where e.ask_id = of_ask and e.words_in = 'item';
      continue;
    end if;
    select said.keys into event_keys from public.events v cross join lateral public.text_editions_ask_event(v.payload) said where v.id = event.id;
    insert into public.text_editions (ask_id, place, number, at, words_in, words_event, part_words, answered_by,
      part_ids, part_types, part_made, part_changed, text_sha256)
    select of_ask, edition, edition, coalesce(parts.changed_at, case when event.later then event.at end),
      case when event.id is null then 'here' else 'event' end, event.id,
      case when event.id is null then parts.texts end, case when event.id is null then parts.answered_by end,
      coalesce(array_agg(parts.ids[own.step] order by said.step), '{}'), coalesce(array_agg(parts.types[own.step] order by said.step), '{}'),
      coalesce(array_agg(parts.made[own.step] order by said.step), '{}'), coalesce(array_agg(parts.changed[own.step] order by said.step), '{}'),
      public.text_edition_sum(coalesce(string_agg(public.text_edition_sum(case when parts.types[own.step] = 'answer'
        then replace(E'answer\n' || coalesce(parts.answered_by, event.answered_by, '') || E'\n' || parts.texts[own.step], E'\r\n', E'\n')
        else own.key end), E'\n' order by said.step), ''))
    from (select key, step, row_number() over (partition by key order by step) as nth
      from unnest(parts.keys) with ordinality as part (key, step)) own
    join (select key, step, row_number() over (partition by key order by step) as nth
      from unnest(coalesce(event_keys, parts.keys)) with ordinality as part (key, step)) said using (key, nth);
  end loop;

  parts := public.text_editions_ask_parts(of_ask, state.revision,
    array(select b.block_id from public.ask_blocks b where b.ask_id = of_ask and b.position is not null order by b.position));
  insert into public.text_editions (ask_id, place, number, at, text_sha256, next_part, words_in, part_ids, part_types, part_made, part_changed)
  values (of_ask, state.revision, state.revision, coalesce(parts.changed_at, item.edited_at, item.created_at), state.body_sha256, state.next_block, 'item',
    parts.ids, parts.types, parts.made, parts.changed);
  return 'right';
end;
$$;

create function public.text_editions_mark(of_kind text, of_id uuid, reason text, more text) returns void
language sql set search_path = pg_catalog, public, pg_temp
as $$
  insert into public.table_copy_open as held (copy, kind, id, why, detail)
  values ('text_editions', of_kind, of_id::text, reason, more)
  on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail, at = excluded.at
    where held.why <> 'differs';
$$;

create function public.text_editions_follow(of_kind text, of_id uuid, whole boolean default false) returns text
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set enable_seqscan = off
as $$
declare
  outcome text;
  reason text := 'to_build';
  refused_column text;
  refused_constraint text;
begin
  begin
    outcome := case of_kind when 'comment' then public.text_editions_follow_comment(of_id) when 'ask' then public.text_editions_follow_ask(of_id, whole) end;
  exception when others then
    if left(sqlstate, 2) in ('40', '53', '55', '57', '58', 'XX') then
      raise;
    end if;
    get stacked diagnostics refused_column = column_name, refused_constraint = constraint_name;
    reason := 'failed';
    outcome := concat_ws(' ', sqlstate, nullif(refused_column, ''), nullif(refused_constraint, ''));
  end;
  if outcome = 'behind' then
    return outcome;
  end if;
  if outcome = 'right' then
    delete from public.table_copy_open o
    where o.copy = 'text_editions' and o.kind = of_kind and o.id = of_id::text and o.why <> 'differs';
    return outcome;
  end if;
  perform public.text_editions_mark(of_kind, of_id, reason, outcome);
  return reason;
end;
$$;

create function public.text_editions_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform pg_catalog.set_config('dispatch.text_editions_followed', '', true);
  return null;
end;
$$;

create function public.text_editions_follow_once(of_kind text, of_id uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  followed text := coalesce(current_setting('dispatch.text_editions_followed', true), '');
  of_text text := of_kind || ' ' || of_id || ',';
  spent numeric := coalesce(nullif(current_setting('dispatch.table_copies_spent', true), ''), '0')::numeric;
  began timestamptz := clock_timestamp();
begin
  if position(of_text in followed) = 0 then
    if spent > 500 then
      perform public.text_editions_mark(of_kind, of_id, 'to_build', 'commit');
    else
      perform public.text_editions_follow(of_kind, of_id);
      perform set_config('dispatch.table_copies_spent', (spent + 1000 * extract(epoch from clock_timestamp() - began))::text, true);
    end if;
    perform set_config('dispatch.text_editions_followed', case when length(followed) > 3600 then '' else followed end || of_text, true);
  end if;
end;
$$;

create function public.text_editions_follow_comment_row() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.text_editions_follow_once('comment', case when tg_op = 'DELETE' then old.comment_id else new.comment_id end);
  return null;
end;
$$;

create function public.text_editions_follow_ask_row() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.text_editions_follow_once('ask', case when tg_op = 'DELETE' then old.ask_id else new.ask_id end);
  return null;
end;
$$;

revoke execute on function public.text_edition_sum(text),
  public.text_editions_comment_parts(uuid, text, integer, public.text_editions), public.text_editions_follow_comment(uuid),
  public.text_editions_ask_event(jsonb), public.text_editions_ask_parts(uuid, integer, text[]), public.text_editions_follow_ask(uuid, boolean),
  public.text_editions_mark(text, uuid, text, text), public.text_editions_follow(text, uuid, boolean), public.text_editions_changed(), public.text_editions_follow_once(text, uuid),
  public.text_editions_follow_comment_row(), public.text_editions_follow_ask_row() from public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (comment_id, ask_id, place, number, at, text_sha256, next_part, words_in, words, part_words, words_event, answered_by,
        correction_id, replaced_by, replaced_at, part_ids, part_types, part_made, part_changed, part_from, part_to)
      on public.text_editions to dispatch_reader;
  end if;
end
$$;
