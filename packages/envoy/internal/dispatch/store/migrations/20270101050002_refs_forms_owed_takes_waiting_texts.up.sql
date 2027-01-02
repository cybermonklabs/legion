-- 20270101050002_refs_forms_owed_takes_waiting_texts.up.sql — each text that waits in a queue this build
-- does not drain waits in refs_forms_owed too.
--
-- The rows stay where they are: the release before this one still drains its own queues while it serves.
-- A message's row also owes the comment with its id where that comment stands, because this build reads the
-- message as that comment and passes over the message's row.
--
-- The lock waits for each write that ran the trigger functions as they were before 20270101050001, which
-- owed a scope in refs_grammar_owed alone: this copy then reads its row. It waits less than
-- deadlock_timeout, 1 s by default, because a write can hold a row of refs_forms_owed that the copy also
-- inserts while it waits for refs_grammar_owed: this file gives way, and the runner tries it again.
set local lock_timeout = '250ms';
lock table refs_grammar_owed in share mode;

do $$
declare
  v_unfinished text[] := array(select kind from refs_one_source_seed_cursor where done_at is null);
  v_waiting bigint;
  v_copied bigint;
  v_unseeded bigint;
begin
  with waiting as (
    select kind, id from refs_grammar_owed
    union
    select kind, id from block_grammar_owed
    union
    select kind, id from refs_decisions_forms_owed
    union
    select kind, id from refs_decisions_forms_seed_owed
    union
    select kind, id from refs_store_forms_owed
    union
    select kind, id from refs_result_forms_owed
    union
    select kind, id from refs_one_source_owed
    union
    select kind, id from refs_one_source_seed_owed
  ), owed as (
    select kind, id from waiting
    union
    select 'comment', c.id from waiting w join comments c on c.id = w.id where w.kind = 'message'
  ), copied as (
    insert into refs_forms_owed (kind, id) select kind, id from owed
    on conflict do nothing
    returning id
  )
  select (select count(*) from owed), (select count(*) from copied) into v_waiting, v_copied;

  -- A server that stopped before its seed of refs_one_source_seed_owed ended can hold texts that no queue
  -- names. Nothing seeds that queue from now on, so each text of a kind the seed did not finish is owed. A
  -- message is read as the comment with its id: the comments that stand are owed here, and a message whose
  -- comment the copy of the posts has not made yet hands its own row over when it is made.
  --
  -- v_unfinished is read before the copy above. The last batch of a kind adds its rows and ends the kind in one
  -- transaction: where it commits before the copy, the copy takes its rows, and where it commits later, the kind
  -- is in v_unfinished.
  insert into refs_forms_owed (kind, id)
  select text.kind, text.id from (
    select 'ask' as seeded, 'ask' as kind, id from asks
    union all
    select 'comment', 'comment', id from comments
    union all
    select 'message', 'message', id from messages where issue_key is not null
    union all
    select 'message', 'comment', id from comments where moved
    union all
    select 'artifact', 'artifact', a.id from artifacts a
    where exists (select from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
  ) text
  where text.seeded = any (v_unfinished)
  on conflict do nothing;
  get diagnostics v_unseeded = row_count;

  if v_waiting + v_unseeded > 0 then
    raise warning '% texts waited in the queues that no build drains from now on: refs_forms_owed held % of them and took %, and it took % that the seed had not reached',
      v_waiting, v_waiting - v_copied, v_copied, v_unseeded;
  end if;
end
$$;
