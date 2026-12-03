-- 20261203001003_messages_refs_one_source_trigger.up.sql
-- An issue message any build writes is owed an index with the one-source rule 20261203001000 adds
-- (refs_one_source_owed), on 20261117025903's predicate, which is 20261103205040's: every insert
-- and every write of the body of a message with an issue. A build that predates this rule writes
-- back the edge of a key the body writes in code. A direct message is indexed by nothing, so it
-- owes nothing.
-- Its own migration, so the transaction holds messages' lock alone (20261117025903's precedent).
create trigger messages_refs_one_source_owed after insert or update of body on messages
  for each row when (new.issue_key is not null) execute function refs_one_source_owe('message');
