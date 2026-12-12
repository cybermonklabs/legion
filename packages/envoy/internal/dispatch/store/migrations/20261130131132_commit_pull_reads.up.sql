-- 20261130131132_commit_pull_reads.up.sql
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:67d1511b96aa4942629d3910b55b960e232e5cdaef12cb79e259b3f17355cd86
--
-- The moment before which no process reads GitHub again for the pull requests of one commit of
-- one repository, shared by every process: a process that keeps that moment in its own memory
-- alone lets N processes behind one load balancer read one commit up to N times a span.
--
--   repo        the repository, under its canonical name (refs.Renames).
--   sha         the commit.
--   not_before  the moment before which no process may read the pair again. A row whose moment
--               has passed refuses nothing.
--   answered    whether an answer of GitHub's stands behind the claim: the read it was granted
--               for stored GitHub's answer about the commit. False where that read is under way,
--               failed at GitHub or stopped with its process. A granted claim sets it false.
--
--   commit_pull_reads_not_before  the rows whose moment has passed.
--
-- The boot's repository-rename pass (store.RewriteRenamedRepositories, its line
-- commit_pull_reads.repo) names the table: in one transaction it deletes each row under a
-- repository's old name whose commit a row under the new name, or under an old name that sorts
-- first, already holds (collisions), and writes the new name in repo of the rows left
-- (nameWrite); its count of the rows that still name an old name reads the table too.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (`internal/dispatch/store/README.md`).
-- Rolling back past this migration is an image
-- rollback alone.
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:efef7bf92ad6af22dcf90b6889dc5541d2a21d76c4a7be68e30cc2eec79812f7
create table commit_pull_reads (
    repo text not null,
    sha text not null,
    not_before timestamptz not null,
    answered boolean not null default false,
    primary key (repo, sha)
);

create index commit_pull_reads_not_before on commit_pull_reads (not_before);
