-- replaces: 20261203165020_question_revisions_artifacts_triggers.up.sql sha256:db87c42dabcb10f47df1b65bf6e01b81f6075d8ba3491dc32ca25336bf16dd82
-- replaces: 20261203165020_question_revisions_artifacts_triggers.up.sql sha256:88e4c2141f8f8ce3432f485bc2bb6f4f7197b9e049fe2f5f9040897cee3cf108
-- replaces: 20261203165020_question_revisions_artifacts_triggers.up.sql sha256:30ebd01f5704e6a1666279f039b6b85ebb50dc397925cedcbdb9805b197707c1
set local lock_timeout = '500ms';

create or replace trigger artifacts_question_revisions_inserted after insert on artifacts
  for each row when (new.is_primary)
  execute function artifacts_question_revisions();
create or replace trigger artifacts_question_revisions_changed after update on artifacts
  for each row when (old.project_key is distinct from new.project_key or old.slug is distinct from new.slug or old.ref_key is distinct from new.ref_key
    or old.issue_key is distinct from new.issue_key or old.is_primary is distinct from new.is_primary)
  execute function artifacts_question_revisions();
create or replace trigger artifacts_question_revisions_deleted after delete on artifacts
  for each row execute function artifacts_question_revisions();
