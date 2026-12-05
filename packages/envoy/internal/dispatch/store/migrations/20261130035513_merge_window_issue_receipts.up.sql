-- 20261130035513_merge_window_issue_receipts.up.sql
--
-- What the merge window last posted about each issue's merge order, and the notices that order
-- needs a person or an architect to read (dispatch://INFRA-6597, "Receipt reads and one architect
-- notice"). Both are written only by the window's own posting transaction and its notice sweep:
-- no second evaluator, no status write and no daemon hold reads them for a decision.
--
-- merge_window_issue_receipts is the posted verdict's projection, one row for each repository,
-- pull request head and dependent issue the check run judged, which the window's successful-post
-- recording transaction replaces (delivery.RecordIssueMergeReceipts) once the window's posting
-- code calls it; until then nothing writes either table. It is a display record: readers
-- (delivery.ReadIssueMergeWaits) take a row as current only while its head is the issue's
-- attributed head and its relation digest is the issue's merge order as it stands; a missing or
-- stale row reads UNKNOWN, never an empty wait.
--   repo             the repository, owner/name lower-cased.
--   head_sha         the pull request head the check run judged.
--   issue_key        the dependent issue.
--   receipt_seq      the projection's own order: a later post of any row takes a larger value.
--   check_run_id     the merge-window check run the verdict was posted as.
--   fingerprint      the window's input fingerprint of the pass that posted it.
--   relation_digest  the dependent's merge order the pass read, as `predecessor@generation` pairs
--                    in key order, a link's generation being its issue_links.created_at.
--   waits            the typed waits: [{"predecessor": KEY, "reason": REASON}], REASON one of
--                    order_pending, order_unknown, separate_entry, unenforceable, queued_alias.
--   inherited_rank   null where the issue's effective rank is its own; else {"ranks": [...],
--                    "lent_by": [KEY, ...]}, the effective rank and the issues lending it.
--   posted_at        when the post was recorded.
--
-- merge_order_attention is the durable outbox of the one notice an abnormal merge wait gets. Its
-- key is the dependent, the predecessor, the link's generation and a stable reason: replay,
-- reconcile and restart find the row and write no second notice, and a removed and re-added link
-- is a new generation. message_id is reserved on insert, so a sweep that stored the message and
-- died before marking the row finds that message by its id and completes the row without another.
--   relation_created_at  the merge_after link's issue_links.created_at, its generation.
--   reason               closed_unmerged, cancelled, parked, unreadable, coverage_lost,
--                        unenforceable or queued_alias.
--   detail               the words of the notice beyond the key; not part of the key.
--   recipient            the destination the sweep chose ({"kind": "session"|"user", "id": ...}),
--                        null until it chose one.
--   delivered_at         when the notice was stored; null while it is due.
--   ended_at, ended_reason  when the sweep ended the row with no notice, and why: a notice that is
--                        moot, such as one on a dependent that has closed and merges nothing more.
--                        Both null while the row is due or delivered, and both set once it ends.
--   attempts, last_error the sweep's tries and the last reason no destination took it. The sweep
--                        takes due rows by fewest tries and then oldest, so rows that keep failing
--                        never keep a newer row out of its pass.
--
-- Two new tables, so no existing row is rewritten, and the census answers 0. The three foreign keys
-- to issues (key) take SHARE ROW EXCLUSIVE on issues for the migration's short transaction, as
-- adding any foreign key does: an issue write waits behind it, and an issue read does not.
create table merge_window_issue_receipts (
    repo text not null check (repo = lower(repo)),
    head_sha text not null,
    issue_key text not null references issues (key) on delete cascade,
    receipt_seq bigint generated always as identity,
    check_run_id bigint not null,
    fingerprint text not null,
    relation_digest text not null,
    waits jsonb not null default '[]'::jsonb check (jsonb_typeof(waits) = 'array'),
    inherited_rank jsonb check (inherited_rank is null or jsonb_typeof(inherited_rank) = 'object'),
    posted_at timestamptz not null default now(),
    primary key (repo, head_sha, issue_key)
);
create index merge_window_issue_receipts_issue on merge_window_issue_receipts (issue_key, receipt_seq desc);

create table merge_order_attention (
    dependent text not null references issues (key) on delete cascade,
    predecessor text not null references issues (key) on delete cascade,
    relation_created_at timestamptz not null,
    reason text not null check (reason in (
        'closed_unmerged', 'cancelled', 'parked', 'unreadable', 'coverage_lost', 'unenforceable', 'queued_alias'
    )),
    message_id uuid not null unique default gen_random_uuid(),
    detail text not null default '',
    recipient jsonb,
    created_at timestamptz not null default now(),
    delivered_at timestamptz,
    ended_at timestamptz,
    ended_reason text,
    attempts integer not null default 0,
    last_error text,
    primary key (dependent, predecessor, relation_created_at, reason),
    check ((ended_at is null) = (ended_reason is null)),
    check (delivered_at is null or ended_at is null)
);
create index merge_order_attention_due on merge_order_attention (attempts, created_at, message_id)
    where delivered_at is null and ended_at is null;
