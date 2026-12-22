-- 20261130131132_commit_pull_reads.up.sql
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:67d1511b96aa4942629d3910b55b960e232e5cdaef12cb79e259b3f17355cd86
--
-- Which commits' pull requests a read of GitHub has stored an answer about, recorded for every
-- Dispatch process, so replicas do not each repeat the read. Results reads also use the
-- process-local delivery.CommitPullReads cache; its claims bound answer application within one
-- process, not speculative GitHub fetches.
--
-- RecordCommitPullAnswered (delivery/commit_pull_reads.go) writes a pair's row once a writer has
-- stored GitHub's answer, then deletes each row whose not_before has passed that no other
-- transaction holds (for update skip locked); a later record sweeps a row it passed over.
-- endCommitPullReads deletes a commit's rows in each head write at that commit.
-- AnsweredCommitPulls reads the rows that still stand; a results read that may ask GitHub (no cut
-- and no commit named, a GitHub client configured, and a before_merge result) calls it, through
-- readAnsweredElsewhere, before it reads any bases.
--
--   repo        the repository under the name its caller resolved.
--   sha         the commit.
--   not_before  the moment until which the stored answer holds reads of the pair off GitHub; a
--               held answer (one standing more than CommitPullSettledFor past the read) holds no
--               read while GitHub names the repository otherwise (answeredElsewhereHolds). A row
--               whose moment has passed holds nothing.
--   answered    whether a read stored GitHub's answer about the commit. RecordCommitPullAnswered
--               writes only true, and AnsweredCommitPulls reads only rows where it is true. The
--               claims are held in each process's memory, not here, so no statement writes false,
--               the default.
--
--   commit_pull_reads_not_before  finds, for the sweep in RecordCommitPullAnswered, the rows
--                                 whose not_before has passed.
--
-- Until a later release removed it, the boot's repository-rename pass rewrote `repo` to the new
-- name after deleting colliding rows under old names.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (`internal/dispatch/store/README.md`).
-- Rolling back past this migration is an image
-- rollback alone.
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:efef7bf92ad6af22dcf90b6889dc5541d2a21d76c4a7be68e30cc2eec79812f7
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:79c7e546f39337988ae3529905d511ffc90269d51319b611e60f87cd843bdaeb
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:1de731f8a697050d353b9136c4fb06b0b3480ab063a60a91b1d27da917f6ef51
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:0259595f20d4d59207ea37e698857ff7a237b6b264a6004b4acebd1ecec0c19b
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:6c2b90bee2a3c4ed1dfd0277b7d41b5d15abd875b811b4fb143c543e8722da0a
create table commit_pull_reads (
    repo text not null,
    sha text not null,
    not_before timestamptz not null,
    answered boolean not null default false,
    primary key (repo, sha)
);

create index commit_pull_reads_not_before on commit_pull_reads (not_before);
