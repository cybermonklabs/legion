-- 0059_comments_search_trigger.up.sql
-- replaces: 0059_comments_search_trigger.up.sql sha256:2c7b39e5f44400c960e82a48b2ab1b28e52dba8659638a82ea89a35af4ef21b9
-- LEGION-465 part 4 of 7: comments.search is filled by a trigger, not generated.
--
-- The generated column cannot take the new expression in place on Postgres 16 (SET EXPRESSION is
-- Postgres 17), and dropping and re-adding one rewrites the table under ACCESS EXCLUSIVE for as
-- long as every row's vector takes (29 s per 100 MB of text). DROP EXPRESSION is a catalog change
-- that keeps every value, so the column becomes a plain one that this BEFORE trigger fills on every
-- insert and on every update of the body, exactly as the generated expression did
-- (to_tsvector('english', body)) with search_text applied. No application code writes search. Its
-- own migration, so the transaction holds this table's ACCESS EXCLUSIVE lock alone, for
-- milliseconds, and never while waiting for another table's; 0062 re-indexes the rows the new
-- expression changes.
--
-- Migrations `0056`–`0062` make search indexing linear, with a separate trigger migration for each
-- table. `0062` re-indexes only rows with runs of sixteen or more underscore-joined segments, under
-- `ROW EXCLUSIVE`.
--
-- The censuses for `0056`–`0061` answer `0`: neither the function nor the trigger migrations refuse
-- or rewrite a row. The census for `0062` counts only the candidate rows whose stored vector the
-- new expression changes.
alter table comments alter column search drop expression;
create function comments_search() returns trigger language plpgsql as $$
begin
  new.search := to_tsvector('english', search_text(new.body));
  return new;
end $$;
create trigger comments_search before insert or update of body on comments
  for each row execute function comments_search();
