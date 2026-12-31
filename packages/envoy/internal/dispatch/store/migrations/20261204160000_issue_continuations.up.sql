-- 20261204160000_issue_continuations.up.sql
--
-- The kept lists of the continued /api/v2 issue lists.
-- A first page of GET /api/v2/issues or GET /api/v2/projects/{key}/issues sent with
-- continuation=true, with rows after the page, keeps the keys of its whole filtered list here, in
-- the order it read them, in the transaction that reads the page. Each later page reads its own
-- part of that list by the page_token of the rel="next" link the page before it answered, and
-- reads those issues as they stand then (internal/dispatch/api/continuation).
--
-- issue_continuations holds one row for each continuation: id, the random 128-bit id its token
-- names; owner, the key owner of the caller that read the first page (requestKeyLogin); route, the
-- list's route; path, the project key of GET /api/v2/projects/{key}/issues and an empty text for
-- GET /api/v2/issues; filters, the lower-case hex SHA-256 of the list's filters
-- (continuation.FilterDigest); projects, each project the first page's reader saw, which a later
-- page checks its caller sees too before it judges anything of the list: the reader's filter, or a
-- chain it climbed, can rest on an issue of a project that holds none of the kept keys; total, the
-- count of kept keys; created_at, the first page's transaction time; and expires_at, that time plus
-- 15 minutes on the database's clock (continuation.Life), which the token carries too, so a token
-- whose row is gone still reads as expired.
--
-- issue_continuation_keys holds the kept keys in rows of at most 250 (continuation.ChunkSize,
-- contracts.MaxIssuePageLimit): chunk n holds the keys at the places from 250n to 250n + 249, so a
-- page of at most 250 reads at most two rows by its primary key, whatever its place
-- (continuation.KeyRowsStatement). One row for each key would write up to 178,000 rows and index
-- entries at the first page of the largest list at ten times today's data, and one array for each
-- continuation would make each later page detoast the whole list. A continuation's key rows go
-- with its row (on delete cascade). The keys are compressed by lz4 where the server offers it: the
-- largest list's first page at ten times writes its 714 rows in about 29 ms, where the default pglz
-- took 62 ms, for about 45% more WAL, and rows of 1,000 or 2,500 keys took longer than either. A
-- server built without lz4 refuses the setting, so there the column keeps the server's default.
--
-- No foreign key to issues: a kept key takes no lock on an issue row, so no write of an issue
-- waits on a continuation, and production deletes no issue. A later page reads its keys' issues
-- under the caller's read rule of that moment, and answers 410 PAGE_TOKEN_EXPIRED where one of
-- them is no longer readable.
--
-- The checks keep out the rows no first page writes: a route other than the two lists, a path
-- beside GET /api/v2/issues or none beside the project route, a digest that is not 64 lower-case
-- hex digits, a continuation of no key or of no project, one that expires before it was made, a
-- negative chunk, and a key row of no key or of more than 250.
--
-- issue_continuations_expires_at is the sweep's index: the maintenance pass deletes the
-- continuations whose expires_at is at or before now(), oldest expires_at first and at most 1,000
-- in a pass, and the cascade deletes their key rows. A later page judges the expiry itself, so no
-- read waits for the delete, and the tables hold the continuations of the last 15 minutes rather
-- than every one ever made.
--
-- Two new tables and their indexes: the migration locks only the relations it creates, the
-- foreign key's SHARE ROW EXCLUSIVE included, which falls on issue_continuations, and it reads,
-- locks and rewrites no existing table or row. The release before this one neither reads nor
-- writes these tables, so it serves beside this one on the migrated database, as a rolling update
-- requires of a migration (docs/site, dispatch/server/processes.md, "Two builds at once").
create table issue_continuations (
  id uuid primary key,
  owner text not null,
  route text not null check (route in ('GET /api/v2/issues', 'GET /api/v2/projects/{key}/issues')),
  path text not null,
  filters text not null check (filters ~ '^[0-9a-f]{64}$'),
  projects text[] not null check (cardinality(projects) > 0),
  -- total stays integer: it counts one list's issues, and it bounds a token's place, which the
  -- token holds in 4 bytes.
  -- squawk-ignore prefer-bigint-over-int
  total integer not null check (total > 0),
  created_at timestamptz not null,
  expires_at timestamptz not null,
  check ((route = 'GET /api/v2/issues') = (path = '')),
  check (expires_at > created_at)
);

create index issue_continuations_expires_at on issue_continuations (expires_at);

create table issue_continuation_keys (
  continuation_id uuid not null references issue_continuations (id) on delete cascade,
  -- chunk stays integer: it is a place in the list divided by 250, below total.
  -- squawk-ignore prefer-bigint-over-int
  chunk integer not null check (chunk >= 0),
  keys text[] not null check (cardinality(keys) between 1 and 250),
  primary key (continuation_id, chunk)
);

do $$
begin
  if exists (select from pg_settings where name = 'default_toast_compression' and 'lz4' = any (enumvals)) then
    alter table issue_continuation_keys alter column keys set compression lz4;
  end if;
end;
$$;
