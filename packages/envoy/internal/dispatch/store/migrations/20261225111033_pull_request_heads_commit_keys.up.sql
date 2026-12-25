-- What a pull request's last head writes read of it, so a later event of the same head and base
-- that cannot change its issue reads nothing of GitHub (delivery's storeCommitKeys,
-- storeReadInputs, storedCommitKeys, keptHeadRead).
--
-- commit_keys and commit_trailer_keys are the issue keys the commit messages of the pull request
-- name, and the keys their `Dispatch:` trailer lines below each subject name, as the last head
-- write that read those messages found them. commit_keys_head and commit_keys_base are the head
-- commit and the base branch they were read at: messages that GitHub's list proves are that head's
-- (a merged pull request's list, a list of one page whose last commit is the head) or GitHub's
-- comparison of that base and that head. commit_keys_version is the version of the parser that
-- read the keys (prtext.Version); keys of another version read as none. An event of the pull
-- request at the same head and base is attributed from them; a row that holds none, or the keys of
-- another head, base or version, has its commits read where they can decide its issue. A head write
-- that moves the row's head leaves them as they are, since they name the head they were read at.
--
-- read_inputs_digest is the digest of the inputs other than the commits that the last write which
-- read them all and stamped the row read decided its issue from (delivery's readInputsDigest),
-- parser version included: the keys of the title, of the title and body, of the branch and of the
-- body's trailers, and the GitHub issues the body cites. '' is a row that stands for no inputs: a
-- stamp of a row no read reached (MarkPullRequestHeadChecked), or a write whose commit messages
-- came from a list of a head and base it could not name (delivery's readInputsOf). It equals no
-- event's digest, and it is not null, so such a row does not read as one written before these
-- columns. An event at the row's head and base whose digest equals it reads no commit list and
-- keeps the row's read.
--
-- A pull request whose issue needs its commit messages therefore reads that list at every one of
-- its events until a read of the reconcile's fills these columns, since every intake read of the
-- numbered list stores '' rather than a digest, and the backfill arm below offers only a row that
-- stores none at all. dispatch://INFRA-10045 removes that read by comparing the base and the head,
-- which names both, so its keys may be filed.
--
-- Every row this migration adds the columns to holds none of them, so the delivery reconcile
-- offers each open row a complete read under this release's rule left without read inputs once,
-- fills them and its commit keys, and never offers it again (ListStalePullRequestHeads). That
-- one-time fill is the only read such a row gets: no event of it reads GitHub for them. The arm
-- has no date in it and takes what the pass has left of its 50 rows, after the rows no read has
-- stamped, so how long the backfill takes is the open rows of the release divided by that, and
-- the only statement of when it is over is the count itself: it is done when
-- `select count(*) from pull_request_heads where state = 'open' and attribution_rule = <this
-- release's> and checked_at is not null and attribution_complete and read_inputs_digest is null`
-- reads 0.
--
-- All six columns are nullable adds with no default, so the migration rewrites no row. The
-- previous release neither reads nor writes them. While it serves beside this one, its head writes
-- leave them standing: a write of another head cannot meet keys that name their own head and base,
-- and a write that leaves a row unread or of another rule makes this release's kept check fail on
-- checked_at or attribution_rule, so stale columns are never read. Rolling back needs no step: the
-- previous image ignores the columns. To remove them for good, drop the six columns; this release's
-- rows then read as rows written before them.
alter table pull_request_heads
  add column commit_keys_head text,
  add column commit_keys_base text,
  add column commit_keys text[],
  add column commit_trailer_keys text[],
  add column commit_keys_version integer,
  add column read_inputs_digest text;
