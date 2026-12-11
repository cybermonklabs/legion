-- 20261209213309_ci_head_checks.up.sql
--
-- Dispatch's copy of the CI evidence that Envoy's webhook intake publishes as revisions, and the
-- record of each difference a results read finds between its CI answer from GitHub and the
-- answer from the copy. A head is keyed by its repository, lower-cased under its canonical name
-- (delivery.CIHeadOf), and its head SHA as GitHub writes it.
--
--   ci_heads              one row for each head the copy knows: a revision's consumer made it, or
--                         a results read enrolled it. revision is the number of the newest
--                         revision applied, null until a revision arrives, so the row tells
--                         "intake holds this head, with no run of that name" from "intake sent no
--                         revision of this head". settled and complete are that revision's flags,
--                         revision_at its time. enrolled_at is when a results read found the head
--                         without a revision and enrolled it, null where only the consumer made
--                         the row. asked_at is the backfill's last ask of intake for the head.
--   ci_head_checks        each check run of a head, keyed by its App and its check-run id, as the
--                         newest observation the contract's order admitted; revision is the
--                         number of the revision that wrote the row. It stores the name, App
--                         slug, check-suite id, workflow event, status and conclusion, start
--                         and completion times, URL, output title and summary, and unresolved
--                         flag. A field GitHub can leave empty is '', a check suite or a time
--                         GitHub has not given is null. seq, read_boundary and read_at are the
--                         facts the contract's order reads of
--                         the observation (cievidence.CheckRun's Seq and Read): the sequence of
--                         intake's record that took it, 0 for one it has not taken, and the read
--                         point of the read answer it came from, both null for an observation no
--                         read answer gave.
--   ci_head_statuses      each commit status of a head, keyed by repository, head SHA and
--                         context: state, target URL, description, GitHub creation time and
--                         status id, creator login and id, and revision. The newest wins by the
--                         contract's order (GitHub's created_at, then the status id). A creator
--                         GitHub names no id of is null.
--   ci_parity_mismatches  one row for each key of a difference (issue, check block, head, field),
--                         whatever the number of reads that found it: the two values the last
--                         read found, when the key was first and last seen, how many reads
--                         recorded it, and count_at_change, the count at which the row took its
--                         present values (1 for its insert), which tells a new or changed
--                         difference from an unchanged repeat. Missing-head and incomplete
--                         comparisons use their outcome as field. RecordCIParity returns each
--                         row whose count equals count_at_change for a ci_parity_mismatch log.
--                         Concurrent writes of the same values produce only one log if the
--                         difference is new or changed, and none if it was already unchanged:
--                         the second writer compares against the row the first committed.
--
-- The indexes serve the backfill's listing of the enrolled heads that hold no revision
-- (ci_heads_unheld, partial on those heads, in the listing's order: the time each became due, then
-- repository and head SHA; the time is read in UTC, since an index holds only an immutable
-- expression, and timezone('UTC', timestamptz) and a timestamp plus an interval are immutable
-- where a timestamptz plus an interval is not), the retention's scan of the held heads by the time
-- of their newest revision (ci_heads_revision_at), and the results read of a head's runs by name
-- (ci_head_checks_name). A head's checks and statuses go with its row (on delete cascade), so one
-- delete of ci_heads removes a head's rows of all three tables.
--
-- Retention uses the same issue_heads relation as delivery.HeadsAttributedTo over every issue:
-- every open or merged pull request head attributed to or linked from one. It protects each
-- physical (canonical repository, head SHA) at any age, including repository-scoped and older
-- named-commit heads. Other heads with a revision become eligible more than 7 days after their
-- newest revision; an enrolled head with no revision remains pending. The backfill runs this
-- deletion on each pass (delivery.DeleteCIHeadsTheResultsReadCannotRead).
--
-- Four new tables: nothing existing is read, written or locked (no foreign key reaches a table
-- outside them, and ci_parity_mismatches' issue_key has none, as event_write_ids' has none), and
-- the release before this one neither reads nor writes them, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations").
-- Rolling back the application leaves these tables and their schema_migrations version in place.
create table ci_heads (
    repo text not null,
    head_sha text not null,
    revision bigint,
    settled boolean not null default false,
    complete boolean not null default false,
    revision_at timestamptz,
    enrolled_at timestamptz,
    asked_at timestamptz,
    primary key (repo, head_sha)
);

-- The '1 hour' is delivery.CIHeadAskAgainAfter, which the listing's statement writes in the same
-- words (delivery.ciHeadsToAskDue), so the planner reads the listing's order off this index: the
-- two must stay equal.
create index ci_heads_unheld on ci_heads (coalesce((asked_at at time zone 'UTC') + interval '1 hour', enrolled_at at time zone 'UTC'), repo, head_sha) where revision is null;

create index ci_heads_revision_at on ci_heads (revision_at) where revision is not null;

create table ci_head_checks (
    repo text not null,
    head_sha text not null,
    app_id bigint not null,
    check_run_id bigint not null,
    app_slug text not null default '',
    check_suite_id bigint,
    workflow_event text not null default '',
    name text not null,
    status text not null,
    conclusion text not null default '',
    started_at timestamptz,
    completed_at timestamptz,
    url text not null default '',
    output_title text not null default '',
    output_summary text not null default '',
    unresolved boolean not null default false,
    seq bigint not null default 0,
    read_boundary bigint,
    read_at timestamptz,
    revision bigint not null,
    constraint ci_head_checks_read_point_check check ((read_boundary is null) = (read_at is null)),
    primary key (repo, head_sha, app_id, check_run_id),
    foreign key (repo, head_sha) references ci_heads (repo, head_sha) on delete cascade
);

create index ci_head_checks_name on ci_head_checks (repo, head_sha, name);

create table ci_head_statuses (
    repo text not null,
    head_sha text not null,
    context text not null,
    state text not null,
    target_url text not null default '',
    description text not null default '',
    created_at timestamptz not null,
    status_id bigint not null,
    creator_login text not null default '',
    creator_id bigint,
    revision bigint not null,
    primary key (repo, head_sha, context),
    foreign key (repo, head_sha) references ci_heads (repo, head_sha) on delete cascade
);

create table ci_parity_mismatches (
    issue_key text not null,
    check_block_id text not null,
    repo text not null,
    head_sha text not null,
    field text not null,
    copy_value text not null default '',
    github_value text not null default '',
    first_seen timestamptz not null,
    last_seen timestamptz not null,
    count bigint not null default 1,
    count_at_change bigint not null default 1,
    primary key (issue_key, check_block_id, repo, head_sha, field)
);
