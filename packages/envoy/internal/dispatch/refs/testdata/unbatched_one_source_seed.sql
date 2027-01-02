-- unbatched_one_source_seed.sql: the one-statement seed of the one source queue as
-- cybermonklabs/legion#10408 carried it at 2323dc19, in migration 20261221081137, before
-- INFRA-4847's ruling moved the seed into the forms duty's batches (refs.SeedOneSourceBatch). The
-- tests hold the batched seed to owe the same rows (TestTheBatchedSeedOwesWhatTheOneStatementSeedOwed);
-- nothing runs it on a database outside a test. Its message arm reads the comments that were messages.
insert into refs_one_source_seed_owed (kind, id)
select 'ask', k.id from (
  select id, block_id, question, options, (select held.answer from ask_answers held where held.ask_id = asks.id) as answer from asks
) k
where k.block_id is not null
   or k.question ~ '[`\t]|~~~| {4}'
   or (coalesce(k.options::text, '') || coalesce(k.answer::text, '')) ~ '[`\t]|~~~| {4}|\\t'
union all
select 'comment', c.id from comments c
where c.body ~ '[`\t]|~~~| {4}'
union all
select 'message', m.id from comments m
where m.moved and m.issue_key is not null and m.body ~ '[`\t]|~~~| {4}'
union all
select 'artifact', v.artifact_id
from (
  select artifact_id, max(number) as number from artifact_versions
  where markdown is not null
  group by artifact_id
) latest
join artifact_versions v on v.artifact_id = latest.artifact_id and v.number = latest.number
where v.markdown ~ '[`\t]|~~~| {4}'
   or (strpos(v.markdown, ':::') > 0 and (strpos(v.markdown, 'selected=') > 0 or strpos(v.markdown, 'answer=') > 0))
on conflict (kind, id) do nothing;
