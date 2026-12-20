-- 20261220063613_vector_0_8_7.up.sql
--
-- Moves the extension vector (pgvector) to 0.8.7 in a database that holds an older version, so a
-- database created before a server offered 0.8.7 ends at the version a database created now gets.
-- 0072_embeddings_core.up.sql creates vector with `create extension if not exists vector`, which
-- installs the server's default version and never moves it afterwards. pgvector 0.8.7 ships one
-- full install script, vector--0.8.7.sql, so a new install gets 0.8.7, and a database created
-- earlier keeps the version it was created at, 0.8.5 say. Between those two versions the update
-- scripts change no object a query uses: vector--0.8.5--0.8.6.sql holds no statement, and
-- vector--0.8.6--0.8.7.sql adds a comment to each function, type, aggregate and operator of the
-- extension.
--
-- The block runs `alter extension vector update to '0.8.7'` only where all three of these hold:
--
-- - The database holds vector. Every database that ran 0072 holds it, and 0072 runs before this
--   migration on a new database and ran long before it on a deployed one, so a database without it
--   lost it by hand. Creating vector is 0072's work, not this migration's, so the block leaves it
--   absent.
--
-- - Its version is below 0.8.7, read as three numbers joined by dots, since as text '0.10.0'
--   sorts below '0.8.7' and '0.8.10' does too. A version that is not three such numbers is left
--   as it is.
--
-- - The server has an update path from that version to 0.8.7: pg_extension_update_paths, which
--   reads the server's own update scripts, names one. A server whose pgvector is older, such as a
--   development server built before 0.8.7, has none, nor has a server whose scripts do not start at
--   the installed version. There the statement would fail every boot, for a version that changes
--   no query, so the block does nothing instead, and the database keeps the version it holds.
--   pg_extension_update_paths refuses an extension the server has no control file of, so the
--   block first returns where pg_available_extensions has no vector.
--
-- Where any of the three fails, the block does nothing. So where vector is already 0.8.7 the block
-- runs no alter: only the extension's owner or a superuser may run one (SQLSTATE 42501, "must be
-- owner of extension vector"), and in a database whose extensions another role created before
-- Dispatch's login migrated it, that login is not the owner. Where the alter does run, the login
-- must own vector. On Cloud SQL the login dispatch created vector in 0072 and owns it, and Cloud
-- SQL lets an extension's owner run `alter extension ... update`
-- (https://cloud.google.com/sql/docs/postgres/extensions). On plain Postgres vector is not a
-- trusted extension, so only a superuser may update it.
--
-- The statement runs in the runner's transaction, as 0072 creates vector, and takes no lock on a
-- table: the update writes the extension's catalog rows and the comments on its objects.
do $$
declare
  installed text;
  parts int[];
begin
  select extversion into installed from pg_extension where extname = 'vector';
  if installed is null then
    return;
  end if;
  parts := (regexp_match(installed, '^([0-9]+)\.([0-9]+)\.([0-9]+)$'))::int[];
  if parts is null or parts >= array[0, 8, 7] then
    return;
  end if;
  if not exists (select from pg_available_extensions where name = 'vector') then
    return;
  end if;
  if not exists (
    select from pg_extension_update_paths('vector')
     where source = installed and target = '0.8.7' and path is not null
  ) then
    return;
  end if;
  alter extension vector update to '0.8.7';
end
$$;
