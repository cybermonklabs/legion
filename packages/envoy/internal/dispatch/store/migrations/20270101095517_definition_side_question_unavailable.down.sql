-- Rollback of 20270101095517_definition_side_question_unavailable: it drops the four side question columns from
-- definitions, so the table stands as it did before. A side question that is owed past its 60 s wait stays owed
-- until the sweep of the release that serves then settles it, and the writer and question that only these
-- columns still held are lost. Run it only with no process of that migration's release serving, since that
-- release's reads and writes of side questions name the columns. The drop takes ACCESS EXCLUSIVE on definitions
-- until the transaction ends, and rewrites no row.
alter table definitions
  drop column side_question_unavailable_at,
  drop column side_question_sent_at,
  drop column side_question_writer,
  drop column side_question_text;
