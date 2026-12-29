-- replaces: 20261203165019_question_revisions_artifact_versions_triggers.up.sql sha256:a0e265d71af52cce8e2b9fda42e9a28c5ef812d638cfbedd90e803f88d81354f
-- replaces: 20261203165019_question_revisions_artifact_versions_triggers.up.sql sha256:04b7f6c40f1c46b276793add21daf04da2954dcc77f0437074f4fff0379a99bd
-- replaces: 20261203165019_question_revisions_artifact_versions_triggers.up.sql sha256:7d6c1a61d5a54fb4c21b726189d0c93d1fe6d5e843da3ce8f53952f2603ece21
set local lock_timeout = '500ms';

create or replace trigger artifact_versions_question_revisions_written after insert or delete on artifact_versions
  for each row execute function artifact_versions_question_revisions();
create or replace trigger artifact_versions_question_revisions_changed after update of artifact_id, number, markdown on artifact_versions
  for each row when (old.artifact_id is distinct from new.artifact_id or old.number is distinct from new.number or old.markdown is distinct from new.markdown)
  execute function artifact_versions_question_revisions();
