-- 20261130131132_commit_pull_reads.up.sql
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:67d1511b96aa4942629d3910b55b960e232e5cdaef12cb79e259b3f17355cd86
--
-- The moment before which no process reads GitHub again for the pull requests of one commit of
-- one repository, shared by every process: a process that keeps that moment in its own memory
-- alone lets N processes behind one load balancer read one commit up to N times a span.
--
--   repo        the repository under the name its caller resolved.
--   sha         the commit.
--   not_before  the moment before which no process may read the pair again. A row whose moment
--               has passed refuses nothing.
--   answered    whether an answer of GitHub's stands behind the claim: the read it was granted
--               for stored GitHub's answer about the commit. False where that read is under way,
--               failed at GitHub or stopped with its process. A granted claim sets it false.
--
--   commit_pull_reads_not_before  the rows whose moment has passed.
--
-- Until a later release removed it, the boot's repository-rename pass rewrote `repo` to the new
-- name after deleting colliding rows under old names. No statement moves a row to another
-- repository name now.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (`internal/dispatch/store/README.md`).
-- Rolling back past this migration is an image
-- rollback alone.
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:efef7bf92ad6af22dcf90b6889dc5541d2a21d76c4a7be68e30cc2eec79812f7
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:79c7e546f39337988ae3529905d511ffc90269d51319b611e60f87cd843bdaeb
create table commit_pull_reads (
    repo text not null,
    sha text not null,
    not_before timestamptz not null,
    answered boolean not null default false,
    primary key (repo, sha)
);

create index commit_pull_reads_not_before on commit_pull_reads (not_before);
