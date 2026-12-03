-- 20261203001010_refs_one_source_seed.up.sql
-- Owes an index with the one-source rule 20261203001000 adds to every source already stored
-- whose edges that rule can change, by a predicate that can hold more sources than those and
-- never fewer. How many rows it owes is one read a person can take on production before the
-- deploy, with a read-only login and no write:
--
--   select count(*) from (
--     select 'ask' as kind, k.id from asks k
--     where k.block_id is not null
--        or exists (
--          select 1 from (
--            select k.question as part
--            union all
--            select k.answer->>'text'
--            union all
--            select option->>'label' from jsonb_array_elements(k.options) as option
--            union all
--            select option->>'description' from jsonb_array_elements(k.options) as option
--            union all
--            select selected from jsonb_array_elements_text(
--              case when jsonb_typeof(k.answer->'selected') = 'array' then k.answer->'selected' else '[]'::jsonb end
--            ) as selected
--          ) as parts
--          where parts.part ~ '`|\t|~~~| {4}')
--     union all
--     select 'comment', c.id from comments c where c.body ~ '`|\t|~~~| {4}'
--     union all
--     select 'message', m.id from messages m where m.issue_key is not null and m.body ~ '`|\t|~~~| {4}'
--     union all
--     select 'artifact', a.id from artifacts a
--     cross join lateral (
--       select v.markdown from artifact_versions v
--       where v.artifact_id = a.id and v.markdown is not null
--       order by v.number desc limit 1
--     ) as latest
--     where latest.markdown ~ '`|\t|~~~| {4}'
--        or latest.markdown ~ ':::ask\{[^\n]*(answer=|selected=)'
--   ) as owed
--
-- The predicate, arm by arm:
--   - each ask a document block holds (block_id is set): this build leaves that ask's question
--     and options to the block, so the edges an older build wrote from them go;
--   - each document whose latest markdown version holds an ask opener carrying `answer=` or
--     `selected=`: those two values are a copy of the ask's answer, which this build reads as
--     the ask's alone, so the document's edges from their words go;
--   - each comment, ask, issue message and document at its latest markdown version whose text
--     holds a backtick, a run of three tildes, a tab, or four spaces in a row ('`|\t|~~~| {4}',
--     where \t is the regular expression's tab): a reference written in code is held by no index
--     now, and a key in code stands in a code span (a backtick), a fence (backticks or tildes)
--     or an indented block, and an indented line holds a tab or four spaces in a row past its
--     containers' markers, a quote's or a list item's included (`>     CORE-1`), which a rule
--     reading the line's first character would miss.
-- An ask's parts are read as JSON rather than as `options::text`, which spells a tab as the two
-- characters \t, and its selected labels through
-- `case when jsonb_typeof(answer->'selected') = 'array' then answer->'selected' else '[]'::jsonb end`,
-- since an answer stored before answers wrote an empty list holds JSON null there, as
-- 0019_ask_search_options guards the same read.
--
-- The triggers of 20261203001001-20261203001009 are live by now, so a write that lands while
-- this runs is owed by its trigger, and a row a trigger already wrote keeps its enqueued_at.
-- Reads asks, comments, messages, artifacts and artifact_versions (ACCESS SHARE) and writes only
-- refs_one_source_owed (20261117025905's and 20261103205042's precedent). A write of a text
-- already stored still waits until the seed commits: its trigger's insert meets the (kind, id)
-- key this statement has inserted and not yet committed. A writer that touches two stored
-- sources in the reverse of this statement's order (asks, comments, messages, documents) can
-- deadlock with it (40P01), which the migration runner does not retry.
insert into refs_one_source_owed (kind, id)
select 'ask' as kind, k.id from asks k
where k.block_id is not null
   or exists (
     select 1 from (
       select k.question as part
       union all
       select k.answer->>'text'
       union all
       select option->>'label' from jsonb_array_elements(k.options) as option
       union all
       select option->>'description' from jsonb_array_elements(k.options) as option
       union all
       select selected from jsonb_array_elements_text(
         case when jsonb_typeof(k.answer->'selected') = 'array' then k.answer->'selected' else '[]'::jsonb end
       ) as selected
     ) as parts
     where parts.part ~ '`|\t|~~~| {4}')
union all
select 'comment', c.id from comments c where c.body ~ '`|\t|~~~| {4}'
union all
select 'message', m.id from messages m where m.issue_key is not null and m.body ~ '`|\t|~~~| {4}'
union all
select 'artifact', a.id from artifacts a
cross join lateral (
  select v.markdown from artifact_versions v
  where v.artifact_id = a.id and v.markdown is not null
  order by v.number desc limit 1
) as latest
where latest.markdown ~ '`|\t|~~~| {4}'
   or latest.markdown ~ ':::ask\{[^\n]*(answer=|selected=)'
on conflict (kind, id) do nothing;
