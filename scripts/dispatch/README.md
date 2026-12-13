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
message whose first line is exactly `Design gate opened on an ancestor's approval.` and whose line
`- The ancestor is KEY.` names an issue of another project than the one the message is on. That
message is the daemon's `basisOpenedMessage` (`packages/daemon/internal/workflow/gate_basis.go`),
and its first spec reference is the root's own, so the census reads the ancestor from that line.

```bash
bun scripts/dispatch/cross-project-basis-census.ts \
  --project LEGION \
  --project ACME \
  --from 2026-11-07T00:00:00Z \
  --to 2026-11-21T00:00:00Z \
  --pair LEGION-12=ACME-6
```

`--project` is required and repeats: the asks and the messages on the issues of each named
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
census reads the whole event log once, whatever the window. The asks and the messages counted are
the window's. The chains, the approvals they are read against and each ask's first opening are
each issue's whole history (`GET /api/v1/issues/{key}/events`), read for each ask's issue and for
each issue its chain reaches, eight issues at a time, so a parent set, an approval given or an ask
opened before the window is read as it stood. Dispatch is resolved as for the ask census above.

`--events-file PATH` reads a saved log instead, one event to a line as the event log route serves
it, such as the `dispatch-events.jsonl` an end-to-end run keeps. `--from` and `--to`, when given,
only narrow the asks and the messages counted; the whole file is read for the chains, the
approvals and each ask's first opening. A chain that reaches an issue the log holds no issue event
of stops the run and names the issue, in both modes.

`--pair ROOT=ANCESTOR` repeats. For each pair it prints every spec-approval ask on the root in the
window: whether the ancestor was on the root's chain, the ancestor spec's latest version and newest
review when the ask opened, and the answer or the closing the log holds for the ask. Then it prints
each opening on the root that names the ancestor. So a reading can say, for each named root,
whether its gate opened on the other project's approval and, where it did not, what the
ancestor's spec held.

`--json` prints `{asks, openings, pairs}` as one JSON object on stdout and nothing else.

`__tests__/cross-project-basis-census.test.ts` runs the census on
`__fixtures__/cross-project-basis-census.json`, the whole event log of a scratch Dispatch built from
this repository. The log holds an ask under an approved issue of another project, which is listed;
an ask under an approved issue of the same project, one under an issue of another project that no
person approved, and one under an issue a person approved at an older version than its latest,
none of which is listed; and a message in `basisOpenedMessage`'s format whose ancestor is of
another project, which is listed, beside one whose ancestor is of the same project, which is not.
That Dispatch refused a parent of another project, so the fixture's links across projects were
written in its database and reach the log in the `issue.updated` of a label write.

## Display read census

`display-read-census.ts` reads every stored text of a Dispatch deployment through its API and
asks, text by text, whether Go's display read (`pmdoc.ReadForDisplay`) says what the browser's own
engine says. It is the measurement INFRA-635 rests on, and the recipe is INFRA-172's
(`docs/solutions/envoy/a-change-to-how-dispatch-reads-stored-markdown-censuses-every-stored-version-and-rewrites-the-hits-before-the-merge-INFRA-172.md`).

```bash
bun scripts/dispatch/display-read-census.ts --fetch-only   # hours: read production
bun scripts/dispatch/display-read-census.ts --no-fetch      # minutes: class what was read
bun scripts/dispatch/display-read-census.ts --no-fetch --json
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
so an outage an hour in costs the hour and not the pass. INFRA-172's first pass lost 689 requests
to an outage and was discarded.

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

`__tests__/display-read-census.test.ts` holds the classing to
`__fixtures__/display-read-census.json`: ten texts written for the purpose, eight of them with the
trees this repository's own two readers made of them, and the two pairs no text produced written
by hand, plus the stored texts and files the guard is tested on.

The fixture is generated, not written by hand: `/legion/scratch/tmp/drc-probe/fixture.ts` on the
pod that ran the census holds the texts and calls `classifyCorpus` and `classifyBatch`, then
writes the JSON; `bun fixture.ts` followed by `bunx biome check --write scripts/dispatch` gives
back the committed file byte for byte. It stays scratch and out of the tree; its whole input is
the fixture's own `markdown` and `why` fields, so it can be written again from them.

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
   and `receipts-counts.txt`, its counts. It owns the transcript rules: which transcript row is a
   receipt of a comment, which sessions count as the pair's session, and each pair's status.
3. `report.ts` reads the three files and writes one markdown document and one TSV file of the
   document's pairs.

example-org/deployment's `transcript-store/comment-delivery/run.sh` does steps 1 and 2 on a dev box, which
reaches both Dispatch's database and the transcript store.

### The run

Use one window for both steps. That run chooses `TO`. Both times are UTC, in the form
`2026-10-01T00:00:00Z`. Each psql run is one read-only transaction, so a mistake cannot write, and
`-q` keeps psql's `SET` line out of the CSV. The subcommand's runs are each one read-only
transaction too, on the database `DATABASE_URL` names, and its output is psql's byte for byte;
example-org/deployment's runner uses the psql form.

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
  4. `mention-queued`: the newest attempt of a mention to the pair is `queued`. The Envoy
     listener took the mention and stored it for the session, which it knows and which was not
     running; the session reads it when it runs again, within the 72 hours the stream keeps it.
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

- `session_not_in_store`: the store does not hold the session. The store holds the Oh My Pi
  sessions of the dev boxes and of the Legion pods, and no Claude Code session of either. It loads
  each machine on its own schedule, so a session newer than its machine's last load is not in it
  yet.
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
- **A1** (`--a1-query`): `GET /api/v1/search?q=<query>` fails when the answer has a `degraded`
  field, and passes when it has none and at least one result:
  `A1 degraded=yes|no results=<n> pass|fail`. An empty answer without `degraded` prints
  `A1 degraded=no results=0 unavailable: no-results`. A query with no indexable word gets an empty
  answer without the embedder being tried, so an empty answer proves nothing.
- **A2** (`--pair`): the issue's lexemes and the query's lexemes come from Postgres (below), and
  `shared` counts the query's distinct lexemes that the issue's row also holds. Then
  `GET /api/v1/search?q=<query>&limit=5`, with nothing else, gives `position`: where the issue's
  own row (kind `issue`, owned by the issue) stands among the first five results. A document,
  comment, ask or message the issue owns never counts. A pair passes when `shared=0` and the row
  is at position 1 to 5, and fails otherwise. Without `--lexeme-database`, or when the database
  fails, it prints `shared=unchecked` and is unavailable. When the issue read fails, it prints
  `A2 <KEY> shared=unchecked position=<1-5|none> unavailable: <category>`. Each pair prints
  `A2 <KEY> shared=<n|unchecked> position=<1-5|none> <verdict>`. When the pair's own search is
  unavailable it prints `A2 <KEY> unavailable: <category>`, with no shared and no position. A2
  passes when any pair passes, is unavailable when none passes and any is unavailable, and fails
  otherwise.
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

## Moved approval request check

`moved-approval-production-check.ts` is a production check of the report a document version
write carries when it takes an open approval request back from the person it was waiting on
(`moved_approval_request`), and anyone can run it again. It proves, on the running build, that
such a write names that request in its own answer: the ask the request stands on, the issue it
was opened in, and every document it names with the version it asks about beside the version
that document stands at now. It also proves the other half: a write of a document no open
request names carries no report at all.

```bash
bun scripts/dispatch/moved-approval-production-check.ts --project ACME
```

`--project` is required and takes one project key. **The check writes in production**, in the
project that key names: it makes a scratch issue of its own with a spec, uploads
`verification.md` and `notes.md` to it, requests approval of the spec with its Verification
document, writes the versions that move that request, and closes the scratch issue in a
`finally`, with a reason naming INFRA-3096, so a step that fails leaves no open approval request
in production. It touches no issue it did not itself create: an answer that is not the 201 of an
issue of the named project stops the run before a request is opened. Dispatch is resolved as for
the census above (`sessionDispatchSettings` over the envoy.json `command` reads, `DISPATCH_URL`
and `DISPATCH_TOKEN_FILE` or `DISPATCH_TOKEN` first). With Dispatch off it prints
`unavailable: config` and exits 2; it never prints the resolution's notices, which name files.

The steps print one line each, in this order:

- **Build**, always: `GET /healthz`, sent no token, read on 200 and on 503. It prints
  `build commit=<sha|null> schema=<n|null> ok=<true|false>`. This is no assertion of its own,
  since whether that commit carries a given merge is decided outside the script, with
  `gh api repos/cybermonklabs/legion/compare/<merge>...<commit> --jq .status` (`ahead` or
  `identical`). An unreadable `/healthz` makes the run unavailable.
- **Scratch**: the issue and its three documents, `scratch issue=<KEY>
  documents=spec.md,verification.md,notes.md pass`. Its status write must leave the issue
  `in_progress`: an issue that stands in any other status prints `status issue=<KEY>
  status=other fail` in place of that line.
- **Request**: `POST /api/v1/artifacts/{id}/approval-requests` with `include_verification`,
  `request ask=<uuid> include-verification=yes pass`.
- **Moved**, an assertion: `POST /api/v1/artifacts/{id}/edits` writes a new version of
  `verification.md`, and its own answer must carry the report. It prints
  `moved ask=<uuid|other> issue=<KEY|other> documents=<name>:<requested>/<version>,… pass|fail`:
  the ask id when it is the one the request opened, the issue key when it is the scratch issue's
  and no project stands beside it, and each document the report names with the version the
  request asks about and the version that document stands at now. It passes when all three hold
  and the entry for `verification.md` carries the version the request asks about beside the
  version this write stored. An answer with no report prints `moved report=none fail`.
- **Observed**: the same edit again, run through the pod's own `dispatch doc-edit` (`dispatch` on
  `PATH`, resolving Dispatch from this process's environment), `observed cli-line=yes|no
  exit=<status|none>`. This is an observation and no assertion, because a pod prints the line
  only once the `@sjawhar/pi-envoy` pin of the worker image carries this change. `exit=none` says
  the command could not be run at all.
- **Control**, an assertion: the same edit on `notes.md`, the document of that issue no open
  approval request names, whose answer must carry no report:
  `control document=notes.md report=none|present pass|fail`.
- **Close**, an assertion, in a `finally`: the closing reason as a message, then the close
  itself, which is sent whatever that message did, since the close is what withdraws the
  request: `close issue=<KEY> status=done|other pass|fail`. A reason that could not be posted
  is not reported, and costs the issue its closing words alone.

A step that could not be carried out prints `<step> unavailable: <category>`
(`auth|refused|transport|malformed|not-found|landed`) instead of its verdict and is never a pass;
the close, the one step that names a value before `unavailable:`, prints
`close issue=<KEY> unavailable: <category>`. A failed scratch or request stops the steps after
it, and the close still runs for an issue the run made.

A write that landed with no answer to give (`409 KEY_COMMITTED`, or a replayed 2xx reading
`ANSWER_NOT_KEPT`) made what it was sent to make, so the step reads it back and goes on from it,
printing `scratch|status|upload|request|close landed: read back` first: the scratch issue is the
newest open issue of the project holding the scratch title (`GET /api/v1/issues?project=`), an
upload the issue's document of that name (`GET /api/v1/issues/{key}/artifacts`), the request the
issue's open approval ask on the spec (`GET /api/v1/issues/{key}/asks?state=open`), and a status
write or the close the issue as it stands (`GET /api/v1/issues/{key}`), whose status is checked
as the write's own answer would be. Where the read finds nothing, the step prints `unavailable:
landed`. An edit that landed is `moved unavailable: landed` or `control unavailable: landed`: the
report it is judged by was in the answer Dispatch no longer has.

The last two lines are `result pass|fail|unavailable exit=<code>` and the count of the
assertions, `all 3 assertions passed` or `assertions passed <n> of 3`, so a reader can tell a
whole run from a cut one. Exit 0: every assertion passed. Exit 1: an assertion failed and no step
was unavailable. Exit 2: a step was unavailable, or the scratch issue stood in another status
(`status issue=<KEY> status=other fail`, no assertion, which stops the run as an unavailable
step does), or a usage error.

Output is allowlisted on stdout and stderr alike: the issue key the run made (checked against
the key pattern and the project the flag named), the names of the documents it uploaded, version
numbers, the ask id of the request it opened (checked as a uuid), a verdict word, a fixed failure
category and the build commit. Anything the server answers that is none of these is printed as
`other`, so a key, a name or an id of someone else's issue never appears. The script never prints
a URL, the token, a response body, an exception's text, an issue title, or the output of the
`dispatch` command it runs, of which only the exit status and whether the line appeared leave the
run. This repository is public, and such a line carries private hosts and names.

## Graph transaction production probe

`production-probe.sh` is the read-only production check of graph transactions on the running
build (`c-production`). Its bytes are the Dispatch document `production-probe-sh`, which the check
downloads, strips of its three header lines and runs as `bash <file> --issue <KEY>`, so it is one
file: a Bash entry that runs the Bun program it carries. It runs from the root of an installed
checkout and imports that checkout's `production-check-runtime.ts` and `DispatchClient`, so it
reads Dispatch as every check here does (`resolveDispatch`). It writes nothing but its own scratch
repositories under `TMPDIR`: no result, no boundary, no Dispatch write, no database write and no
deployment change. It needs Bash, Bun, Git and `gh`. It prints one JSON report on stdout and exits
0 for pass, 1 for fail, 2 for could-not-run and 3 for pending. Could-not-run outranks fail, and
fail outranks pending: the report lists every reason it reached, each with its status. A pending
report asks for another scheduled look and carries `PRODUCTION_PROBE_NEXT_LOOK` where the tester
set it.

```bash
bash scripts/dispatch/production-probe.sh --issue KEY
```

`--issue` is its one argument; any other argument, or a key that is not `[A-Z][A-Z0-9]*-<n>`, is
could-not-run. Everything else comes from the environment, because the check's command names
`--issue` alone:

| Variable | What it is |
| --- | --- |
| `TMPDIR` | Required. The run makes and removes two bare Git repositories of its own here. |
| `DISPATCH_URL`, `DISPATCH_TOKEN` or the session's settings | Dispatch, as `resolveDispatch` reads it for every check here. |
| `PRODUCTION_PROBE_REMOTE` | Required. The Git URL the merges and the serving build are fetched from, with no credential in it. |
| `PRODUCTION_PROBE_DB_READER` | Required before the database read. An executable that runs the approved read of Dispatch's database: it takes the query on stdin and no argument, runs one `psql`, and prints the one value the query answers. |
| `PRODUCTION_PROBE_DB_USER` | Required before the database read. The role the read must run as. The probe compares it with `current_user` and never prints it. |
| `PRODUCTION_PROBE_BOUNDARY` | A JSON file of the boundary a first look printed, as the tester recorded it (below). Without it the run is a first look. |
| `PRODUCTION_PROBE_HISTORY` | A JSON file of the cluster's history over the window (below). |
| `PRODUCTION_PROBE_HISTORY_READER` | An executable that answers that history for the window it is given on stdin, after the database read; where it is set, it replaces the file. |
| `PRODUCTION_PROBE_NEXT_LOOK` | The time of the next look the tester scheduled, printed on a pending report. |

The repository is public, so the database host, the login and the way its token is made are no
part of the script: the reader executable holds them. Write it from the deployment's own guide to
reading Dispatch's database. Keep that command whole, its token's file and the trap that removes
it included, and have it read the query from stdin with the guide's `psql` options, adding only
`-A -t`, which change how psql prints and send nothing. The probe sends one statement, a `SELECT`:
no `BEGIN`, `COMMIT`, `SET`, `SET TRANSACTION`, psql backslash command, advisory lock or
notification, and every table named with its schema. psql's `--single-transaction -c 'SET
TRANSACTION READ ONLY'` opens the read-only transaction around it, and the one statement reads
every grant, row and definition below in one snapshot. The probe runs the reader once in a run,
so runs take turns under the login's connection limit as the guide says. A refusal, a timeout or
an answer that is not that one value is could-not-run, and the probe prints none of the reader's
output, which can name the host.

Each read in the statement is bounded by an index or a singleton: the tuples above the boundary
by `graph_tuples`' key, at most 10,001 of them; for each, at most two links by
`graph_tuple_transactions`' key and the transaction by `graph_transactions`' key; the highest
tuple by the key; the process registry, which the server prunes after ten minutes; the arrivals
of the window; `schema_migrations`; the singleton rows of `graph_head_state` and
`graph_horizon`; and the catalog. These are bounds of the plan, not a time measured in
production. A count past 10,000 makes the look pending (`observation-limit`): a truncated count
neither passes nor proves a failure.

### The merges and the serving build

The probe reads the issue (`GET /api/v1/issues/{key}`): its `resolved_repo` is the repository, and
each `external_links` URL of a pull request in that repository names a pull request of the issue.
It reads each with `gh api repos/<repo>/pulls/<n>`. A merged one adds its `merge_commit_sha`; an
open one is pending (`not-merged`); a closed one that never merged is listed and adds nothing. It
adds each merge Dispatch names for the issue's `c-production` check in that repository
(`compared_with`'s `merge_commit`, `GET /api/v1/issues/{key}/results`). An issue with no
repository, no linked pull request, no `c-production` check or no merge is could-not-run. The
probe infers no merge it did not read.

The serving build is `/healthz`'s `fleet_commit`, the commit every live server process announced,
and `commit`, the answering process's. A null `fleet_commit` is pending. The probe fetches the
merges and those commits into a bare repository with `--filter=tree:0`, then, for each merge, asks
Git which is the other's ancestor. A serving build that holds every merge goes on. One that is an
ancestor of a merge is an older deployment: pending (`older-serving`). One that neither holds a
merge nor precedes it is a history that cannot reach the merge: fail (`divergent-history`). A
failed fetch is could-not-run (`git-fetch`), and so is a commit Git does not hold or a Git error.
All of it runs before the database is read, so a divergent or older build reads nothing from the
database.

### The read and the boundary

The database read must run as the named role, not a superuser, in a read-only transaction, with
`SELECT` on each relation it reads and no write privilege on any of them, or the run is
could-not-run. It reports each process's commit, protocol and schema numbers with counts by
generation, and is pending while no process is live, while a live process serves another commit,
while a live process advertises graph protocol 0, while `graph_head_state` is not `complete` with
its coverage complete or `graph_horizon` has no row, while a migration that a merge or the serving
build carries (`packages/envoy/internal/dispatch/store/migrations`, read from a depth-one fetch)
or either graph transaction protocol migration is missing from `schema_migrations`, or while
`/healthz`'s `schema_version` differs from the highest one recorded.

A first look prints `boundary`: the issue, the database, `S0` (the highest tuple sequence in its
snapshot), `observed_at` (the statement's start), the live processes that advertised protocol 0,
and whether that census was whole. It completes no look and is pending (`first-observation`). The
tester records it in Dispatch, outside the probe, and a later look takes that record as its
boundary file, with the same fields and `recorded_in`, the `dispatch://` address of the record. A
boundary of another database, one not before the read, or an `S0` above the highest tuple now is
could-not-run. `S0` bounds the window and nothing else: the probe reads no bootstrap or safe
position from it.

A later look takes every tuple in its snapshot with a sequence above `S0`. It is pending with
none. Each needs exactly one link in `graph_tuple_transactions`, and that link's
`graph_transactions` row. Two links, or a link with no row, fail. A row of protocol 0 is pending.
A tuple with no link is never read as an earlier build's write that passes: it fails only where
the look proves no earlier build could have written it, and is pending otherwise. The proof needs
all of these:

- the boundary's census was whole and recorded no protocol 0 process;
- no process row whose heartbeat reaches into the window advertises protocol 0, and no
  `graph_legacy_arrivals` row (a protocol 0 registration, readmission or dashboard publish) was
  stamped since the boundary;
- a history whose whole coverage runs from the boundary to the read's end, and that covers every
  Dispatch pod and command Job and every process's protocol, including those gone since;
- every pod and Job of that history in the window advertises protocol 1 or more and runs a commit
  that holds every merge;
- every process row of the window is a process of that history, with the same commit and protocol.

The history file is `{"issue", "source", "from", "through", "complete", "pods_complete",
"command_jobs_complete", "processes_complete", "records"}`, each record `{"kind": "pod" or
"command-job", "commit", "protocol", "generation", "from", "through" or null, "instances"}`, the
instances being the server process ids of that record. The history reader is given
`{"issue", "from", "through"}` on stdin and answers the same object. No script of this repository
reads that history: the registry forgets a process ten minutes after it stops, the arrivals keep
each process's latest arrival only, and a list of the pods and Jobs that exist now omits those
that have gone. Until the deployment provides a reader of the cluster's recorded history, a look
with a tuple that has no link is pending.

### The view's arms

The same statement reads `pg_get_viewdef('public.graph_edges', true)`. The probe splits its
top-level `UNION ALL` arms and names each by the first relation its own `FROM` reads, as
`packages/envoy/internal/dispatch/docs/graph_edges_cutover_test.go`'s `readGraphEdgesArms` does,
and prints each arm's number, relation and hash. A definition it cannot split that way is
could-not-run. While an arm over `block_refs` or `document_blocks`, or an arm over `comments`
that renders `anchored_to` or `owned_by`, stands, the look is pending (`retained-moved-arm`).

### The tests

`__tests__/production-probe.test.ts` copies the script to a file of its own, checks the copy's
bytes against the source's, and runs the copy with `bash` against a Git repository of its own (a
base, the merge, the serving build after it, and a branch that leaves the base), a stand-in
Dispatch on a loopback port and a `gh` that answers the pull requests. Its rows end before the
database: a divergent build that fails and an older one that is pending, both without calling
the reader; a fetch that fails; an open pull request; a merge the check's results name; and each
input the probe cannot use. It runs in `bun test scripts/dispatch`.

`packages/dispatch/e2e/probes/production-probe.test.ts` runs the script against a database the
real migrations made: a prebuilt head build boots once on the harness's own Postgres and stops
before any row. A role of its own reads it through a reader that runs the guide's `psql` options.
Its rows cover a pass, a first look, no newer tuple, a missing link that fails only with the whole
proof and is pending beside an earlier Job, a history short of the Jobs, a live or lapsed
protocol 0 process and an arrival, a link with no transaction row, protocol 0
metadata, an unfinished bootstrap, a missing protocol migration, the four moved arms of the
migrated view, and a role or grant that is not the one the run needs. Its manual target is
`//packages/dispatch:e2e_production_probe` (`packages/dispatch/e2e/README.md`).
