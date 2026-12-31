-- replaces: 20261203165022_question_revisions_comments_triggers.up.sql sha256:32351e3e979f8568903558b2d88aee067794826dd5e75fb5dc346d09364953f1
-- replaces: 20261203165022_question_revisions_comments_triggers.up.sql sha256:83049c5ba60af82e1006029f35a90d98873af297f52fda5cc0220c96051edfe0
-- replaces: 20261203165022_question_revisions_comments_triggers.up.sql sha256:fc50f82a6b468635b4cd048839cc59824f64e537206d891e9cfda05bcd673360
set local lock_timeout = '500ms';

create or replace trigger comments_question_revisions_changed after update on comments
  for each row when (old.reply_to is distinct from new.reply_to or old.ask_id is distinct from new.ask_id
    or old.artifact_id is distinct from new.artifact_id or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
    or old.issue_key is distinct from new.issue_key)
  execute function comments_question_revisions();
create or replace trigger comments_question_revisions_deleted after delete on comments
  for each row execute function comments_question_revisions();
