-- The merge window keeps its state from GitHub's events (dispatch://INFRA-7964, t-window-events;
-- INFRA-3663's design, section 5.7), and its five-minute pass becomes a bounded repair pass.
--
-- merge_window_event_positions: the greatest stream sequence (ENVOY_NOTIFICATIONS) of the events
-- each repository's window state holds, written in the transaction of each event's write, beside
-- the event's (delivery, merge_window) row of applied_deliveries.
--
-- merge_window_repairs: each pull request the window owes one read of GitHub, by reason: a marker
-- (a body too large for one message), a merge_conflict, an event whose write could not be made in
-- the deliveries allowed (parked with its reason), a review or a settlement at a head the window
-- does not hold. The repair pass reads each once and ends it.
--
-- merge_window_event_gaps: each time events of the window's stream may have been lost before the
-- window applied them: a durable created again at the stream's next message with no start of its
-- own, a stream created again, an outage past the stream's MaxAge, or a fall of the durable's
-- NumPending past what a delivery takes, which a purge, an expiry or a loss makes (repo null: every
-- repository); and an event of one repository that no delivery can apply, malformed or
-- undecodable (repo that repository). Each repository whose last complete read began before a gap
-- of it owes a cold start, a complete read (merge_window_repositories.complete_read_at).
--
-- merge_window_event_stream: the stream the window's events come on as the repair pass last read
-- it: its identity (bus.StreamIDMetadataKey, '' where it carries none), by which a stream created
-- again is a gap, and when the delivery durable was last found to have acknowledged every message
-- the stream held at a pass's start, by which an outage past the stream's MaxAge is a gap.
--
-- merge_window_repositories.complete_read_at is when the last complete read of the repository
-- began: a cold start or the slow reconcile, an hour after the last, makes one now, where read_at
-- is when the window's state was last found current. repair_passes counts the repair passes since
-- that complete read, by which the slow reconcile comes due at the period an hour after it.
-- base_moved_at is when a push event last moved the recorded base: a complete read after it reads
-- every open pull request's mergeable at the new base. mergeable_unknown_reads counts the complete
-- reads in a row at the base mergeable_unknown_base that left an open pull request with no
-- mergeable answer, because GitHub was still computing it after the base moved there; while it is
-- between 1 and the retries allowed at the recorded base, the next pass reads the repository whole
-- again, and a read at another base begins a run of its own. code_owners_owed is whether the CODEOWNERS
-- file waits for a read: a push to the base that touched it, or one that says too little to tell,
-- owes one.
--
-- pull_request_window_facts' and pull_request_window_files' changed_files, additions and deletions
-- are GitHub's counts of a pull request's change: the facts' from its last pull_request body, the
-- files' from the read they were listed at. A head's files count as read only where both agree.
create table merge_window_event_positions (
    repo text primary key,
    stream_seq bigint not null,
    applied_at timestamptz not null
);

create table merge_window_repairs (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    reason text not null,
    owed_at timestamptz not null,
    primary key (repo, number)
);

create table merge_window_event_gaps (
    id bigint generated always as identity primary key,
    repo text,
    reason text not null,
    recorded_at timestamptz not null
);

create table merge_window_event_stream (
    stream text primary key,
    stream_id text not null,
    caught_up_at timestamptz
);

-- merge_window_base_moves_owed: each branch whose base a push moved where the intake parked the
-- push past its delivery cap, so its force-push record (merge_window_base_force_pushes) was never
-- written. The next repair pass writes that record, uncertain, and deletes the row in the same
-- transaction.
create table merge_window_base_moves_owed (
    repo text not null,
    base_ref text not null,
    owed_at timestamptz not null,
    primary key (repo, base_ref)
);

alter table merge_window_repositories
    add column complete_read_at timestamptz,
    add column repair_passes bigint not null default 0,
    add column base_moved_at timestamptz,
    add column mergeable_unknown_reads bigint not null default 0,
    add column mergeable_unknown_base text,
    add column code_owners_owed boolean not null default true;

alter table pull_request_window_facts
    add column changed_files bigint,
    add column additions bigint,
    add column deletions bigint;

alter table pull_request_window_files
    add column changed_files bigint,
    add column additions bigint,
    add column deletions bigint;

-- Five new tables, created empty, and nullable or defaulted columns; no existing row is read or
-- rewritten. The release before this one neither reads nor writes any of them, so it rolls beside
-- this one (internal/dispatch/store/README.md, "Rolling releases"): its complete passes go on
-- writing merge_window_repositories, whose complete_read_at stays null, so this release's first
-- repair pass of each repository is its cold start. Rolling back needs only the image; the down
-- file drops them.
