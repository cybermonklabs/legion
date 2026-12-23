-- replaces: 20261125125702_after_merge_states.up.sql sha256:a8befc85b8bc53b6679e2d6f7829ca99018c6492df49baeaeaf04facbd61bd1c
-- replaces: 20261125125702_after_merge_states.up.sql sha256:052b910f1dff9f71554aa536e9f8096eca5b2992d9267b2cbce70f30b43217ef
-- 20261125125702_after_merge_states.up.sql
--
-- What the results read needs to say whether a result's commit holds the merge of the work, which
-- of two merges is the newer, and which deploy a check that reads a live system counts results of.
--
--   pull_request_heads.merge_commit_sha
--                      the commit that merged the pull request into its base branch, as the
--                      `pull_request` envelope or GitHub's answer for one pull request names it;
--                      '' where the row is not merged or no write has carried one yet. Before
--                      this column PullRequestHead.MergeCommitSHA only seeded branch_commits and
--                      was written to no column (delivery/pull_request_heads.go).
--   pull_request_heads.merged_at
--                      when GitHub merged it, so a read orders two merges by the time each one
--                      merged, not by event_at, the newest event's updated_at, which a later edit
--                      of an older pull request moves. Null where the row is not merged or no
--                      write has carried it yet.
--   pull_request_heads_merged_head_ref
--                      the merged rows of one repository by their head branch: the read that
--                      follows a branch's landing to the default branch asks which merged pull
--                      request had that branch as its head (delivery.LandingOf).
--   commit_holds       GitHub's answer whether one commit's history holds one merge commit, keyed
--                      by the repository of the commit, lowercased as branch_commits keys it. Two
--                      commits never change, so a no is kept for good as a yes is. A read that
--                      failed is stored nowhere (delivery.Branches.CommitHolds).
--   deploys            the record of deploys: the commit of a repository that a program runs, and
--                      since when. program is the deployed program's name; the current deploy of
--                      a program is its row of the latest deployed_at, then the higher id. source
--                      is 'delivery_run', a row the delivery timeline writes for one production
--                      run (run_id, run_attempt; one row per run), or 'route', a row a deploy job
--                      posts. recorded_by is the actor that wrote it, as check_results.actor is.
--   delivery_runs.run_attempt
--                      GitHub's actual attempt, null for existing rows until a later GitHub read
--                      supplies it. Intake and reconcile preserve unknown rather than invent one.
--   deploys.run_completed_at
--                      the source run completion this writer already observed. It advances when a
--                      same-build rerun leaves deployed_at unchanged, preventing a later replay.
--   check_results.check_subject, check_results.check_program
--                      the check block's `subject` and `program` attributes as the record route
--                      read them when it stored the result, '' where the check named none. They
--                      decide no answer: they bound which open issues a recorded deploy is
--                      announced on. check_results_live holds the rows that name a subject.
--
-- How the merge columns fill. Raising delivery.AttributionRuleVersion, as this release did (to 6),
-- makes the reconcile offer each stored merged row once more (ListStalePullRequestHeads: its rule
-- arm a row a read has stamped, its unread arm one no read has), and its refresh writes the merge
-- commit and its time from GitHub's answer. Neither arm offers a row with a read_via, a pull
-- request of a fork's parent: the parent pull requests step reads it instead, a merged one only
-- while no read has stamped it (Reconcile.ReadParentPullRequests). A read that must order a merged
-- row with no merge time refreshes it first where a rule older than
-- delivery.AttributionRuleVersion last judged it (api's fillMergeTimes). A write that carries
-- neither keeps both as stored.
-- No result recorded before this migration could name a subject or a program, since no build then
-- let an author write either, so no backfill was owed; block schema version 7 and later let an
-- author create both.
--
-- Adding a column with a constant default, or a nullable one, writes the catalog alone and
-- rewrites no row. Each ALTER takes ACCESS EXCLUSIVE on its table, and the runner's one
-- transaction holds every lock until commit, so each read and write of pull_request_heads,
-- delivery_runs and check_results waits from that table's first ALTER to the commit. The builds of
-- pull_request_heads_merged_head_ref and check_results_live read their tables under that lock, not
-- under the SHARE a create index takes alone: pull_request_heads holds a row per pull request
-- Dispatch has learned of, from a `pull_request` event or from a read of GitHub, and check_results
-- a row per recorded result. commit_holds and deploys are new. The release before this one neither
-- reads nor writes any of it, and names its columns in each insert (upsertHeadRow,
-- insertCheckResult), so the defaults serve every row it writes while it still serves
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261125125702_after_merge_states.up.sql sha256:05ca4a917f6fbe2495a40ee5c29a5a64dfa2f3ba88018430a3117d859f949d77
-- replaces: 20261125125702_after_merge_states.up.sql sha256:3f542440bbe212e7facf7aed5382ea1d24230fefa0f8b8b1bdba347947542a3c
-- replaces: 20261125125702_after_merge_states.up.sql sha256:6e78f523961a05c2fe511492b86b92ea3962b57cd0aa850fe61400e8475b1b98
-- replaces: 20261125125702_after_merge_states.up.sql sha256:7cf515106ed0e3cb453ea36567684e492b7fa7eb09c340f1917e792a3148809a
-- replaces: 20261125125702_after_merge_states.up.sql sha256:e9ed171d6b68900b0e0aef098749311f430f376d6096b4fee94938420123fb95
-- replaces: 20261125125702_after_merge_states.up.sql sha256:df78c69a04ee06f164d892ad23bb4677ae62c3149d1495a31f878391acbc041d
-- replaces: 20261125125702_after_merge_states.up.sql sha256:f17a7b004113475c1230946f08a8d189451a008013a6c0ead12839a9e50a7195
--
-- The way back is an image rollback alone. By hand, with no process of a release that carries this
-- migration serving, and after the rollbacks of 20261203074731, 20261203074732 and 20261203080541
-- where schema_migrations records them (the file refuses before that),
-- 20261125125702_after_merge_states.down.sql also takes the schema back: it loses every stored
-- hold, deploy, merge commit, merge time, run attempt and mark, and it deletes this migration's
-- version row, so a release that carries this migration applies it again at its next boot with
-- DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on, and the release
-- then reads each hold from GitHub again and holds no deploy until the next one is recorded. To
-- order merges, a results read then refreshes a merged row with no merge time only where a rule
-- older than delivery.AttributionRuleVersion last judged it, but it refreshes a row whose merge
-- commit it needs whatever its rule (mergeCommitOf), which stores that row's merge time too; a set
-- of two or more merges that still holds a row with no merge time stays unordered. Run that file
-- as it is: it is one statement, so its drops and its delete are one transaction however it is
-- run, and a failure of any part leaves the schema and the version row.
--
-- The first text of this version, which the first replaces line names, differs in its comment
-- alone: it copied the down file's drops and delete as separate statements, which psql with
-- autocommit commits one by one. A database that recorded it keeps its row of this version, which
-- that replaces line accepts.
--
-- `pull_request_heads.merge_commit_sha` has default `''`, and `merged_at` is nullable. An open row
-- stores neither: GitHub's open-pull-request `merge_commit_sha` is a test merge. Stored merges sort
-- by `merged_at` newest first, nulls last, then by descending pull request number
-- (`delivery.Attributor.MergeOfIssue`, `delivery.Attributor.MergeIn`, `delivery.LandingOf`). A
-- set of two or more merges that still holds a row with no merge time after the results read's
-- refreshes (api's fillMergeTimes) stays unordered.
--
-- The release that shipped this migration raised `delivery.AttributionRuleVersion` to 6. Later
-- releases raised it again. Rule 8 broke ties between candidates by issue key in byte order.
-- Rule 10 stopped at the first source naming an issue, so a merged row that a later source had
-- credited was judged again. Rule 12 excluded a cited GitHub issue whose linking issue resolved to
-- another repository or none, and a row that rule 10 credited to nobody for such a citation was
-- judged again, from the branch and trailers. Rule 14 ranked commit trailers above title/body
-- mentions. After the unread rows, the rule clause offered at most `delivery.RejudgedHeadsPerPass`
-- older-rule rows per pass, open before merged, and each refresh read the pull request's merge
-- commit and merge time from GitHub; the bound counted rows per pass, not API calls. Under rule
-- 14 a refresh also read commit pages where no rank above commit trailers named an issue
-- (`delivery.attributeHead`), even when title/body mentions did.
--
-- The key of `pull_request_heads_merged_head_ref` is `(lower(repo), head_ref)`. `commit_holds` keys
-- the answer by lowercased `repo` and `(commit_sha, merge_sha)`. Each deploy row names the
-- lowercased `repo`, `commit_sha`, `deployed_at` and its writer in `recorded_by`. `program` is 1 to
-- 64 characters of `[a-z0-9-]`. `deploys_run` makes delivery rows unique on `(source, run_id)`, and
-- `deploys_newest` serves the current-row lookup.
--
-- Reconciliation overlaps its last progress by up to one hour (`reconcileOverlap`), within the
-- backfill window. The existing progress keys did not restart for `run_attempt`, so an older row
-- outside those reads can remain unknown indefinitely. A GitHub answer that omits the attempt
-- leaves delivery_runs.run_attempt unknown: the delivery writes (UpsertRun) store no attempt rather
-- than attempt 1. The CI-results reconcile alone keys such a run as its first attempt
-- (cireconcile.latestAttempt).
--
-- The release that shipped this migration refused introducing `subject` or `program` in a document
-- that did not already have the attribute. The transaction holds its locks until commit.
-- An image rollback leaves the expanded schema intact.
alter table pull_request_heads add column merge_commit_sha text not null default '';
alter table pull_request_heads add column merged_at timestamptz;
alter table delivery_runs add column run_attempt integer;
create index pull_request_heads_merged_head_ref on pull_request_heads (lower(repo), head_ref)
  where state = 'merged';

create table commit_holds (
    repo text not null,
    commit_sha text not null,
    merge_sha text not null,
    holds boolean not null,
    checked_at timestamptz not null,
    primary key (repo, commit_sha, merge_sha)
);

create table deploys (
    id bigserial primary key,
    repo text not null,
    program text not null check (program ~ '^[a-z0-9-]{1,64}$'),
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    deployed_at timestamptz not null,
    source text not null check (source in ('delivery_run', 'route')),
    run_id bigint,
    run_attempt integer,
    -- Last source completion observed, which moves even when the same build's deployed_at does not.
    run_completed_at timestamptz,
    url text not null default '',
    recorded_at timestamptz not null default now(),
    recorded_by jsonb not null
);
-- The current deploy of each program of a repository: its newest row first.
create index deploys_newest on deploys (repo, program, deployed_at desc, id desc);
-- One row per production run of the delivery timeline, which a re-run of that run updates.
create unique index deploys_run on deploys (source, run_id) where run_id is not null;

alter table check_results add column check_subject text not null default '';
alter table check_results add column check_program text not null default '';
create index check_results_live on check_results (check_subject) where check_subject <> '';
