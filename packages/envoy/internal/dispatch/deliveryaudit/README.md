# Comment delivery audit

Two read-only psql scripts that answer whether a person's Dispatch comments reached the agent
sessions they were owed to (sjawhar/legion#2366):

- `comments.sql` lists every comment a person (an author of kind `user`) created in a time window,
  ask-thread replies included, with each agent session or role the comment was owed or was
  addressed to: one row per (comment, target). Its output, `comments.csv`, is the input of
  `tq receipts` (example-org/deployment `transcript-store/`).
- `trace.sql` shows everything Dispatch recorded about one comment's delivery. Its
  `transaction_events` rows give each event's `published_destinations`, the destinations recorded as
  reached when the outbox published it, and `refused_destinations`, the subjects it could not send
  to, each with its reason.
  For a direct post, which belongs to one agent session and to no issue or document, `error` and
  `resolve_error` are empty: a session's error report is a text of that conversation. `comments.sql`
  lists no direct post.

Delivery values come from `event_delivery`, which selects the keyed state row when present and the legacy event columns during seeding.
The output columns stay the same across rollout phases.

Neither script writes. Each run below is one read-only transaction anyway, so a mistake cannot
write. `envoy-dispatch delivery-audit` runs the scripts this binary embeds; psql runs the files
here, and `-q` keeps psql's `SET` line out of the CSV. Each script opens with
`set local statement_timeout = 0`, which holds only inside that one transaction
(`--single-transaction`), and `-q` keeps its `SET` tag out of the output too. Both write the same
bytes: the subcommand binds each psql variable as a parameter and writes each result as
`psql --csv` does (`deliveryaudit.go`, `Run`). The package's test (`deliveryaudit_test.go`) runs
the subcommand's runner over records the real API handlers and outbox wrote, and holds its CSV to
the bytes psql wrote (`testdata/psql-csv.csv`). `statement_timeout_test.go` holds each script to
answer past the role's default, and its output to what psql wrote for it
(`testdata/comments-psql.csv`, `testdata/trace-psql.csv`).

## Running

With the subcommand, from the image or a build of `packages/envoy/cmd/dispatch`, `DATABASE_URL`
naming the database:

```bash
envoy-dispatch delivery-audit comments \
  --from 2026-10-01T00:00:00Z --to 2026-11-01T00:00:00Z > comments.csv

envoy-dispatch delivery-audit trace --comment <comment uuid> > trace.csv
```

It migrates nothing and holds one connection. It exits 2 on a usage error (`--help` prints the
usage), and 1 when `DATABASE_URL` is missing or the database cannot be reached or read, saying why
on stderr with no password.

With psql, from this directory. A psql runner, example-org/deployment's
`transcript-store/comment-delivery/run.sh` included, must pass `-q`, as these commands do: without
it, each script's `set local statement_timeout = 0` writes a leading `SET` line into the output.

```bash
psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv \
  -c 'SET TRANSACTION READ ONLY' \
  -v from=2026-10-01T00:00:00Z -v to=2026-11-01T00:00:00Z \
  -f comments.sql > comments.csv

psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv \
  -c 'SET TRANSACTION READ ONLY' \
  -v comment=<comment uuid> \
  -f trace.sql > trace.csv
```

`from` and `to` are timestamps with a time zone; the subcommand takes each as an RFC 3339 time and
refuses a `--from` that is not before `--to`. The window is half-open: a comment created at
`from` is in it, and one created at `to` is not. Every timestamp the scripts print is UTC, in the
form `2026-10-27T04:59:37.551758Z`.

`trace.sql` runs five selects. psql, and the subcommand, print each one's header and rows in turn,
and the first column of each, `section`, names the result: `transaction_events`,
`comment_mentions`, `comment_deliveries`, `issue_state` and `thread`.

## `comments.csv` columns

The columns, in this order, are a contract that other scripts consume. `tq receipts` (example-org/deployment `transcript-store/`)
reads `comment_id`, `event_id`, `published_at`, `target`, `mention_session_id`,
`mention_envelope_ids`, `mention_btw_reply_id` and `mention_modes` by name. The other columns are
for `report.ts` (`scripts/dispatch/comment-delivery/`) and for people.

| Column | Meaning |
| --- | --- |
| `comment_id` | The comment's id. |
| `event_id` | The id of the comment's `comment.created` event. Empty when the comment has none. |
| `owner` | What the comment is on: the issue key, or `<project>/<artifact slug>` for a comment on a project document. |
| `created_at` | When the comment was created. |
| `published_at` | When the outbox published the comment's event. Empty while it is unpublished. |
| `author` | The person, as the comment stores them (`author.id`, the login). |
| `shape` | `ask_thread`: a reply on an ask's thread. `reply`: a reply in a comment thread. `anchored`: a new comment on a passage of a document. `conversation`: any other new comment. |
| `reopened` | `true` when the comment's own transaction reopened its resolved thread, that is, when it also wrote `comment.reopened` for the thread's root. That event has the same owner and the same `created_at`, and it comes one sequence number before. Otherwise `false`. |
| `target` | A target the comment was owed or addressed to: `session:<id>` or `role:<token>`. Empty on the one row of a comment that has no target. (`comment_id`, `target`) is unique. |
| `owed_reasons` | Why the comment was owed to the target: `route`, `claimant`, `follower`, `asker` and `mention`, sorted and joined with `;`. `addressed-only` when the target is addressed and none of those reasons holds for it. Empty when `target` is empty. |
| `addressed` | `true` when a subject in the event's `published_destinations` names the target, and otherwise `false`. A copy can be sent and not be there. `trace.sql` shows whether the outbox recorded a permanent refusal, with its reason. |
| `mention_session_id` | When a mention named this target: the session the mention names (`comment_mentions.resolved_session_id`), or, for a role mention whose `resolved_session_id` is null, the session named by the newest of its delivery attempts that names one (`comment_deliveries.session_id`). Empty when no mention named the target, or when no attempt resolved to a session Envoy knows. |
| `mention_envelope_ids` | When a mention named this target: the envelope id of each of its delivery attempts, by attempt number, joined with `,`. The envelope id is the id the Envoy listener minted when it accepted the send. An attempt that has none (it failed, it is pending, or the stream already held the message) is an empty element, so this column always has one element per element of `mention_modes`: `,abc` means attempt 1 has no envelope id and attempt 2 has `abc`. Empty when no mention named the target. |
| `mention_btw_reply_id` | The `reply_id` of the newest `btw` attempt that has one: the comment the session's side turn posted as its answer. Empty when there is none. |
| `mention_modes` | When a mention named this target: the delivery mode (`btw`, `aside` or `steer`) of each of its attempts, by attempt number, joined with `,`, in the same order as `mention_envelope_ids`. Empty when no mention named the target. |
| `mention_state` | The state of the newest attempt: `pending` (Dispatch has not settled it yet), `sent` (the Envoy listener handed the mention to the session, which was running), `queued` (with a session in `mention_attempt_session_id`: the listener took the mention and stored it for the session, which it knows and which was not running, and the session reads it when it runs again, within the 72 hours the stream keeps it; with an empty `mention_attempt_session_id`, on a `role:` target: Dispatch published the mention for the role's first holder, and the listener keeps it on the role's kept lane for the first session that holds the role live, within one hour) or `failed`. Empty when no mention named the target. |
| `mention_error` | That attempt's error, or its resolve error when it has no error. Otherwise empty. |
| `route_used` | The issue's route at the time, as Dispatch stores it (`role:<name>` or `session:<id>`). Empty when the issue had no route, or when the comment is on no issue. |
| `claim_used` | The issue's claimant at the time, as `<kind>:<id>`, such as `session:<id>` or `user:<login>`. Empty when the issue had no claim. |
| `route_source` | Where `route_used` and `claim_used` were read. When both came from one `issue.*` event, this is that event's sequence number. When they came from different events, it is `<route seq>;claim=<claim seq>`. Either part is `issues-row` when no event carried that value and the `issues` row was read instead. Empty when the comment is on no issue. |
| `mention_attempt_session_id` | When a mention named this target: the session the newest attempt names (`comment_deliveries.session_id` of the highest attempt), the one Dispatch resolved for that attempt and its receipt names. Empty when no mention named the target, and when that attempt names no session, as an attempt Dispatch published for a role's first holder does. It can differ from `mention_session_id`, which is read when the comment was created: a later attempt can go to another session, or be kept for a role whose holder has left. The column is last so that every column before it keeps its place. |

`psql --csv`, and the subcommand, put a value that holds a comma in double quotes, for example
`"steer,btw"`.

A comment with no target has exactly one row, with `target` empty. Rows are ordered by
`created_at`, then `comment_id`, then `target`.
