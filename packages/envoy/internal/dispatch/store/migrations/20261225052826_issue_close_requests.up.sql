-- The record of each verified close request (POST /api/v2/issues/{key}/close), by its caller's
-- request_id, so every repeat of the id is answered the first answer and writes nothing more.
--
--   issue_close_requests  one row per issue and request_id: the expected_revision and the actor
--                         (kind and id) the request named, its outcome (closed, already_closed or
--                         refused), the refusal's code (null for any other outcome) and reason, the
--                         issue's revision the answer left or was refused at, when it was answered,
--                         and the open children a refusal for them found, each {key, project}. The
--                         reason names only the issues the caller may read and counts the rest; a
--                         read by another reader names the children from children by its own sight.
--
-- The route writes a row under the issue's owner lock, in the transaction of the close it
-- records, so a close and its record land together or neither does. A repeat of a request_id
-- that names another expected_revision or actor is refused and writes no row.
--
-- A new table that the release before neither reads nor writes, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
create table issue_close_requests (
    issue_key text not null references issues (key) on delete cascade,
    request_id uuid not null,
    expected_revision bigint not null,
    actor jsonb not null,
    outcome text not null,
    code text,
    reason text not null,
    revision bigint not null,
    answered_at timestamptz not null default clock_timestamp(),
    children jsonb not null default '[]',
    primary key (issue_key, request_id)
);

create index issue_close_requests_newest on issue_close_requests (issue_key, answered_at desc);
