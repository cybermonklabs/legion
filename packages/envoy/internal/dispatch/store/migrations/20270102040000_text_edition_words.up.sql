-- 20270102040000_text_edition_words.up.sql — the words of an edition and of its parts.
--
-- text_edition_words gives the words of a comment that an edition had, and text_edition_part_words those of
-- one part of a comment or a question, by its place in part_ids. Both give null where nobody knows the words,
-- and where the comment or the question has changed since its present edition was made: the places of the
-- parts would then cut other words. text_edition_answered_by gives the person whose answer an edition of a
-- question has. text_edition_ask_words gives the words of all parts of a question, in the order of part_ids,
-- from its row in asks or from the payload of its event, and text_edition_ask_sums the sums that their
-- text_sha256 is made of.
--
-- text_edition_part_words reads and sums the whole text for each part. A reader of many parts of one text
-- reads the text once and cuts it itself.
--
-- They run with the rights of their caller, so each policy of the tables that they read holds.
--
-- The release before calls none of them, so a rollback is an image rollback.
create function public.text_edition_ask_words(question text, options jsonb, answer jsonb) returns text[]
language sql immutable parallel safe
return array[coalesce(question, '')]
  || array(select coalesce(option.said ->> 'label', '') || coalesce(' — ' || nullif(option.said ->> 'description', ''), '')
    from jsonb_array_elements(case when jsonb_typeof(options) = 'array' then options else '[]' end) with ordinality as option (said, step)
    order by option.step)
  || case when jsonb_typeof(answer) = 'object' then array[concat_ws(' - ',
    (select nullif(string_agg(label.said, ', ' order by label.step), '')
      from jsonb_array_elements_text(case when jsonb_typeof(answer -> 'selected') = 'array' then answer -> 'selected' else '[]' end)
        with ordinality as label (said, step)),
    nullif(answer ->> 'text', ''))] end;

create function public.text_edition_ask_sums(words text[], types text[], answered_by text) returns text[]
language sql immutable parallel safe
return array(select public.text_edition_sum(replace(part.type || E'\n' || case when part.type = 'answer' then coalesce(answered_by, '') || E'\n' else '' end || part.words, E'\r\n', E'\n'))
  from unnest(words, types) with ordinality as part (words, type, step) order by part.step);

create function public.text_edition_words(edition public.text_editions) returns text
language sql stable parallel safe
return case edition.words_in
  when 'here' then edition.words
  when 'event' then (select v.payload ->> 'body' from public.events v where v.id = edition.words_event)
  when 'item' then (select c.body from public.comments c where c.id = edition.comment_id and public.text_edition_sum(c.body) = edition.text_sha256)
  when 'next' then (select coalesce(later.words, (select c.body from public.comments c where c.id = edition.comment_id and public.text_edition_sum(c.body) = edition.text_sha256))
    from public.text_editions later
    where later.comment_id = edition.comment_id and later.place > edition.place and later.words_in <> 'next'
    order by later.place limit 1)
  end;

create function public.text_edition_answered_by(edition public.text_editions) returns text
language sql stable parallel safe
return case when 'answer' = any (edition.part_types) then case edition.words_in
  when 'here' then edition.answered_by
  when 'event' then (select v.payload -> 'answer' ->> 'user' from public.events v where v.id = edition.words_event)
  when 'item' then (select a.answer ->> 'user' from public.asks a where a.id = edition.ask_id)
  end end;

create function public.text_edition_part_words(edition public.text_editions, part integer) returns text
language sql stable parallel safe
return case
  when edition.comment_id is not null then substr(public.text_edition_words(edition), edition.part_from[part] + 1, edition.part_to[part] - edition.part_from[part])
  when edition.part_words is not null then edition.part_words[part]
  when edition.words_in = 'event' then (select (public.text_edition_ask_words(v.payload ->> 'question', v.payload -> 'options', v.payload -> 'answer'))[part]
    from public.events v where v.id = edition.words_event)
  when edition.words_in = 'item' then (select said.words[part]
    from public.asks a
    cross join lateral (select public.text_edition_ask_words(a.question, a.options, a.answer) as words) said
    where a.id = edition.ask_id and edition.text_sha256 = public.text_edition_sum(
      array_to_string(public.text_edition_ask_sums(said.words, edition.part_types, a.answer ->> 'user'), E'\n')))
  end;

revoke execute on function public.text_edition_ask_words(text, jsonb, jsonb), public.text_edition_ask_sums(text[], text[], text),
  public.text_edition_words(public.text_editions), public.text_edition_answered_by(public.text_editions),
  public.text_edition_part_words(public.text_editions, integer) from public;
grant execute on function public.text_edition_sum(text), public.text_edition_ask_words(text, jsonb, jsonb), public.text_edition_ask_sums(text[], text[], text),
  public.text_edition_words(public.text_editions), public.text_edition_answered_by(public.text_editions),
  public.text_edition_part_words(public.text_editions, integer) to dispatch_app;
