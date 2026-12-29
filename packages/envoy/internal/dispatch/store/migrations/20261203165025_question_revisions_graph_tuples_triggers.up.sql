-- replaces: 20261203165025_question_revisions_graph_tuples_triggers.up.sql sha256:734e2c7609cd2c101eb8bacc3a2990ff00216bfeabf445d93c11c4110844d040
-- replaces: 20261203165025_question_revisions_graph_tuples_triggers.up.sql sha256:c99427ad07f412886c6aed38a11c6f594f5f897963c9b74a85145f5716dee4d4
-- replaces: 20261203165025_question_revisions_graph_tuples_triggers.up.sql sha256:a8d5f9ed910e56856bf53cc05012f35715b2e5bb08f89b3e7df1c76d7dbb4dbd
set local lock_timeout = '500ms';

create or replace trigger graph_tuples_question_revisions_inserted after insert on graph_tuples
  for each row when (new.kind = 'copied_from' and new.to_kind = 'ask')
  execute function graph_tuples_question_revisions();
create or replace trigger graph_tuples_question_revisions_changed after update on graph_tuples
  for each row when ((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask'))
  execute function graph_tuples_question_revisions();
create or replace trigger graph_tuples_question_revisions_deleted after delete on graph_tuples
  for each row when (old.kind = 'copied_from' and old.to_kind = 'ask')
  execute function graph_tuples_question_revisions();
