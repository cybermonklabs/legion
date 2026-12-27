-- Scratch proof for the migration lock job: a nullable column on an existing table outside the every-page list, under a 500 ms lock bound.
set local lock_timeout = '500ms';
set local statement_timeout = '1s';
alter table check_results add column scratch_note text;
