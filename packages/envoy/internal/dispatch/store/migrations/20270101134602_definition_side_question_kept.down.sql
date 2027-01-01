-- Rollback of 20270101134602_definition_side_question_kept: it drops side_question_kept_at from definitions, so the
-- table stands as it did before. The record of which carried side questions an earlier release's listener kept is
-- lost, and envoy-dispatch carry-side-questions of the release before this one reads a repeat of a kept copy as a
-- delivery. The drop takes ACCESS EXCLUSIVE on definitions until the transaction ends, and rewrites no row.
set local lock_timeout = '500ms';
alter table definitions
  drop column side_question_kept_at;
