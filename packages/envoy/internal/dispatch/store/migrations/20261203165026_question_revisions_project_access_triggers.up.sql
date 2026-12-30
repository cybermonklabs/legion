-- replaces: 20261203165026_question_revisions_project_access_triggers.up.sql sha256:219bcefcd3b85431e632c4431e51953615caf7aaeee62a3e002b2d71fc9ee73b
-- replaces: 20261203165026_question_revisions_project_access_triggers.up.sql sha256:8685ec0551f1ced6b70d19c156ef3d059bed53d40f7b865368fe7afd76aa76fe
-- replaces: 20261203165026_question_revisions_project_access_triggers.up.sql sha256:1ce61fb23293794c96cb1f14416e35b134809fe9fa3cfb6d76cf0d37345c1b45
set local lock_timeout = '500ms';

create or replace trigger project_access_question_revisions_written after insert or delete on project_access
  for each row execute function project_access_question_revisions();
create or replace trigger project_access_question_revisions_changed after update on project_access
  for each row when (old.project_key is distinct from new.project_key or old.principal_kind is distinct from new.principal_kind
    or old.principal is distinct from new.principal)
  execute function project_access_question_revisions();
