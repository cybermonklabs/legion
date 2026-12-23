-- 20261102122200_check_results.up.sql
-- replaces: 20261102122200_check_results.up.sql sha256:2d1e587785cc27fd7ca355cc5477f245479fc2a2354d0ec32e6674ec3e87b4f7
--
-- One row per result recorded against a `check` block of an issue's Verification document
-- (dispatch result). A result proves one check ran, so the row names the check, the words it
-- proved and the commit it ran at:
--   issue_key          the issue the result was recorded on, which may be a descendant of the
--                      issue whose Verification document holds the check.
--   check_issue_key    the issue whose Verification document holds the check, and the issue the
--                      result.recorded event is appended on.
--   check_artifact_id  that Verification document.
--   check_block_id     the check block's id within it.
--   check_version      document_blocks.changed_version of that block when the result was
--                      recorded: the document version whose words the result proves.
--   check_sha256       document_blocks.text_sha256 of that block at the same moment. A read of
--                      the results compares it and check_version with the block's digest and
--                      changed version now: where either matches, check_words_moved is false.
--                      Where both differ, the read compares the block's text recorded at its
--                      changed version with its text recorded at check_version, leaving out the
--                      check's branches attribute, and answers check_words_moved true where they
--                      differ or either is not recorded (api/results_check_words.go
--                      checkWordsMoved). A read at a cut leaves check_words_moved out.
--   role               the role the recording session holds on the recording issue, one that
--                      legionclaim.IsRole takes (such as implementer, tester or reviewer), or ''
--                      for a session that holds none and for a person. Where the recording
--                      issue's project records proven sessions, it is also '' for a session
--                      whose credential does not prove it, and for a session whose role-holder
--                      row the daemon did not publish with its own proof (api's
--                      readIssueActorRole). This migration's check takes at most 32 characters of
--                      [a-z-]; later migrations changed the check (below). The pull-request body
--                      line prints a stored role as written.
--   surface, run       where a person reaches the change and the command that proved it.
--   observed           what the command printed.
--   commit_sha         the commit the check ran at: 40 hex digits as this migration checks it;
--                      20261221052955 also admits a SHA-256 repository's 64 (commitid.Valid).
--   negative_control   how the recorder broke the behaviour the result proves: by removing its
--                      rule or property, or by giving an input that rule must refuse. The record
--                      route refuses a pass of a before_merge check that states none
--                      (refuseMissingNegativeControl).
--   failed, skipped, excluded
--                      how many cases the run failed, skipped and excluded; a pass counting any
--                      of them contradicts itself and is refused by the route.
--   verdict            'pass' or 'fail'.
--   screenshots        dispatch:// references to image documents of the recording issue or of
--                      the check's issue.
--   session, actor     the session that recorded it ('' for a person) and the actor as jsonb
--                      (model.Actor), the shape events.actor holds. Some tables, such as
--                      write_suggestions and related_checks, store an actor as actor_kind and
--                      actor_id text instead.
--   event_seq          the seq of the result.recorded event on the check's issue, so a reader
--                      can find the event a row was written by.
-- Nothing updates a row: a result is a record of one run, and another run is another row.
--
-- A new table: nothing existing is read or rewritten. Its foreign keys take SHARE ROW EXCLUSIVE
-- on issues and artifacts until the commit, so a write of either table waits for the commit and a
-- read does not. The runner's first lock, SHARE UPDATE EXCLUSIVE, covers both tables too and
-- conflicts with no plain read or write (`internal/pgmigrate/doc.go`). The release before this
-- one neither reads nor writes the table, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). Rolling back past it is an image rollback alone.
-- replaces: 20261102122200_check_results.up.sql sha256:b921c3fda08ec1a9b0b8e0a263704d01c5a9a2a82ac4a8f68a836ec0756afeae
-- replaces: 20261102122200_check_results.up.sql sha256:53e9ec869c5a665ce2c313715f1f70931cd955c024a9c9d9340d1c69b8b456b0
-- replaces: 20261102122200_check_results.up.sql sha256:e3da2d719281fb8ec66529f1b82c6add8276d53d49a193af4e927444a49c3820
--
-- From `20261128161114_check_results_no_role` on, `POST /api/v1/issues/{key}/results` stored the
-- role the session held on the recording issue, or `""` for none; a row recorded before that kept
-- the role its request named. That migration widened `check_results_role_check` to take `''`, and
-- `20261202192055_check_results_role_grammar` then held each row written from then on to `''` or
-- a role legionclaim.IsRole takes.
--
-- The table's own check refuses a `pass` that counts a failed, skipped or excluded case.
--
-- `check_results_check` serves the read of one Verification document's results that the
-- Verification tab draws (GET /api/v1/issues/{key}/results), by check_artifact_id and ordered by
-- check and then newest first (api/results_rows.go loadCheckResults). `check_results_issue` is
-- keyed on issue_key. No read looks up one issue's results by issue_key or by check_issue_key, so
-- the body's comment "for the issue's own reads", above the statement that creates that index,
-- names reads the code does not make. The deploy fan-out (delivery/deploy_fan_out.go
-- liveCheckIssues) reads both columns of unretracted results whose check_subject is production or
-- graph, and joins them to the open issues after its cursor.
create table check_results (
    id uuid primary key default gen_random_uuid(),
    issue_key text not null references issues (key) on delete cascade,
    check_issue_key text not null references issues (key) on delete cascade,
    check_artifact_id uuid not null references artifacts (id) on delete cascade,
    check_block_id text not null,
    check_version integer not null,
    check_sha256 text not null,
    role text not null check (role ~ '^[a-z-]{1,32}$'),
    surface text not null default '',
    run text not null default '',
    observed text not null default '',
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    negative_control text not null default '',
    failed integer not null default 0 check (failed >= 0),
    skipped integer not null default 0 check (skipped >= 0),
    excluded integer not null default 0 check (excluded >= 0),
    verdict text not null check (verdict in ('pass', 'fail')),
    screenshots text[] not null default '{}',
    session text not null default '',
    actor jsonb not null,
    created_at timestamptz not null default now(),
    event_seq bigint,
    check (verdict <> 'pass' or (failed = 0 and skipped = 0 and excluded = 0))
);

-- The Verification tab's read: every result of one check, newest first.
create index check_results_check on check_results (check_artifact_id, check_block_id, created_at desc);
-- Every result an issue recorded, for the issue's own reads.
create index check_results_issue on check_results (issue_key);
