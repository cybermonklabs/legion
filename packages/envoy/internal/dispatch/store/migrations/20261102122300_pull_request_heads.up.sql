-- 20261102122300_pull_request_heads.up.sql
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:a16ce979a9a216ac81cab7772eb77b0adb32a05be557efec3d6ac2d150680318
--
-- The current head of the pull requests Dispatch records from `pull_request` events and reads of
-- GitHub, so a recorded check result can say whether it ran at the commit the work stands at.
-- This is not delivery_pull_requests, which keeps only the merged pull requests of the delivery
-- population and holds no head commit at all: this table holds open ones too, by any author and
-- in any repository, and keeps one row per pull request rather than one per merge.
--   repo, number       the pull request, as the rest of Dispatch names one ("owner/repo" and n).
--   head_sha           the commit its branch stands at; the envelope's head_sha, which on a
--                      merge ("closed" with merged true) is the final head of the merged work.
--   head_ref, base_ref the branch names.
--   state              'open', 'closed' (closed unmerged) or 'merged'.
--   issue_key          the issue Dispatch's pull request attribution picks for it
--                      (delivery/attribution.go), null when none is named.
--   attribution_source the persisted source category of the deciding rank, or 'none'.
--   title, url         what the event or the App read said, for a reader.
--   event_at           the pull request's updated_at, as the event or the read of GitHub that last
--                      wrote the row reported it (a write that carries none keeps the stored one).
--                      A write whose time is older than the row's, such as an event that arrives
--                      after a newer one, leaves the row as it is but for closed_at and opened_at
--                      (20261206090014): an older close still advances closed_at, and an older
--                      reopen opened_at, to its event time where that is later than the stored one
--                      (writeHeadLifetime).
--   checked_at         when Dispatch last read the pull request from GitHub: the reconcile or a
--                      read-through reading it through the App, or a `pull_request` event whose
--                      own read was complete. On an open or merged row, null asks the reconcile
--                      to read it at its next pass; `delivery.UpsertPullRequestHead` lists the
--                      writes that leave it null. Elapsed time alone does not trigger another
--                      read of a row with no read_via (20261222142000); the reconcile's parent
--                      pull requests step reads an open row with a read_via again once
--                      `delivery.ParentPullRequestReadEvery` has passed since its last read.
--
-- A new table: nothing existing is read or rewritten. Its foreign key takes SHARE ROW EXCLUSIVE on
-- issues until the commit, so a write of issues waits for the commit and a read does not. The
-- runner's first lock, SHARE UPDATE EXCLUSIVE, covers issues too and conflicts with no plain read
-- or write (`internal/pgmigrate/doc.go`). The release before this one neither reads nor writes
-- the table, so it rolls beside this one (`internal/dispatch/store/README.md`). Rolling back past
-- it is an image rollback alone.
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:3aad07d1e0634dae8855ffd4f11c90f3c8baee10790ab412645fc9ba91c472ac
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:f80d72cc043ad2d8517ed8d50f992bce2275b5d49b1b3f794dd0ca4333783bde
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:eb446943d114e8e14518343236da25df0825897cfa8b254c9edc302c3eaa2e3d
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:93a3c2cc0d3cc13de7de8af4ee4b4d0e20c08d194e60df3e14c6fcad63017cfd
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:5223eda555b98037553f43f3c05461a782a2570763315bc615755096a25e95de
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:2136de197e0be3ff984ddb7e9ab0ef3aa55e4431cb8345bfc8060c1df5a94cce
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:6a65418809020ac8c90c34cc133934948288ab7817807ec148dcf1050cb7b13d
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:23f044786a350c7ca0d67af2f0c0333ffc15f27c06e25fb59204bd7ec1696daa
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:3126c4210588546c7b5c9f576270498fbb08958f897761d13321b4516d3e0abb
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:83f21ab16576dc6171e698cb056cc17fe9a91815856e213811e2cb0ea1ff19e5
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:915050394be01c6c8e717c6ea994ff6173e515ece5e2c5f66260a6aa133ac999
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:0a7dbf52cb85b56c02623ad50c1bfac0f965342a5175b4700bf0636b4d6ef1cd
--
-- `repo` is the repository as the pull request's first write spelled it: a later write that spells
-- it in another letter case lands on that stored row and keeps its spelling (storedHeadSpelling).
-- The reconcile's parent pull requests step moves a row an earlier release keyed under a fork to
-- the key of the fork's parent (delivery.Reconcile.ReadParentPullRequests). Read-throughs can also
-- create head rows without a `pull_request` event.
--
-- The ranks are declared in `delivery/attribution.go`, and the first rank that yields a candidate
-- supplies the candidates (`attributionCandidates`). An issue's external link to the pull request
-- names that issue, and a trailer names every key it holds, whether or not an issue has that key;
-- a citation, a branch's key or a mention names an issue only where that issue resolves to the
-- pull request's repository. Of those candidates, attribution picks the first whose issue resolves
-- to the pull request's repository (`firstHeldCandidate`, `attributionHeld`). So the walk goes on
-- past a branch's key or a mention that names no stored issue, and stops at a trailer's key even
-- where it names no stored issue. Rule 14 distinguishes
-- trailers from mentions: a body's `Dispatch:` trailer ranks above commit trailers, and commit
-- trailers above title/body mentions. The rank constants are the one statement of the order;
-- they keep the five persisted source categories, with both body ranks stored as `title_body`
-- and both commit ranks as `commit_message`. A trailer naming an issue stops the walk before a
-- mention: a body's trailer naming another repository's issue does not attribute the pull request
-- to an issue of its own repository that its prose mentions. A commit trailer must be below the
-- subject line (`commitTrailerKeys`): `dispatch: keep the rows` as the subject declares no issue,
-- and keys in a subject are mentions.
--
-- A pull request with no trailer and a title naming another repository's issue before its own
-- can still take its own when no higher rank names an issue, since a mention of another
-- repository's issue is no candidate (`attributionKeysHeld`). If the first naming rank names no
-- issue of the pull request's repository, the pull request is attributed to nobody (`none`), not
-- to an issue a later rank mentions. The App fetches commit messages when no rank above commit
-- trailers names an issue, even when title/body mentions already do (`attributeHead`);
-- `fetchCommitMessagesWithToken` owns the paging bounds.
-- A body citation of a GitHub issue is not a candidate if its linking issue resolves to another
-- repository or to none (`attributionCitedHeld`): a bare `#N` names whoever links that number.
-- The walk goes on to the branch and trailers instead of clearing the attribution:
-- `delivery.TestACitationWhoseLinkingIssueFailsTheHoldDoesNotStopTheWalk` covers that edit.
-- A head branch in another repository also attributes to nobody (`headInOwnRepository`).
-- `attributionCandidatesQuery` uses `refs.IssueRepoTerms`, the same repository-resolution rule as
-- the issue page, and reads the highest-ranked candidates up to `attributionCandidateBound`.
--
-- The same rule picks the head's `issue_key` (`headAttribution`) and the stored delivery row's
-- issue (`AttributePullRequests`, which judges a merged pull request again from the database
-- alone: its stored inputs, the issue links stored now and where each issue resolves, with no
-- GitHub call). GitHub supplies the delivery row's inputs at the merge. A later release
-- (`20261128154633_delivery_pull_requests_trailer_keys`) read them again through the backfill
-- after an `edited` envelope marked them stale: `delivery.ForgetAttributionInputs` marked the
-- delivery row stored under the repository's canonical name (refs.Renames.Canonical), before the
-- head write, and its failure handed the envelope back as a failed head write would, so a merged
-- pull request's title or body edit changed both attributions rather than the head row alone. A
-- later release
-- (`20261215043907_delivery_pull_requests_head_repo`) made the head row's `issue_key` the pull
-- request's issue and the delivery row its copy (`followHeadIssue`, `storeCompletedPullRequest`),
-- and had `ForgetAttributionInputs` mark every delivery row of the pull request, the repository
-- compared without case.
-- Raising `delivery.AttributionRuleVersion`, as rule 10 did when it stopped at the first naming
-- source, rejudges stored open and merged rows with no read_via; it rejudges no merged row with a
-- read_via that a read has stamped. No write un-merges a merged row.
--
-- `delivery.ListStalePullRequestHeads` offers an open or merged row once after a write leaves it
-- unread, whatever its issue, and once per newer rule version. It never offers a row with a
-- read_via (20261222142000), a pull request of a fork's parent, which the reconcile's parent pull
-- requests step reads instead. It does not re-read a stamped row on a timer.
-- `delivery.UpsertPullRequestHead` lists the writes that leave it unread. After unread
-- rows, the older-rule arm offers open before merged heads, up to `delivery.RejudgedHeadsPerPass`
-- (50) in all. `20261128191029_pull_request_heads_merged_unread_any_issue` rebuilt the merged
-- unread index; `20261105070440_pull_request_heads_attribution_rule` added the rule column. Without
-- rejudging, a merged row could keep its old rule's issue indefinitely, since nothing else read a
-- merged head row from GitHub again, leaving a result at no basis or at the head of an issue the
-- pull request no longer names.
--
-- GitHub's `pull_request` events carry changes to an open pull request: `synchronize` for a push,
-- `closed` for a close, merge or head-branch rename, `reopened` for a reopen, and `edited` for
-- a new base. Intake writes the row from each event. `internal/dispatch/redeliver` resends failed
-- deliveries while GitHub retains them (72 hours), and intake's durable consumer can read events
-- the stream retained while no process consumed them. As `ListStalePullRequestHeads` explains,
-- a lost close or merge not carried in a branch push can leave the row open and the issue's
-- checks held until the next event: a close that leaves its head branch, a rebase merge, a batch
-- merge whose base push does not name the pull request, or a lost push too.
--
-- `Reconcile.runOnce` runs the head pass before it reads delivery settings or checks App
-- permissions on the deploy repository. A recorded result is compared with heads even without
-- delivery settings. When settings formerly gated the head pass, a result could indefinitely
-- stay current against a head a later push had replaced. A failure is logged and included in
-- `delivery_settings.last_error` beside the other step failures when the pass reaches them.
--
-- Besides the reconcile and `pull_request` envelopes, a recorded result or an issue results read
-- (`GET /api/v1/issues/{key}/results`) can read a commit's pull requests through from GitHub. A
-- recorded result does so for a commit that heads no open or merged pull request attributed to the
-- check's issue or linked from it (`delivery.Attributor.HeadAttributedTo`). The results read does
-- so for a `before_merge` result's commit that heads no stored open or merged pull request of its
-- repository, or that heads one whose row an incomplete write left crediting another issue than
-- the check's, or none (`delivery.HeadStoredAt`). A recorded result stores the heads through
-- `delivery.Attributor.ReadThroughCommitPulls`.
-- A writer's results read asks GitHub through `delivery.Attributor.ReadCommitPulls` and stores the
-- heads through `delivery.StoreCommitPulls` only once it takes the shared claim of the repository
-- and commit, when it applies the answer. A read-only results read uses `ReadCommitPulls` and keeps
-- its answer only for that request, taking no shared claim.
--
-- `pull_request_heads_issue_head` serves the results comparison. `pull_request_heads_open_stale`
-- serves the reconcile's open rows. `20261128191029_pull_request_heads_merged_unread_any_issue`
-- made `pull_request_heads_merged_unread` partial on `state = 'merged' and checked_at is null`, and
-- `20261111060005_pull_request_heads_merged_rule` keyed merged rows by `attribution_rule` in
-- `pull_request_heads_merged_rule`. `20261105112616_pull_request_heads_repo_head` added
-- `pull_request_heads_repo_head` for the results lookup before asking GitHub: does any open or
-- merged pull request in this repository have this commit as its head?
create table pull_request_heads (
    repo text not null,
    number integer not null,
    head_sha text not null,
    head_ref text not null default '',
    base_ref text not null default '',
    state text not null check (state in ('open', 'closed', 'merged')),
    issue_key text references issues (key) on delete set null,
    attribution_source text not null default 'none',
    title text not null default '',
    url text not null default '',
    event_at timestamptz,
    checked_at timestamptz,
    primary key (repo, number)
);

-- The results read: is this commit the head of a pull request attributed to this issue?
create index pull_request_heads_issue_head on pull_request_heads (issue_key, head_sha) where issue_key is not null;
-- The reconcile's batch: the open rows read longest ago first.
create index pull_request_heads_open_stale on pull_request_heads (checked_at) where state = 'open';
-- The reconcile's second arm: the merged rows no read has reached that are attributed to
-- nobody, which one read settles. Partial on all three columns, so the arm is an index read of
-- a handful of rows rather than a scan of every merged pull request.
create index pull_request_heads_merged_unread on pull_request_heads (repo, number)
  where state = 'merged' and issue_key is null and checked_at is null;
