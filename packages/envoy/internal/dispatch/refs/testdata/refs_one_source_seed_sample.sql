-- refs_one_source_seed_sample.sql: a sampled count of the stored texts the one source seed parses
-- (refs.SeedOneSourceBatch, INFRA-7366 R2, cybermonklabs/legion#10408), the most it can owe an
-- index, for an operator to run on production's database before the release that carries the
-- seed, so the seed's work and an upper bound of the forms duty's drain time are known from
-- production's own texts.
--
-- Read only: it runs in a read-only transaction, which PostgreSQL refuses any write in, under a
-- statement timeout of one minute, and rolls back; it touches no table but by SELECT. It reads
-- about one block in a hundred of each table (`tablesample system (1)`), and for a sampled
-- artifact its latest markdown version alone, by artifact_versions' primary key.
--
-- Run: psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f refs_one_source_seed_sample.sql
--
-- Each row is a kind, the sampled rows that the seed's pre-filter holds for (parsed) and the rows
-- sampled (sampled); the message row reads the comments that were messages, and also counts those
-- that have an issue, which alone the seed reads. A kind's parsed size is parsed / sampled times the kind's whole count. The
-- predicates are the seed's own words (refs.OneSourceCodeOwed, refs.OneSourceAskOwed and
-- refs.OneSourceAskOpener): a text the pre-filter holds for holds a code marker (a backtick, or a
-- tilde fence or four columns of indentation at a line's start past its containers' markers) and
-- a bare key or `#id`, or is an ask a document block holds, or a document that can hold an old ask
-- opener's answer. The seed owes the last two whole, and of the rest the texts whose code holds a
-- bare key or `#id` (refs.OneSourceCodeRuleMoves), which only a parse can count.
-- TestTheSampledCountReadsTheSeedsOwnPredicates holds this file to those words.
begin transaction read only;
set local statement_timeout = '60s';
-- sample:begin
select 'comment' as kind,
       count(*) filter (where (body ~ '`|(^|\n)\ufeff?([ \t>*+.)0-9-]|\[\^([^]\\\n]|\\[^\n])*\]:)*( {4}|\t|~~~)' and body ~ '(^|[^A-Za-z0-9])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*|#[A-Za-z0-9_-])')) as parsed,
       count(*) as sampled,
       null::bigint as with_issue
  from comments tablesample system (1)
union all
select 'message',
       count(*) filter (where issue_key is not null and (body ~ '`|(^|\n)\ufeff?([ \t>*+.)0-9-]|\[\^([^]\\\n]|\\[^\n])*\]:)*( {4}|\t|~~~)' and body ~ '(^|[^A-Za-z0-9])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*|#[A-Za-z0-9_-])')),
       count(*),
       count(*) filter (where issue_key is not null)
  from comments tablesample system (1)
 where moved
union all
select 'ask',
       count(*) filter (where block_id is not null or ((question ~ '`|(^|\n)\ufeff?([ \t>*+.)0-9-]|\[\^([^]\\\n]|\\[^\n])*\]:)*( {4}|\t|~~~)' or (coalesce(options::text, '') || coalesce(answer::text, '')) ~ '`|("|\\n)\ufeff?([ >*+.)0-9-]|\\t|\[\^([^]"\\]|\\.|\\\\\])*\]:)*( {4}|\\t|~~~)') and (question || (coalesce(options::text, '') || coalesce(answer::text, ''))) ~ '[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*|#[A-Za-z0-9_-]')),
       count(*),
       null
  from (
    select block_id, question, options,
           (select held.answer from ask_answers held where held.ask_id = sampled.id) as answer
      from asks sampled tablesample system (1)
  ) asks
union all
select 'artifact',
       count(*) filter (where (markdown ~ '`|(^|\n)\ufeff?([ \t>*+.)0-9-]|\[\^([^]\\\n]|\\[^\n])*\]:)*( {4}|\t|~~~)' and markdown ~ '(^|[^A-Za-z0-9])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*|#[A-Za-z0-9_-])') or (strpos(markdown, ':::') > 0 and (strpos(markdown, 'selected=') > 0 or strpos(markdown, 'answer=') > 0))),
       count(*),
       null
  from (select id from artifacts tablesample system (1)) a
  left join lateral (
    select case when markdown is not null then markdown else artifact_version_text(artifact_id, number) end as markdown
      from artifact_versions stored
     where stored.artifact_id = a.id
       and (stored.markdown is not null or exists (
           select from public.artifact_version_forms version_form
            where version_form.version_id = stored.id and version_form.text_form is not null
       ))
     order by stored.number desc limit 1
  ) v on true;
-- sample:end
rollback;
