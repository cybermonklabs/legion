-- 0057_issues_search_trigger.up.sql
-- replaces: 0057_issues_search_trigger.up.sql sha256:e17c8f5080413992c47e9edc1651fcbe0b01daf0239e08c6b5f17b111f70b1c6
-- LEGION-465 part 2 of 7: issues.search is filled by a trigger, not generated.
--
-- The generated column cannot take the new expression in place on Postgres 16 (SET EXPRESSION is
-- Postgres 17), and dropping and re-adding one rewrites the table under ACCESS EXCLUSIVE for as
-- long as every row's vector takes (29 s per 100 MB of text). DROP EXPRESSION is a catalog change
-- that keeps every value, so the column becomes a plain one that this BEFORE trigger fills on every
-- insert and on every update of the text it reads, exactly as the generated expression did
-- (setweight(to_tsvector('english', key), 'A') || setweight(to_tsvector('english', title), 'A'))
-- with search_text applied. No application code writes search. Its own migration, so the
-- transaction holds this table's ACCESS EXCLUSIVE lock alone, for milliseconds, and never while
-- waiting for another table's; 0062 re-indexes the rows the new expression changes.
--
-- Migrations `0056`–`0062` make search indexing linear, with a separate trigger migration for each
-- table. `0062` re-indexes only rows with runs of sixteen or more underscore-joined segments, under
-- `ROW EXCLUSIVE`.
--
-- The censuses for `0056`–`0061` answer `0`: neither the function nor the trigger migrations refuse
-- or rewrite a row. The census for `0062` counts only the candidate rows whose stored vector the
-- new expression changes.
alter table issues alter column search drop expression;
create function issues_search() returns trigger language plpgsql as $$
begin
  new.search := setweight(to_tsvector('english', search_text(new.key)), 'A')
             || setweight(to_tsvector('english', search_text(new.title)), 'A');
  return new;
end $$;
create trigger issues_search before insert or update of key, title on issues
  for each row execute function issues_search();
