# Dispatch scripts

## Ask census

`ask-census.ts` reproduces the question and approval-request counting used for LEGION-470. It
reads every issue updated since the window opened and each issue's asks, then every page of the
events of each issue that carries an approval ask, whenever that ask was opened. Eight issues are
read at a time, each through its own Dispatch client, so each issue's reads get the client's
60-second deadline (`DISPATCH_TOOL_DEADLINE_MS`) to themselves and a run may take as long as it
needs.

```bash
bun scripts/dispatch/ask-census.ts \
  --from 2026-10-01T03:40:00Z \
  --to 2026-10-02T02:10:00Z \
  --project ACME \
  --project LEGION
```

`--project` is required and repeats: name each Dispatch project the census reads.

The script resolves Dispatch as every command does, with `sessionDispatchSettings`
(`packages/envoy-client/src/session-settings.ts`) over the envoy.json harness `command` reads: the
file `ENVOY_CONFIG_FILE` names, else the omp profile's or `CLAUDE_CONFIG_DIR`'s (only under
`CLAUDE_CODE_CHILD_SESSION=1`, as in a Claude Code shell), else `~/.config/legion/envoy.json`: the
URL from `DISPATCH_URL`, else `dispatch.serverUrl` with `dispatch.enabled`; the token from
`DISPATCH_TOKEN_FILE`, else `DISPATCH_TOKEN`, else `dispatch.token`. A checkout's
`.opencode/envoy.json`, which is not read, is named on stderr with its rename while the checkout
has no `.envoy/envoy.json`. With Dispatch off it stops with `Dispatch is not configured: <notice>`,
the notice saying which file and why, or `dispatch config: <error>`. It prints total asks, ask
blocks, standalone question asks, approval requests, per-issue counts, approval rounds, every
standalone question with a blank `code` column, and a per-session table.

A session still running an old plugin can be removed from the measurement with a repeated
`--exclude-session <id>`. The summary prints how many asks were excluded.

`--json` prints the same numbers as one JSON object on stdout and nothing else — the ask totals,
the per-issue counts, the approval rounds, the coded standalone questions, the coding totals, the
excluded-ask count and the per-session rows — so one day's numbers can be compared with another's.

Classify each standalone question in a CSV passed with `--codes`:

```text
# ask-id,code
4d0b86f4-6a98-4199-b91d-45830f6a1d1b,design
34edccbb-4b4e-4e7d-9d81-2fa7d8e4198b,to-do
```

The allowed codes are `to-do`, `design`, `may-I-proceed`, and `operations`. A `to-do` needs an
action or permission only a human can complete. `design` is a decision about the issue document.
`may-I-proceed` asks permission for work already requested. `operations` is a people or operations
decision with no design document. The script reports uncoded standalone questions separately.

For every document with approval activity in the window, **Approval rounds** shows Inbox rows,
arrivals, and human turns. An arrival is the request reaching the human's Inbox: each `ask.opened`,
and each `ask.handed_back`. An `ask.edited` only rewords a request (a move to a new version, a new
summary) and never arrives; a hand-back with a new summary is an `ask.edited` followed by its
`ask.handed_back`, one arrival. Before #1671, when an approval request began following its
document's versions, a request made again opened a new row, so there each arrival is an
`ask.opened`. A human turn is an answer to the request or a reply in its thread,
and, from the round's first request on, an answer or reply on an ask block in the document
the request names: a choice the human raises while the request is open becomes such a block, and
the hand-back after its answer responds to that turn. A round with more arrivals than human turns
plus one is flagged.

## Cross-project basis census

`cross-project-basis-census.ts` reads two lists for the named projects from Dispatch's event log.
The first is each spec-approval ask on a root whose chain, read up to its first issue of another
project, reaches an issue whose spec held a person's approval of its latest version when the ask
opened: a person was asked to approve a design that an approved issue of another project already
held. The second is each design gate step that an ancestor of another project opened: each
comment or message whose first line is exactly `Design gate opened on an ancestor's approval.` and
whose line `- The ancestor is KEY.` names an issue of another project than the one the post is on.
That post is the daemon's `basisOpenedMessage` (`packages/daemon/internal/workflow/gate_basis.go`),
a comment, or a message from a daemon before comments,
and its first spec reference is the root's own, so the census reads the ancestor from that line.

```bash
bun run census:cross-project-basis \
  --project LEGION \
  --project ACME \
  --from 2026-11-07T00:00:00Z \
  --to 2026-11-21T00:00:00Z \
  --pair LEGION-12=ACME-6
```

`--project` is required and repeats: the asks, comments and messages on the issues of each named
project are counted. The census reads them as Dispatch's events state them:

- A spec-approval ask is the first `ask.opened` of an approval request whose document is the
  issue's primary document, the `primary_artifact_id` its issue events name. The first is decided
  from the ask's whole history before the window applies: Dispatch appends another `ask.opened`
  when it restores an ask on an issue that reopens, so an ask first opened before `--from` and
  restored in the window is not counted, in the lists or in a `--pair` reading.
- A root is an issue whose every ancestor of its own project is `done`, read up its `parent` chain
  as the issue events left each issue when the ask opened. The read ends at the first ancestor of
  another project.
- A spec holds a person's approval of its latest version when its newest review
  (`artifact.approved` or `artifact.changes_requested`) is an approval by an actor of kind `user`
  of its latest version: the highest version an `artifact.version` named by then, or 1, the
  version a spec is made at with its issue, which no event names. This is the check the daemon's
  `register_gate` makes of a basis.

Without `--events-file`, `--from` and `--to` are both required. The script first finds the id of
the log's last event, by a doubling and then a halving search of `GET /api/v1/events/log` one event
a read, as the route takes only `after` and `limit`. It then pages the route from the log's first
event through that id, 1,000 events a page, and keeps each event whose `created_at` is at or after
`--from` and before `--to`. It reads every page because ids and times are not in one order:
Dispatch stamps an event with its transaction's start, and a transaction that started earlier can
append later, so no event's time says where the window's other events lie. The cost is that a live
census reads the whole event log once, whatever the window. The asks, comments and messages counted are
the window's. The chains, the approvals they are read against and each ask's first opening are
each issue's whole history (`GET /api/v1/issues/{key}/events`), read for each ask's issue and for
each issue its chain reaches, eight issues at a time, so a parent set, an approval given or an ask
opened before the window is read as it stood. Dispatch is resolved as for the ask census above.

`--events-file PATH` reads a saved log instead, one event to a line as the event log route serves
it, such as the `dispatch-events.jsonl` an end-to-end run keeps. `--from` and `--to`, when given,
only narrow the asks, comments and messages counted; the whole file is read for the chains, the
approvals and each ask's first opening. A chain that reaches an issue the log holds no issue event
of stops the run and names the issue, in both modes.

`--pair ROOT=ANCESTOR` repeats. For each pair it prints every spec-approval ask on the root in the
window: whether the ancestor was on the root's chain, the ancestor spec's latest version and newest
review when the ask opened, and the answer or the closing the log holds for the ask. Then it prints
each opening on the root that names the ancestor. So a reading can say, for each named root,
whether its gate opened on the other project's approval and, where it did not, what the
ancestor's spec held.

`--json` prints `{asks, openings, pairs}` as one JSON object on stdout and nothing else.

## Display read census

`display-read-census.ts` reads every stored text of a Dispatch deployment through its API and
asks, text by text, whether Go's display read (`pmdoc.ReadForDisplay`) says what the browser's own
engine says. The recipe it follows is in
`docs/solutions/envoy/a-change-to-how-dispatch-reads-stored-markdown-censuses-every-stored-version-and-rewrites-the-hits-before-the-merge-INFRA-172.md`.

```bash
bun run census:display-read --fetch-only   # hours: read production
bun run census:display-read --no-fetch      # minutes: class what was read
bun run census:display-read --no-fetch --json
```

It reads comments, the messages on issues, each ask's question, option labels and descriptions,
answer text and resolution reason, each document's approval reason, each architecture component's
prose, and every version of every document. Dispatch is resolved as for the ask census, with
`sessionDispatchSettings`, so it reads with the session's own agent token.

Three rules of the recipe are in the script and not negotiable: a version is read with
`GET /api/v1/artifacts/{id}/versions/{n}`, never `/text`, which renders the live tree again; each
project's issues come from one unpaged `GET /api/v1/issues?project=`, because offset paging
repeats and skips issues while others write; and a network failure or a 5xx is retried. It sends
**at most five requests a second**, eight in flight, so a pass over a deployment of some three
thousand issues takes between one and a half and two hours.

The corpus is written under `$TMPDIR` (`--work`, `--corpus`) and **is never committed**: it is
production's prose. It doubles as the resume file. Each unit of work - one list, one version - is
appended as one JSONL line as it lands, and a pass started again skips every unit already in it,
so an outage an hour in costs the hour and not the pass.

The census never decodes as JSON a version the route answers as an attachment (a stored file's
bytes), whatever the bytes spell: it records the version with no text and `"served":"file"`. A
version read as JSON records `"served":"markdown"`, and a version whose read failed records
neither, with its error and no text. A version unit with a text and no `served` may hold a stored
file's bytes as its text, which nothing in the text tells apart. The next run that fetches reads
each such unit again and keeps every other unit, an empty version and a failed read among them.
No run reads the texts of a corpus that still holds one (`--no-fetch`, the classing after a
fetch, `--check-no-stored-text`): it stops and names how many there are.

Both readings come from the readers themselves, through the pmdoc differential's harnesses
(`packages/envoy/internal/dispatch/pmdoc/gen/differential.ts` and that package's
`TestDifferentialDump`): a document version is held to the editing engine in `DisplayVersion`, and
every other stored text to the read-only engine in `DisplayLatest`, which is the pairing the
differential's own cross-reader gates use. Trees are compared with their block ids ignored.

Classing is the long half of a run - hours over a hundred thousand texts on two cores, where
reading them takes one - so it is done once. Every text classed is appended to `verdicts.jsonl`
in the work directory, each run reads only the texts no run has classed, and the readings of each
such batch stay in a `batch-<time>/` directory of their own. A pass over a corpus that grew by a
quarter therefore costs a quarter of the classing. Delete `verdicts.jsonl` to class them all
again, which is what a change to either reader, or to the classes, calls for; the batch
directories hold the readings and can be deleted whenever the disk is wanted back.

Each text falls in one class, defined in the script's opening comment: **the two agree**, **format
differs** (one visible text, two trees), **the browser lost text** (the browser's visible text is
Go's with characters deleted), **Go loses text** (the other way round, which must never happen),
**the text differs both ways**, **the browser cannot read it** (the engine threw) and **Go cannot
read it**. A *group* is where the text is stored. The report gives every class, its split by
group, every group's total, the requests the pass made and how long it took.

`--check-no-stored-text FILE...` is the guard that keeps production's words out of the repository.
It refuses a file that holds, run together with its whitespace collapsed, the first 64 characters
of any paragraph of any text the census read, and names the text it came from; it exits 1 on a hit
and 0 on none. It reads the corpus and nothing else, so it needs a pass to have been run.

## Comment delivery

`comment-delivery/report.ts` answers which comments people wrote in Dispatch reached no agent
session, and why (sjawhar/legion#2366). The run has three steps. Every step only reads.

1. `comments.sql` reads Dispatch's database and writes `comments.csv`: every comment that a person
   wrote in the window, one row for each session or role that the comment was owed or sent to (a
   pair). `trace.sql` writes Dispatch's whole record of one comment. Both are in
   `packages/envoy/internal/dispatch/deliveryaudit/`. Its `README.md` gives their columns. psql
   runs them, or `envoy-dispatch delivery-audit`, which embeds them and writes the same bytes.
2. `tq receipts` (in example-org/deployment `transcript-store/`) reads
   `comments.csv` and the transcript store. It writes `receipts.tsv`, one status for each pair,
   and `receipts-counts.txt`, its counts. It owns this report's transcript rules: which transcript
   row is a receipt of a comment, which sessions count as the pair's session, and each pair's
   status. Only a row of Oh My Pi is a receipt, so a pair of a Claude Code or Codex session that
   the store holds is `not_received`, unless a mention went to it as a BTW.
3. `report.ts` reads the three files and writes one markdown document and one TSV file of the
   document's pairs.

example-org/deployment's `transcript-store/comment-delivery/run.sh` does steps 1 and 2 on a dev box, which
reaches both Dispatch's database and the transcript store.

### The run

Use one window for both steps. That run chooses `TO`. Both times are UTC, in the form
`2026-10-01T00:00:00Z`. Each psql run is one read-only transaction, so a mistake cannot write, and
`-q` keeps psql's `SET` line out of the CSV. Each script opens with
`set local statement_timeout = 0`, which holds only inside that one transaction
(`--single-transaction`), and `-q` keeps its `SET` tag out of the output too. The subcommand's runs
are each one read-only transaction too, on the database `DATABASE_URL` names, and its output is
psql's byte for byte. A psql runner, example-org/deployment's runner included, must pass `-q`, as
the commands below do: without it, each script's `set local statement_timeout = 0` writes a
leading `SET` line into the output.

```bash
FROM=2026-10-01T00:00:00Z
TO=2026-10-27T05:00:00Z

# 1. Dispatch: every person's comment in the window, one row per pair.
psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv \
  -c 'SET TRANSACTION READ ONLY' \
  -v from="$FROM" -v to="$TO" \
  -f packages/envoy/internal/dispatch/deliveryaudit/comments.sql > comments.csv
# Or, with the subcommand of the envoy-dispatch image or a build of packages/envoy/cmd/dispatch:
envoy-dispatch delivery-audit comments --from "$FROM" --to "$TO" > comments.csv

# Optional: Dispatch's whole record of one comment, once for each comment to show.
psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv \
  -c 'SET TRANSACTION READ ONLY' \
  -v comment=03207432-749f-4211-9607-e378dc636807 \
  -f packages/envoy/internal/dispatch/deliveryaudit/trace.sql > trace-03207432.csv
# Or:
envoy-dispatch delivery-audit trace --comment 03207432-749f-4211-9607-e378dc636807 > trace-03207432.csv

# 2. The transcript store (example-org/deployment transcript-store/): receipts.tsv on stdout, the counts on stderr.
tq receipts --comments comments.csv --from "$FROM" > receipts.tsv 2> receipts-counts.txt

# 3. The document, and the TSV file of its pairs.
bun scripts/dispatch/comment-delivery/report.ts \
  --comments comments.csv --receipts receipts.tsv --counts receipts-counts.txt \
  --findings findings-bet-15.md --trace trace-03207432.csv \
  --pairs human-comment-delivery-2026-10-pairs.tsv > human-comment-delivery-2026-10.md
```

`--pairs` is required. `report.ts` writes the rows of the pairs to that file, and not to the
document, because Dispatch refuses a Markdown document with too many elements; upload the file as
an artifact beside the document. The file is TSV with a header line and one row for each pair, in
the order of the document's comments. Its columns are `comment_id`, `target`, `owed_because`,
`sent_by_the_outbox`, `mention_attempts`, `checked_session`, `status`, `class` and `cause`. A
backslash, a tab, a carriage return and a newline in a value are written as `\\`, `\t`, `\r` and
`\n`. The document's "Each pair" section gives the file's base name and its number of rows.

`--findings` and `--trace` can each be given more than one time. The document holds each findings
file whole, as Markdown, in the order given, in its "Findings" section after the table of causes
and their fixes. Start the headings of a findings file at `###`, because the section is a `##`
heading. The document holds each trace file whole, in a code block under the file's name, in the
order given. The same files give the same document and the same pairs file, byte for byte.

`report.ts` reads `receipts-counts.txt` as exactly these 15 lines, in this order. Each line is a
key, a tab and a value, with no header. `from` and `to` are UTC times in the form
`2026-10-01T00:00:00Z`. Every other value is a plain integer. The file ends with a newline.

```text
from	<UTC time>
to	<UTC time>
listed_pairs	<N>
received	<N>
not_received	<N>
unknown	<N>
unknown_session_not_in_store	<N>
unknown_role	<N>
unknown_btw	<N>
unlisted_rows	<N>
comments	<N>
comments_with_receipt	<N>
comments_without_receipt	<N>
empty_target_pairs	<N>
rows_without_id	<N>
```

The document gives `from` and `to` as its window. `report.ts` counts each number again from
`comments.csv` and `receipts.tsv`, and it checks these rules:

- `listed_pairs` = `received` + `not_received` + `unknown`, the listed rows of `receipts.tsv`.
- `unknown` = `unknown_session_not_in_store` + `unknown_role` + `unknown_btw`.
- `unlisted_rows` is the number of rows of `receipts.tsv` with `listed` `false`.
- `comments` = `comments_with_receipt` + `comments_without_receipt`: the distinct `comment_id`s
  of `comments.csv`, also those of a comment with no target. A comment "with receipt" has a row
  in `receipts.tsv`, listed or unlisted, with the status `received`. Its evidence can be
  `transcript` or `btw_reply:<id>`.
- `empty_target_pairs` is the number of rows of `comments.csv` with no target. Such a row has no
  row in `receipts.tsv`, so `listed_pairs` = the rows of `comments.csv` - `empty_target_pairs`.
- `rows_without_id` is 0. It counts the rows of a person's comment in the transcripts from which
  `tq receipts` read no id. When it is not 0, `receipts.tsv` can miss receipts.

`receipts.tsv` has its rows sorted by `comment_id`, then `listed` (`true` first), then `target`.
`listed` is `true` or `false`. A time is in the form `2026-10-20T04:00:01.000Z`, or empty. An
unlisted row has the target `session:<base session id>`: the id of the session that its forks
come from. Its `checked_session` can be empty.

### Classes

A pair is judged from its status in `receipts.tsv`:

- `received`: delivered. The evidence is `transcript` (a transcript has the comment), or
  `btw_reply:<id>` (the session's BTW side turn posted that reply to the comment).
- `unknown`: unknown, with the reason that `tq receipts` gives.
- `not_received`: not delivered, with the first cause that applies, in this order:
  1. `never-published`: Dispatch's outbox never published the comment's event.
  2. `not-addressed:<rule>`: the pair was owed the comment, the outbox did not send it to the
     pair (`addressed` is `false`), and no delivery of a mention to the pair was sent, queued or
     failed. The rule says why the pair was owed it: `claimant`, `route`, `follower`, `asker` or
     `mention`, joined with `+`.
  3. `mention-failed:<error>`: the newest attempt of a mention to the pair failed. The error is
     `session-not-live`, `receipt-timeout` or `other`.
  4. `mention-queued`: the newest attempt of a mention to the pair is `queued`, and the pair is a
     session or that attempt names one (`mention_attempt_session_id`). The Envoy listener took the
     mention and stored it for the session, which it knows and which was not running; the session
     reads it when it runs again, within the 72 hours the stream keeps it. `mention-kept`: the
     newest attempt of a mention to the pair is `queued` and names no session, and the pair is a
     role. Dispatch published the mention for the role's first holder, and the listener keeps it
     on the role's kept lane for the first session that holds the role live, within one hour; when
     no session takes it, Dispatch records the attempt `failed`, and a person can retry it. The
     session that the mention resolved to when the comment was created (`mention_session_id`)
     does not decide either: a later attempt can name another session, or none.
  5. `not-running`: the comment's `published_at` is not between the session's
     `target_started_at` and `target_ended_at`. These are the transcript store's recorded start
     and end of the session's transcript file, not the times that the session's process was up.
     An empty `target_ended_at` means that the store records no end for the file.
  6. `running-no-row`: any other `not_received` pair. Dispatch sent the comment to the session
     within the store's recorded start and end of the session's file, and the transcript does
     not have it. The process can still have been down inside that span; the loss is in the last
     hop or in the plugin.

`report.ts` puts each comment in one class. It checks the classes in this order and uses the
first that applies:

1. **Delivered.** A row of the comment in `receipts.tsv` has the status `received`. The row can be
   a pair or an unlisted row. An unlisted row is a session that took the comment in and is not a
   pair's session or a session forked from one.
2. **Not delivered, `never-published`.** Dispatch's outbox never published the event.
3. **Not delivered, `no-target`.** No session was owed the comment, and Dispatch sent it to no
   session or role.
4. **Unknown.** A pair of the comment is unknown. The document names each such pair and its
   reason.
5. **Not delivered, with one cause.** The first cause of its pairs, in the order above.

### What unknown means

An unknown pair is one that the report cannot judge. The transcript store cannot show whether the
pair got the comment. The reason is one of these:

- `session_not_in_store`: the store does not hold the session. The store holds sessions of Oh My
  Pi, Claude Code and Codex, from the machines that it imports. It loads each machine on its own
  schedule, so a session newer than its machine's last load is not in it yet.
- `role`: the pair is a role, and no mention of the role resolved to a session. No session's
  transcript can show the receipt.
- `btw`: Dispatch delivered a mention as a BTW, and has no reply from the side turn. A BTW side
  turn adds nothing to the transcript.

An unknown is never counted as delivered or as not delivered.

### The document and its refusals

The document gives the counts of comments and of pairs with the identity
`total = delivered + not delivered by cause + unknown`. `CAUSES` in `classes.ts` maps each cause to
its fix. The document has a row for each comment, the pairs file has a row for each pair, and the
document lists the unlisted rows. No session was owed a comment with the cause `no-target`; give
the cause of each such comment in a findings file.

The document writes each value that it copies from its input (an owner, an author, a target, an
evidence, a receipt's place, a file name) as a code span, so that a Markdown editor does not make
an e-mail address or a URL in it a link and the uploaded document stays byte for byte the one a
re-run writes. A comment id of only hex digits and dashes stays bare. A findings file and a trace
go in as they are.

The report refuses its input (exit 1, each problem on stderr, nothing on stdout, no pairs file) in
these cases:

- A file that `--comments`, `--receipts`, `--counts`, `--findings` or `--trace` names cannot be
  read.
- A header is not the expected columns.
- A row repeats: the same `comment_id` and `target` in `comments.csv`, in two listed rows of
  `receipts.tsv`, or in two unlisted rows.
- The rows of `receipts.tsv` are not sorted. The report names the first row out of order.
- A pair of `comments.csv` has no listed row, or a listed row has no pair in `comments.csv`.
- A row of `receipts.tsv` names a comment that `comments.csv` does not hold, or an event that is
  not its comment's.
- A value is not one of its values: `listed`, `status`, `unknown_reason`, `evidence`, a time, an
  unlisted row's target, a mention mode or state. Or two values disagree: an `unknown` with no
  reason, a `received` with no evidence, a number of mention envelope ids that is not the number
  of mention modes.
- The rows of one comment in `comments.csv` disagree.
- A line of `receipts-counts.txt` is missing, extra, out of order or not in its form; a sum of
  its numbers is not true; a number in it is not the number that `report.ts` counts; or
  `rows_without_id` is not 0. The report names the line.

## Meaning search check

`meaning-search-check.ts` is a production check of Dispatch meaning search, and anyone can run it
again. A1 checks that a search answer was not degraded to keyword-only ranking.
A2 checks that a query sharing no word with its issue finds that issue in the top five. A3 reads
the coverage report: every item has a current vector from the expected model.

A1 and each A2 pair search up to 3 times, and stop at the first answer without a `degraded` field.
A search whose query embedding outlasts Dispatch's budget answers by keywords, marked
`degraded`; a healthy but slow deployment can answer one search that way. The check judges the
first answer without `degraded`, or the last answer where every attempt was degraded, and prints
how many searches it took as `attempts=<1-3>`. A1 fails when every attempt is degraded; A2
judges the last answer's position and lexemes even when every attempt is degraded.

```bash
bun scripts/dispatch/meaning-search-check.ts \
  --a1-query 'meaning search' \
  --pair 'KEY=QUERY' \
  --lexeme-database "$TMPDIR/pg/.s.PGSQL.5432" \
  --coverage --expect-model '<the identity the deploy configures>' \
  --coverage-wait 600
```

Each check runs only when its flags are given, and at least one must be. `--coverage` and
`--expect-model` go together, and `--coverage-wait` (seconds, default 600) only with them.
`--pair KEY=QUERY` repeats, one per pre-registered pair, and splits at the first `=`; the operator
gives each pair's key at run time. Dispatch is resolved as for the census
above (`sessionDispatchSettings` over the envoy.json `command` reads, `DISPATCH_URL` and
`DISPATCH_TOKEN_FILE` or `DISPATCH_TOKEN` first). With Dispatch off it prints
`unavailable: config` and exits 2; it never prints the resolution's notices, which name files.

- **Build**, always: `GET /healthz`, sent no token, read on 200 and on 503. It prints
  `build commit=<sha|null> schema=<n|null> ok=<true|false>`. Whether that commit carries a given
  merge is checked outside the script, with
  `gh api repos/cybermonklabs/legion/compare/<merge>...<commit> --jq .status` (`ahead` or `identical`).
  An unreadable `/healthz` makes the run unavailable.
- **A1** (`--a1-query`): `GET /api/v1/search?q=<query>` fails when its answer has a `degraded`
  field on every attempt, and passes when the first answer without one has at least one result:
  `A1 degraded=yes|no results=<n> attempts=<1-3> pass|fail`. An empty answer without `degraded`
  prints `A1 degraded=no results=0 attempts=<1-3> unavailable: no-results`. A query with no
  indexable word gets an empty answer without the embedder being tried, so an empty answer proves
  nothing.
- **A2** (`--pair`): the issue's lexemes and the query's lexemes come from Postgres (below), and
  `shared` counts the query's distinct lexemes that the issue's row also holds. Then
  `GET /api/v1/search?q=<query>&limit=5`, with nothing else, gives `position`: where the issue's
  own row (kind `issue`, owned by the issue) stands among the first five results of the judged
  answer. A document, comment, ask or message the issue owns never counts. A pair passes when
  `shared=0` and the row is at position 1 to 5, and fails otherwise. Without `--lexeme-database`,
  or when the database fails, it prints `shared=unchecked` and is unavailable. When the issue read
  fails, it prints
  `A2 <KEY> shared=unchecked position=<1-5|none> degraded=yes|no attempts=<1-3> unavailable: <category>`.
  Each pair prints
  `A2 <KEY> shared=<n|unchecked> position=<1-5|none> degraded=yes|no attempts=<1-3> <verdict>`,
  where `degraded=yes` says every attempt was degraded. When a search of the pair is unavailable
  it prints `A2 <KEY> unavailable: <category>`, with no shared and no position. A2 passes when any
  pair passes, is unavailable when none passes and any is unavailable, and fails otherwise.
- **A3** (`--coverage`): `GET /api/v1/search/coverage`. A report that departs from its shape is
  malformed: `identity` a string or null, `place` `bedrock`, `azure` or null, at least one kind,
  each kind named `^[a-z][a-z0-9_]{0,31}$`, and `items = current + lacking + failed` for `total`
  and each kind. The check takes whatever kinds the report lists. It passes when `identity` is
  exactly `--expect-model`, `total.items` is above 0, and `total.failed` and `total.lacking` are 0
  in one snapshot. A fresh write is embedded a few seconds later, so while lacking items are all
  that is wrong it reads again every 5 seconds within `--coverage-wait`. When the wait runs out it
  fails on the last snapshot, whose `oldest_lacking_s` tells a write in flight from a stall. It
  prints `A3 identity=match|mismatch place=<place|none>`, the counts, `reads=<n>` and the verdict,
  then the counts of each kind.

The last line is `result pass|fail|unavailable exit=<code>`. Exit 0: every check asked for passed.
Exit 1: a check failed and none was unavailable. Exit 2: a check was unavailable, or a usage
error. An unavailable check
(`unavailable: auth|refused|transport|malformed|not-found|no-results|lexeme-database`) is never a
pass. `refused` is a 4xx refusal other than 401, 403, 404, 408 or 429, for example a query longer
than search accepts. A 5xx, 408 or 429 can clear on its own, so it is `transport`.

Output is allowlisted on stdout and stderr alike: keys, kind names, positions, counts, the build
commit, match or mismatch, the place and the failure category. The script never prints a URL, the
token, a response body, an issue title, a query, the coverage identity (on Azure it holds the
endpoint host) or an exception's text. This repository is public, and a search result's link
carries the private host while an issue title can carry a private name.

### Lexeme database

`--lexeme-database` takes a Postgres URL (`postgres://` or `postgresql://`) or the path of a
server's `.s.PGSQL.5432` socket. Any Postgres 18 works, as production and CI run 18: the check uses only
the built-in `english` configuration, in one statement per pair with every value bound, and
reads or writes no table. The statement mirrors the issue row's vector
(`migrations/0088_issues_title_lexemes.up.sql`, with `search_text` from
`migrations/0056_search_text.up.sql`) and search's own `websearch_to_tsquery('english', q)`. A
throwaway PostgreSQL 18.6, the version production runs, that listens only on a unix socket in
`$TMPDIR/pg`, from zonky's pinned Linux x86-64 binaries on Maven Central. The block is safe to run
again, also from a second shell at the same time: it holds a lock while it works, prints the socket
path and starts nothing when a server answers on the socket, refuses when none answers but
`$TMPDIR/pg/data/postmaster.pid` is left, downloads the server only when `$TMPDIR/pg/server` is
absent, creates the cluster only when `$TMPDIR/pg/data` is absent, then starts it and prints the
socket path:

```bash
pg="$TMPDIR/pg" v=18.6.0 && mkdir -p "$pg" && (
  flock 9 && cd "$pg" || exit 1
  # Ask the socket, never pg_ctl status: each role of an issue pod has its own PID namespace, so
  # postmaster.pid names a process only in the role that started the server.
  if python3 -c 'import socket, sys; s = socket.socket(socket.AF_UNIX); s.settimeout(5); s.connect(sys.argv[1])' "$pg/.s.PGSQL.5432" 2>/dev/null; then
    echo "$pg/.s.PGSQL.5432"
    exit 0
  fi
  if [ -e data/postmaster.pid ]; then
    echo "no server answers on $pg, but data/postmaster.pid is left: stop the server from the shell that started it, or remove $pg" >&2
    exit 1
  fi
  if [ ! -d server ]; then
    rm -rf server.new &&
      curl -fsSL -o pg.jar "https://repo1.maven.org/maven2/io/zonky/test/postgres/embedded-postgres-binaries-linux-amd64/$v/embedded-postgres-binaries-linux-amd64-$v.jar" &&
      python3 -c 'import zipfile; zipfile.ZipFile("pg.jar").extract("postgres-linux-x86_64.txz")' &&
      python3 -c 'import lzma, tarfile; tarfile.open(fileobj=lzma.open("postgres-linux-x86_64.txz")).extractall("server.new", filter="data")' &&
      mv server.new server ||
      exit 1
  fi
  if [ ! -d data ]; then
    rm -rf data.new &&
      server/bin/initdb -D data.new -U postgres --auth=trust -E UTF8 -c listen_addresses= -c "unix_socket_directories=$pg" &&
      mv data.new data ||
      exit 1
  fi
  # 9>&-: the server must not inherit the lock, or every later run waits on it.
  server/bin/pg_ctl -D data -l pg.log start 9>&- || exit 1
  echo "$pg/.s.PGSQL.5432"
) 9>"$pg/setup.lock"
```

If a run fails, run `rm -rf "$TMPDIR/pg"` and run the block again.

Pass it as `--lexeme-database "$TMPDIR/pg/.s.PGSQL.5432"`; the check connects as `postgres` to the
`postgres` database. Stop it with `server/bin/pg_ctl -D data stop` from `$TMPDIR/pg`, only in the
shell that started it: `pg_ctl` signals the PID in `postmaster.pid`, which in any other role of an
issue pod is another process or none. When no server answers and the block refuses, remove
`$TMPDIR/pg` and run the block again.

### The pre-registered pairs

The pairs, each a query and the key of the issue it should find, are recorded on the deployment's
issue; the keys are given only at run time. The queries:

- watching a running bot, the screen keeps scrolling down whenever output arrives, so earlier
  lines are impossible to study
- language model vendor billing balance ran dry and automated code checks halted
- flowchart markup inside pages shows as raw text instead of a drawn picture

Each query was fixed before the deploy and matched nothing on production then. A2 is judged on
the issue's own row because its key and title are the only text Dispatch indexes for that row
(`migrations/0088_issues_title_lexemes.up.sql`), and each query shares no lexeme with them. Each
query does share lexemes with its issue's spec, so a hit on a document the issue owns would be a
keyword match, not meaning search.

## Cases of an older plugin

`older-plugin-cases.ts` counts the comments that Dispatch sent to an agent's session and that the
session was never shown, or was shown more than once, as can happen on an older plugin. It counts
one window of time. For a window after a release it also counts the last working day before the
release, so that the two can be compared. It reads Dispatch's database in read-only transactions
and the stored transcripts, and writes nothing.

It counts each comment on an issue or a document, and each message on an issue as a comment. A day
before the release gives the same count whether the database still keeps messages apart or the
release has already stored them as comments. Posts on no issue and no document, which are the direct
posts to a session and the copies of a broadcast, have numbers and lists of their own ("Direct posts
and broadcast copies", below).

### What the count needs

- `OLDER_PLUGIN_CASES_DATABASE_URL`: the URL of a read-only login to Dispatch's database that can
  read `comments`, `comment_mentions`, `comment_deliveries`, `messages`, `message_deliveries`,
  `delivery_intents` and `events`. It is read from the environment alone, so that it stands in no
  process list, and `tq` does not get it. The count reads six hours of comments at a time, each over
  a connection of its own. It reads all of them before the first transcript, so a password that lasts
  an hour is enough for a longer count. A query that passes the login's own time limit ends the count.
- `tq` on the `PATH`, which reads the transcript store.
- For a window after the release, the sessions of each hub, each a saved
  `GET /v1/sessions?include=unresponsive`: `--sessions-attached` from before the release, which is
  required, and `--sessions-now` from the time of the count, without which no session counts as
  live. Each repeats, one file for each hub.
- For direct posts, `--sessions-saved`: the same list, saved at any other time, such as once a day.
  It repeats too. The more often a list is saved, the fewer posts have a plugin that is not known.

### Run the count

```bash
# One working day before the release.
bun scripts/dispatch/older-plugin-cases.ts --release-at 2026-12-28T10:00:00Z --day 2026-12-25

# After the release, beside the last working day before it.
bun scripts/dispatch/older-plugin-cases.ts --release-at 2026-12-28T10:00:00Z \
  --from 2026-12-28T10:00:00Z --to 2026-12-30T00:00:00Z \
  --sessions-attached attached-hub-a.json --sessions-now now-hub-a.json \
  --sessions-saved 2026-12-28-hub-a.json --sessions-saved 2026-12-29-hub-a.json
```

`--release-at` is the time from which production runs the release. While that time is not known,
give any time at or after the end of the window. Days are in UTC, and a working day is one from
Monday to Friday; `--before-day` names another day to compare with, such as when that day was a
holiday. `--json` prints the numbers and every pair as one JSON object. `--counted-at` sets the
time of the count, which the report shows. A count after the release names case 2 among what it
cannot see where that time is at most 72 hours after the release.

To see that the count finds a missing card, put a `tq` of your own first on the `PATH`, which runs
the real one and leaves out each line that holds the id of one comment. The count then has no card
of that comment. Do not choose a reply to a question: its card holds no id of the comment. Do the same
with a direct post that was shown as a card, and the list of missed posts names it.

### Read the result

Each number is a pair of a comment and a session. With two windows it reads
`after the release / before it`. The windows differ in length and traffic, so compare each number
with its `Comments read`, the comments whose cards the count could look for.

A card is a row that a plugin writes for a delivery. It is matched by the id of the comment or of
its event, never by its words, so the output of `dispatch read` is no card. On Claude Code a card
is a prompt of the plugin, which can quote several messages that the agent has not read, or a row
in a turn. Claude Code can also show a card in a turn as an attachment, which the store does not
hold.

A card that a person pastes into a message is no card, so the count takes a card only from the place
where the plugin puts one. Codex marks no such place in two rows. In a row of its hook, the count
takes a card only before the first message of a person, since a later one can be pasted. A Codex
prompt that begins with a pasted card looks like the plugin's own, and counts as a card.

A missing card counts as lost only where the session wrote a row at most 72 hours after the send,
and then began a later turn or is live and in no turn. The stream keeps a message for 72 hours, so
a session that wrote nothing for longer could no longer get it, whatever its plugin. A send can
wait for hours, so its time is the one at which Dispatch recorded that it was sent. Where Dispatch
sent a comment to one session more than once, the last send counts, except on Claude Code, where the
comment is "Not seen" if any of the sends came during a turn.

| Finding | What the count takes for it |
| --- | --- |
| Lost | No card, not expired, and neither case 6 nor case 7 |
| Expired | No card, and the session's first stored row after the send came more than 72 hours after it. It counts here before it counts as lost, case 6 or case 7 |
| Case 6 | No card, on Oh My Pi or Claude Code, where another session of the same program, host and working directory had one, and that session ended before this one's next turn or, where this one had no later turn, is not live |
| Case 7 | No card of the session's own copy, where a mention of a role was sent to another session |
| Case 1 | A second card on Claude Code or Codex that meets no other case |
| Case 2 | A second card more than 72 hours after the last one |
| Case 3 | A card in a fork on Claude Code or Codex, where its parent had a card of the same version of the comment before the fork |
| Case 4 | A card after the card of a Retry |
| Case 5 | The card of a Retry, after an attempt in the same mode that is queued, or that failed with a cause that says it may have been delivered, where the session had the card of a mention before it or was sent no copy of its own |
| With the rules loaded | A second card, or none, in a session whose plugin registers `comment-once` |
| No case, No loss | An edit, any other Retry or repeat, a send that was refused, or a card under another id |
| To read again | No card, and the session is live, in a turn, and began no later turn after the send. If it did, the comment counts as lost |
| Not seen | No card, and the count cannot tell: no transcript is stored, Dispatch recorded no time of the send, the transcript has no row after the send, a turn of Claude Code ran at one of the sends, or the session is not live and had no later turn |

No plugin registers `comment-once` yet, so no session counts as one with the rules loaded.

"Not seen" is not zero losses. The last part of the report says how many sessions it holds and what
else the count cannot see. After a release, "Report at once" lists each comment that counts as
lost, case 6 or case 7, with its session. It leaves out a session whose program is not known or has
no plugin of ours. For a window before the release, only `--json` names the pairs.

### Direct posts and broadcast copies

This part of the report counts each direct post and each broadcast copy that Dispatch sent to a
session in the window. It lists each one that the session was not shown although it had a later turn,
each one that needs a reader, and each one that the session was shown more often than it was sent. A
list gives the post's id, its session, its program, its plugin and the time of the send, and never its
words. With two windows, the numbers are for both and the lists for the one after the release alone;
`--json` holds the posts of both. None of these posts is in the numbers of comments.

A post is shown by a card or by a turn. A card holds the id of the post. So does a turn that Claude
Code's prompt quotes, or that Codex's hook hands on. Any other turn holds only the person's words, so
the count compares a digest of them with the digest of the post, and takes a turn for the last post
with those words that has not been shown yet. No plugin shows a broadcast copy as a turn, so a copy is
matched by its id alone. The store masks a secret, so a turn whose words hold one does not match and
its post can count as missed.

The same words can also be typed in the session's own terminal, as a person does when an agent does
not react. So a turn that holds only the words shows the post for certain only until another turn has
begun after the send.

| Finding | What the count takes for it |
| --- | --- |
| Missed | No card and no turn, and the session began a later turn after one of the sends. The plugin is the one at that send; of two such sends, the one that reads comments |
| Perhaps missed | No card and no turn for certain. Only the same words came, after another turn began |
| Shown twice | More cards and turns than sends. A person's Retry is a send of its own |
| Perhaps shown twice | Shown, and the same words came again after another turn began, more often in all than it was sent |
| Expired, Not seen | As for a comment, but a session with no later turn is "Not seen" even where it is live, or worked on for long in the turn that ran at the send |

A Retry from after the window's end does not change the findings of the window: the count then takes
only what the session wrote before that Retry.

Left out are a typed command (a direct post that begins with `/`, or with `!` and a command), a post
that a Stop withdrew, one whose sends are all pending, queued or failed, and a `btw`. A `btw` runs as a
side question that leaves no row. With an answer it ran. With none it can have run, have been missed, or
have come late, when Oh My Pi shows it as a card and does not run it. The report does not tell these
apart: it gives their number beside that of the answered ones. A first `btw` with
no answer, sent since the release to a session that is not known to read comments, is not left out,
since an older plugin shows it as a card.

Since the release Dispatch sends a direct post as a comment. These plugins read such a comment and
have to show it: `pi-envoy` from 33.6.0, `claude-envoy` from 18.6.0 and `codex-envoy` from 18.6.0.
`PLUGINS` in `older-plugin-cases/session-lists.ts` holds the versions. So read the lists like this:

- **Missed on a plugin that reads comments:** each post is a fault to repair.
- **Missed on an older plugin:** the post is only counted, since such a plugin can miss it.
- **Missed, plugin not known:** each post can be a fault. Read it by hand.
- **Not certain:** the session had a later turn, but the count cannot tell what it was shown. These are
  "Perhaps missed", "Perhaps shown twice", "Expired" and "sent while a turn of Claude Code ran". Read
  each by hand.

The plugin of a session is the one in the hubs' lists, since the transcript store does not hold it. The
last time before the send at which a list saw the session (`last_seen`) counts, whichever of the three
options gave the list. "Plugin not known" are the posts for which no list tells it:

- No list saw the session before the send.
- A list saw an older plugin before the send, but the next list that saw the session after it shows no
  older one, or there is no such list: the plugin can have been updated in between. So a plugin counts
  as older only with a list from after the send too, such as that of `--sessions-now`.
- The version is that of a build from the repository, which has no release number: 16.12.1 for
  `pi-envoy`, 1.0.0 or `source` for the two others. A Legion pod can run such a build, old or new.
- The plugin is none of the three.

### Compared with `tq receipts`

This count and `tq receipts`, above, can differ on one comment. `tq receipts` takes only a row of
Oh My Pi for a receipt, reads only what a person wrote as a new comment, and takes a card in a fork
for one of its parent. This count also reads Claude Code and Codex, messages, edits and the
comments of agents, and it judges each session by its own cards.
