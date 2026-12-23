-- 20261121043859_request_key_steps.up.sql
-- replaces: 20261121043859_request_key_steps.up.sql sha256:beebf38bfd996e63633edb8d3f94b87b06ef8dafb6819af8265e534fcd23d116
--
-- INFRA-4731: each committed step's entry of a keyed status change (POST
-- /api/v1/issues/{key}/status-change), in the order the steps committed, beside its request key's
-- recovery point. The point's head stays on the key's row (request_keys.recovery): the ids of the
-- events the steps appended on the issue the call names, the ids of the asks its close withdrew,
-- and the mark that every step ran with the answer's issue. Each step that writes adds its rows
-- here in its own transaction, in the statement that adds to the head, right after the step's
-- write phase (api's writeIssue, through docs.Ledger.AfterWrites), and every reader of the point
-- reads the rows back under its changed and moved members (api's recoveryPointRead), so a repeat
-- answers each entry's issue as its step's write answered it rather than as it stands then, and
-- its comment on the issue the call names lists what the steps before it changed. A row goes with
-- its key through the cascade: when the sweep deletes keys past their window (sweepRequestKeys),
-- and when a claim finds its key past its window (claimRequestKey). The release of a key that
-- committed nothing never removes one, since a key that holds step rows holds a point.
--
--   id                the order the steps committed in, which the readers aggregate by, and with
--                     the key the row's primary key.
--   login             whose key it is, as request_keys names it.
--   idempotency_key   the key, as request_keys names it.
--   entry             the step's entry as the route answers it: the issue's key, its status and
--                     parent after the step, its last_seq before the step, and the issue as the
--                     step's write answered it (api's statusChangeEntry).
--   moved             what the step of an option changed, which the comment on the issue the call
--                     names lists: the issue's key, the option, and the status the step moved it
--                     from and to, none for an unlink (api's statusChangeMove). Null for the named
--                     issue's own step, which no option makes.
--
-- A table of its own rather than a member of the head: each step adds its own rows (its entry,
-- and one for each closed issue its reopen moved that the caller's credential covers), where
-- rewriting a growing jsonb value at every step costs the square of the steps. The primary key
-- leads with the
-- key and ends with id, so it serves both of the table's reads with no index beside it: every
-- reader's aggregate of one key's rows in id order, and the cascade's delete of one key's rows.
--
-- A new table nothing before this release names. The foreign key holds request_keys in SHARE ROW
-- EXCLUSIVE for the short transaction of the migration, so a keyed request's claim waits behind
-- it while a read does not; otherwise nothing existing is read or rewritten. The release before
-- this one neither reads nor writes the table, so the two roll side by side
-- (`internal/dispatch/store/README.md`). The table starts empty; rolling back past it is an image rollback alone.
-- The identifier is the UTC moment this file was created, as every migration past the numbered
-- series is named.
-- replaces: 20261121043859_request_key_steps.up.sql sha256:e7b60a5712caf50541651547f5a37eedc87820212163ba8e22b70046f6d112d3
-- replaces: 20261121043859_request_key_steps.up.sql sha256:ae21e344daa889f1f46abb82ae99a237c2f1e902d4ab46b6cfa4d20d9af3cc35
create table request_key_steps (
    id bigint generated always as identity,
    login text not null,
    idempotency_key text not null,
    entry jsonb not null,
    moved jsonb,
    primary key (login, idempotency_key, id),
    foreign key (login, idempotency_key) references request_keys (login, idempotency_key) on delete cascade
);
