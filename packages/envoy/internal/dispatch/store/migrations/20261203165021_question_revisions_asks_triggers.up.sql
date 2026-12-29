-- replaces: 20261203165021_question_revisions_asks_triggers.up.sql sha256:b982aadc2ea65b85782680e956daadca662af9dd5cd839ba869e64a7dc6c0c98
-- replaces: 20261203165021_question_revisions_asks_triggers.up.sql sha256:7e0fedeee733664bbe9c912e0b7fedca1307a5da4b3632dda5368465348d96df
-- replaces: 20261203165021_question_revisions_asks_triggers.up.sql sha256:4aedf279d915aab5f839f8c4a91fd821a613fa58d8d8871a3c1b6386052e66d9
set local lock_timeout = '500ms';

create or replace trigger asks_question_revisions_written after insert or delete on asks
  for each row execute function asks_question_revisions();
create or replace trigger asks_question_revisions_changed after update of block_artifact_id, block_id, issue_key, artifact_id, anchor, state, question on asks
  for each row when (old.block_artifact_id is distinct from new.block_artifact_id or old.block_id is distinct from new.block_id
    or old.issue_key is distinct from new.issue_key or old.artifact_id is distinct from new.artifact_id
    or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
    or old.state is distinct from new.state or old.question is distinct from new.question)
  execute function asks_question_revisions();
