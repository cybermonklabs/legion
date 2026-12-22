-- 0058_artifact_versions_search_trigger.up.sql
-- replaces: 0058_artifact_versions_search_trigger.up.sql sha256:03987b77eb7622ed7c0201275578c0d7e6ca8c3bacb2a5c1332e4c7fc79954bc
-- replaces: 0058_artifact_versions_search_trigger.up.sql sha256:0c6b5a27b8dcb864e6aa2bdd71e0af7c326a38b617974204bc192d07fcd755b5
-- LEGION-465 part 3 of 7: artifact_versions.search is filled by a trigger, not generated.
--
-- The generated column cannot take the new expression in place on Postgres 16 (SET EXPRESSION is
-- Postgres 17), and dropping and re-adding one rewrites the table under ACCESS EXCLUSIVE for as
-- long as every row's vector takes (29 s per 100 MB of text). DROP EXPRESSION is a catalog change
-- that keeps every value, so the column becomes a plain one that this BEFORE trigger fills on every
-- insert and on every update of the markdown, exactly as 0019's generated expression did
-- (to_tsvector('english', regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g'))) with
-- search_text applied. No application code writes search. Its own migration, so the transaction
-- holds this table's ACCESS EXCLUSIVE lock alone, for milliseconds, and never while waiting for
-- another table's; 0062 re-indexes every regex-matching candidate, even if its vector stays the same.
--
-- 0010 wrote that expression with coalesce(markdown, '') and 0019 rewrote it without, so today a
-- binary version - whose markdown is NULL - has a NULL vector, every function in the expression
-- being STRICT, and an empty markdown has the empty vector. The search reads documents alone
-- (a.kind = 'doc'), so neither value is ever matched; the trigger keeps 0019's, and
-- TestSearchTextMigrationKeepsEveryRowShapesVector holds every shape to the generated column's output.
--
-- Migrations `0056`–`0062` make search indexing linear, with a separate trigger migration for each
-- table. `0062` re-indexes only rows with runs of sixteen or more underscore-joined segments, under
-- `ROW EXCLUSIVE`.
--
-- Neither the function nor trigger migrations `0056`–`0061` refuse or rewrite a row.
-- `0062` rewrites every regex-matching candidate to recompute its vector, even if the vector stays the same.
alter table artifact_versions alter column search drop expression;
create function artifact_versions_search() returns trigger language plpgsql as $$
begin
  new.search := to_tsvector('english', regexp_replace(search_text(new.markdown), '(?s):::ask\{.*?:::', '', 'g'));
  return new;
end $$;
create trigger artifact_versions_search before insert or update of markdown on artifact_versions
  for each row execute function artifact_versions_search();
