-- 20261218080734_file_text.up.sql
--
-- The file text of the latest version of each uploaded file, so that Dispatch search can read an
-- uploaded text file (a .sql, .txt or .json file, a log) as it reads a Markdown document of the
-- same text (INFRA-9261). A file is text when all of its bytes are valid UTF-8 and none is NUL,
-- whatever type its client declared, and its file text is its first 1 MiB, cut back to the last
-- whole character (filetext.Text). One row for each artifact of kind file that an issue or a project
-- owns and that has a version; a file an agent session owns has none, since search reads the files
-- of issues and projects alone (INFRA-9261's decision d-scope):
--
--   artifact_id  the file's artifacts row, whose delete takes this row with it.
--   number       the version the row is about: the file's latest, as far as the row knows.
--   state        pending while that version's text is owed, text where the version is a text
--                file, and not_text where it is not.
--   text         the file text, in state text alone (file_text_text_in_state_text). It is not
--                put in artifact_versions.markdown, which other readers take as a document's
--                (api's serveArtifactVersion).
--   owed_at      when the row last became owed: the transaction that inserted its version, or
--                20261218080735's for the files stored before it (the column's default).
--   claimed_at   when an extractor last claimed the row to read its version's bytes; null where
--                none has, or where a write since moved the row. After a read that failed, a
--                time ahead of now, so that no batch claims the row again before its backoff
--                ends (store.ExtractFileTexts).
--   failures     how many reads of the version's bytes have failed in a row since the row last
--                became owed: after the nth failed read the extractor waits 2^(n-1) minutes (1, 2,
--                4 and so on), at most a day, before it reads the row again, so a file whose bytes
--                it can never read costs a read a day, not a read a minute.
--
-- Three writers keep it. 20261218080735's trigger owes the row each new version of the file that
-- either build of a roll inserts, and owes the latest version of each file stored before it. An
-- upload of this build writes the text of its version in the version's transaction (api's
-- storeArtifact), since it holds the bytes. The extractor (store.ExtractFileTexts, which every
-- process runs every second) claims the owed rows, reads each version's bytes from its row or
-- from the file store, and writes the text only where the row still owes that version, so a late
-- write never puts back the text of an older version.
--
-- file_text_pending is the extractor's claim of the owed rows, latest owed first and then in key
-- order, so a version owed during the first pass over the files stored before 20261218080735 is
-- claimed by the next batch rather than after that whole pass. An owed row is rare once that pass
-- is done, so a batch that finds none reads one page of the index.
--
-- A new table and its index. Its foreign key takes SHARE ROW EXCLUSIVE on artifacts, which waits
-- for the writers of artifacts in flight and for no read, until this transaction commits, bounded
-- by the runner's lock_timeout; no row of artifacts is read or rewritten. The trigger on
-- artifact_versions is the next migration, so that neither transaction holds the lock of one of
-- the two tables while it waits for the other's (20261210055750's header says why). The release
-- before this one neither reads nor writes the table, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations"). Rolling back past it is an image rollback
-- alone: an earlier build ignores the table.
create table file_text (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null, -- artifact_versions.number is an integer.
    state text not null check (state in ('pending', 'text', 'not_text')),
    text text,
    owed_at timestamptz not null default now(),
    claimed_at timestamptz,
    -- squawk-ignore prefer-bigint-over-int
    failures integer not null default 0, -- a count of reads, which never nears 2^31.
    constraint file_text_text_in_state_text check ((state = 'text') = (text is not null))
);

-- This migration creates the table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index file_text_pending on file_text (owed_at desc, artifact_id) where state = 'pending';
