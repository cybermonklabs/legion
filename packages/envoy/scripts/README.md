# Envoy diagnostic scripts

## PostgreSQL client URLs

`lib/pg-url.sh` keeps a database password out of a client's arguments and supplies it through the child's `PGPASSWORD`.
It refuses a removal that changes the URL's authority or makes malformed password syntax valid, an unsupported `sslpassword`, or a supplied password beside a decoded `service` query parameter or any exported `PGSERVICE`, even an empty one.
A service profile can override `PGPASSWORD`, so extracting a URL password in that case would change authentication.
`PGSERVICEFILE` alone selects no profile and remains supported, as does service selection without a URL password.
An unexported `PGSERVICE` shell variable does not select a profile for a child process and remains allowed.
The shell, Go, Python and TypeScript splitters are tested on the shared `fixtures/pg-url.json`, and their client launchers enforce the same ambient-service refusal.
The Go, Python and TypeScript ones refuse any raw `?` in the user name, since a URL parser such as Go's `net/url` ends the host at the first `?`.
`lib/pg-url.sh` takes one, since `psql` reads the user information up to the `@`, and refuses a raw `?` before the `@` only where an `=` or `&` follows it: there `psql` would read a query's password as part of the user name.

## Block text compaction

### Start and pause the pass

The pass starts paused and reads `public.document_block_text_compaction.paused` before each batch.
Start it 12 hours or more after the deploy that applied the migration `20261229110500`: a version that was younger than that at the migration has no `texts_written_at`, so a pass started earlier leaves its texts whole until the next pass over the whole table, seven days later.
Start or resume it with:

```sh
psql -X --no-password -v ON_ERROR_STOP=1 -c \
  'update public.document_block_text_compaction set paused = false where singleton'
```

Pause it at a batch boundary with:

```sh
psql -X --no-password -v ON_ERROR_STOP=1 -c \
  'update public.document_block_text_compaction set paused = true where singleton'
```

The statement waits for a running batch, at most about six seconds, and no batch shortens a text once it returns.
A batch takes that long only for one large version whose text is slow to rebuild, and no read or save waits for that part of it.
While the pass is paused, or a rollback holds its advisory lock, it checks again about once a minute.

One server process at a time runs two kinds of pass:

- A short pass reads only the documents with a block text written after the last short pass began, less 13 hours (`document_block_versions.texts_written_at`).
  A past text is shortened once its version is 12 hours old, and the 13th hour covers a write that was still open when that pass began.
  The next one is due six hours after the last one began, or went on after a restart, and an hour after the last one ended at the earliest, so that the pass over the whole table gets its turn.

- A pass over the whole table is due about seven days after the last one.
  It finds the past texts that no short pass is told of, such as those that an earlier release wrote, tries skipped versions and texts again, and lets a due short pass go first between two batches.
  While the list for a short pass fails, that list is asked for again a minute after the pause that follows it, and the pass over the whole table goes on.

The same row of `document_block_text_compaction` says when each kind is due (`changed_due_at`, `whole_due_at`).
It also names the last text that an unfinished pass over the whole table read (`whole_artifact`, `whole_block`, `whole_version`), and the last document that an unfinished short pass finished (`changed_artifact`), with the time when that pass began (`changed_began`).
After a restart, a pause or a move to another process, each pass goes on from there.
A document before the place of a short pass that changes in the meantime belongs to the next one.

The pass shares `DISPATCH_MEANING_FILL_DUTY` (default `0.25`) and `DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND` (default `2097152`) with the existing fill workers.
Dispatch reads these settings at startup.
Restart Dispatch to apply a setting change.

Every 30 seconds and at the end of a pass, the progress log reports `pass`, `shortened`, `rows_skipped`, `versions_skipped`, `versions_damaged`, `scanned`, `artifact`, `block` and `version`.
The line at the end of a pass adds `took`.
The pass goes past what it cannot shorten, and names the document (`skipped_document`) and the version each time:

- A version whose rebuild ran out of time keeps all its texts whole and counts in `versions_skipped`.

- A version that the server cannot rebuild, because its stored form is damaged, keeps all its texts whole and counts in `versions_damaged`.
  Its line is an error and holds the server's own error: recover that version from a backup.

- A text whose update ran out of time, because another transaction held its row, stays whole alone, and the line names its block (`skipped_block`).

A pass does not go past a row of `document_block_texts` whose stored text is damaged on the disk.
It stops there and logs `dispatch: block text compaction failed` with the server's error each minute.
Short passes still run where the pass over the whole table stopped, but where a short pass stopped, neither kind goes on.
Recover the row from a backup.

### Roll back to the earlier schema

Dispatch can go back to `legion-envoy-v64.5.0` or a later release with no script: those releases read a shortened text through `document_block_history` and save through `document_block_text_store`.
Every older release writes the column `text`, so run `packages/envoy/scripts/rollback-block-texts.sh` before you go back to one.
It restores shortened block texts from their versions, checks each SHA-256, renames `kept_text` back to `text`, and removes the records of the range migrations that were applied.
A later upgrade applies those migrations again.

Use a checkout that holds the script and its migration files.
Connect with libpq's `PGHOST`, `PGPORT`, `PGDATABASE` and `PGUSER`, and supply the password through `PGPASSFILE` or `PGPASSWORD`.
The database role must own the affected tables and views.

1. Deploy `legion-envoy-v64.5.0` or a later release that does not hold the migration `20261229071433_document_block_texts_kept_text`, and wait until it alone serves.
   A server that holds the migration applies it again at each start, and then the older release fails at its first save of a block's text.

2. Pause the pass:

   ```sh
   psql -X --no-password -v ON_ERROR_STOP=1 -c \
     'update public.document_block_text_compaction set paused = true where singleton'
   ```

3. Restore the texts and undo the schema change:

   ```sh
   packages/envoy/scripts/rollback-block-texts.sh --batch-size 100
   ```

4. Right before the deploy, check that the table has the column `text`:

   ```sh
   psql -X --no-password -v ON_ERROR_STOP=1 -At -c \
     "select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'document_block_texts' and column_name = 'text'"
   ```

   Where this prints `0`, a server that holds the migrations started after step 3 and applied them again.
   Go back to step 1: the pass is paused after those migrations too.

5. Deploy the older release.

The script holds the pass's advisory lock across its restore batches.
Each batch commits independently, and each progress notice follows that commit.
Restart the same command after an interruption.
A repeated run after success reports that the original column already exists.
The batch size defaults to 100 and accepts an integer from 1 to 999999.

After the restore, the script waits until no session holds a snapshot or an open write from before its end, at most 300 seconds or the number of seconds that `--snapshot-wait` gives.
A snapshot from before the restore would read a shortened text as removed once the schema has changed.
Where a transaction outlasts the wait, such as a `pg_dump`, the script stops and names the sessions: the texts are restored, and the schema is unchanged.
End those transactions or wait for them, then run the command again.

A missing version, a changed slice or a remaining mark fails the command before the rename.
Earlier committed batches remain restored.
Read the failing row's version with `select artifact_version_text(artifact_id, shortened_version)` from `document_block_texts`, selecting that row by its artifact, block and version.
The row's `shortened_offset` and `shortened_length` select bytes of that version's UTF-8 Markdown, starting at byte one.
Its `shortened_sha256` identifies the exact block text to recover from a backup.
Recover the version text that reproduces that slice and digest before restarting.
The final schema changes acquire their locks without waiting and release all acquired locks between attempts.
A busy database can make that step fail after 30 seconds.
Restart the command when the locks are available.
Validation scans for remaining marks before the final exclusive lock, while reads and saves can continue.

To give up a rollback and stay on this release, drop the constraint that a failed run can leave on the table, and only then start the pass again:

```sh
psql -X --no-password -v ON_ERROR_STOP=1 --single-transaction -c "set lock_timeout = '5s'" -c \
  'alter table public.document_block_texts drop constraint if exists document_block_texts_rollback_whole' -c \
  'update public.document_block_text_compaction set whole_due_at = null, whole_artifact = null, whole_block = null, whole_version = null where singleton'
```

While that constraint stands, every batch that shortens a text fails.
Clearing `whole_due_at` and the pass's place makes a pass over the whole table start at once at its first row, so it shortens every restored text again.

## e2e-local.sh

Runs the local listener against a throwaway NATS server it builds and runs
itself by default (`internal/testnats/cmd/natsd`), so it needs no container runtime. It
posts signed public GitHub fixtures and a three-paragraph direct message,
checks the one-warning response for a never-seen GitHub repository, reads the
registered session back by id from `/v1/registry/<session_id>` and an id that
never registered as `404 {"error":"no live session <id>; this listener does
not know when it last registered","state":"gone"}` — dispatch://INFRA-392 puts
the state the refusal was decided on beside the kept `no live session <id>`
prefix, with a `last_seen` only when this listener still remembers a
registration, and, when it remembers none, those words in its place rather
than a missing field, so a sender can tell a session this listener watched
reach the gone horizon from one it has never heard of — rejects an unheld
role publish before claiming it for a stand-in session that takes every
delivery from its own NATS consumer, refuses a registration naming a port,
captures the raw notification envelopes, and proves that the shared TypeScript
renderer prints the full direct message once, with no separate summary line
repeating its first line.

The script checks the INFO caller record for the accepted direct send and the
WARN records for a send to an unknown session and a role publish without a
source session. It matches the route, the target session or topic, and the
outcome and HTTP status in `listener.log`. Each record carries a generated
`request_id`, the loopback `peer` address and port, and `credential: "none"`.
None carries a message, payload, payload summary, or payload reference.
The response and bus-envelope checks still verify the message contents.

Before any other sends or the core capture, the stored-wake section checks five
steps against the fresh listener and NATS: the retained `listener_ready` is on
the shared subject alone and the unknown-project agent counter starts at zero;
an unheld `legion-acme-acme-1-reviewer` publish with `keep: false` stores a role
wake on the shared and `acme` subjects; a send to an unregistered session whose
Legion registry entry names `acme`, with no answering project record, stores
both agent-wake copies; a send to a never-seen session with no registry entry
stores a shared-only wake and raises `agent_message`/`no_entry` from zero to
one; and a publish to `notifications.legion.acme.wake` answers 400 naming that
subject and stores nothing new.
Both pairs must be the same envelope except for their topic.
The Bun helper reads subject counts with JetStream `STREAM.INFO`
(`subjects_filter: notifications.legion.>`) and stored envelopes with
`STREAM.MSG.GET` (`last_by_subj`), polling for each asynchronous wake inside a
15-second bound rather than reading core-subscription lines or listener logs.

When NATS stops, the listener refuses a send with `503`,
`{"error":"envoy: the message bus did not answer: …"}` and `Retry-After: 1`.
The script checks the refusal over curl and through `createEnvoyClient` within
the client's five-second deadline. The client raises an
`EnvoySendUnconfirmedError` with its resend key and the listener's 503
`EnvoyApiError`, rather than timing out. This step runs last because it stops
the run's NATS.

```bash
packages/envoy/scripts/e2e-local.sh
```

To use prebuilt `listener`, `natsd` and `fixturebuckets` executables instead of building them,
pass `--binaries <directory>`.

The run writes its reusable evidence to `packages/envoy/out/e2e/`:

- `envelopes.jsonl` — raw NATS envelope frames
- `session-frames.jsonl` — the envelopes the session took from its own consumer
- `rendered-ts.txt` — `renderInbound` output for every envelope
- `listener.log` — the listener's own log, including one record per send and publish
- `absent-session-response.json` — the 404 body naming the session nothing registered
- `wake-stream.jsonl` — each stored-wake poll, with the stream info, subject
  counts, raw stored-message replies and decoded envelopes, labelled by step
- `wake-http.jsonl` — the stored-wake section requests and their HTTP statuses
  and response bodies
- `wake-metrics-start.txt`, `wake-metrics-unknown.txt` — `/metrics` at the
  start and after the unknown-project wake
- `bus-down-send-response.json`, `bus-down-send-headers.txt`,
  `bus-down-send-result.txt` — the bus-down 503 body, its headers, and its
  status and `time_total`
- `bus-down-client-error.json` — the `EnvoySendUnconfirmedError` the real client raised for it

The OS chooses the NATS and listener ports, and each URL is built from the address
its own process reports. natsd listens on a loopback address it claims for itself
(a `127.a.b.c` other than 127.0.0.1 on Linux, 127.0.0.1 elsewhere), so no client of
another stack on the machine reaches it. `E2E_NATS_PORT` or `E2E_PORT` sets a port
explicitly: it is used as given. An `E2E_PORT` already in use fails the run with
`address already in use`. An `E2E_NATS_PORT` another program holds on 127.0.0.1
does not stop the run on Linux, where natsd serves that port on its own address;
off Linux it fails the same way. The session opens no port: it registers with
none, which a listener now refuses above 0, and takes its messages from its own
NATS consumer. The NATS server is a process of this checkout's own build,
stopped on exit with the listener and the two fake clients. The Bazel test
`//packages/envoy/scripts:e2e_local` runs in a sandbox with Bazel-built binaries and the
pinned Bun install. Bazel reuses its result until a declared input changes.

## e2e-merge-state.sh

Proves on the real listener and the real `envoy-dispatch` that a session subscribed to a pull
request's topics gets one conflict event when a push makes the pull request's head conflict with its
base, none while GitHub reads it mergeable, and none twice for one head, and that one query reads
the pull requests of two repositories (`internal/mergestate`). It starts the stack `e2e-local.sh`
starts (natsd of this checkout's build, fixturebuckets and the listener with the GitHub webhook
route), Dispatch with its merge-state reader on a database of the run's own, a GitHub stand-in
(`e2e-merge-state.ts github`) and a session that takes its messages from its own durable consumer
(`e2e-merge-state.ts session`).

```bash
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  packages/envoy/scripts/e2e-merge-state.sh [--out <dir>] [--listener-bin <path>] [--dispatch-bin <path>] [--until <step>]
```

`packages/envoy/scripts/e2e-local.sh --merge-state` runs the same script.
`LEGION_TEST_PG_DSN` names a loopback PostgreSQL with pgvector, where the run creates a database of
its own and drops it at the end, and the checkout's Bun dependencies must be installed.
The helper resolves NATS from `scripts/package.json`, its dependency's workspace, so an isolated
install needs no root-level NATS link.
Dispatch reaches the stand-in through `DISPATCH_GITHUB_API_BASE` with a throwaway App key the run
generates, under `DISPATCH_DEV_SIGNIN=1`, whose boot refuses a GitHub base that is not loopback.
The stand-in verifies each App JWT against the key's public half and each installation token
against the tokens it minted, serves the installation catalog the reader resolves a subscribed
topic through, and answers the GraphQL merge-state query with the head, base and `mergeable` the
run sets.
It also serves a second repository of the same installation, whose one pull request is always
`MERGEABLE`, and records which repositories each query names.
It answers a query of one unnamed `repository` field and one of several aliased fields alike, so
`--dispatch-bin` can run a build of either shape.
The webhooks are signed with the run's secret.

Each step prints `== <step>` and `ok <step>`, or `FAIL <step>: <why>` and ends the run:

- `first-read`: the session subscribes to `notifications.github.<owner>.<repo>.pr.<n>.>` in both
  repositories and the listener's scan owes each pull request its first read.
- `two-repositories`: a push to the base of each repository, one right after the other, is read in
  one query that names both. A listing of the records can fall between the two pushes, so the step
  tries the pair up to three times.
- `mergeable-true`: a push to the base answered `MERGEABLE` is read, and no conflict event reaches
  the session in a whole confirmation window.
- `base-conflict`: a push to the base answered `CONFLICTING` gives exactly one conflict event of the
  head, after two `CONFLICTING` reads at least `mergestate.ConfirmWait` (a minute) apart.
- `same-head`: a second push to the base with the same head is read, and no second event comes in a
  whole confirmation window.
- `new-head`: a `pull_request` synchronize to a new head that still conflicts gives exactly one
  more event, of the new head.
- `durable-consumer`: the session's consumer is the durable `s-<session id>`, it acked both events,
  and the stream stores each on the session's own subject.
- `stand-in-auth`: the stand-in refused no App JWT and no installation token of Dispatch's.
- `shutdown`: `envoy-dispatch` exits by itself within 10 seconds of SIGTERM, and it released the hold
  of the merge-state reader first. Another process tries to take the hold every 10 seconds, so it
  gets it then and not after the hold runs out, and waits 10 more before its first query.
- `query-pace`: no two merge-state queries of the run reached the stand-in less than 3 seconds apart,
  so no two came together. The run does not prove the pace of 4 seconds, because its queries come
  about 5 seconds apart: the rows of the hourly limit in `internal/mergestate/load_test.go` do.

The run fails at its end, by the name of the step, when a step up to the last one did not run.

No setting shortens the confirmation, so the run waits at the code's own timers: its fixed waits
alone are two 90-second quiet windows and two confirmations of at least 60 seconds each.
`--until <step>` ends the run with success after that step, `shutdown` and `query-pace`:
`--until two-repositories` needs none of those waits.
`--listener-bin` and `--dispatch-bin` run other builds, for a control against another commit.
The evidence stays in `--out` (default a new directory under `$TMPDIR`): each process's log, the
stand-in's requests, the session's frames and offers, each webhook's body and answer,
`stream.json` and `phases.jsonl`, the seconds and times each step read.
The binaries, the App key and the NATS store go in a work directory removed at the end.

## scrub-github-fixture

Scrubs one recorded GitHub webhook body (JSON) for the load corpus
(`fixtures/github/recorded/`), so the body holds no real host, login, email or id. It reads the body
from a path, or from standard input with none or `-`, and writes the scrubbed body to standard
output in jq's own form (two spaces of indentation, the keys in their input order).

```bash
packages/envoy/scripts/scrub-github-fixture <body.json> >scrubbed.json
```

Each `login` and `username` value becomes `scrubbed-login-<n>` (a `[bot]` suffix kept).
Every word of another string that is such a login, in any letter case, becomes the same value, except in a URL's scheme or authority, in the `git@` user of a `git@<host>:<path>` address and in GitHub's fragment prefixes `#issuecomment-`, `#discussion_r` and `#pullrequestreview-`, which name no user; a login before `.git` (`<login>.git` in a clone URL) is such a word.
A URL's authority, after its userinfo, ends where the generator's scan ends one: at its path, query or fragment, at whitespace, a quote, an angle bracket, `[`, `]`, a backtick, `{`, `}`, `|`, `\` or `^`, or after an IPv6 address in brackets and an optional `:<port>`, so the `<login>` of `[https://github.com](<login>/repo)` is such a word.
Each URL's host, and the host of each
git address (`git@<host>:`, `ssh://git@<host>` and an organization's `org-<digits>@<host>:`), becomes
`example.invalid`, with `git@` kept and the organization's id mapped as below.
Each email becomes `<scrubbed login>@example.invalid`.
A GitHub noreply email, including `<digits>+<login>[bot]@users.noreply.github.com`, reuses the
login's number without its numeric prefix or `[bot]` suffix.
Each number under an `id` or `*_id` key becomes `1000000 + <n>`, and each string under a `node_id` or
`*_node_id` key becomes `SCRUBBED_NODE_ID_<n>`. The same input value takes the same output value
everywhere in one body. An id value also maps as a whole numeric token in a string, including URL
paths and queries, `org-<digits>@` users and noreply address users; known id forms without a field get a
new fixed value, and a whole string equal to a node id takes that node id's value. Issue, pull
request, milestone and attempt URL numbers, avatar versions, ports, diff hunk headers and the SPDX
slug's version in a repository's `license.url` (`/licenses/gpl-3.0`) stay; in other text, every number
equal to no id stays too. SHA letter-and-digit runs and the hex references in a
`compare/<hex>...<hex>` URL keep their bytes, even an all-digit SHA reference.
A workflow job's whole `GitHub Actions <n>` runner name is also an id form when <n> equals that
job's `runner_id`; its number takes the runner id's fixed value.
The id rewrite reads the text as it came in, as the id checks do.
It writes each login's word as the login's value and keeps each email whole, so an id never changes a login's or email's digits.
The host and email rewrites that follow replace a whole host or email, and no login is rewritten after the id rewrite, so no later rewrite turns a number the id rewrite wrote into another.
A run of sentence or markdown punctuation (`.` `,` `)` `]` `'` `` ` `` `*` `!` `?` `;` `:`) that ends a URL is no part of the URL, so the number before it is read as a path segment or query value like any other, and the punctuation stays.

It refuses a body it cannot scrub whole, writes nothing, names each field (its jq path) on standard
error and exits 1: a URL that carries userinfo other than `ssh://git@`, an IP address, a
`<user>@<host>:` address whose user is neither `git` nor `org-<digits>`, a digits-only URL path
segment or query value outside a known id or non-id context whose number equals no id in the
body, and an id-equal numeric token outside a recognized id form in a field a consumer reads.
When no such rule refuses the body, it writes the body it would write to its work directory, runs the corpus generator's scan on it (`webhook-corpus scan`, `loadtest/cmd/webhook-corpus/README.md`) and refuses each finding the same way, `<field>: <what>` as the scan prints it: a host other than `example.invalid`, a string shaped as a credential, or a login it did not write.
The scan reads a dotted name left outside a URL's scheme and authority, an email or a git address as a host when its last label is a top-level domain in the public suffix list's ICANN section, or `.internal` or `.local`, so `github.com/octocat` or `mycompany.de` in a text, and `github.com` after an `@` that begins no email, as in `<name>@github.com`, are refused.
Such a name is found wherever it starts, after a `.`, a backtick or a `]` too, and a `\.` (an escaped period) parts its labels as a `.` does, so the rest of a host that a URL's rewritten host leaves (``https://example.invalid`.corp.mycompany.com``) is refused.
A label may hold letters of any script, and `。` (U+3002), `．` (U+FF0E) and `｡` (U+FF61) part labels as `.` does.
The scan converts the name with `golang.org/x/net/idna` before the public-suffix lookup, so `evil.рф` is looked up as `evil.xn--p1ai` and refused as `evil.рф`, as are `evil.中国` and `evil。de`, and it refuses a name that cannot be converted, such as `ab--cd.zz`, whose label has `--` in its third and fourth places.
The scan reads a URL's path, query and fragment as it reads any other text, so the `notes.md` of `https://github.com/o/r/blob/main/notes.md` is refused.
The scrub rewrites a host only where it stands as a URL's authority, an email's host or a git address's host, so the scan is the only guard against a host written inside a path, as in `https://example.invalid/redirect/evil.de/x`.
A name that equals a file-name token of the scan's exemption list, whole and as written (`README.md`), is no host, and a file name that a recorded body needs, in a URL's path as in any other text, passes only as such a token; the rule and the list live in `loadtest/cmd/webhook-corpus/scan.go`, so one rule refuses a host in the scrub and in the generator.
A scan that cannot run (no Go, a build error, a scan that exits 2) refuses the body too, writing nothing: `could not run the generator's scan`, with the first line of its error.
It also refuses a login made only of digits (a `login` or `username` value, less a `[bot]` suffix), and an email in a text whose user, less a `<digits>+` prefix and a `[bot]` suffix, is made only of digits, printing no email: the scrub cannot tell such a word from a number.
Field paths match case-insensitively for
ASCII letters, including strings nested in the number fields consumers stringify; the scrub refuses
rather than change their nonidentity values. An input that is not one JSON object also exits 1, and
a usage error exits 2. It needs jq 1.7 or later.
It also needs the generator's scan: the built generator binary that `WEBHOOK_CORPUS` names when it is set, or else Go, to `go run ./loadtest/cmd/webhook-corpus scan` from `packages/envoy`.

A URL's userinfo runs to the last `@` before its path, query or fragment, as URL parsers read it, so a URL whose user is an email or whose password holds an `@` is refused whole, and no refusal prints a part of either.
A URL glued to the character before it (`-https://user@host`) is refused for its userinfo too, `git@` included.

## e2e-refill.sh

Proves on the real listener and a NATS server of its own (`internal/testnats/cmd/natsd`, its file
store under the output directory) that the listener keeps its copy of a bucket while it reads the
bucket again, and that its two list routes refuse, with no active-sessions sample, while it cannot
stand behind that copy (INFRA-261). `internal/testnats/cmd/refillrig` does the work a shell cannot
do quickly: it seeds the session and interest buckets, through the listener's
`POST /v1/interests/subscribe` and straight into the buckets, deletes and recreates a bucket,
polls `GET /v1/sessions`, `GET /v1/interests/` and `/metrics` as fast as they answer, relays the
listener's NATS connection in `reread` (`refillrig readhold`), and judges each scenario from those
polls beside the listener's own log lines.

```bash
packages/envoy/scripts/e2e-refill.sh [--scenario reread|interrupt|refuse|recreate-live|all]
```

The listener's watcher reads its bucket's stream every 2 s, so it finds a recreated bucket itself
and starts the read of the new bucket at once. The `reread` and `interrupt` scenarios observe that
read of a whole bucket, so the rig stops the listener (`SIGSTOP`) while it deletes, creates and
fills the bucket, and continues it once the bucket is full. The listener logs readiness before
arming its self-health monitor's ticker and logs the monitor start afterwards. Those lines
bound its scheduled tick times: the rig begins a phase only when at least 15 s (`reread`) or
20 s (`interrupt`) remain before the earliest possible next scheduled tick. The listeners of
`--binaries` tick once an hour, so no tick falls inside a part; a production `--listener-bin` ticks
every 30 s, and the rig places each phase between its ticks. A phase whose
observation reaches that time, or logs a self-health failure or rebuild, is `INVALID` unless the
judge found a failure. A healthy tick's work can run late and is not itself logged. The polls stop
after each list has answered ten times past the judge's settle window following the read; a missing
post-settle answer cannot pass.

- `reread`: registers 300 `old` and 300 `both` sessions. It then recreates the session bucket with
  changed `both` records and 300 `new` records, then the interest bucket with the same changes.
  The last recreate keeps the session bucket's records unchanged. Eight delete markers in each
  new bucket must not appear in either list. Every `old` and `both` row must be listed until the
  read's completed `cache warm-up` line, a delivered row never goes back, and the list is exactly
  the bucket after it. The listener reaches NATS through `refillrig readhold`, a relay that passes
  every byte on unchanged but the frames it holds. Each phase arms the relay for the recreated
  bucket before it continues the listener, and the relay holds the read's own watch (the consumer
  that delivers the last value of each key) from the record at half the scan's first pending count
  on, so the read cannot complete. The phase starts the recreated list's poll only once the
  listener has continued, so none of its requests waits across the stop, and `refillrig release`
  ends the hold once that poll holds a `200` that began at least 1 ms after the install line and
  has ended: the read waits for that observation, never for a set time. A hold that reaches its
  limit, 5 s (half the listener's 10 s scan idle bound), ends by itself and the phase is `INVALID`.
  The judge also requires one hold of the read's own watch before its last record, a release after
  the end of an answer it counts inside the read and before the completed line, no consumer of
  that watch made again, and no lost NATS connection, second install line or timed-out scan
  between the install line and the completed line; a phase that misses any of these is `INVALID`.
  It prints how long after that answer's end (or the hold, when later) the release came. A phase
  whose rig could not recreate its bucket or arm the relay ends the scenario.
- `interrupt`: on a 21,000-record session bucket, stops NATS the moment the read of the new bucket
  begins (its `bucket was recreated; its cache is re-read` line), either with `SIGSTOP` until the
  scan times out (or the watcher ends) and then `SIGCONT`, or with `SIGKILL` and a restart
  (`--interrupt-by stop|restart`, both by default). Nothing may be removed until a later read,
  which the listener starts itself, completes and sweeps; the verdict names which incomplete
  outcome the log shows. The bucket is three times what NATS sends before the listener
  acknowledges more (2 MB, about 6,700 of these records), so the scan cannot end on what arrived
  before the stop. The `SIGSTOP` mode starts `listener-quick-reread`, a test build of the listener
  whose session registry ends a read that delivers nothing for 2 s as timed out and reads the
  bucket again 500 ms later (`-X main.sessionScanIdleBuild=2s -X main.sessionRereadDelayBuild=500ms`),
  in place of the production 10 s and 5 s, so the phase fits its 20 s before the next tick on a slow
  machine.
  Both modes wait for a list poll that began after the interruption before allowing NATS to
  resume the read.
- `recreate-live`: recreates the session bucket under a running listener before the next possible
  self-health tick, so the tick cannot be what reads it, in two shapes: an old stream shorter than
  the new one, and one longer (the old bucket's records written three times). The old bucket has a
  30 s `MaxAge` (the listener adopts a bucket's), 3,000 `same` and 3,000 `chg` sessions, and `hb`,
  whose old record expires 3.5 s after the recreate; the new one holds `same` unchanged, `chg` with
  changed titles, 3,000 `new` and `hb` renewed. The recreate lands 200 ms after a watcher probe,
  leaving most of the two-second interval for the fill. The rig stops NATS when the watcher
  finds the recreate. It waits for an answer to a list request that began after `hb`'s latest
  possible expiry, then resumes NATS. Each shape passes when the watcher finds the recreate and
  completes the read of the new bucket before the tick, with no self-health failure or rebuild.
  Every `GET /v1/sessions` answer includes every record of the old copy, `hb` included,
  until the read completes.
  Before the copy stops following, an answer must not show new-only records while omitting old
  records. A NATS consumer could move to the new stream and resume past the sequences that the
  old stream covered. After the read and the fill complete, the list must match the new bucket.
  A listener that finds a recreate only by the self-health tick's `Check` fails both
  shapes: in the longer one the finding comes only after the tick; in the shorter one the copy
  still follows when the old records expire, 8 s after the recreate, and its answers then miss
  `same` records. `refillrig recreate -fill-log` records when each record of the fill was acknowledged, so a
  read that begins before the fill is done is judged against what the bucket held. NATS can send
  2 MB before the listener acknowledges more (the push consumer's flow-control window); the 9,001
  records exceed that window, so the stop can hold the read back. Each shape runs once: an
  `INVALID` shape is the part's verdict.
- `refuse`: a start on 12,000-record buckets, where every list answer is the refilling `503` with
  `Retry-After: 5` or the whole bucket and no gauge has a sample while its list refuses. With NATS
  down, both lists must serve their copies within the stale bound (10 s for the
  `listener-short-stale` of `--binaries`, 2 minutes for a production listener). Past the bound,
  they must answer the refilling `503`, and `/metrics` must have neither gauge's sample. The test
  then checks for a complete `200` within 30 s of NATS's return with both gauges equal to the
  lists. It also checks empty buckets, which answer `200 []` and `0` samples. NATS stays down until
  each poll has answered ten times at least 5 s past the bound.
  `--during-refuse <command>` runs while both lists refuse and `--after-refuse <command>` once they
  are whole again, each with `bash -c`, `ENVOY_URL` and `REFILL_RIG_ROLE`, `REFILL_RIG_HOLDER` (a
  registered session whose topics make it that role's holder), `REFILL_RIG_SESSIONS` and
  `REFILL_RIG_DIR` exported, so another client (an MCP host, Dispatch) is checked in the same
  window; their output is in `refuse/during-refuse.log` and `refuse/after-refuse.log`.

Each scenario prints `verdict <scenario> PASS <what it saw>`, `FAIL <reason>`, or
`INVALID <reason>` when the run missed the window it was there to observe (no poll inside the read,
a hold of a `reread` read that reached its limit, a scan that finished before the interruption, a
read that began before the bucket was filled, a self-health tick inside the read of
`recreate-live`), which is never a pass.
It exits 0 when every verdict passes, 1 on a `FAIL`, and 4 on an `INVALID` with no `FAIL`.

The Bazel target runs seven shards: reread, each interrupt mode, each live recreate shape, boot
and empty buckets together, and outage. A shard fails if it does not record its assigned verdict.
Each shard uses its own NATS loopback address and listener port. The test is Linux-only.
The listener test `TestListsRefuseAfterTheBoundWhileNATSIsDown` checks the two-minute default
bound against a controlled clock.

`--binaries <dir>` runs the refill rig, `fixturebuckets`, `loopbackhost`, the listener, `listener-quick-reread`, `listener-short-stale` and natsd of that directory, built from this checkout, and builds none of them, so the run needs no Go.
Without it the script builds each with the host `go` into `<out>/bin`.
With it, the script refuses, before it creates or removes anything, an `--out` that shares a tree with that directory: the same directory, one inside the other, or either reached through a link to the other.
`e2e-refill.test.sh` (`e2e_refill_test`) checks each of those refusals, and that disjoint directories pass, with stand-in programs and no NATS or listener.
`--listener-bin` and `--natsd-bin` run other builds, such as a listener with a planted fault. A
listener given with `--listener-bin` also runs the `SIGSTOP` mode of `interrupt`, at that build's
own waits (a 10 s scan idle timeout and a 5 s wait to read again in a production build).
The listener must log `self-health monitor started` after arming its monitor; an older binary that
does not emit it cannot supply the tick bound and the run fails.
A natsd given with `--natsd-bin` must honor `-a` and `-p`:
the run claims its address, passes it with `-a` at each start, and refuses a server that reports another host.
The evidence (each scenario's listener and NATS logs and every poll, one JSON line each) goes to `--out`
(default `$TEST_UNDECLARED_OUTPUTS_DIR/envoy-e2e-refill` under a Bazel test, else `$TMPDIR/envoy-e2e-refill`).
`E2E_REFILL_NATS_PORT` (14232) and `E2E_REFILL_PORT` (19030) move the ports.
NATS listens on a loopback address the run claims for itself
(`lib/nats-host.sh`: a `127.a.b.c` on Linux, 127.0.0.1 elsewhere) and is restarted on that address,
so its URLs in the output name that address.

A record's set and variant are in what the listener keeps of it: the session id names the set, a
session row's title (`refill <set> <index> v<n>`) and an interest row's directory
(`/refill/<set>/v<n>`) name the variant. The listener drops a registration's topic that no stream
subject captures, so no seeded record carries its variant in a topic. `refillrig register` asks for
each session's own consumer, as a plugin does: the listener refuses a registration that asks for
none unless it comes from `@sjawhar/pi-envoy` 14.1.0 or later, and the rig names no plugin.
A registration the listener refuses with a `503` that says to ask again (one with a `Retry-After`,
or `consumer_error`) is sent again after the answer's `Retry-After` (a second where it names none)
for up to 10 s from its first refusal: a CI leg whose machine stalls for a few seconds under the
load of other tests gets that answer from a listener whose bus did not answer within the
registration's 3.5 s, and a plugin registers again after it. A registration refused past the 10 s
fails the run, as does any other refusal; the refusals of several stalls in one run do not, however
many they add up to. A run that sent any registration again ends with a line that says how many
and quotes the first refusal.

The Bazel target `//packages/envoy/scripts:e2e_refill` uses `--binaries` on `:e2e_refill_binaries`,
which Bazel builds. The remote cache serves its result while none of its inputs changed.
The CI leg keeps the evidence directory.

## check-session-consumer-list.sh

Proves on a real listener and a NATS server of its own (`internal/testnats/cmd/natsd`) that the
listener's session consumer sweep reads the stream's whole consumer list when the server reports
list positions as missing or as an unnamed stand-in, deletes the consumer of a gone session it
reaches with the floor that consumer stood at, deletes nothing it was not handed, and deletes
nothing when the list is refused. A clustered nats-server v2.15.1 reports each position of a list
page in `consumers`, `missing` or `offline`, and a consumer all of whose peers are offline as a
record with an empty name beside its name in `missing`; a read that counts only the answered
records stops at a page of missing names and asks the next page too early after a mixed one. The
listener asks each page after the first at the last position of the page before it, and the two
pages must share exactly one name, so a read whose count of the positions is wrong never adds up.

```bash
packages/envoy/scripts/check-session-consumer-list.sh --listener <listener binary> --work <new dir> \
  [--case missing-only|boundary|refusal|all] [--natsd-bin <path>]
```

The listener reaches NATS only through `refillrig listproxy`, a relay that passes every byte on
unchanged but the answers to `$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS`, which it rewrites by a
rules file the script moves into place before each listener run. A natsd of one server announces no
other address, so the listener cannot go around the proxy. The rewritten answers are controlled
protocol input, shaped as the server shapes them, not a reproduced cluster outage: a stand-in is
built as the server builds one, with the cluster of the captured stand-in in
`internal/bus/testdata/consumer-list/all-offline.json`, and a refusal is the server's own error page
for a cluster with no meta leader. Every rewritten entry of the proxy's log says so.

Before the cases, a first listener registers 255 `live` sessions through its route
(`refillrig register`), which creates their consumers, and `refillrig stale` creates the consumers
of 257 `stale` sessions straight on NATS, as the listener creates one, with no session record, so
the sweep reads them gone. `refillrig stale` first publishes 264 messages on the stream, and each
stale consumer starts at a sequence of its own inside them, so each has a floor no other stale
consumer has. In the server's list order (by name) the listener's
durable is at position 0, the live consumers at 1 to 255 and the stale ones at 256 to 512. Each
case snapshots the stream straight from NATS (`refillrig snapshot`: every consumer with
the floor a delete records, and each session's resume record), checks that layout
(`refillrig listrules`, `INVALID` where it differs), starts the listener with
`ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=30s`, stops it once its sweep's first line is logged,
snapshots again and judges (`refillrig listjudge`):

- `missing-only`: positions 256 to 511 reported missing (the stream must hold 513 consumers). The
  listener's reads ask offsets 0, 255 and 510, each read whole; the stale consumer at 512, the only
  one it is handed, is deleted and its session's resume record holds that consumer's floor and the
  stream's identity; no missing consumer is deleted or given a resume record; every live consumer
  and the durable stand.
- `boundary`: the live consumer at position 100 replaced by a stand-in and reported missing, every
  position after 256 reported missing. The next offset is still 255 and the stale consumer at 256 is
  deleted with its floor recorded; a read that counts the stand-in's empty name asks 256, whose page
  shares no name with the first page, so none of its reads adds up and it deletes nothing.
- `refusal`: the list's first page refused. The sweep logs that it could not list the session
  consumers, naming the refusal, deletes nothing and records nothing, and the grant probe's page
  (offset 2147483647, past the list's end) passes unchanged. The probe comes with the kept-role
  sweep's first pass, inside 5 minutes of the start, so the case waits up to 330 s for it; a run
  that saw no probe is `INVALID`.

Each case prints `verdict <case> PASS <what it saw>`, `FAIL <reasons>`, or `INVALID <reason>` when
the layout differs or the run missed what it was to observe, which is never a pass. It exits 0 when
every verdict passes, 1 on a `FAIL`, 4 on an `INVALID` with no `FAIL`, 2 on a usage error and 3
when the environment cannot run it. The work directory must be new or empty, and keeps the
evidence: `command.txt` (the command line, the checkout's revision, the listener's SHA-256 and Go
build information), `verdicts.txt`, `listproxy.jsonl` (each list request with its offset, the
rules' case, what was rewritten, and the server's own and the delivered answers), `nats-1.log`,
`setup/listener.log`, and for each case its `listener.log`, `before.json`, `after.json`,
`rules.json` and `judge.commands`, which judges the evidence again. `--listener` takes any build,
such as one whose consumer list reads as the merge base's for a negative control.
`CHECK_SCL_NATS_PORT` (14242) and `CHECK_SCL_PORT` (19040) move the ports, which differ from
`e2e-refill.sh`'s so both run on one machine. The two scripts start and stop NATS and the listener
through the same helpers, `lib/listener-rig.sh`.

A run takes 2 to 10 minutes, mostly waiting: the refusal case waits up to 330 s for the grant probe,
and in an agent pod, where the probe came early, the whole run took 2.5 minutes. No CI job runs it.

## dev-postgres.sh

`dev-postgres.sh` starts PostgreSQL for local Dispatch and broker development.
See [Local Postgres](../../../docs/site/src/content/docs/dispatch/server/local-postgres.md).

## dev-broker.sh

`dev-broker.sh` starts the local broker stack.
See `docs/site/src/content/docs/broker/guides/run-locally.md` for setup.
Without `DEV_BROKER_POSTGRES_URL`, the script uses the `dispatch-pg` container from `dev-postgres.sh`.
The broker script waits for TCP (`pg_isready -h 127.0.0.1`) before it creates its database.
The image's temporary setup server can answer on the Unix socket while Postgres's TCP port, which the broker connects to, remains closed.

`lib/rig-banner.sh` reads this script's banner, and `dev-stack.sh`'s and `dev-airlock.sh`'s, from the banner's own block of the log alone, once its last line is written, and refuses a log that holds the banner's first line twice.
`approve-check.sh` reads its `dev-stack.sh` banner through that reader but leaves `PATH` unchanged.
A refused banner stops that check with an `UNKNOWN` step: exit 3, or exit 1 if an earlier step failed.

`lib/await.sh` holds the waits of `dev-broker.sh`, `dev-airlock.sh` and `airlock-check.sh`.
A wait has no time limit of its own: it ends at its fact, at the exit of a process it watches, or when the caller stops the script, and a stopped script prints the wait it was in (`dev-broker: stopped while waiting for …`).
What the broker's code has already done by the end of a wait is read once, so a broker that does it late fails: the grant once the approval page has answered, the proxy's address once the metrics port's is logged, and the lines of k47's refused calls once those of its allowed calls are there.
k47 sends its refused calls first for that: the broker logs a refusal before it answers it, and a call that it carried only after.
`airlock-check.sh`, `judge-check.sh`, `proxy-chain-check.sh` and `github-profile-check.sh` print that line from the log of the stack they stopped (`stack_stop` in `lib/await.sh` holds the stop for the first three).
Each producer that `dev-broker.sh` or `dev-airlock.sh` starts writes its own log directly and `mirror_log` copies it to stderr, so a dead mirror cannot hold back a producer's readiness line.
`dev-broker.sh`'s own output is the exception: it reaches `dev-airlock.sh`'s log through a watched `tee`, because the checks read `dev-broker.sh`'s exports from there, so the copy must be in place before `dev-airlock.sh` is ready.
A stack's script and its mirrors write to one log at once, so both print through `copy_lines` (`lib/await.sh`), a loop of the shell's own `read` and `printf`.
`cat` must not take its place: it copies one file to another with `copy_file_range`, which moves the log's shared position without the lock of a plain write, and other writers' lines are then lost.

## dev-stack.sh

`dev-stack.sh --callout` starts a development issuer, two brokers, a NATS hub, a listener and Dispatch on one machine.
Its database input is the last `--database-url VALUE` or `--database-url=VALUE` option when nonempty, then `LEGION_TEST_PG_DSN`, then `DATABASE_URL`.
Prefer an environment variable when the URL holds a password; a caller's CLI arguments are visible in the process list.
Before creating a work directory or starting a client or build, the script clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` and checks the effective URL with the shared libpq loopback guard.
It refuses any `service` or `sslpassword` key, including an empty or percent-encoded key, without printing connection-string values.
`pg_url_run` (`lib/pg-url.sh`) moves the URL's password into `PGPASSWORD`, and reads a query key as libpq does, with percent escapes decoded and the spaces around it dropped, so `password ` is the password too.
The SSL-key passphrase is refused because libpq reads one from no environment variable, so it would stand in psql's arguments.

Dispatch's migrations need `vector` and `btree_gin`.
`pg_textsearch` is optional in a database that does not hold it: preload it in `shared_preload_libraries` to rank search by BM25; without it Dispatch uses PostgreSQL's built-in ranking.
Where the database already holds the extension and the server does not preload it, Dispatch refuses to start.
A new database copies `template1`, so it can already hold the extension.
For `pg_textsearch` 1.5.1, set `pg_textsearch.compress_segments=off`: the compressed posting reader can read beyond a segment and fail reads or vacuum ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584), fixed in 1.6.0).
`dev-postgres.sh` supplies these development settings.
The stack creates and drops its own broker and Dispatch databases and checks that each derived URL selects the intended database.

`DEV_STACK_LOG_DIR`, when set, is the directory each process of the stack writes its log in while it runs, in place of the work directory's `logs/`, and the banner's `logs:` line names it.
The run's tokens, keys and secrets stay in the work directory, and no server writes one of them in its log.
`nats-callout-sessions.sh` sets it to its Bazel test's undeclared outputs, so a run killed at its deadline keeps each server's lines; a caller that reads `$DEV_STACK_DIR/logs` leaves it unset.

## dev-airlock.sh

Brings up the whole local surface the airlock's checks run on, with no container
runtime and no cluster, and prints the exports a check needs. It runs
`dev-broker.sh` for Postgres, `dev-oidc-issuer`, the six built binaries and that
script's own broker, and reads what it printed, rather than starting any of that a
second time. On top it starts a `cmd/dev-proxy-stands` of its own (the stand-in
services S and T, the GitHub, Google and Microsoft endpoints and the AWS service, the `ca` stand,
the stand-in of Certificate Authority Service, and the anthropic kind's Admin API at
`api.anthropic.com` with the IAM `generateIdToken` and Anthropic token exchange the broker mints
its tokens at), which is a second such process: `dev-broker.sh` starts one too, for the GitHub its
own `github-app` secrets mint at, and this script points nothing at that one. It then writes a
profiles file (`BROKER_PROFILES_FILE`, in the kinds form: a `kinds` list of a test kind for each
stand-in and the `anthropic` kind as the deployment writes it, the `github-app` secret's profile,
`AIRLOCK_PLAIN_GITHUB` of an untagged copy of that App, and the narrowed anthropic secret's
profile) and a memory store whose secrets each name their kind in a `proxy` tag, gives the
`ca` stand the profiles file's hosts as its policy, starts **two** broker processes on a database
of their own with the whole `BROKER_AIRLOCK_*` block and the proxy chain's settings, puts one TCP
front
over both brokers' API ports and one over both proxy ports (`dev-airlock-stands
front`, round-robin per connection), and enrols one pod session the way the Legion
daemon does — a service login at `POST /v1/launcher-credentials/token`, then
`POST /v1/enrollments` of kind `pod` — so `agent-secrets self` answers `kind: pod`.
It keeps that session's lease alive for as long as it runs, with the renewer the
Legion worker shim gives a pod: `agent-secrets renew --pod-token-file` on the pod
token `dev-oidc-issuer` rewrites in place. The broker ends a session whose lease
(`BROKER_LEASE_SECONDS`, 900 seconds by default) passes unrenewed, and every grant
of it with it, so without the renewer a check that holds a grant for longer would
have its calls refused 407 midway.

Each broker takes its proxy's intermediate from the `ca` stand (`BROKER_PROXY_CA_POOL`,
`BROKER_PROXY_TEST_CA_URL`), as a production pod takes it from its pool, and the script
waits for each broker's `proxy intermediate` line: every call a check makes through the
proxy verifies a chain of test root, test intermediate and leaf. `AIRLOCK_CA_CERT_FILE`
is a file of the stack's two roots, that test root and the stands' own authority, which
a client of the stack trusts; `PROXY_ROOT_FILE` is the test root alone. The brokers and
the `ca` stand date their certificates by one clock file, `PROXY_CLOCK_OFFSET_FILE`
(`BROKER_PROXY_TEST_CLOCK_OFFSET_FILE`), which holds `0s` until a check writes another Go
duration into it. `PROXY_CA_URL` and `PROXY_CA_POOL` name the stand and the pool,
`PROXY_STANDS_CA_CERT_FILE` and `PROXY_STANDS_CA_KEY_FILE` the stands' own authority, which
a check can mount as a broker's self-signed pair.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/dev-airlock.sh
```

Everything it makes lives under `${TMPDIR:-/tmp}`, as `dev-broker.sh`'s work
directory now does. Each bound host (`s.airlock.test` and the rest) listens on port
443 of a loopback address of its own, because the airlock refuses a request whose
`Host` header is not its CONNECT target and a client writes the port into that
header for every port but 443. `dev-airlock-stands` binds each at the first address at or
above 127.0.0.2 that has port 443 free and reports it, and the script reads that report, so
a second stack takes other addresses. The bind itself is the choice, since an address found free
beforehand could be taken before the bind. When none is free, the start fails and the log lists
the port's listeners (`ss -ltnpe`). The airlock's secrets are owned by the service the
enrolled pod runs as, so its requests for them are granted at once; the
`azure-login` secret and the two `anthropic-federation` secrets
(`AIRLOCK_ANTHROPIC_NARROWED`, `proxy-narrowed=true` with one profile of the kind's three
`allow` rows, and `AIRLOCK_ANTHROPIC_KIND`, with none) are human tier, and the exports
name the approver and the sign-in URL a check approves them with. `api.anthropic.com`
resolves to the Admin API stand on `AIRLOCK_ANTHROPIC_ADDRESS` (`BROKER_AIRLOCK_TEST_RESOLVE`), and the
broker mints at the IAM and token exchange stands (`BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL`,
`BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL`); a POST of `{"expires_in": <seconds>}` to
`AIRLOCK_ANTHROPIC_ANSWER_URL` changes the lifetime the exchange answers.

`POD_GITHUB_WRITE` is a pod's GitHub profile, as `GITHUB_WRITE` is a deployment's: a value token
of `GITHUB_WRITE`'s permissions on the owner `acme` (installation 8, which holds them), asked for
by the service the pod session enrols as, behind the kind `podgithub`, which binds `github.com`,
`api.github.com` and `uploads.github.com`. Its source is `AIRLOCK_POD_GITHUB_APP`, a copy of the
App tagged with that kind. With `DEV_AIRLOCK_PROXIED_GITHUB=1` the `github-tls` stand answers
them on port 443 of `AIRLOCK_GITHUB_PROXIED_ADDRESS`, and the brokers are told that address for
them and may dial them there; `scripts/e2e/pod-airlock.sh` sets it and points the machine's own
`/etc/hosts` at that address.
Without it the stack says nothing of those names, so a call through the proxy resolves them as
it resolves any host and reaches GitHub, as `airlock-check.sh`'s k7 and k9 do.
`DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME` (a Go duration, an hour unless set) is how long the GitHub
stand's installation tokens last; every route refuses a token 401 once its `expires_at` has
passed. The GitHub stand serves git over HTTP for each bare repository under
`AIRLOCK_GITHUB_GIT_ROOT`, a clone or a fetch to a token of `contents` at read and a push to one
at write, redirects a job's log to S by its address for a token of `actions` at read, and answers
every call it took at `AIRLOCK_GITHUB_CALLS_URL`, each credential named by its SHA-256 alone.

The `bound-github` check uses the App fixture `GITHUB_ROUTED_TEST`. It holds installations 7
(`acme-org`) and 9 (`beta-org`). The separate `GITHUB_PUBLIC_TEST` fixture grants a stored
token for `upstream/u`. A GitHub request cannot select that token by carrying the App's
placeholder. The stand records each call at `AIRLOCK_GITHUB_CALLS_URL`. To simulate a lost
comment response, POST to `AIRLOCK_GITHUB_DROP_URL`; the stand writes the comment but cuts
the response.

Options: `--keep-values` and `--no-kind`, the two negative controls
(`BROKER_AIRLOCK_TEST_KEEP_VALUES` and `BROKER_AIRLOCK_TEST_NO_KIND`),
`--idle-seconds N` (`BROKER_AIRLOCK_IDLE_SECONDS`; check k9's control sets 60),
`--one-broker`, and `--help`. A usage error exits 2, and so does a
`DEV_AIRLOCK_PROXIED_GITHUB` other than `1` or a `DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME` that is no
duration.

## proxy-chain-check.sh

Runs the checks of the proxy's chain on the local stack (`dev-airlock.sh --one-broker`)
and prints, for each property, what it expected beside what it got, in the same result
block as `judge-check.sh`. It moves the stack's clock by writing `PROXY_CLOCK_OFFSET_FILE`,
so it drives days of a broker's life without a restart, and makes each call at a moved
clock with `openssl s_client` under `agent-secrets`, through the grant's own proxy URL,
verifying the chain the broker presented against the test root alone at that moment
(`-attime`). A step that needs another broker starts one beside the stack's, with the stack
broker's environment (`lib/exec-env.sh`), and points the two fronts at it. The stack's start,
its banner reading and the extra-broker launch are `lib/check-stack.sh`, which `judge-check.sh`
sources too.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/proxy-chain-check.sh [k27|k21|compat]
```

- `k27`, the default: the first call's leaf chains through an intermediate to the test root
  and lasts at most 25 hours; at 5 days and 1 minute the broker logs a new intermediate and
  the call succeeds; with the `ca` stand failing from day 4, the leaf at 6 days and 12 hours
  ends no later than the old intermediate; when the stand answers again the broker logs a
  new intermediate; a second process is not ready while the stand fails; a broker rolled onto
  a profiles file with a new host, at the generation after the stack's, before the stand's policy
  names it is not ready, and after the policy is applied the call to the new host succeeds. From
  that roll on, the stack's own broker, at the stack's generation, answers `503 POLICY_STALE`, and
  no step calls it. Its negative control is a broker with `BROKER_PROXY_TEST_RENEWAL_MARGIN=0s`,
  which at 5 days and 1 minute still signs with its first intermediate and logs no renewal.
- `k21`: a broker whose mounted `BROKER_AIRLOCK_CA_CERT_FILE` and `BROKER_AIRLOCK_CA_KEY_FILE`
  are an intermediate and its chain to its root starts, ready, and signs a leaf a client
  verifies against the root alone; its control, the same intermediate with no chain, is
  refused at start.
- `compat`: `agent-secrets` built from a release before the chain (`--old-client-ref`, the
  newest public `legion-envoy-v*` release by default), given a release that carries two roots
  (`BROKER_PROXY_RELEASE_ROOTS_FILE`), writes both into its bundle and reaches S through a broker
  signing under either; its control, a release carrying one root, cannot verify a broker
  signing under the other.

It ends `check <part>: passed`, `check <part>: failed (<n> of <m>)`, or `check <part>: UNKNOWN`
when it evaluated no property, and exits 0 only when every property passed. It needs what
`dev-airlock.sh` needs and openssl 3; `compat` also builds the old client from git. Each bound
host listens on port 443 of a loopback address, so run it where this user may bind 443, as in
a container's network namespace. `--keep-stack` leaves the stack and the run's work directory
up.

## airlock-check.sh

Runs one `before_merge` check of the airlock's verification document
(dispatch://INFRA-1352/artifact/verification-md) end to end and says whether it
passed, so the implementer who records the result and the tester who re-runs it read
the same evidence. It starts the stack the check needs (`dev-airlock.sh`, with the
options that check's negative control asks for), runs the check's steps, runs the
negative control, stops the stack, and prints a result block to paste into `dispatch
result` — what the check expected, what this run observed and what the control did —
then one `PASS:` or `FAIL:` line for each property the check's outcome sentence
names and one for its control, an `UNKNOWN:` or `DEFERRED:` line for a property this
head does not build (no pass), and last `check <id>: passed`, `check <id>: failed
(<n> of <m>)`, or `check <id>: not every property judged (...)`, which exits 3.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/airlock-check.sh k3
```

`<id>` is `k1`, `k2`, `k3`, `k4`, `k5`, `k6`, `k7`, `k8`, `k9`, `k15`, `k47` or `bound-github`.
`--keep-stack` leaves the stack and the run's work directory up to look at a failure
with, `--help` prints the usage, and a usage error exits 2. `k9` is a long run — ten
minutes of connections and two stacks, about twenty-five minutes in all; `k47` builds
two control brokers and takes about ten; every other check takes a few minutes.

`k8` runs `envoy-broker profiles check <copy> --against <the head's file> --secrets-json
<store list> --config <descriptor> --against-config <descriptor>` on ten copies of the stack's
profiles file, each but the one that is no JSON at the head's generation plus one, as a changed
file must be. The store list is the fake store's tags in `gcloud secrets list`'s form, since a
profile with no `proxy` string takes its kind from its source's tag and the check answers 3
without them, and the descriptor, on both sides, is the one `envoy-broker policy-config
descriptor` makes of the stack broker's own settings, since the copies change the profiles file
alone and the check answers 3 at an equal generation without it; a descriptor the broker cannot
make, or one with no digest, fails the check there. The copies are a kind with no host,
a kind's new host, header and variable, a kind's changed `fields` (an `UNKNOWN:` line: the
named-fields slice builds them), a new row of a kind's `allow`, a new row of a profile's
`allow` inside its kind's, a kind removed, a kind naming a secret, and a file that is no
JSON. The removed kind is run twice: against the store as it is, where a secret still
tagged with that kind is refused and the copy with it, and against the store with that
kind's secrets untagged, where the copy passes and lists the kind removed. It starts a
local broker on each failing copy and reads its refusal, then gives a test key a judge
tag of 1800 seconds and reads the policy load's refusal; the head's file against itself
and the same key at 900 seconds are its control. The pull request half of k8 is the
deployment's.

`k47` is the `anthropic` kind's check: it prints the kind, and for each anthropic
secret approves its grant as the stack's person and sends, with the placeholder as a
Bearer token, the three requests the kind allows and three it refuses, then reads the
Admin API stand's, the IAM stand's and the exchange's records, the broker's call and
mint lines, the command's environment and the release answer. It runs a parent whose
`NO_PROXY` names `api.anthropic.com` (its control, a grant of another kind, keeps the
entry), a new grant whose first call meets an exchange that answers an `expires_in` of
3601, and the rules test on a copy whose kind allows `GET` alone, with
`--secrets-json` built from the fake store's tags. Its two code controls are brokers
built from a copy of this module with one defect put in, the kind's `allow` out of the
decision and the minter's lifetime bound out, started beside the stack's with its
fronts pointed at them. It judges whether the command's environment holds the placeholder
in `ANTHROPIC_ADMIN_TOKEN`. Every call names the stand's loopback address with curl's
`--resolve`, so no call reaches Anthropic.

`bound-github` uses stock GitHub CLI 2.104.0, checked against its pinned archive digest.
It points GitHub's names at the local stand with `DEV_AIRLOCK_PROXIED_GITHUB=1`. With one
App slot placeholder, it checks REST reads under installations 7 and 9 and a GraphQL node ID
under installation 9. It verifies that the separate stored token works only when explicitly
presented and that requests with no repository or no matching App slot do not reach the stand.

No line it prints is a credential: a value is compared by its SHA-256 (the first 16
hex digits) and its length, and every line that compares one says so, which is a rule
of the verification document itself.

Four checks need more than the stack. `k1` scans the command's memory, and
`/proc/sys/kernel/yama/ptrace_scope` is 1 in a Legion pod, so only an ancestor of the
command may read its `/proc/<pid>/mem`: the scan is a small Python program
(`scripts/airlock/memscan.py`) that starts `agent-secrets` itself and scans the
descendant it started. `k6` and `k7` drive real clients and the real consumers:
`airlock-clients.sh` below installs `az`, `gcloud`, `pulumi` and `boto3`. `k6` signs
`az` in as an admin `az` command does under its grant (`az login --service-principal`
with the grant's federated token, in a throwaway `AZURE_CONFIG_DIR`). `k7` runs its
GitHub admin and Google Workspace calls under `agent-secrets` itself, and `gcloud`
with the operator's login as its access token file in a throwaway `CLOUDSDK_CONFIG`;
these are the check's own steps. `k7` fetches `shims/gh`, the two scripts it runs and
`gws/accounts.json`, whose read tier it reports, from `sjawhar/dotfiles` at main with
`gh api`. `k15` needs no stack: it builds the Lean model with `lake`, prints its
theorem statements and their axioms, and runs the comparison fuzz test for ten minutes
with a worker for each CPU the process may use (`go -C tools run ./models/cmd/models cpus`,
the count the models runner gives its own fuzz stage). It has no negative control.

Before starting `k7`, set these operator inputs. An absent or empty input is a usage
error (exit 2), reported before setup starts, and so is a broker name that is not
uppercase letters, digits and single underscores starting with a letter, the one form
`k7`'s fixtures map to a store id until their secrets take dotted names:

- `AIRLOCK_GCLOUD_SECRET`: the broker name of the operator's gcloud login, which the
  `gcloud` step reads, for example `GCLOUD_OPERATOR`.
- `AIRLOCK_GWS_READ_SECRET`: the broker name of the operator's Google Workspace
  read login, for example `GWS_OPERATOR_READ_OAUTH`.
- `AIRLOCK_GWS_ADMIN_SECRET`: the broker name of the operator's Google Workspace
  administrator login, for example `GWS_OPERATOR_ADMIN_OAUTH`.
- `AIRLOCK_GWS_TIER_KEY`: the account key in `gws/accounts.json` whose
  `tiers.read.command` the check reads, for example `operator`.

The check uses fake login values in its local store, each stored under the name the
broker reads its input's name by (lower-cased, each underscore a hyphen). These inputs
identify the consumer's existing broker names and account; they do not rename the
operator's logins.

The programs the checks drive are files, not text a run writes out. The three Go
clients are subcommands of `cmd/dev-proxy-stands`, the binary `dev-broker.sh`
builds and `dev-airlock.sh` runs: `probe-private` is `k4`'s private-address probe,
`probe-bound` is `k7`'s call to a bound host, and `load` is `k9`'s load driver and
the plain tunnel its baseline goes through. CI compiles and vets all three with the
rest of that command. The others are under `scripts/airlock/`: `k7-consumers.sh`
(the fixture and Google consumer boundary), `memscan.py`, `k6`'s boto3 steps
(`aws-boto3.py`), `k7`'s Slack poster (`slack.ts`) and `k7`'s git credential helper.

The grant's proxy password and placeholder stay out of a command's arguments, which
every process of the pod reads in `/proc/<pid>/cmdline`. `load` reads the proxy URL from
`--proxy-file` and the bearer from `--header-file`, and refuses `--proxy` and `--header`;
curl reads the proxy from a config (`-K`) and the header from standard input; and `k7`'s
git step reads the proxy from `GIT_CONFIG_*`. Each file is a `<(printf …)` path.

Where a check needs a secret the stack does not hold, the run extends the stack's own
memory store and makes every broker reread it. A control that needs other
profiles or another proxy setting — `k4`'s, which turns the refusal of a loopback address
off for one host — is a second broker process on the stack's own database, authority
and stand-ins with that one setting changed, and the step's `HTTPS_PROXY` pointed at
it. Every broker the run starts of its own — that control's, `k7`'s and the ones `k8`
expects to refuse to start — takes its environment from the running stack broker
(`/proc/<pid>/environ`) with the few variables it must change put in their place, so
none of them can be missing a setting `dev-airlock.sh` gave the stack's. `k7` goes
furthest with that device: its names are the consumers' own and its hosts are the real
services, so its broker has the stack's whole environment with its profiles file, its two
ports and its public URL changed, and both `AGENT_SECRETS_URL` and the grant's proxy
point at it. Its profiles file is the stack's with the consumers' kinds added, at the
generation after the stack's: its first load commits that generation as the policy head,
and from then on the stack's own brokers answer `503 POLICY_STALE` to every request,
decision and release, so every step after it goes through this broker. Before it starts,
the `ca` stand is given that file's hosts as its policy, as a deploy applies the pool's
issuance policy before a roll, and the broker is ready once it logs its intermediate: a
broker takes only an intermediate that permits exactly its own bound hosts, and one with
none completes no TLS handshake on its proxy port. `k5`'s control is a second stack under
`--keep-values`, `k6`'s a second stack under `--no-kind`, and `k9`'s a second stack under
`--idle-seconds 60`.

`k6` approves its own human-tier grant the way a person does: a pod session has no
operator, so the run signs in at the stack's issuer, which signs the approver in with
no page to fill, reads the request's page and posts the decision back with an `Origin`
header and each `printed` record and signed `scope_digest` the page printed, without which the
broker refuses the form `403 PAGE_TOKEN_INVALID`. `k9` runs each broker with `GOMAXPROCS=1`
by exporting it into the environment it starts the stack with, since `dev-airlock.sh`
has no option for it, and reads each
broker's CPU time from `utime` and `stime` in `/proc/<pid>/stat` and its peak memory
from `VmHWM` in `/proc/<pid>/status`, which is the quantity `getrusage` reports as
`ru_maxrss` for a process one can wait on — these two are `dev-airlock.sh`'s children,
not the check's.

It needs bash, curl, jq, go, python3, openssl, node and psql; `k2` and `k7` also need
`gh` (`k2`'s own step and the negative controls of `k2` and `k7` run the
`agent-secrets` of the pinned release before the airlock, `OLD_CLI_DEFAULT_TAG` in the
script, which `AIRLOCK_OLD_CLI_TAG` overrides, and `k7`'s consumer files come from
`sjawhar/dotfiles`), `k6` and `k7` need `bun`,
`wget`, `git`, `uv` and the clients `airlock-clients.sh` installs, `k9` needs `git`,
and `k15` needs `lake` from the Lean toolchain the environment names; `bound-github` fetches its gh from
github.com. Each bound host
listens on port 443 of a loopback address of its own.
The stand binds the first free one, so a second stack can run beside the first.

## github-profile-check.sh

Runs the end-to-end checks of the broker's GitHub credentials on a local stack of its own: `p1`,
the profiles file served; `p2`, a GitHub profile's token asked for with its permissions cut to
what the installation holds; `p3`, a proxied profile's token kept in the proxy and sent only where
its kind allows; `p4`, a body carrying the removed `github_app` field refused
`GITHUB_APP_FIELD_REMOVED`; `p5`, a dotted App's access words served, its own name refused and a
target outside its accounts refused; and `p6`, the App's own token put only into a `GET` or a
`HEAD` under `/app`. It prints one `PASS` or `FAIL` line for each property they name, then
`all <n> assertions passed` when every one passed, so a reader tells a complete run from a
cut-off one.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/github-profile-check.sh
```

It starts `dev-broker.sh`, whose profiles file declares the kind `github` and the namespace
`demo`, names three of its uppercase `github-app` secrets, the two proxied profiles
(`DEMO_GITHUB_READ` and `DEMO_GITHUB_ADMIN_READ`) whose source is `DEMO_GITHUB_APP_PROXIED`, a copy
of `DEMO_GITHUB_APP` tagged `proxy=github`, and `github.demo.app`, the profile of the App's own
token of `github.demo`, a dotted App that serves its five access words with no profile of theirs.
It sets `DEV_BROKER_GITHUB_PERMISSIONS`, so the App's installations hold less than the profiles
and the words ask for, and `DEV_BROKER_PROXIED_GITHUB_IP=loopback`, so the stand-in GitHub is
served over TLS on port 443 of the first loopback address that has it free,
where the broker's proxy reaches it as `api.github.test`. It is the one driver that hands the
stand-in an installation map (`dev-airlock-stands --installation-permissions`). It enrols one pod
session of the service that owns the secrets, as the Legion daemon enrols a worker pod.

- `p1` reads the broker's `broker: profiles applied` line, runs `broker profiles check` on the
  stack's file with the store's tags (`--secrets-json`), which reports each profile and the
  namespace `demo` added, and adds an uppercase `github-app` secret no profile names to the store,
  which is refused `PROFILE_REFUSED` naming `github-app-by-name`.
- `p2` reads the token request the stand-in recorded, the broker's left-out lines and the values
  answer's `github_left_out`, drives an empty cut (`PROFILE_MINT_REFUSED`, no token request) and a
  token wider than asked (`MINT_FAILED`, given back).
- `p3` runs a child under each proxied profile: its value, sent straight to the stand-in, is
  refused; its read through the proxy reaches the stand-in with a minted token; a `POST`, which
  the `github` kind's `allow` does not hold, is refused by the proxy and reaches nothing; and the
  stand-in's deploy-key, organization-installations and commit-status routes answer by what the
  cut left in each token.
- `p4` posts a `github_app` body with `curl` to `POST /v1/requests` and
  `POST /v1/grants/{id}/values`.
- `p5` runs `github.demo.read --target acme-org`, whose token request the stand-in records with
  the `read` permissions cut; asks for `github.demo` by its own name, which is refused
  `PROFILE_REFUSED` naming `github-app-by-name` and the five words, `github.demo.push` among
  them, and runs nothing; and asks for `github.demo.push --target other-org`, which is refused
  `TARGET_REFUSED` with no token request to the stand-in.
- `p6` runs a child under `github.demo.app`, as `github.demo.app=DEMO_APP_TOKEN` since a dotted
  name is no shell name and gets no variable of its own: its `GET /app` through the proxy reaches the
  stand-in, which verifies the token as the App's own and answers 200, and its
  `POST /app/installations/<id>/access_tokens` is refused by the proxy, `403 APP_TOKEN_REFUSED`,
  so the stand-in is sent no such call.

No line it prints is a credential: a child prints the status of each call and no part
of any answer, a token read back from the stand-in is printed by its length, and a
refusal is printed as `agent-secrets` wrote it. Every line names the exit or HTTP status
it read. When the stack does not start, or the session cannot be enrolled, it prints one
`UNKNOWN` line saying which and exits 3, since no property was read. It exits 0 when
every property passed, 1 when one did not, and 2 on a usage error; `--keep-stack`
leaves the stack and the run's work directory up to look at a failure with, and
`--help` prints the usage.

Its negative control swaps the broker and drops the namespaces list (and `github.demo.app`) for
it: `DEV_BROKER_BROKER_BIN`, which it passes
to `dev-broker.sh`, names a broker binary that script starts in place of the one it
builds, and a broker built before dotted names fails `p5`, `p6` and the two lines of `p1` that
want the namespace and the reason `github-app-by-name`. Such a broker reads no `namespaces` list,
so the control sets `DEV_BROKER_PROFILES_WITHOUT_NAMESPACES=1` too, which `dev-broker.sh` takes to
write the profiles file without the list and without `github.demo.app`:
`DEV_BROKER_BROKER_BIN=<a broker built before dotted names>
DEV_BROKER_PROFILES_WITHOUT_NAMESPACES=1 scripts/github-profile-check.sh`. It needs bash, curl 7.84 or
later, jq, go and setsid, and a machine that
lets this user bind port 443 of a loopback address, as a Legion pod does; elsewhere the stand-in
cannot bind it and the run is `UNKNOWN`. It takes a few minutes once Go's build cache
holds the stack's binaries; on a cold cache it waits for `dev-broker.sh`'s six builds
under a bound of their own, up to 30 minutes. The stack runs in a session of its own and
is stopped as one process group, so a stop during the build ends that build with the
stack.

## project-secrets-check.sh

Shows on the local stack that a private Dispatch project's secret goes only to a
credential that names the project (R11 of dispatch://INFRA-3862). It starts one
`dev-stack.sh --project-access` run, makes `PRIV` private (owner carol, access list
bob), writes `PRIV_KEY` (tagged `dispatch-project=PRIV`, shared, agent tier, and `proxy=priv`, the kind the stack's profiles file declares) and
`PUB_KEY` (untagged), and drives six callers. For each it runs `agent-secrets request`
of the two secrets and one trade (`packages/cipher-client/scripts/print-trade.ts`,
which prints the token's `project_scope` and `projects` from the broker's
introspection), and prints one `PASS` or `FAIL` line per answer, naming the caller and
the secret. The last line is `project-secrets-check: <n> rows ran, <m> passed`; it
exits 0 only when all 16 rows ran and passed.

```bash
cd packages/envoy && LEGION_TEST_PG_DSN=... bash scripts/project-secrets-check.sh
```

| Caller | What passes |
| --- | --- |
| PRIV's pod (`legion-priv-worker`, mapped to PRIV for carol by its exchange entry) | its trade is `named` with `["PRIV"]`; after `agent-secrets enroll --pod --service legion-priv`, `PRIV_KEY` and `PUB_KEY` are granted |
| carol's session listing PRIV (`AGENT_SECRETS_PROJECTS=PRIV`) on the stack's machine, which no machine registration names | avenue F's refusal (`machine_not_registered` at the trade, `MACHINE_NOT_REGISTERED` at enrollment); before F's check exists, only a `person`-scope token with `["PRIV"]`, and both secrets granted. The line says which branch ran |
| alice's session listing PRIV | her trade is refused (her person cannot see PRIV) and her enrollment is refused `PROJECT_NOT_VISIBLE` |
| carol's session naming nothing | `PUB_KEY` granted, `PRIV_KEY` denied `project-not-named` |
| the machine's own session | its trade names no project, `PUB_KEY` granted, `PRIV_KEY` denied `project-not-named` |
| PRIV's pod behind the airlock | a request through the proxy that spends the `PRIV_KEY` placeholder is served by the bound host (the host's own answer is read); after carol is taken off PRIV and the broker's 30-second K3 cache has passed, the next request's `CONNECT` is refused 407 |

carol and alice each sign in with `agent-secrets login` on a box of their own (a HOME,
key directory, sign-in store and `agent-secrets-helper` each), at the stack's issuer.
Their sessions read no sign-in, so `agent-secrets register --exec` sends them to the
box's helper, which enrolls them under the person's sign-in with the projects the
session listed.

The negative control writes `PRIV_KEY` with no project tag; its `proxy` tag stays. Every caller then gets it,
and the run exits 1 with the line `control: the first caller that got PRIV_KEY although
it should have been refused: <caller>` (on the right stack, carol's session naming
nothing):

```bash
LEGION_TEST_PG_DSN=... bash scripts/project-secrets-check.sh --control untagged
```

Live mode runs the session half against a deployment and writes nothing:

```bash
bash scripts/project-secrets-check.sh --broker-url <broker> --secret <NAME>
```

Its environment names the pod's exchange token (`AGENT_SECRETS_MACHINE_TOKEN_FILE`),
the pod's enrolled key directory (`AGENT_SECRETS_KEY_DIR`), the operator's helper with
its machine login (`AGENT_SECRETS_HELPER_SOCK`), and an account token the broker lists
in `BROKER_API_ACCOUNTS` (`AGENT_SECRETS_ACCOUNT_TOKEN_FILE`), the only caller the
broker lets read a token's introspection. A missing one of the first three exits 2; a
missing account token fails the trade line as `UNKNOWN`. It runs the pod's trade (which
names the project), the pod's request for the secret, and the operator's session
listing that project, which reads F's check as the stack's row does. It takes no
Dispatch URL, since nothing of the session half reads one.

Dispatch's access writes cannot make this run's rows: `PUT /api/v1/projects/{key}/access`
refuses a switch to private in this release (`409 PRIVATE_SWITCH_UNAVAILABLE`), and its
owner and list writes need the project's owner or an administrator (`DISPATCH_ADMINS`)
signed in, which this run is not. So the run writes Dispatch's rows directly, reads them
back, and says so on its output. The writes are two functions:
`standin_put_access_private` makes PRIV private with carol its owner and bob on its
list, what `PUT /api/v1/projects/PRIV/access {"visibility":"private"}`, which this release
refuses, and `PUT /api/v1/projects/PRIV/access/persons/bob@example.com` would write; and,
in the airlock row, `standin_put_access_owner` gives PRIV to bob, what `PUT
/api/v1/projects/PRIV/access {"owner":"bob@example.com"}` writes. The rows need the access
schema (`projects.owner`, `projects.visibility`, `project_access`), so on a Dispatch
without it the run stops before any row and names the route the write stands in for.

The driver needs what `dev-stack.sh` needs (Docker included, for the airlock's stands), `bun` with
this repository's packages installed, and a few minutes.

## callout-check.sh

Proves, on the whole local stack behind the NATS auth service, what the hub lets a
connection reach: `check c-callout-live` of the NATS auth service's verification.
`dev-stack.sh --callout` is that stack: natsd behind the auth callout, the service in two
brokers on one database, and the listener and Dispatch connecting as services with the
NATS-audience tokens the issuer writes them. All of what `--callout` adds is in
`lib/callout-stack.sh`, which `dev-stack.sh` sources on every run; without the option each
addition is empty. The check prints one line per property:
a session subscribes its own delivery channel; it is refused another session's, in
nats-server's own words (`Permissions Violation for Subscription to "..."`); a connection
with no credential is refused, and a token neither broker issued is refused (a stand-in token
endpoint plays the other broker), each in nats-server's own `Authorization Violation`, the only
answer `natsprobe` exits 4 for; the hub lists the listener's connection authorized as
`listener/<its machine id>`; and with one broker killed, three new sessions are each
admitted within 2 s, the first counted from the kill. A session opened before the hub has
read the killed broker's close can be routed to the dead replica and refused at the hub's
authorization timeout, so the check opens the first session once the hub lists one
`envoy-broker-callout` connection fewer (both brokers' connections carry that name, with the
broker's build after it when the binary names one), and says how long the drop took. The last
line is `all 6 assertions passed` (exit 0) or `<k> of 6 assertions failed` (exit 1); a probe that
reports nothing reads `UNKNOWN` and fails.

```bash
LEGION_TEST_PG_DSN=postgres://... bash scripts/callout-check.sh   # starts and stops its own stack
# or, in a shell that exported a `dev-stack.sh --callout` banner:
bash scripts/callout-check.sh
```

With nothing exported it starts `dev-stack.sh --callout` itself, passing on its own
arguments (`--database-url`, `--binaries`), and stops it on exit, which drops its
databases; against an exported stack it kills that stack's second broker, which the stack
outlives. Each probe is `natsprobe` (`cmd/natsprobe`), which tries any one subject by
hand too: as a session it trades the stack's pod token for a broker token. With
`AGENT_SECRETS_MACHINE_IDENTITY=kubernetes` and `AGENT_SECRETS_KEY_DIR` set, it proves
`key.pem` in that directory and stops before the trade when that file cannot be read or is
not a PKCS#8 P-256 key; otherwise it proves a fresh key. A `dev-stack.sh` banner exports
`AGENT_SECRETS_KEY_DIR` for a directory with no `key.pem`, so in that shell run the probe as
`callout-check.sh` does, under `env -i` with only the variables a trade reads, or unset
`AGENT_SECRETS_KEY_DIR` first. As a service it presents `--service-token-file`, and
`--no-credential` presents nothing.

## clickhouse-identity-rig.sh

Runs check `c-broker-identity`: the event store's reader, Redpanda Connect, reading ClickHouse's two
durables through the identity the NATS auth service admits it by, the CONNECT user `clickhouse`
and an issuer-signed NATS user JWT as its password, on a throwaway three-server cluster that keeps
every client in the global account behind the auth callout (`calloutd`, the broker's decision
code), and writing into `events.bus` on a ClickHouse server. The notification stream comes from
`testnatsstream.Provision` and ClickHouse's durable from the listener's own create
(`bus.Client.EnsureClickHouseDurable`). It checks that the reader reads through each round of
server restarts (`RIG_RESTART_ROUNDS`, `RIG_RESTART_SIGNAL`, `RIG_REFUSE_RECONNECT`), then counts
in the store every message published across the restarts and a credential rotation (a restart of
the reader with a new JWT, as a rotation restarts its Deployment), once the durable's 60 s
acknowledgement wait has passed since the latest of the last id, the last disruption and the last
row stored. Each message is counted by its rows in `events.bus` and in `rig.keyed`, a table keyed
by the owner's id as the typed views keep it: the count passes with none missing, none unread and
each read message one row in the keyed table (`one row per owner's id: N of N`); a second raw row
is reported, and fails it only with `RIG_COUNT_RAW=1`. The background publisher must still be
publishing when it is stopped, which a control shows the check can see. Two controls must fail:
the durable recreated with deliver policy new while messages are published, which leaves some
unread, and a JWT left to expire. It shows that a pull from another identity's durable draws
nothing, runs the negative control Verification writes (calloutd answering ClickHouse with the
other identity's grant, `-clickhouse-grant`), and judges the subjects the reader sent, from the
servers' trace logs, against `natsgrant.ClickHouse`. With `RIG_INBOX_INQUIRY=1` it also runs the
inbox inquiry, no step of the check: Redpanda Connect takes no inbox prefix, so its grant
subscribes `_INBOX.>`.

It needs a ClickHouse server that reads `$RIG_DIR/clickhouse/config.d` (linked into its own
`config.d` once `$RIG_DIR/clickhouse/ready` exists), serves its native port on 127.0.0.1:9000 and
stops at `$RIG_DIR/done`, so it runs as a build Job with ClickHouse beside it; `calloutd`,
`clickhouserig` (`internal/testnats/cmd/`), `nats-server` and `redpanda-connect` come from `RIG_*`
variables, each required. `RIG_NATS_SERVER` names the nats-server `packages/envoy` links, built
with `GOWORK=off go -C packages/envoy build $(packages/envoy/scripts/nats-server-stamp.sh) -o <out> github.com/nats-io/nats-server/v2`,
never a box's own, which may be the stock release.
Each line is PASS, FAIL or UNKNOWN, and the last counts them.
`clickhouse-identity-rig.test.sh` holds the store judge and the arguments to recorded files.

## backend-count.sh

Counts, for each test it names, the runs that passed on each store the registry holds: the
test's own subtest of each store (`onEachStore`, `cmd/cipher/store_rig_test.go`), so a store or
use change cannot pass on one store alone. The stores are the base names of the registry's files,
`internal/cipher/secretstore/backends/*.go` other than `backends.go` and the tests; a registry
with none prints `UNKNOWN: no registry file` and exits 1.

```bash
packages/envoy/scripts/backend-count.sh PACKAGE... -- TEST...
```

It runs only the named tests in only the named packages, `go test -json -count=1 -tags testhooks -timeout 5m
-run '^(TEST|…)$' PACKAGE...` with the flags of `nats-server-stamp.sh`, since the packages' tests
link nats-server, each package a `./` path under `packages/envoy`, and prints
`TEST aws=N gcp=M memory=K` for each, then `go_test_exit=E`. It exits 1 when no package or no
test is named, when a package is not a `./` path, when a name is not a Go test name, when a named
test has no passing run on some store (a test in none of the named packages included), or when go
test failed. It counts only the tests it names, so another test's store subtests cannot stand in
for a new test's.
`GO_TEST_SKIP` is go test's `-skip` pattern: the negative control
`GO_TEST_SKIP='^(TestA|TestB)$/^memory$'` makes both lines read `memory=0` and the run exit 1.
`GO_TEST_TIMEOUT` replaces the 5-minute `-timeout` for a run of its own.
The store-form test targets, `cipher_backend_count_test` and `api_backend_count_test`, run `backend-count-check.sh` as their `check` after their tests pass: it converts the target's own `test.log` with the Go SDK's `test2json` (`//bazel/go:test2json`, in the check target's data) and passes the stream to `backend-count.sh --report`.
The check puts the pinned jq (`:pinned_jq`, a copy of `//bazel/tools:jq` in its data) first on `PATH`, so `backend-count.sh` runs that jq and not the runner's.
Where `RUNNER_TEMP` is set, a standalone test run also keeps its report in `$RUNNER_TEMP/go-test-events/backend-count-*.jsonl`, one file per run.
Elsewhere it deletes the temporary report on exit; `--report` writes no events file.

## database-skips.sh

The skip reader of the module's database-backed packages: it reads one package's `go test -json` report and fails on any skip in it but those its `EXPECTED_SKIPS` table names.
A database suite skips, which go test counts as a pass and prints nothing for without `-v`, when its variable is unset, and a `t.Skip` left in one skips it with the variable set.
It runs no `go` command.

```bash
packages/envoy/scripts/database-skips.sh --report REPORT.json [-run=PATTERN] [-skip=PATTERN] --package IMPORT_PATH
```

`--report` names the report, and `--package` names its package by the import path the report gives it (`github.com/sjawhar/envoy/<dir>`); both are required, and events of any other package are not read.
`database-skips-check.sh` converts a Bazel test's own log with `//bazel/go:test2json` and checks the report in the sandbox, with the pinned jq (`:pinned_jq`, in the check's data) first on `PATH`, as `backend-count-check.sh` does.
`required-cases-check.sh`, the check of the API's issue-list targets, puts the same pinned jq first on `PATH`, refuses a run whose case record does not hold each test that `-test.run` names exactly once, and no other, then runs `database-skips-check.sh`.
To read a local run of a package, write its report with `go test $(scripts/nats-server-stamp.sh) -tags testhooks -json ./internal/dispatch/api/tests/issues/ >REPORT.json` and name the package with `--package`.
Such a run of an API test package names its scale tests as skips unless `DISPATCH_ISSUE_LIST_SCALE_TESTS=1` is set, and the tests of its `test_membership/on_request` (below) as skips unless their variables are set; give the same names to `-skip`, as the package's `<subject>_test` does, to leave them out.
`-run=PATTERN` and `-skip=PATTERN` say which tests the run that wrote the report took, as a Bazel target's `-test.run` and `-test.skip` do, each in one shape only, `^(Name|Name|…)$`, each alternative a whole test name: `Test`, `Fuzz` or `Example`, then no whitespace and no regex metacharacter, the rule the test groups list tests by.
Any other shape (`^(.*)$`, `^(A)|(B)$`, a bare name) is refused as a usage error.
An `EXPECTED_SKIPS` line of the package whose test the pattern leaves out is not held, and every other line of the package is, a line whose test the package no longer has among them, which reads UNKNOWN in the report whose pattern takes it.

It prints `SKIP PACKAGE TEST` for each skip that `EXPECTED_SKIPS` does not name, then `database_skips=N`.
The tests `EXPECTED_SKIPS` names skip by their own design in each target that does not set what they need (a released client, a recorded staging drill, an earlier build, a running Envoy stack), and are not counted.
Each of its lines is a JSON array of an import path, a test name and the reason the test skips, so a name is read exactly, whatever spaces and quotes it holds; a line of any other form is refused by name.
The table is one single-quoted shell word, so a line writes an apostrophe `\u0027`.
Where another target runs the test, the reason names that target by its label: `tools/inventory` takes the skip for no gap only where the target a line names ended the test in the same run.
A test that skips in every CI run of a target can instead leave that target by name: in `internal/dispatch/api/tests`, the `<subject>_test` of `asks`, `documents`, `issues`, `plain` and `search` leaves out the tests of its package's `test_membership/on_request` (the timing lane's `DISPATCH_BENCH_TIMING` rows, the `DISPATCH_APPEND_COST` measurement, the `DISPATCH_SEARCH_WORKERS_MEASURE` and `DISPATCH_SEARCH_BACKLOG_MEASURE` measurements, the `EDIT_TIME_SHAPES` measurement, `TestSearchReadsOnCorpus`, the `DISPATCH_RECORD_GOLDENS` recorder, the two `DISPATCH_PRIORITIES_HEAVY` measurements and the two tests of the priorities seed, `DISPATCH_PRIORITIES_CORPUS_URL` and `DISPATCH_PRIORITIES_ANSWER_FILE`), so no CI shard of it reports their skips.
`go test -tags testhooks -run` with a test's variable set still runs it as before. Each of those five packages has an `on_request_test`, tagged `manual`, which runs the group in Bazel with the variables passed through, under the small, short, 60 s budget; only the timing rows, in `issues`, `plain` and `search`, can pass there (`bazel test --test_env=DISPATCH_BENCH_TIMING=1 //packages/envoy/internal/dispatch/api/tests/issues:on_request_test`), since the append-cost measurement runs for many minutes, past the target's 60 s deadline, so run it with `go test -tags testhooks` and `DISPATCH_APPEND_COST=1`; the search workers' measurement loads the database for a minute, past the target's 60 s deadline and the 60 s default case cap, so run it with `go test -tags testhooks` and `DISPATCH_SEARCH_WORKERS_MEASURE=1`; the time of each write beside a backlog of files takes two minutes, so run it with `go test -tags testhooks` and `DISPATCH_SEARCH_BACKLOG_MEASURE=1`; the edit timing gets its variables from `scripts/edit-time.sh`; the corpus comparison needs `scripts/search-reads-compare.sh` and a corpus copy; the recorder records only in a checkout of its base commit; the two `DISPATCH_PRIORITIES_HEAVY` measurements each build a database of ten times the issues or the members, past the target's 60 s deadline, so run them with `go test -tags testhooks` and `DISPATCH_PRIORITIES_HEAVY=1`; and the two tests of the priorities seed need a database to fill and a file of answers from outside the test, so run each with `go test -tags testhooks` and its variable.
`api-no-database-skips.sh`, the `check` of the API's no-database targets, `scripts/e2e/lib/daemon-go-job-envoy.py` and `tools/inventory/evidence.py` read the same table off this script's text.
A report that is missing, empty or no test2json stream, one that holds no test of the package that passed or failed (its tests all skipped, or its `TestMain` returned before it ran them), and an `EXPECTED_SKIPS` line the report must hold and does not, print `database_skips=UNKNOWN`, name what could not be read, and exit 1.
A failed test fails the count.
It exits 0 only when tests ran, none skipped but the expected ones and none failed.
A failure prints, on stderr, each failed test, each test a failed package never finished, that package's output from its first `panic: ` on, that of its tests that did not pass, and any line test2json files under a test after that test's own `--- PASS` or `--- SKIP` (a timed-out binary's goroutine dump and a data race report among them), and the build output.

## nats-server-stamp.sh

Prints, one a line, the go flags of the stamp rule for each build or test outside Bazel that links the nats-server that `go.mod` names: `-buildvcs=false`, and an `-ldflags` whose `-X` sets nats-server's `gitCommit` to `NATS_SERVER_GIT_COMMIT` of `bazel/go/nats_server_stamp.bzl`.
Bazel stamps the same value through `//patches:nats-server-stamp.patch`, on the server's library, so every binary and test that links it carries it, and `TestTheStampValueIsTheReplacedCommit` (`internal/testnats`) holds the value to the start of the linked commit: the commit in each `replace`, or, where none of the three modules has a `replace`, the required release's commit, which `NATS_SERVER_RELEASE_COMMITS` of the same file records from its tag.
`//packages/envoy/internal/testnats:testnats_bazel_test` starts `//bazel/nats:server`, which runs `//bazel/tools:nats_server_2_15_4` as every `//bazel/nats` service does, and fails unless its INFO announces that release and that commit's first seven characters.
nats-server's `init()` puts the build's `vcs.revision` in `gitCommit` wherever the build records one, which in a checkout is the checkout's own commit, so a stamped build records none.
Its arguments are more linker flags for its `-ldflags`, since go keeps only the last `-ldflags` it is given; with arguments that line holds spaces, so read the lines into an array:

```bash
go build $(scripts/nats-server-stamp.sh) -o natsd ./internal/testnats/cmd/natsd
go test $(scripts/nats-server-stamp.sh) -run '^TestTheRuleStampsTheModuleBuiltServers$' ./internal/testnats/
mapfile -t stamp < <(scripts/nats-server-stamp.sh -s -w)
CGO_ENABLED=0 go build "${stamp[@]}" -o natsd ./internal/testnats/cmd/natsd
```

Every script and workflow that runs `go build` or `go test` outside Bazel on a package that links `github.com/nats-io/nats-server/v2/server` passes its flags, whether or not a test there reads the stamp, and `cmdtest`'s builds take them too.
A `go test` run by hand needs them where a test reads an in-process server's `git_commit` (`internal/testnats`, `internal/bus`): without them that test fails naming this script.
A missing value file, or one with no single `NATS_SERVER_GIT_COMMIT = "<hex commit>"` line, makes it exit 1 and print a flag that go refuses, so a build that takes its output as arguments stops rather than running unstamped.
Hooked builds (`forced-order.sh`) link a patched copy and take no stamp.

## forced-order.sh

Runs the forced-order tests of each package named, every `TestForcedOrder…` test, on a
nats-server whose own code carries hold points: places where a test parks the server's goroutine
(`internal/testnats/hooks.go`, `testnats.Hook`) to force an order its scheduling would only
sometimes produce — a consumer's state write held while a consumer of the same name is deleted
and created again, a JetStream API request held while its server shuts down, released before
`Stop` returns, a committed stream entry held before one server stores it.

```bash
packages/envoy/scripts/forced-order.sh ./internal/bus/
packages/envoy/scripts/forced-order.sh -server 2.10.29 ./consumernames/
packages/envoy/scripts/forced-order.sh -drop write.preIO ./internal/bus/
packages/envoy/scripts/forced-order.sh -timeout 25m ./internal/bus/
```

It copies the nats-server module the build links out of the module cache: the release `go.mod`
requires, or the module version its `replace` names (a `replace` by a directory is refused), or,
with `-server`, that stock release. It reads the copy's base release from `VERSION` in its
`server/const.go` and applies one hook set of `internal/testnats/testdata/hooked/v<base>/`: the
stock set at the directory's top, or a ported set in a subdirectory named for the change it ports
(`v2.15.4/loadlastseq-fix/`). A set whose `server.patch` hooks `lastSeqLocked` fits only a copy
whose `lastSeqLocked` is, byte for byte, the one its `zz_measure_write.go` holds between
`/*lastSeqLocked` and `lastSeqLocked*/`, and any set fits only a copy its `server.patch` applies to
with `--fuzz=0`; a copy that no set fits, or two do, is refused, and none runs unhooked. To the
copy it adds the shared `testdata/hooked/zz_measure.go` (the event, the hook and the reporting
helpers) and the set's `zz_measure_write.go` (its consumer state writer, and on 2.15.4 the
duplicate-window hooks, which read that version's own fields, and the last-sequence reads and
block helpers that `internal/lastseqfault` calls), and writes `server/zz_measure_digest.go`, the
sha256 of the hooked source tree, which a run reads as `MeasureSourceDigest`, a restart keeping it.
A hooked build links that copy and takes no stamp (`nats-server-stamp.sh`). It then runs
`go test -tags odatrace,testhooks -race -v -run '^TestForcedOrder'` (`-tags odatrace` alone in the daemon module) with
nats-server replaced by the copy: for a module of the workspace, in a copy of `go.work` with
absolute `use` paths, so every other module version is the one CI's own build links, except a
module the hooked version requires at a later release (2.10.29 adds `go.uber.org/automaxprocs`);
for a module with no workspace, on a copy of the
module's `go.mod`. A workspace that does not use the module, or that replaces a module with a
directory, is refused.
Replacements whose targets are module versions remain in the copied workspace.
The workspace and sum copies are writable inside the build, even when Bazel stages the original files read-only.
`-prepare <dir>` requires an empty existing directory and refuses it before writing if it already holds files or links.
It reads go's JSON with `jq`. Besides the hooks, one change of
nats-server's own order is in 2.10.29's patch: `setSystemAccount` stores the system account before
it starts the Raft send queue, whose goroutine reads that account to register its client. In the
released 2.10.29 a goroutine that reads first registers with no account, and every Raft message the
member sends goes nowhere, so no other member hears it; 2.15.4 hands the queue its account. So the
2.10.29 tests cover the order of its writes, not its start. Nothing else of nats-server
changes, the repository's own files are never written, and no other build sees a hook.
The hold points are `write.preIO`, `write.preRename` (2.15.4: 2.10.29 writes `o.dat` in
place), `flush.encoded`, `store.create`, `api.worker`, `client.publish`, `meta.apply`,
`stream.apply`, `vote.request` (2.15.4: a vote request one copy of a Raft group is about to
judge, in the group's own goroutine, named by the group that `meta.apply` gives a consumer; a hold
on each copy but the candidate's keeps a new group from electing its first leader), and
`dedupe.reset` and `dedupe.purged` (2.15.4: a stream update past its
re-arm of the purge of remembered duplicate ids and before it stores the new window, and a purge
that has done its work with the dedupe lock held; 2.10.29's purge takes the lock its update holds
across both steps, so no purge runs between them there), and `system.account` (2.10.29 alone: a
start with its system account stored and its Raft send queue started, whose goroutine reads that
account and reports `sendq.registered` with the account it registered its client with; a hold at the
first until the second has the goroutine read while the start waits, and it still finds the account);
`hooks.go` says where each one is. A server's shutdown, and its lame duck, report `server.shutdown`
before they stop anything and `server.down` once the shutdown has waited for its goroutines: the
hook releases every hold on that server at the first and parks none of its goroutines until the
second, so a `Stop` or a `LameDuck` with an operation held returns, and the held operation lands
or fails. 2.15.4's lame duck closes its clients first and leaves JetStream to `Shutdown`, and the
report comes as the lame duck begins, before it moves its Raft leaders.
On 2.15.4, `lastseq.check` and `lastseq.read` are a read of a subject's last sequence that has
loaded one block's per-subject state: the read of a publish's expected-last-subject-sequence
check (`LoadLastSeq`) and the read of a message get by subject (`LoadLastMsg`).
`testnats.Hooks.Fail` makes one such load fail, which is how `internal/lastseqfault` puts its
transient fault on the check alone; `-drop` takes neither, since neither has a hook call that names
it.

`-C` names the module, relative to the caller's directory, as `go -C` does (`packages/envoy` by
default), and the packages are relative to it; an empty `-C` is refused. `-server` runs that stock
nats-server release in place of the one the build links, outside the two-build window; a release
with no hook set is refused, so a module that moves to a new nats-server fails here until its
hooks are ported; an empty value is refused too. `-drop <point>` removes the hook calls that pass that point, exactly,
before the build, which is each test's control: a test holding at a dropped point fails
waiting for its hold, and with `-drop server.shutdown` the test that stops a held server
fails at its own deadline, since the stop then waits for the parked goroutine. A name no hook of
that version reports is refused before anything is built, so a mistyped point cannot fail a test
on a compile error. It fails, naming the package, when a package declares no `TestForcedOrder`
test, or runs none because every one skipped. The script reads each package's verdict from its own
events and replaces a skip-only package's `ok` with `FAIL`.
`-tests <prefix>` runs the tests whose names begin with that prefix in place of `TestForcedOrder…`,
with the same checks; the prefix is `Test` and letters, digits or underscores.
`-tests <test>/<subtest path>` runs only the subtests under that path of the one test so named, each
element of the path matched whole (`TestLastSeqFaultTheRoleClaim/leader-copy/after-reads`), and a
package fails unless one of those subtests ran; a path element is letters, digits, underscores or
hyphens. Any other value is refused.
`-norace` builds the tests without the race detector, for rows whose outcomes no timing decides.
Every build passes `-trimpath`, so the hooked copy's temporary directory stays out of the build cache's keys.
Go also writes a replaced module's path into the binary.
The copy of `go.work` names the hooked copy beside it as `./nats-server`, so two builds of one tree give the same bytes and Bazel can reuse what follows from them.
Each `hooked_copy_path_<group>_test` checks every binary in one output directory without building the other groups.
The build actions of both rules (`forced_order_binaries`, `hooked_test_binaries`) start from a seed, `forced_order_seed` and `lastseqfault_seed` (`go_module_seed`, `bazel/go/module_seed.bzl`): a Go build cache that holds the standard library and the other modules' packages compiled with the action's flags, so an edit to a file of this repository compiles only this repository's packages and the hooked nats-server.
Each build's log says how many cache entries came from the seed and how many it did not hold (`seedcache exec`), and a build that took none fails: its flags and the seed's then differ.
Build (2) of the fault cases (below) compiles nothing outside its window and takes no entry, so `hooked-binaries.sh` runs each `go test` under `seedcache exec`, not the whole script.
The race builds of `forced_order_binaries` also compile C with Zig, which lies at another path on each run: the action calls it by name and leaves out debug information, C's and the binary's, since both the path given in `CC` and the paths in that information changed the bytes.
A module with no workspace has no such name: Go reads a `go.mod`'s relative path from the module's own directory, so that build keeps the copy's absolute path and its binary differs each time.
`-build-only <dir>` builds each package's test binary into the directory and runs nothing, with a `manifest` (binary, import path and directory a line), `nats-version`, `source-digest` (the hooked tree's digest), `test2json` and, under `-build`, the `plan` and each build value its build has (`build`, `patch-sha256`, `module-sum`, `reverted`).
`-binaries <dir>` runs those binaries in place of a build, each in its package's directory with the packages side by side, through `test2json`, with the same checks of the prefix's tests and of skips.
It hands each build value to the run as `ENVOY_FORCED_ORDER_BUILD`, `ENVOY_FORCED_ORDER_PATCH_SHA256`, `ENVOY_FORCED_ORDER_MODULE_SUM` and `ENVOY_FORCED_ORDER_REVERTED`.
Where the directory's plan has the window open, it refuses to run without the build's own identity: the `build` value and, on build (2), `patch-sha256` for a reversed member, `module-sum` for the release before the first fixed one, or `module-sum` and `reverted` for a reverted release.
It refuses a build (2) directory that holds the closed window's plan alone, since that directory holds no build to run.
It also refuses `-server`, `-build`, `-drop` and `-norace`, which belong to the build.
Each binary's output reaches the log as it comes, and a binary that ends with no verdict of its package, as one that panics on its timeout does, gets its package's `FAIL` line and fails the run.

`-build linked|without-fix` makes one of the two hooked builds of the fault cases' two-build window, which `internal/lastseqfault/window` reads from the head's files alone: its planner, `window/cmd/plan` (`FORCED_ORDER_PLAN` names one built already, and otherwise go runs it from Envoy's module), prints the plan, and the script refuses a plan whose linked module or release is not the build's.
Outside the window, `linked` is the one build and sets no build value, and `without-fix` writes the plan alone and builds nothing.
Inside it, `linked` is build (1), the module version Envoy links (the release `go.mod` requires, or the cut its `replace` names), which the judge treats as a build with the fix (`ENVOY_FORCED_ORDER_BUILD=linked`), and `without-fix` is build (2), on which the declarations of harm apply (`ENVOY_FORCED_ORDER_BUILD=without-fix`): the linked cut with the fix member's own diff, `testdata/hooked/v<base>/loadlastseq-fix.patch`, applied in reverse with `--fuzz=0`, with the patch's sha256; or, where Envoy links a release at or above its line's first fixed release (`asks.Ask.FirstFixed`), NATS's release before that one, stock, with its `h1:` module sum; or, for a line with no release before its first fixed one, that release with `revert.patch` applied in reverse, with its module sum and the commits `revert.commits` lists.
The planner refuses any other module as build (2), a pre-release among them.
For a cut below its line's first fixed release, or on a line with no shipped-fix record, build (1) reads the linked module's source and refuses a cut record whose member statement the source does not bear out: `yes` where the reverse of the base's `loadlastseq-fix.patch` does not apply with `--fuzz=0`, or `no` where that reverse applies or the patch itself does not.
It refuses the cut too where that patch is missing, empty or no diff, since nothing then reads the source.
`v2.15.4/loadlastseq-fix.patch` is the change that upstream's `ef851475debdb9aebf6add5f7d19ef495331d60a` makes to `server/filestore.go`, at v2.15.4's line numbers; that commit's other file, `server/filestore_test.go`, is left out, since its hunk does not apply to v2.15.4 and no build here compiles it.
Build (2) is refused where a file it reverses with is missing or empty: `loadlastseq-fix.patch`, or `revert.patch` and `revert.commits`.
`-build` takes no `-server`, `-compile` or `-prepare`.
`forced-order.test.sh` runs the script and the real planner on fixture checkouts (`testdata/forced-order`); the planner's `-records <file>`, which `forced-order.sh` never passes, gives it a case's shipped-fix records and hub rule in place of the ones it compiles in.
`forced-order.test.sh [<part> [<planner>]]` runs the cases of one part, or every part with `all` or no argument, and builds the planner with go unless `<planner>` names one built already.
CI runs each part as a small target of its own, `//packages/envoy/scripts:forced_order_script_<part>_test` with `_` for each `-` of the part's name, and `//packages/envoy/scripts:forced_order_script_test` is the suite of those parts; a target fails where `BUILD.bazel` declares other parts than the script has.
`forced-order-module.test.sh` is a test of its own beside that suite, `//packages/envoy/scripts:forced_order_module_test`: it builds and runs hooked binaries where the nearest `go.mod` is Envoy's own and where it is the repository's root, the latter with `GOWORK=off` and with no `GOWORK`, holds that neither that `go.mod` nor its `go.sum` changes, and holds that a nats-server replaced by a directory and a directory with no module are refused.
The script needs go, jq and GNU patch.
The fixture builds read their modules from a module cache that the script writes, with `GOPROXY=off`, so no case reaches the network.
The hook fixtures of 2.15.6 and 2.15.7 keep the member's diff, and 2.15.6-rc.1 has a hook set, so only the rules of `forced-order.sh` and the planner skip the source read of the first two and refuse the third as build (2).

`-timeout <duration>` sets go test's timeout and takes precedence over `GO_TEST_TIMEOUT`.
An empty flag value is refused.
Without the flag, `GO_TEST_TIMEOUT` sets the timeout, defaulting to `10m` if unset or empty.
Under a Bazel target's deadline (`LEGION_DEADLINE_END`, from `bazel/sh/deadline.sh`), each test binary's timeout is held to what the deadline leaves at that binary's own start, less 60 s for a goroutine dump, so a hung test prints every goroutine's stack before the deadline's TERM, which prints nothing; go test starts each binary through a launcher (`-exec`) that takes the cap, a timeout of 0 takes it too, a binary that starts with 60 s or less left fails at once, and the timeout must be whole hours, minutes and seconds.
Three forced-order targets of this module run prebuilt tests against the version the workspace links, each test in its own process: `forced_order_linked_test` those of `internal/bus` and `consumernames`, `forced_order_listener_test` those of `cmd/listener`, and `forced_order_dispatch_test` those of `cmd/dispatch` and `internal/dispatch/legion`.
The last two share one build (`forced_order_dispatch_binaries`), since both link Dispatch's server; the first reads none of Dispatch, so an edit there leaves its result cached.
The Legion package's three regressions hold `stream.signal` to check that the intake rig's `quiet` and `judgedOrWaiting`, and the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute`, wait for an acknowledged message that the durable has not counted.
They run on the linked server alone and need `DISPATCH_TEST_DATABASE_URL`, which the target's own Postgres service gives them (`services = ["postgres"]`).
One row of the listener target holds `dedupe.reset`.
The rows of nats-server 2.15.4's `LoadLastSeq` fault (nats-io/nats-server#9072), which run Envoy's
own writes through `internal/lastseqfault`'s `Run`, are named `TestLastSeqFault…`, so no target's
`TestForcedOrder` run selects them.
Each case states what each of its controls must show (`lastseqfault.Case.Expect`), and a trial fails where its outcome differs, either way.
Harm of Envoy's code is declared in one place, `internal/lastseqfault/asks`, a package with no build tag, so a service's check reads it at release time without the fault build: `asks.Declared` lists each trial whose harm a case declares, by row, owner, shape, fault and placement, with the link of the record it rests on; a trial that varies inside nats-server names, in `SeenIn`, a file under `internal/lastseqfault/asks/testdata/seen` holding the report lines of two recorded runs at one head, one with the harm and one without, which `asks`'s unit test, run by every pull request that reaches it, holds it to.
`asks.Asks` holds, by that link, the record of each answered ask on a patched server, with the answer and the kinds of harm it covers, and each shipped-fix record, keyed by its NATS release's page, which names that release's build, its line, the line's first fixed release (`FirstFixed`) and all three kinds; the pull request that first declares against a record copies it from Dispatch, whichever issue owns the harm.
`lastseqfault.Run` adds a case's rows of `asks.Declared` to its controls' expectations and refuses a case whose own `Expect` names Envoy's code or a declaration whose writer is none of the listener, catch-up, fan-out and the role service; a harm whose kind the record does not name or whose link no record answers fails its trial, and so does one in a row a service writes declared against a patch unless `natsversion`'s hub rule holds that service on a listed patched build, or against a shipped-fix record whose release the rule's own minimum does not pass (`packages/envoy/README.md`); a rule no release may carry fails every trial of Envoy's code, a varying trial's kinds meet each of these rules, and every declared harm fails once the run's own nats-server is a patched build the rule lists, by version and commit, or is at or above the rule's minimum or, with none set, the first fixed release in its own line's shipped-fix record; each trial's line of the report carries its `ask` and `answer`.
On build (1) of the two-build window no declaration applies and any harm of Envoy's code fails, while a planted control there may show harm or not, but for one marked to show none on every build.
On build (2) the declarations apply with no regression rule, and each planted control shows the kind it states; each trial's line records the control's expectation in `control_expects` as well as in words.
`lastseqfault_tests` (`lastseqfault.bzl`) makes their targets from that file's two lists, on build (1) for each package of `FAULT_CASE_PACKAGES` and on build (2) for each of `SECOND_BUILD_PACKAGES`; a listed package that the call gives no cases fails the load.
Their names are `lastseqfault_<case>_<trial>_test` for `./internal/lastseqfault/` and `lastseqfault_listener_<case>_<trial>_test` for `./cmd/listener/` on build (1), and `lastseqfault_without_fix_<case>_<trial>_test` and `lastseqfault_listener_without_fix_<case>_<trial>_test` on build (2).
Each runs one trial of one case through `forced-order.sh -binaries -tests <case>/<trial>` on its package's test binary of its build, which `hooked_test_binaries` (`hooked_binaries.bzl`, with `build = "without-fix"` for build (2)) builds once with `-norace`, offline from `@go_module_proxy`, in an action Bazel caches.
Each target reads the head's files from declared runfiles, and the linked nats-server's `server/const.go` from the runfiles `LASTSEQFAULT_NATS_SERVER_SRCS` names.
A target of build (2) runs `internal/lastseqfault/window/cmd/secondbuild`, which refuses root and reads the window from the head's files, never from the build directory.
Inside the window and outside it, the target fails where its runfiles lack an input of build (2) (`go.work` and each used module's `go.mod`, `internal/testnats/testdata/hooked`, the shipped-fix records, the hub rule, `lastseqfault.bzl`, the recipe and wrapper, the planner's sources and each file the build directory's listing names).
It also fails where the build directory is not the one that the head's plan decides: the build without the fix inside the window, and the closed plan alone outside it.
Outside the window it then asks no trial and passes.
Inside it, it runs the wrapper, `lastseqfault-without-fix.sh`, as a child, which runs `forced-order.sh -binaries`, and checks what the child left, so a wrapper that returns early or hides a failed trial fails the target.
There, each target fails unless the child's output shows go test's pass of each case that the target runs, or that `LASTSEQFAULT_SLICES` names for the census.
A trial's target also fails unless its report holds one line for each trial of its selection and no other, by the test's full name (`test`), each on build (2) with the directory's `source-digest` and the identity its kind needs, and each planted control with the harm its `control_expects` asks.
Each target is `small` and runs one trial on three hooked servers inside its declared test binary, on loopback ports. The runner passes Bazel's `TEST_TIMEOUT` to Go; `testwait` reserves a quarter of that time (15 s for a small target), up to 30 s, for cleanup and reporting.
Under the every-copy fault the second writer's write gets `bus.RequestTimeout` plus 1 s (`everyCopyWriteWait`), and every other write 15 s (`writeWait`): `bus.writtenWithin` resends a write that draws no stream response until `RequestTimeout` after its first send, and a role claim's tries keep back up to 1 s for its cleanup read (`store.ClaimTriesDeadline`).
The servers keep their files where every test cluster does ([a test NATS cluster keeps its stores in memory](../../../docs/testing/a-test-nats-cluster-keeps-its-stores-in-memory.md)). The harness makes every copy's block file unreadable there and checks the declared harms after every copy recovers.

The fault campaign runs on a nats-server whose hooks have the `lastseq.check` and `lastseq.read` points.
2.10.29's hooks have neither, so a trial's wait for the check could not run there.
On the first build each trial fails unless its servers announce the release that the head's files link.
The fault itself is not 2.15.4's alone: 2.10.29's `LoadLastMsg` also answers a block it cannot load as "not found", which a check of expected sequence 0 takes as a match.
A run waits for its members to agree on the stream's leader and its current copies, read from each member's own state, and for that leader to serve: to lead the stream in its own state and answer a `$JS.API.STREAM.MSG.GET` of the last sequence with its message, or, for an empty stream, a get of sequence 1 with "not found", an answer only the stream's leader gives (`testnats.Cluster.AwaitAgreedStreamLeader` and `MoveStreamLeader`), not by polling `STREAM.INFO`, which draws no answer while the stream elects a leader.
Before the fault, a trial waits for the stream's leader to apply the first record (`AwaitMemberApplied`), since a leader refuses a conditional write on a subject whose last write it has not finished applying without reading the subject's last sequence, and reads the last sequence from member 0's own state while member 0 leads the stream (`LeaderLastSeq`).
A trial that holds the second writer's write fails by name in five cases: the writer's send gave up before its write reached the hold; a writer that always publishes (`Contender.MayDecline` false) answered before its write reached the hold; the release ended 100 ms or less before the moment the writer's send gives up, counted from the write's start (`Contender.SendDeadline`: `bus.PublishBound` for the kept cursor's walk, `sendRequestBound(takeoverRecordWindow)` for the takeover and handover writers, and the role claim's tries, which keep back a cleanup reserve), since past that moment the trial cannot show that the send was still waiting: the role claim then answers from its cleanup read of the record, the takeover and handover writers from a read-back under the same bound, and the kept cursor's claiming write returns the publish's error, which ends the walk; the writer answered before the release; and the server did not report the released write's check before that moment, whatever the writer answered, or the writer's answer came at or past that moment as a success while the record the stream's leader answers then (a `$JS.API.STREAM.MSG.GET` of the subject, as Envoy's read-back reads it) is not owned by that writer alone (`Contender.Owns`), since a read-back that finds another writer's record, or one both writers own, does not show that writer's own write landed.
The 100 ms (`releaseMargin`) makes it unlikely that the write's own answer just misses the moment the writer's send gives up and gives way to Envoy's read-back: it is about 25 times the longest time measured from a release to the hooked server's `lastseq.check` of the released write, 3.992 ms, a measurement made outside this tree; runs that held the routes frozen across the release (`testnats.Cluster.FreezeRoutes`) are left out.
The figure leaves out the time from the check to the writer's answer, which the margin must also cover.
The role claim owns a record as its own read-back requires (`store.RoleClaim.HeldByClaimant`: the record names the claimant's session and client instance), so its success after its send gave up stands when its own write landed.
After the release it waits for the hooked server to report the write's expected-last-subject-sequence check and, except in the faulted-read control, fails unless that check met the fault: a failed load, on member 0 when the fault is on member 0 alone.
At the before-reads placement no hold stands: once the second writer answered, the trial waits for the server's last-sequence check of its write and requires that check to have met the fault before anything clears, then applies the last case.
A writer there that published nothing fails by name when its send gave up first, or when it always publishes; otherwise it is judged as having written nothing, and its trial fails unless a read of its own, by its client and of a subject it reads, met the fault.
A writer's answer is the moment its send answered (`Contender.Write`'s `answered`; where it is not called, `Write`'s return), not the end of the work it does after it: a claim's handover, or a kept cursor's walk past its first cursor write.
Each package's `<name>_census_test` and `<name>_without_fix_census_test` run every case with `LASTSEQFAULT_SLICES` naming the trial of each target of their build; `Run` then runs no trial (`window.Census`) and fails unless each trial of its case is in exactly one of them.
A new case or trial fails the census until a target runs it.
The census also fails a case whose planted controls, by the kinds of harm each states, do not together include the harm the case names (`Case.ControlsShow`), since each control's own target checks only the kind that control states.
The census of build (2) runs inside the window only.
Each planted record of the fault check's plants has a row in a unit or script test, and `internal/lastseqfault/testdata/plants/ledger.tsv` and `internal/lastseqfault/window/testdata/plants/ledger.tsv` map each plant and its control, by the check's words, to that row; `window`'s tests require each ledger row to match exactly one row name in the test source, without executing the control.
The targets run from declared runfiles with `block-network`, without `no-sandbox` or `external`, so Bazel can reuse their results. Loopback-only networking requires a sandbox that enforces `block-network`.
`ci` runs them on a pull request whose change reaches them through the build graph.
The cases make a block unreadable by its mode, which root ignores. Slice targets set `LASTSEQFAULT_REQUIRE=1` so they fail if a trial cannot run.
A trial that reaches its outcome writes `lastseqfault-report.jsonl` in its target's test outputs. Ordinary cacheable runs leave its `head` field empty; the invocation records the commit and cache status.
To capture report lines for a varying-trial declaration, run the trial with `--nocache_test_results --test_env=LASTSEQFAULT_HEAD=<commit>` at that commit.
Outside Bazel, run them as a user that is not root, with the build, the report's file and the commit named:
`LASTSEQFAULT_REPORT=<file> LASTSEQFAULT_HEAD=<commit> packages/envoy/scripts/forced-order.sh -build linked -norace -timeout 60m -tests TestLastSeqFault ./internal/lastseqfault/ ./cmd/listener/`.
Outside the two-build window that is the one build; inside it that is build (1), and a second run with `-build without-fix` runs build (2).
Most rows of `internal/bus` and `consumernames` run on one copy, an R1 cluster and R3; the others run on one of them.
The `consumernames` row whose held candidate reads absent holds `vote.request` on each copy of the
candidate's group but the candidate's, so the candidate answers its info with no leader, and it
deletes the candidate only once its votes are released and it is led: no member answers a
delete of a consumer whose group has no leader.
The v2.10.29 target runs `./consumernames/` alone. The session consumers and the listener refuse that server version.
Its `GO_TEST_TIMEOUT` is 55 s, inside Bazel's 60 s: `testwait` keeps a quarter of it, so a wait that stalls gives up about 41 s after its test's process starts and names itself before Bazel stops the target.
Every forced-order target runs race-test binaries built in a build action (`forced_order_binaries`, its `server` naming 2.10.29 for that suite) through `forced-order-run.sh`, which runs each test in a process of its own and fails a test that did not pass; it takes a skip only of a test that the target's `FORCED_ORDER_MAY_SKIP` names.
`forced_order_intake_test` prebuilds the four daemon intake cases against the linked server. The three-replica shard for each collision order runs the fixed-name control. A separate `forced_order_intake_r3_treatment_*` target runs the fresh-name case for that order. The other topologies still run both cases in their existing shards.
When `go.mod` moves to a nats-server with no hooks, the unversioned runs, envoy's and the daemon's, fail until the hooks are ported.
The log shows Go's verbose output. Only `go test -json` stdout goes into the events file.
Each Bazel test that runs `forced-order.sh -binaries` or `forced-order-run.sh` writes its own `test.xml` from those events (`go-test-report.sh`), a case for each test and subtest that ran.
It leaves the report to Bazel, whose one case fails with the target, where the run failed and each Go test passed or was skipped.
A run that passes and cannot write its report fails.
Where `RUNNER_TEMP` is set, the script keeps the events in `$RUNNER_TEMP/go-test-events/forced-order-*.jsonl`; elsewhere it deletes
the temporary events file on exit.

## aws-moto-check.sh

Runs the built `agent-secrets` against moto's AWS, with no AWS account:
`cmd/cipher/secret_moto_test.go`'s `TestTheBuiltCLIAgainstMoto` (build tag
`moto`), which creates IAM users `writer` and `nobody` in moto, writes them as profiles,
turns moto's IAM checks on, and runs the secret forms under each source of the AWS SDK's
own order: access keys in the environment, which outrank `AWS_PROFILE`; `AWS_PROFILE`;
`AWS_DEFAULT_PROFILE`; and the rest of the default chain (a container credentials
endpoint the test serves), reading each form's `using` line. A profile variable that names
a profile the AWS config does not hold stops the command before that endpoint signs in.

```bash
packages/envoy/scripts/aws-moto-check.sh [BINARY]
```

It starts `moto[server]==5.2.5` through `uvx` on a free loopback port under the account
the tests' key ARN names, runs the test with `AGENT_SECRETS_BINARY` set to BINARY (empty:
the test builds the CLI from this tree), stops moto, and exits with go test's status; the
test fails, and never skips, without `AGENT_SECRETS_MOTO_URL`. A release binary as BINARY
is the negative control. moto ignores a policy's conditions and refuses with an XML
`AccessDenied` rather than `AccessDeniedException`, so this proves no IAM policy, and
the refusal's text is proved in process only. It needs uv, curl, python3 and go.

## airlock-lean-axioms.sh

This script holds the airlock model's theorems to the axioms Lean's own kernel admits.
The Bazel target `//packages/envoy/internal/cipher/proxyrules:formal_model_airlock` and `k15` of `airlock-check.sh` both run it.
Both count the `#print axioms` lines of `Axioms.lean`, so both check each theorem added there.

```bash
packages/envoy/scripts/airlock-lean-axioms.sh packages/envoy/internal/cipher/proxyrules/lean
```

It runs `lake env lean Axioms.lean` in that directory and writes what that printed to
its stdout, so a reader of either log sees the axioms. What is wrong goes to stderr
and exits 1: an axiom outside `propext`, `Classical.choice` and `Quot.sound`, a
`sorryAx`, a count of printed theorems other than the number of `#print axioms` lines
in `Axioms.lean`, or a `lake env lean` that failed. `--axioms-file PATH` keeps a copy
of the axiom text for a caller that reads it back, which is what `k15` does for its
result block; `--help` prints the usage, and a usage error exits 2.

## airlock-clients.sh

Installs the clients checks `k6` and `k7` drive — the Azure CLI, the Google Cloud CLI,
Pulumi with the Tailscale provider, and boto3 — each at a pinned version whose SHA-256
is checked before anything of it runs, under `${TMPDIR:-/tmp}`, and prints the exports
a check needs on stdout. A Legion issue pod has no Pulumi and no boto3, and a pod on a
worker image from before dispatch://INFRA-3257 has no `az` and no `gcloud` either. An
image since then carries both, and the script still installs its own, first on the
`PATH` its exports set, so the checks drive the same versions on every digest:

```bash
eval "$(packages/envoy/scripts/airlock-clients.sh)"
```

Everything it says about itself goes to stderr and every line of stdout is an export
(`PATH`, `CLOUDSDK_PYTHON`, `PULUMI_HOME`, `UV_CACHE_DIR`, `AIRLOCK_BOTO3_PYTHON`,
`AIRLOCK_PULUMI_TAILSCALE_VERSION`, `AIRLOCK_CLIENTS_DIR`), so the line above is the
whole of how a caller uses it; `airlock-check.sh` runs it that way for `k6` and `k7`.
A second run finds what the first installed and fetches nothing: each client sits
beside a stamp file holding the version and the digest the script pins, and a stamp
that matches is the install. `--dir DIR` installs elsewhere, `--force` fetches again,
`--help` prints the usage, and a usage error exits 2.

The script writes each download to a temporary file, compares its SHA-256 with the
pinned digest, and only then unpacks or installs it. A mismatch ends the run and
removes the temporary file. The two Python clients are pinned that way rather than by `uv run --with
<package>==<version>`, which pins the version but checks no digest: their wheels are
fetched and checked, then installed with `uv` into an environment of their own, so the
client itself is the pinned and checked artifact and `uv` resolves its dependencies
from that wheel's own requirements.

## airlock-mutants.sh

Proves that the airlock's differential fuzz test, the Lean proofs, the proxy's own tests,
the policy's and the request state machine's tests, and the NATS grant and layout tests catch a
defect. Each file of
`internal/cipher/proxyrules/testdata/mutants`, `internal/cipher/proxy/testdata/mutants`,
`internal/cipher/policy/testdata/mutants` and `internal/cipher/requests/testdata/mutants` is one
defect as a unified diff; for each, the script copies `packages/envoy` to a fresh directory under
`$TMPDIR`, applies that one patch there, and requires the copy to fail — a `go-*.patch` under the
comparison fuzz test over the committed seed corpus, a `lean-*.patch` under `lake build` or, when
it still builds, that same comparison against the mutated model, and a `proxy-*.patch`,
`policy-*.patch` or `requests-*.patch` under every test its own `# must fail: <Test>` lines name,
in that package. By default, a `proxy-*.patch` must fail each of those tests in both runs of the
proxy package's `TestMain`, the run of an HTTP/1.1 client and the run of an h2-only one: a named
test that passes, skips or ends with no verdict in either run is not a catch, and the `FAIL:` line
names the test and the run, and for a run with no verdict what ended it: its deadline or a kill,
or the test binary itself, with its exit status. A `requests-*.patch`, and a
`nats-session-path-*.patch`, `nats-session-list-*.patch` or `nats-daemon-projects-*.patch`, need the
Postgres `BROKER_TEST_DATABASE_URL` names. Without one it is not run: it prints `UNKNOWN:`, the summary
names it, and the run exits 3, so a check that reads the exit never takes a mutant nobody ran for a
caught one.
`--skip-database-mutants` leaves those mutants out on purpose: each prints `SKIPPED:`, the summary
lists them, and they alone do not make the run exit 3. Each `proxy-*`, `policy-*` and `requests-*`
mutant's named tests run first on an unpatched copy and must pass there, a proxy mutant's in both
runs: one that fails there (a database that refuses connections, a test broken on the head) is
reported `UNKNOWN:` and not run, since its failure would read as a catch. A run in which no mutant
ran exits 3. A mutant nothing catches fails the run.

If a proxy mutant's defect affects only one protocol, add one `# fails in: http/1.1` or
`# fails in: h2` line to its header. Say in the header why only that run is affected.
Each named test must fail in that run. The script does not run the other protocol on the patched
copy. Each test must still pass in both runs on the unpatched copy. The script refuses any other
value, more than one `# fails in:` line, or a `# fails in:` line in a policy or requests mutant.
The `PASS:` line names the runs that caught the mutant.

Each named test of a `proxy-*`, `policy-*` or `requests-*` mutant runs in a test binary run of its
own (`go test -c` once per package of the unpatched copy and once per run of a mutant, then the
binary with `-test.run '^<Test>$'`), in each run it is held to, under a deadline of its own:
`-test.timeout` from `AIRLOCK_MUTANT_RUN_TIMEOUT`, whole seconds or minutes above `30s` (`90s` by
default; a wait of `internal/testwait` gives up a quarter of that time before the deadline, at most
30 s, so by default a row caught by a give-up fails 67.5 s into its run), with a kill a minute past
it.
For the proxy runs it sets `AIRLOCK_PROXY_TEST_PROTOCOL` to `http/1.1` or `h2`, which
makes the proxy package's `TestMain` run that one protocol alone; unset, `TestMain` runs both. One
`go test` of all the named tests would not do: a row whose wait gives up in the HTTP/1.1 run spends
the deadline of every later named test, and `go test` kills the binary in the h2 run before that
run gives a verdict, so the catch would rest on the HTTP/1.1 run of the first named test alone.

A `nats-*.patch` is a NATS mutant.
It lives in the `testdata/mutants` of one of the packages the script's `NATS_MUTANT_PACKAGES` names:
`natsgrant`, `natslayout`, `natslayout/reviewed`, `natslayout/verify`, `natscensus`, `natsproof`,
`internal/cipher/natscallout`, `internal/cipher/sessionlist`, `internal/cipher/sessionpath`, `internal/cipher/api`,
`internal/cipher/oauth`, `internal/cipher/projectaccess`, `internal/ciphertoken`, `internal/cipherclient`, `natscred`, `internal/bus`,
`scripts/testdata/revocation-probe`, `infra/core`, `infra/gcp`, `infra/barrierread`, `infra/census` and `infra/hubfile`.
Its header names each package whose tests must fail, each followed by its tests:

```text
# nats-<defect>: what the patch breaks, and why each named test sees it.
# package: ./natsgrant/
# must fail: TestOneGrant
# must fail: TestTheGrantTable/held/narrow
# package: ./infra/core/
# must fail: TestTheRender
```

A package is a directory of `packages/envoy`, written `./<dir>/`. A test may be a subtest, of
one level or more, each level only letters, digits, `_` and `-`; the script runs it with each
level anchored (`-test.run '^TestTheGrantTable$/^held$/^narrow$'`) and reads the `--- FAIL:` line
of its full name at any indent. Every line of the header, the lines before the unified diff, is a
`# package:` or `# must fail:` line, but the first, which may be the patch's own
`# <name>: <the defect>`. A header that names no package, a package that names no test, a name
two patches share or a line of another form is refused, and the run exits 2.

The mutant is caught only when every named test fails. Each named test first runs on the
original, one unpatched copy of `packages/envoy` per run of the script at
`$TMPDIR/airlock-mutants/original`, under `AIRLOCK_MUTANT_BASELINE_TIMEOUT` (whole seconds or
minutes above `30s`, `30m` by default). Each (package, test) runs there once per run of the script,
however many mutants name it, and a pass prints `BASELINE: <package> <test> <seconds>`, the
seconds the test's own verdict line gives. A baseline that fails, skips or gives no verdict leaves
the mutant `UNKNOWN:`. The patched copy is one more copy at `$TMPDIR/airlock-mutants/copy`, made
again from the original for each mutant; both paths stay the same from one mutant and one run to
the next, so Go's build cache, which keys a compile by its package's directory, serves every
package the patch does not touch. There the script applies the patch, builds each named package,
and runs each named test under twice its baseline plus testwait's 30 s, or under
`AIRLOCK_MUTANT_RUN_TIMEOUT` where that is longer, printed as
`DEADLINE: <package> <test> <seconds>s`. A named test that passes, skips or does not run there is
a hole and fails the run; one that gives no verdict, or a package or `calloutd` that does not
build, leaves the mutant `UNKNOWN:`, never caught. The script then reverses the patch with the
tool that applied it, and a copy that is not the original again fails the mutant, whatever its
tests said. Two runs would share those two copies, and each run's exit removes them, so a run
with a `nats-*` mutant holds `$TMPDIR/airlock-mutants.lock` from before its first build to its
exit; while another process holds it, the run exits 2 naming the lock, having built and removed
nothing.

A package under `./infra/` is built from the copy's `packages/envoy/infra` module with `GOWORK=off`, whose `replace` of the envoy module names the copy's own `packages/envoy`.
Before `./infra/core/`'s test binary, whose live tests start `calloutd`, the script builds `calloutd` from the same tree into `<tree>/.test-bin/calloutd`, outside the test's deadline.
It runs each of the package's tests with cmdtest's `ENVOY_TEST_BINARIES` manifest naming it and `TEST_SRCDIR` at the tree.
No test builds a command inside its deadline, and a patched tree's tests never start an unpatched `calloutd`.
The `./infra/gcp/` test binary is built with the tag `natslive`, whose tests render the hub with Helm.
They need the pinned Helm: the script takes the program that `CLUSTERED_HUB_HELM` names, and else fetches it with this checkout's `scripts/fetch-ci-tool.sh`.
Where that fetch fails, a mutant that names such a test is `UNKNOWN:`, and the package's other mutants still run.

```bash
BROKER_TEST_DATABASE_URL=<a Postgres server> \
  packages/envoy/scripts/airlock-mutants.sh [--skip-database-mutants] [--apply-only] [<name>...]
```

The `go-*` mutants compare against the model this checkout built, at
`internal/cipher/proxyrules/lean/.lake/build/bin/airlock-model` (`lake build` in
`internal/cipher/proxyrules/lean`); the script reads no `AIRLOCK_MODEL` of its caller's.
With no name it runs every mutant; a name is a patch's file name with or without
`.patch`. It prints one `PASS:`, `FAIL:`, `UNKNOWN:` or `SKIPPED:` line per mutant, beside a
NATS mutant's `BASELINE:` and `DEADLINE:` lines. It
exits 1 when any was not caught, else 3 when any was not run or none ran, else 0, and 2 when a
tool it needs is missing (`go`, GNU `patch` or `git`, coreutils `timeout` for the `proxy-*`,
`policy-*`, `requests-*` and `nats-*` mutants, `diff` and `flock` for the `nats-*` mutants, and
`lake` for the model mutants), when `AIRLOCK_MUTANT_RUN_TIMEOUT` or
`AIRLOCK_MUTANT_BASELINE_TIMEOUT` is not a deadline it takes, when it refuses a `nats-*.patch`
header, or when another process holds the lock of the `nats-*` mutants. No patch ever touches
this repository.

`--apply-only` runs no test, build or model. It checks each mutant against the unpatched tree with
the GNU `patch` of a full run and `--dry-run`, which reads the tree, writes nothing and names each
file it checks. It prints `APPLIES: <name>`, or, for a patch that does not apply, `FAIL: <name>`
with the dry run's own words for the file and hunk that failed. One shared copy, patched
and reversed for each mutant, would not do: `patch` can reverse a hunk at another place than it
applied it, both with exit 0, and the next mutant would then meet a changed tree. A dry run reads
each section of a patch against the unpatched file, where a full run reads the file an earlier
section changed, so a patch that names one file twice fails here whatever a full run would do (a
name is read without `./` segments or doubled slashes); so does a patch that names, also as the
source of a rename or copy, a file a full run's copy does not hold: one outside `packages/envoy`,
or, for a mutant not named `lean-*`, one in the Lean build directory. No mutant does either. The
header checks still run, a `requests-*` or `nats-session-path-*` mutant needs no database, and the
run needs no `go`, `lake`, `timeout`, `diff` or `flock`, but needs GNU `patch`. It exits 1 when a
mutant fails, 2 without `patch`, for a `--part` it does not take, or when sorting the names for
`--part` fails or gives another number of names, 3 when it found no mutant, else 0. With no
name given, two patches of one name in the directories it reads stop any run with exit 2 before
`--part` divides the list, naming both files, since a run reads only one patch of a name; names
given on the command line are not checked this way.
`--part=<i>/<n>` checks only every `n`-th mutant from the `i`-th, counted in byte order of the
names whatever the locale, and prints `part <i> of <n>: <k> of the <all> mutants`; a part left
with no mutant exits 3. CI runs it as the test suite
`//packages/envoy/scripts:airlock_mutants_apply_test`: four small tests,
`airlock_mutants_apply_part_1_test` to `_4_test`, each with `--part=<i>/4`, so that each stays
well within the 60 s small-test limit. Their inputs are every file of `packages/envoy`. A pull
request's own `ci` check runs them when the pull request changes a file of
`packages/envoy/scripts`. The merge bot's `ci` run of a group selects the tests its change
affects, so it runs them when the group changes any file of `packages/envoy`, and a group that
leaves a mutant that no longer applies fails there, naming the mutant. They do not show that a
mutant is still caught: only a full run shows that.

## listener-deploy-probe.sh

Watches an Envoy listener from a client's seat while its deployment rolls, and
judges whether any task refused `/v1` while it was in service. A rolling deploy
runs the old and the new task side by side, and a caller that resolves the
listener's name (Dispatch, the Legion daemon, every plugin) can reach either.
Every tick the probe resolves the name with `getent ahostsv4` (or takes the
tasks' addresses from `--targets`) and asks each address, and the name itself,
for `/healthz` and `GET /v1/sessions`. It needs bash, curl, getent and sed only
(no jq), so it also runs inside a listener task over `aws ecs execute-command` (with `ecsExec: true`).

```bash
ENVOY_TOKEN_FILE=<path to the listener bearer> \
  packages/envoy/scripts/listener-deploy-probe.sh \
  --url http://envoy-listener.internal.example:9020 --duration 300
```

Start it, then start the deploy (for example an ECS `--force-new-deployment`),
and let it run past the old task's exit. Options:

- `--targets <ip,ip>` — probe these addresses instead of resolving the name,
  e.g. both tasks' addresses from `aws ecs describe-tasks`.
- `--token-file <path>` — the listener's `/v1` bearer (default
  `$ENVOY_TOKEN_FILE`, then `$ENVOY_TOKEN`). The bearer reaches curl in a header
  file, never on its command line.
- `--interval <s>` (default 1) and `--duration <s>` (default 300; `0` runs
  until Ctrl-C, which still prints the summary).
- `--request-timeout <s>` (default 3, a decimal allowed) — how long each
  request may take, its connection included; the connection alone gets 1 s.
- `--send-to <session>` — also `POST /v1/messages/send` to that session at every
  target each tick, under one idempotency key per tick.
- `--dispatch-url`, `--dispatch-token-file`, `--dispatch-issue <KEY>`,
  `--dispatch-session <session>` (all four together), `--dispatch-mode btw|steer`
  (default `btw`), `--dispatch-every <n>` (default 10) — post a Dispatch issue
  message targeting the session every `n` ticks and record its delivery
  attempt's `state` (and `error`), or `http_<code>` (and Dispatch's `error`)
  when Dispatch refuses the post, which is how a Dispatch delivery during the
  overlap is observed.

Each tick prints one tab-separated line per target:
`ts target healthz_code healthz_status v1_code v1_error send_code dispatch_state`
(`000` when no whole answer came, with `v1_error` naming why for `/v1`: `no connection`,
`timeout`, `empty reply`, `connection reset`; `-` for a column that does not apply; the Dispatch
attempt rides the name's line). On exit it prints, per target, when it was
seen, how many ticks `/healthz` answered, and the `/v1` non-200 answers at the
ticks `/healthz` answered 200, counted by `code:error` with the first and last
time, then the sends and Dispatch attempts by outcome, then the verdict. A
signal ends the run the same way, whether it reaches the probe alone
(`kill <pid>`) or its whole process group, as Ctrl-C at a terminal and
`timeout -s TERM` send it. The group's signal also kills the request or the
sleep in flight. The target whose request it cut short, and each target after
it in that tick, print no line for that tick and are not counted; the summary
and the verdict cover every target line printed before it, and a Dispatch
message that tick had already posted.

### Verdict and exit codes

A target **fails** when `/v1/sessions` answers anything but 200 at any tick
where its `/healthz` answered 200 (whatever its `status`: `healthy` or `degraded`,
as the active pod or a standby, and `starting` from a listener build without the delivery
lease, which answered 200 while it bound its durable), or when it never answers
`/v1/sessions` 200 at all. A `/v1` request that times
out (the probe allows 3 s by default, less than Dispatch's 5 s client timeout), or whose
connection closes or resets without an answer (what Go's `net/http` does after
a handler panics), is a non-200 answer: `000:timeout`, `000:empty reply`,
`000:connection reset`. One that finds nothing listening right after `/healthz`
answered (curl exit 7) is counted in the summary, not judged a refusal: a
listener that stops closes its listening socket first, so the task stopped
between the tick's two requests. A target that never answers `/healthz` is
**unreached**: named in the summary, not failed (a stale A record during the
handover is one). With `--dispatch-*`, the run also **fails** when any Dispatch
message did not record `state` `sent`: a failed delivery attempt, or a post
Dispatch refused (`http_401:invalid bearer token` for a wrong Dispatch
bearer), and the verdict names each such outcome with its count.

| Code | Meaning |
|------|---------|
| 0 | At least one target answered `/healthz`, every target that did passed, and every Dispatch message recorded `state` `sent`. |
| 1 | A target failed, a Dispatch message did not record `state` `sent`, or no target ever answered `/healthz`. |
| 2 | Usage error, or every `/v1` answer of the run was 401 or 403: the bearer is wrong, not the listener. |
| 4 | A required tool is missing (`curl`, `sed`, or `getent` without `--targets`). |

A listener from before LEGION-456 keeps `/v1` closed until its durable binds,
so during a rolling deploy the replacement answers `/healthz` 200 `starting`
and `/v1` 503 `service starting` for most of a minute and the run exits 1. A
listener that opens `/v1` once its caches are warm passes. A listener with the delivery lease
answers `/healthz` 503 `starting` until it can serve, its interest
copy's first complete read of its bucket included, even after a warm-up that
ran out has opened `/v1` before that read, so the probe judges none of its
starting ticks, and a replacement that waits for the old task's deliveries
answers 200 while it serves `/v1`, so it is judged like the task it
replaces.

The refilling answer is another cause. A listener answers `GET /v1/sessions`
`503` with `Retry-After: 5` and code `refilling` (`503:envoy: the agent list is
refilling; try again in a moment` in the summary) while it cannot stand behind
its copy of the session or interest bucket: before its first complete read of
the bucket (its closed `/v1` start gate gives this route the same answer, and a
cache warm-up that timed out opens `/v1` on a copy still being read), or once a
re-read has not completed for longer than its bound (2 minutes, or half the
bucket's `MaxAge` when that is shorter). Until the interest and session copies
have each completed a first read, and the listener has proved the other facts of
its first readiness (`cmd/listener/README.md`, "Readiness"), its `/healthz`
answers 503 `starting`, so the probe judges none of those ticks and a refilling
answer then fails nothing. From then on its `/healthz` answers 200, a later
re-read included, so a refilling answer fails the target: a client that reached
it then was refused the list.

## daemon-release-gate.sh

Says whether every production reader of a message name runs a build of cybermonklabs/legion at or
after a commit: the reading a pull request quotes before it moves a producer onto the new form of a
name (dispatch://INFRA-3862). A Legion daemon whose image predates the both-forms reader takes an
issue event named in the new form for another project's and acknowledges it with no fact, so a
producer that moves first stops the fleet's workflow in silence.

```bash
DAEMON_RELEASE_GATE_PROJECTS=/path/to/projects.json \
DAEMON_RELEASE_GATE_PROJECTS_RENDERER=/trusted/bin/render-projects \
  packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> [--deployment-ref <sha>] <commit>
DAEMON_RELEASE_GATE_PROJECTS=/path/to/projects.json \
DAEMON_RELEASE_GATE_PROJECTS_RENDERER=/trusted/bin/render-projects \
  packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> [--deployment-ref <sha>] \
  --project <KEY> --context <kube-context> --daemon <namespace>/<deployment> <commit>
DAEMON_RELEASE_GATE_PROJECTS=/path/to/projects.json \
DAEMON_RELEASE_GATE_PROJECTS_RENDERER=/trusted/bin/render-projects \
  packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> --clients [--dotfiles <dir>] <commit>
packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> --listeners <commit>
```

`--deployment` names the deployment repository for the listener and session stack pins on its default branch.
The gate reads each stack's config keys under the name declared in its `Pulumi.yaml`.
A missing or invalid project name prints `UNKNOWN`.

Produce the project manifest from the deployment's production stack.
The gate requires its repository and revision to match the selected deployment and the default branch head it resolves from GitHub.
For a direct daemon check of a feature branch, pass its full deployment commit to `--deployment-ref`.
Set `DAEMON_RELEASE_GATE_PROJECTS` to the local manifest and `DAEMON_RELEASE_GATE_PROJECTS_RENDERER` to an absolute executable path from trusted deployment tooling.
The gate runs the renderer with the deployment repository, the independently resolved full commit, and `prod` as three arguments.
The renderer must read that deployment revision and print its production manifest to standard output.
The gate compares the complete project records by key, including activity fields, both pins, repository renames, and rendered daemon configuration.
Listener checks need these inputs only when an image names an older repository that must be recognized through `repositoryRenames`.
The manifest is a JSON object with a nonempty `projects` array. For example,

```json
{
  "repository": "example-org/example-deployment",
  "revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
  "stack": "prod",
  "projects": [
    {
      "key": "EXAMPLE",
      "replicas": 1,
      "runtime": "kubernetes",
      "image": "registry.example/legion@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      "daemonConfig": "runtime:\n  kubernetes:\n    image: registry.example/legion@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"
    }
  ]
}
```

Use one entry per project, with a unique `key` matching `[A-Z][A-Z0-9]*`.
`replicas` is an optional nonnegative integer and `daemon` is an optional boolean.
`image` and `daemonImage` name image references and `repositoryRenames` can contain objects with `from` and `to` GitHub `owner/repo` names.
An unreadable or invalid manifest, a renderer that fails or exceeds five minutes, or any difference in the project records prints `UNKNOWN`.

Without a mode it reads the image each Legion daemon runs: each project's `daemonImage` when
set, else its `image`; a project at `replicas: 0` or `daemon: false` prints `SKIPPED` by name. An entry at
`runtime: tmux` runs its daemon on the project's host VM from `host.legionWorker`'s legion, not from
its `image` (deployment `legion/host.go`), and the gate reads no image for it: it prints `UNKNOWN`
by name, as does an entry on any runtime but `kubernetes`, the default. Each pin's
`org.opencontainers.image.source` and `.revision`
labels are read with `docker buildx imagetools inspect`, an OCI image index one platform at a time
(its `.Image.Config.Labels` is `null`), its `unknown/unknown` attestation entries left out, every
platform agreeing. A pin built from `https://github.com/cybermonklabs/legion`, or from a name the
deployment records as the same repository through the `repositoryRenames` pairs in the manifest,
which the daemon reads as `repository_renames`, so a build made as `sjawhar/legion` before the
transfer is a build of this repository — passes when GitHub's compare of `<commit>...<revision>`
answers `ahead` or `identical`, its line naming the rename; a pin built from any other repository
is refused by name and never compared. A revision label that is not a commit id, 7 to 40 lowercase
hex digits, prints `UNKNOWN` and is never compared: GitHub's compare resolves any ref, so a label
naming a branch (`main`) would compare as wherever that branch points now.

With `--project <KEY>` it checks one project's daemon, both its pin and what runs.
The pin's line says `<KEY> pins <revision>`.
The gate then reads the Deployment that `--daemon` names in the cluster of `--context`, lists the pods its labels select, and judges the image digest that each pod reports for its container, never the image that the Deployment asks for.
That line says `<KEY> (<namespace>/<deployment> in <kube-context>) runs <revision>`.

| Verdict | When |
| --- | --- |
| `GATE OPEN`, exit 0 | The pin and every running pod carry `<commit>`. |
| `GATE SHUT`, exit 1 | The pin or a running pod does not, so a new pin does not cover an old daemon. |
| `UNKNOWN`, exit 3 | Nothing is shut, and something could not be read: the Deployment, its pods, or an image. A Deployment with no pod, a pod that is not ready, a pod with more than one container, a pod that reports no digest, an empty list of projects and a list without `<KEY>` are `UNKNOWN` too. |

A missing or malformed `--daemon` or `--context` is a usage error, exit 2.
The two are read only with `--project`.
This mode also needs `kubectl` with `get` of that Deployment and `list` of the pods in its namespace.

With `--listeners` it reads the listener pins the same way: envoy-cluster's `envoyImage`,
dispatch's `listenerImage`, which that stack sets on its listener in place of `envoyImage`, the
Dispatch server's (a dispatch stack that sets none reads `UNKNOWN`, since its deployment requires
that key, deployment `dispatch/main.go`, and the listener runs no other image), and envoy's
`listenerImage` when the deployment declares the VM hub, `gcp:NatsHub`, whose listener is that
pin's only reader. It judges the Dispatch server's own `envoyImage` too, under the key
`dispatch-server` and never in the listener's place: the server connects to the hub itself
(`cmd/dispatch`: its intakes in `startup_delivery.go` and its agent conversation relay in
`startup_message_bus.go`), and
`legacy-subjects-gate.sh`'s fact (a3) maps each user of the hub that may publish a notification
subject to one of these keys. The VM hub's removal deletes its pin with it, so the gate decides the
hub from the deployment's program, never from the pin: it fetches the deployment repository as one archive at
the head of its default branch and reads every Go file in it that is not a `_test.go`, outside
comments and strings, a link at its target. GitHub makes the archive as `git archive` does, which
leaves out each path a `.gitattributes` marks `export-ignore` and rewrites each it marks
`export-subst`, so the gate also reads the commit's tree (`git/trees/<sha>?recursive=1`) and holds
the archive to it: each Go and module file the tree holds must be in the archive, and each file it
reads must be the tree's blob, by git's own hash of it. A use of `NewNatsHub` anywhere but as the
name of the func that defines it, which Go declares only outside every brace, declares the hub, and
so does the hub's type token, `envoy-infra:gcp:NatsHub`, written as one string, anywhere but inside
the generated SDK's own `NewNatsHub` and as a `case` of its switch of the types it rebuilds: the
gate prints `VM HUB: <file>:<line> at <sha> uses NewNatsHub` (or `registers
envoy-infra:gcp:NatsHub`) and reads the pin, which, if absent, stays `UNKNOWN`. Used nowhere, every
file read, it prints `NO VM HUB: envoy/ at <sha> declares no gcp:NatsHub` and reads no VM pin. A
head, tree, archive or file it cannot read, a tree GitHub lists only in part, a file the archive
leaves out or changed, a Go or module file that is a Git LFS pointer, a hard link, a link that
leaves the repository, a submodule (a tree entry of type commit, or a `.gitmodules`), whose code
GitHub's archive does not hold, a local `replace` or `use` of `envoy/go.mod` or a `go.work` that
leaves it, and an `envoy/` with no Go file or no `go.mod` print `UNKNOWN`, so a missing pin never
reads as a hub that is gone. A stack pin that is no plain image reference prints `UNKNOWN` and is
never read.

`--listeners` also judges, under the key `envoy-infra`, the envoy-infra plugin
`envoy-cluster/Pulumi.yaml` pins in its packages (`envoy-infra: envoy-infra@<version>`): the writer
hold's operator runs that plugin's commands, and its held grant publishes the stream barriers, so
(a3) maps the operator's entry to this key. The version is judged as a client's is, by the commit
its release tag `envoy-infra-v<version>` names in cybermonklabs/legion, compared with `<commit>`;
a `Pulumi.yaml` it cannot read, one that pins no envoy-infra plugin, a pin of another source and a
version no release tag names print `UNKNOWN`.

With `--clients` it reads the clients that deliver to a session, each of which must carry the
client follow filter of `<commit>`, since an older one passes a frame in a form it does not match
in silence:

- In each `image` a running project names (each read once however many projects name it), and in
  the agent-session image the deployment's `sessions/` stack pins (`sessions/Pulumi.prod.yaml`
  `<project>:image`, `<project>` the name `sessions/Pulumi.yaml` declares; that image is built FROM
  the worker image and links its `/opt/legion/pi-envoy`), the two clients the worker build puts at
  `/opt/legion`: `/opt/legion/pi-envoy/package.json` and `/opt/legion/claude-envoy/package.json`
  must both be there, each the package it should be, and the image is judged by the commit its
  build ran at, which `/opt/legion/bin/legion version` in the same image prints (`legion <version>
  commit <sha>`). A manifest's version names no build: claude-envoy's keeps its source's static
  version, and pi-envoy's names a release only when a release build sets it. A `sessions/` stack
  or pin the gate cannot read prints `UNKNOWN` by name. The gate reads pins, not running pods: a
  session launched with an image of its own (a per-launch `--image`) runs clients outside them, and
  a pod keeps the image it started with until it is rolled or repinned, so right after a pin moves,
  `GATE OPEN` speaks for the pins while running sessions may still load the older pi-envoy.
- For each running project's daemon, its `daemonImage`, else its `image`. No session loads the
  clients of the daemon's own container, but the daemon installs `@sjawhar/pi-envoy@<version>` into
  a kept session pod on a stale-plugin relaunch (`packages/daemon/internal/daemon/kubernetes.go`,
  `ResolvedPlugins`): the project's `runtime.kubernetes.plugins` when its `legion.yaml` sets one,
  else the pair linked into the image's legion, which `legion version` prints on its second line
  (`plugins @sjawhar/pi-legion <v> @sjawhar/pi-envoy <v>`). That version is judged by the commit of
  its release tag.
  For each active Kubernetes project, supply `daemonConfig` as a string containing the deployment's rendered `legion.yaml`.
  Its `runtime.kubernetes.image` must match the manifest's `image` so the gate checks the worker the daemon launches.
  The gate prints `UNKNOWN` if it cannot read the rendering or if the rendering sets no `runtime.kubernetes`.
  When the rendering sets no plugin override, a missing or invalid linked plugin version prints `UNKNOWN`.
  A project with no `daemonImage` runs its daemon from its `image`, which is then judged both ways.
- Each command runs in the image with `docker run --rm --quiet --network none --read-only
  --cap-drop ALL --security-opt no-new-privileges --entrypoint`, and every text read from an image
  is printed with its control characters written as `\x<hh>`, so no image can print a line of the
  gate's own. An image not pinned by digest prints `UNKNOWN` and is never run: under a tag, docker
  runs whatever image it holds by that name. `docker run` pulls an image docker does not hold, and
  the gate leaves it there; each worker image is several gigabytes, so remove the ones a run pulled
  (`docker image rm <ref>@sha256:<digest>`) when you are done. A project on a tmux host prints
  `UNKNOWN`: its sessions run the host's clients.
- On this developer box, under `--dotfiles` (default `~/.dotfiles`): the `@sjawhar/pi-envoy` pin of
  `omp/plugins/package.json` and, where it differs, the copy installed beside it; each
  `claude-envoy@legion-plugins` install the dotfiles' Claude Code plugin record
  (`.claude/plugins/installed_plugins.json`) holds, by the manifest at its `installPath`, which must
  lie inside the dotfiles' `.claude`; and the claude-envoy version the marketplace `legion-plugins`
  serves to `.claude/settings.json`. The marketplace is read as Claude Code reads it: its GitHub
  `repo` at its `ref` (sent percent-encoded), the file at its `path`, by default
  `.claude-plugin/marketplace.json`, and the plugin from its npm `registry` when the entry names
  one, which must be an `https` URL (`--registry=<url>`); a `path` with an empty, `.` or `..`
  segment, and any other key of the marketplace source or the npm source, print `UNKNOWN`, since
  either may move what is installed. A marketplace or npm source value that ends in a newline or
  holds a NUL, and a key that is empty or that the shell's read takes to nothing, print `UNKNOWN`
  too. The marketplace's `version` is the spec npm installs from, and
  only a registry spec names a release: npm's own parser (the npm-package-arg npm ships) must call
  it a range, an exact version or a dist-tag. Any other spec (a directory, a git repository, a
  tarball URL, an alias) prints `UNKNOWN` before npm fetches it, since npm builds it from its
  source and runs its `prepare` script even under `--ignore-scripts`. The version is the one npm
  itself takes on this box: the gate runs `npm pack @sjawhar/claude-envoy@<range> --dry-run
  --ignore-scripts --json` in a directory with no `package.json` or `.npmrc` of a project, so npm
  applies every rule of its own pick under the box's npm configuration (the dist-tag its `tag`
  setting names, `before` and, on npm 11, `min-release-age`, deprecation, and the engines of the
  node and npm it runs on), and the gate judges the one version npm answers. The dry run fetches
  the package into npm's cache and writes nothing else. An answer that is not one package named
  `@sjawhar/claude-envoy` prints `UNKNOWN`.
  Each version must be an exact release version and is judged by the commit of its release tag,
  `pi-envoy-v<version>` or `claude-envoy-v<version>`. A settings file that enables no
  `claude-envoy@legion-plugins` prints `SKIPPED`. A pi-envoy in `~/.omp/plugins` or a profile's
  plugin tree that is not the dotfiles' copy, a claude-envoy recorded in `~/.claude` or another
  `CLAUDE_CONFIG_DIR`, a link that does not resolve, a directory the gate may not search, a
  marketplace entry it cannot read, a marketplace that names claude-envoy twice, and a profile,
  `HOME`, dotfiles directory or `CLAUDE_CONFIG_DIR` whose name is not UTF-8 print `UNKNOWN`. The
  Python reader receives path questions and program arguments over its pipe. The gate still
  passes paths to `jq` on the command line. A launcher that reads arguments as text, such as a
  mise shim, can change a non-UTF-8 path passed to `jq` or the Python reader's script path at
  startup. A session started before a pin moved still runs the plugin it loaded: the gate reads
  pins and installs, not processes.

It prints a line per pin or surface (`PASS`, `GATE SHUT`, `UNKNOWN`, `SKIPPED`, `VM HUB` or
`NO VM HUB`) and the verdict on the last: `GATE OPEN` (exit 0) only when every pin it read passed
and it read at least one, `GATE SHUT` (exit 1), or `UNKNOWN` (exit 3) for a pin, file, package,
version or comparison it could not read. Every text it reads from outside it (an image, the
deployment's files and archive, a marketplace, npm, the dotfiles, an error a command printed) is
printed with its control characters written as `\x<hh>`, so none can start or rewrite a line of
the gate's own. A usage error, such as a missing required input, both modes, or `--dotfiles` without
`--clients`, exits 2 and reads nothing. It needs `gh` with read access to both
repositories, Docker with Buildx able to read each pin's registry, `jq`, and Python 3 with PyYAML.
Rendering uses GNU `timeout`, and client checks need `npm`.
Make each registry login into a `DOCKER_CONFIG` of your own, so the shared
one is untouched: for ghcr.io, a token holding `read:packages`, such as `gh auth token`, given to
`docker login ghcr.io -u x --password-stdin`; for the Artifact Registry images
(`<region>-docker.pkg.dev`), a Google login that may read them, in the same `DOCKER_CONFIG`, for
example `gcloud auth
print-access-token | docker login <region>-docker.pkg.dev -u oauth2accesstoken --password-stdin`,
or `gcloud auth configure-docker <region>-docker.pkg.dev` run with that `DOCKER_CONFIG` set, which
makes docker ask `docker-credential-gcloud` for each pull. With only the ghcr.io login, every
Artifact Registry image prints `UNKNOWN`. The VM hub, the running daemon, the images' clients and
the developer box are read by `lib/daemon-release-gate-read-vm-hub.sh`,
`lib/daemon-release-gate-read-running-daemon.sh`, `lib/daemon-release-gate-read-image-clients.sh` and
`lib/daemon-release-gate-read-developer-box.sh`, which the gate sources.

## legacy-subjects-gate.sh

Says whether any reader or writer of the bus still uses the old form of a name the project rename
moved: an issue event named by its key alone (`notifications.dispatch.issue.ACME-12.…`), an agent's
or a role's name with no project (`notifications.agent.<session>`, `notifications.role.<role>`), a
kept lane with no project, and a failed-delivery report of one. It is the reading a pull request
quotes before it refuses the old form and deletes the code that reads both forms. One reading
cannot show that nothing moved, so the gate is read twice, the second no sooner than 180 s after
the first, so each listener's counter line at the second is newer than the one the first read:

```bash
packages/envoy/scripts/legacy-subjects-gate.sh --context <kube-context> --record first.json [--listener <machine>=<url>]... [--bus-alias <nats-urls>]...
# at or after the time the first run names:
DAEMON_RELEASE_GATE_PROJECTS=/path/to/projects.json \
DAEMON_RELEASE_GATE_PROJECTS_RENDERER=/trusted/bin/render-projects \
packages/envoy/scripts/legacy-subjects-gate.sh --context <kube-context> --record second.json --since first.json [--listener <machine>=<url>]... [--bus-alias <nats-urls>]... \
  --deployment <owner/repo> --new-form-commit <commit> --hub-statefulset <name> [--hub-server <name>]... \
  --publisher <identity>=<pin key>... [--broker <namespace>/<deployment>]
# once the second reading prints (a1), (a2), (a3) and (b) true and (c) false:
packages/envoy/scripts/legacy-subjects-purge.sh --context <kube-context> --reading second.json
# then a new pair of readings, which opens only when (c) is true too
```

A listener outside the cluster is read over `https`; `--insecure` takes an `http://` URL, whose
answer anyone on the way could read or change. `--bus-alias <nats-urls>` names another `NATS_URLS`
that reaches the same NATS servers as the listener Deployment's: a listener container that dials
it is read as one of the bus's. When Service `envoy-hub`, which `envoy-listener` dials, selects a
hub's pods in the cluster, the hub's own Service `envoy-nats` reaches the same servers, and the
hub's session listener `envoy-nats-listener` dials that one, so a reading of such a cluster names
it: `--bus-alias nats://envoy-nats.envoy.svc.cluster.local:4222`. Give the same `--bus-alias` at
both readings: a listener the first reading read and the second skips prints `UNKNOWN`. Once the
hub is not static, `--token-file <path>` names where the listener Deployment mounts its projected
NATS token, which the Job then connects with in place of the seed, and `--inbox-prefix <prefix>`
the inbox prefix the listener identity's grant subscribes, which every `nats` call of the Job then
takes.

### The five facts

The second reading opens only when the fleet is clean (below) and five facts read true. Each is
printed on lines that name it first, `(a1) the pins`, `(a2) the running clients`,
`(a3) the publishers`, `(b) the consumers`, `(c) the stream`, and kept in the record's `facts` as
`true`, `false` or `unknown`; a fact the gate cannot read, and a census that enumerated nothing, is
`unknown`, never `true`.

- **(a1) The pins**, for the clients that start later. The gate runs `daemon-release-gate.sh
  --deployment <owner/repo> --clients [--dotfiles <dir>] <commit>` with the manifest and renderer
  it inherits in `DAEMON_RELEASE_GATE_PROJECTS` and `DAEMON_RELEASE_GATE_PROJECTS_RENDERER`.
  The commit is `--new-form-commit`, the full commit from which every client writes only new-form names.
  The fact is true when the release gate prints `GATE OPEN` after reading at least one pin, false on any
  of its `GATE SHUT` lines, and unknown otherwise.
- **(a2) The running clients**: every connection of every hub server, read with
  `$SYS.REQ.SERVER.PING.CONNZ`, page by page, each from the last connection of the page before,
  from a Job of its own (`lib/legacy-subjects-gate-census.sh`) as the `legacy-cutover` user, under
  a connection name the reading draws and leaves out. Each server answers for the account that
  user sits in, the clients' own (`$G` on a hub with no private project). Every server
  `--hub-statefulset` names (its pods, `<name>-<ordinal>`, as each server names itself, once it has
  settled on its spec) and every `--hub-server` must answer every page, and no other server may. Each
  connection must end its name with its build, or with its build and then `privacy-required`, which a
  listener in required privacy mode keeps last: `legion@<commit>`, judged by GitHub's compare of
  `--new-form-commit` with that commit, or `@sjawhar/<plugin>@<version>`, judged by its release tag
  (`pi-envoy-v<version>`; `claude-envoy-v<version>` for claude-envoy and codex-envoy). A build
  behind or beside the commit makes it false; a connection that names no build, a server that does
  not answer, a census that moved between its pages (a count that changed, or a page that does not
  begin with the connection the page before ended on, which a connection closing below the pages
  read shifts at an unchanged count) and one with no connection but its own make it unknown. The
  event store's reader, Redpanda Connect, is judged by its user, `clickhouse/<user key>`, which the
  auth callout gives no other client (`natscallout`'s `decideClickHouse`): it names no build, as no
  program but Legion's and its plugins' can, and builds no subject, reading only its durables, which
  (b) judges; a census of no connection but its own and the reader's is unknown. It never reads port
  8222.
- **(a3) The publishers**: every user of the hub that may publish a notification subject runs a
  listener pin at or after `--new-form-commit`. The users are read from the hub's `auth.conf`,
  which the volume `config` of the `--hub-statefulset`'s pod template takes from one ConfigMap. Where
  that is not `<name>-config`, its name must be that and the hash of the file. The gate reads the
  StatefulSet again after the ConfigMap, and one that changed makes the reading `UNKNOWN`. The file is
  in the shape `infra/core`'s `Authorization.Render` writes, with the entry `envoy-file` that
  `natslayout.WithFileEntry` may have added to its `server_metadata`, each line read whole
  (`lib/legacy-subjects-gate-publishers.jq`): each user, by its `# <name>` line, whose publish allow
  list can match a notification subject (`notifications.>`, `notifications.<x>.>`, `*.>`, `>`) or
  that has none, which allows every subject, unless one deny entry matches every notification
  subject. A line that only begins as one of Render's, which nats-server can read on past its
  value (`no_auth_user: "U…"; accounts { … }`), and a user's object with a key Render does not write
  (`pub` beside `publish`, say) or written otherwise than Render writes it (a key twice, or
  escaped) are another shape. Behind an auth callout, each entry of the auth service's
  `BROKER_NATS_SERVICES`, read from the Deployment `--broker` names once it has settled on its spec
  (its controller has seen its generation, every replica is of that spec and available, and none
  is terminating where the cluster counts those), is one too when
  `lib/legacy-subjects-gate-callout-publishers.json` marks its kind as publishing, by the name the
  service gives its user (`<kind>/<machine id>`). That list classifies every kind config declares,
  and a session's token (`broker-wake`, `dispatch`, `edge-listener`, `listener`, `operator`, whose held grant
  publishes the stream barriers, and `webhook-listener` publish today); an entry whose kind the list
  lacks makes the reading `UNKNOWN`. Nothing the gate reads links a user to the stack that runs it,
  so the operator maps each
  with `--publisher <identity>=<pin key>`, repeated for a user more than one process runs, to a key
  of `daemon-release-gate.sh --listeners`, run beside the gate: `envoy` (the VM hub's listener),
  `envoy-cluster`, `dispatch` (Dispatch's listener), `dispatch-server` or `envoy-infra`. The
  operator's entry (`operator/<account>`) maps to `envoy-infra`, the plugin whose commands the hold
  runs as the operator.
  A broker's entry (`broker-wake/<account>`, without an account's `google:` prefix) needs a
  `--publisher` mapping to the pin key for the broker's own image, not an unrelated listener's.
  The option accepts that key by hand, but `daemon-release-gate.sh --listeners` currently reads
  no broker image pin.
  An entry with no mapping, or a key for which the pin reader prints no `PASS`, is `UNKNOWN`.
  An edge listener's entry (`edge-listener/<machine id>`) maps to `envoy-cluster`: the deployment
  names the edge listener's replicas as that stack's. No edge listener runs yet, so until that
  stack runs one on a pin `--listeners` reads, the mapping is the operator's claim. It is true when every such user is
  mapped and every key it maps to printed `PASS`; a key that printed `GATE SHUT` makes it false; a
  user no `--publisher` maps, a key with no `PASS`, a `--hub-server` (whose users cannot be read),
  an `auth.conf` of another shape, a callout with no `--broker`, whose Deployment cannot be read,
  is rolling out or sets the variable through `valueFrom`, or whose auth service admits an entry
  of a kind the list does not classify, and no such user at all make it unknown, never a pass. The
  record keeps each `--publisher` as given, with its key's verdict (`facts.publishers`). The
  operator's account needs `get` of the ConfigMaps the StatefulSet mounts in `envoy` and, with
  `--broker`, of that Deployment in its namespace; a read it is refused is `UNKNOWN`, naming
  kubectl's answer, and the reading exits 3, the gate's `UNKNOWN`, never 2, which stays the usage
  error that reads nothing and writes no record. A user is judged by the pin it is mapped to, not
  by the build its connections run: a process outside the pins that holds a mapped user's
  credential is seen only by (a2), while it is connected. `lib/legacy-subjects-gate-publishers.jq`
  includes no module and calls builtins alone: jq 1.8.2 fails an assertion (`src/compile.c`,
  `expand_call_arglist`) when a function of an included module calls one its own module included,
  so its readers answer what they read as read and the judge writes it out.
- **(b) The consumers**: each consumer of the stream has acknowledged the newest message of the
  old-form subjects its filters match: its ack floor's stream sequence equal to that message's
  holds, since the floor's own message is acknowledged, and one below it shuts. It is unknown for
  every read the surface lines call unread: the NATS reads' log cut short, a consumer list not read
  whole, a consumer the server could not read (`missing`), fewer distinct consumers than the
  server counts, an empty list, a list with no Legion daemon's consumer, the stream's subjects not
  read whole or a read of the issue or agent family that saw nothing, and an old-form subject whose
  last message was not read. `legacy-subjects-purge.sh` purges on this fact and reads no consumer
  itself, so a consumer (b) did not read is one whose messages a purge would take unacknowledged.
- **(c) The stream** holds no old-form message, under any of the four families; unknown when the
  log is cut short, the subjects were not read whole, or a read of the issue or agent family saw
  nothing.

Every Envoy client names its build after its connection name: the listener, Dispatch and the
broker by the commit the envoy image stamps (`internal/buildversion`), the listener of the release
tarball by the commit its release build stamps the same way, the daemon by the commit
`legion version` prints, and pi-envoy and claude-envoy by the `dist/build-commit` stamp the
worker image writes beside their bundles, else a release's version.

**What the five facts do not cover.** The 72-hour wait they replace saw any client that used an
old form while the stream kept its messages, connected at the reading or not. The facts see a
client only while a pin names its build, (a1) for the clients `daemon-release-gate.sh --clients`
reads and (a3) for the listener pin each user of the hub that may publish is mapped to, or while it
is connected as the census runs (a2); between the two readings the listeners' counters and the
stream's old-form messages see one that writes. So no reading sees a client at an older build that
no pin names, or older than the pin it is judged by, and that is not connected from the first
reading to the census: a session started with a custom `--image`, a session parked or on a machine
that is off, a session on a developer box other than the one `--clients` reads, or an Envoy
listener outside the pins that connects as a mapped user. The span between the readings bounds it:
the longer it is, the more such clients come back and write while it runs, and nothing here sets it
longer than the 180 s above. What such a client meets when it comes back,
read from the code at this commit and from what the switch is to do (refuse the old form and
delete the code that reads both):

- **A session plugin** (pi-envoy, claude-envoy, codex-envoy) publishes no notification subject
  itself: its NATS grant publishes reply inboxes and its own agent-stream frames alone
  (`natsgrant`'s `session`), and every message, interest and role claim it gives goes through the
  listener's routes (`/v1/messages/send`, `/v1/messages/publish`, the registration). Until the
  switch the listener takes an old form and counts it. After it, the listener refuses it with
  `400 legacy_subject`, naming the new form: the call fails where the plugin sees it, nothing is
  stored, and an interest it cannot register delivers it nothing.
- **An Envoy listener at an older build** writes a session's agent subject in the old form itself,
  for the messages it builds for a session (`contracts.LegacyAgentSubject` in `cmd/listener`'s
  `role_lane.go`, `confirmed.go`, `role_keep.go` and `role_takeover.go` at this commit), straight
  to the stream, which its grant (`notifications.>`) and the stream's subjects let it store. Until
  the switch every reader takes both forms. After it no session consumer filters the old form, so
  such a message is stored, acknowledged to the listener and never delivered: lost, with no error
  to anyone. Its durable `listener-<machine>` on the stream (`listener-<machine>~<random>` in the
  fresh naming mode) names it to a reading (`UNKNOWN`) until the durable lapses, 7 days after the
  listener last used it (`cmd/listener/durable.go`).
  (a3) holds the user it connects as to a listener pin, so a listener the pins run is behind only
  when that pin is, and then the gate shuts; one run outside the pins under that user is not seen.
- **A session whose consumer is gone** (deregistered, swept, or unpulled past its inactive
  threshold, an hour or more, `bus.InactiveThresholdFor`) is no consumer (b) reads. When it
  registers again its consumer starts after its resume record's floor and takes what the stream
  stored for it since, in both forms until the switch (`bus.SessionConsumers`' `create`). The purge
  takes every old-form message up to the reading's last one, read by such a session or not, where
  the wait left them until they aged out. So a session whose consumer went while it was away and
  that comes back between the purge and the switch never gets the old-form messages sent to it
  before the producers moved. After the switch its consumer filters the new form alone, so it would
  not get them then either.
- **A restore of the stream** is no client, and no fact reads one. A restore makes the stream an
  archive holds, its messages and its consumers as they were when the archive was taken, and
  nats-server refuses one while a stream of that name exists (v2.15.1's `jsStreamRestoreRequest`
  and `jsClusteredStreamRestoreRequest`), so it follows a delete of the stream. The clustered hub's
  move user may make both, as an operator's act: its grant holds the stream's delete, the restore
  request and the subjects the archive's chunks go to (`$JS.API.STREAM.DELETE.*`,
  `$JS.API.STREAM.RESTORE.*`, `$JS.SNAPSHOT.RESTORE.>`; `prodRenderMoveDestination` in
  `infra/gcp/production_render_test.go`, as `infra/gcp/testdata/production-render.golden` renders
  it), and no other user that render writes may publish the restore request. The same grant's
  `$JS.API.STREAM.UPDATE.*` can instead name a copy restored under another name among the stream's
  sources, and the stream stores what it sources under each message's own subject (nats-server
  refuses an update of a stream's mirror, not of its sources). An archive taken before the purge
  holds the old-form messages the purge took, and a restore keeps the stream's `envoy_stream_id`,
  which lives in its configuration (`bus.StreamIDMetadataKey`). So a restore of such an archive
  after the second reading that read (c) clean puts old-form messages back on
  `ENVOY_NOTIFICATIONS`, and only a new reading would see them: the operator restores no such
  archive, under any name, between that reading and the switch. Until the switch every reader
  takes both forms. After it a consumer the listener sets filters the new form alone and delivers
  no restored old-form message, which stays stored; a consumer the archive brings back keeps the
  filters it had then, both forms, until the listener sets them again (`bus.SessionConsumers`'
  `Ensure` and `UpdateFilter`).

(a3) also reads the users the hub and its auth service are given, not the ones their running
processes hold. A hub server loads `auth.conf` from the ConfigMap only once the kubelet updates the
mounted file and the chart's config reloader reloads the server. The hub's pod template carries no
checksum of the ConfigMap (`configChecksumAnnotation: false` in `infra/gcp/clusteredhub_kube.go`),
so a change to it rolls no pod, and the StatefulSet reads settled while a server still admits a
user the ConfigMap has dropped. In the same way, on a cluster that does not count terminating pods
(`status.terminatingReplicas`), an auth service whose old pod is still stopping reads settled,
and that pod can answer the callout by its old list until it stops. A user dropped in such a span
that still connects at an older build is seen only by (a2), while it is connected.

**The `legacy-cutover` user.** The census and the purge run as one temporary static NATS user of
the hub, which the deployment adds for the cutover and removes before any project is private (a
hub with a private project refuses every static client user). It publishes exactly
`$SYS.REQ.SERVER.PING.CONNZ`, `$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS`,
`$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS`, `$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS` and
`$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS`, and subscribes `_INBOX_legacy_cutover.>` alone.
Its Jobs run in `envoy` as the ServiceAccount `legacy-cutover`, mount its nkey seed through the
SecretProviderClass `legacy-cutover-nats-seed` as the file `nats-seed`, and take the inbox prefix
`_INBOX_legacy_cutover`. The deployment grants that ServiceAccount alone the read of the seed, and
no developer box's own identity reads it, but any principal that may create pods in `envoy` can
start one as that ServiceAccount with that class mounted, as these Jobs do, and read the seed:
the gate's operator already holds that role. So while the deployment keeps the user, the boundary
around its grant, the purge of `ENVOY_NOTIFICATIONS` among it, is who may create pods in `envoy`,
the boundary the listener's own seed has.

### legacy-subjects-purge.sh

`legacy-subjects-purge.sh --context <kube-context> --reading <record>` makes fact (c) true in place
of waiting out the stream's retention. It refuses (`REFUSED`, exit 1), calling nothing, unless the
record is a second reading of that cluster whose (a1), (a2), (a3) and (b) are `true`. It then runs
one Job as the `legacy-cutover` user (`lib/legacy-subjects-purge-nats.sh`) that purges nothing when the
stream is not the reading's (its `envoy_stream_id`), when its subjects cannot be read whole, or when
an old-form subject holds a message after the newest one the reading found; otherwise it purges
each old-form subject by itself (`$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS` with that literal
subject as the filter, so no new-form message goes, and the sequence after the newest old-form
message the reading found as its `seq`, so an old-form message published after the Job's check
stays) and reads the subjects back. It prints a `PURGED` line per subject and `PURGED` (exit 0)
when the read-back holds no old-form subject, or `UNKNOWN` (exit 3). Its Job is created, deleted
and read back as the gate's are, labelled `created-by: legacy-subjects-purge`.
An old-form subject is none of Dispatch's CI intake's (`dispatch-ci`), so this purge writes no CI
gap row; a purge that may remove CI copies is `envoy-dispatch ci-purge`, which records the gap
first (`packages/envoy/infra/docs/nats-hub.md`).

### What the gate reads

What it reads, all of it read-only:

- **Every listener's counter**: `envoy_listener_legacy_subjects_total` (every label set: `interest`
  for a topic a registration named, `role` for a role a claim named, `role_read` for a valid role a
  publish, the role lane or `GET /v1/roles/<role>` named) and the start-time gauge
  `envoy_listener_start_time_seconds`, whose one label, `machine`, is the listener's
  `ENVOY_MACHINE_ID`. The listeners in the cluster are found by what they run, not by name: every
  container, in any namespace, of an image whose path ends `legion/envoy` that runs the image's own
  entrypoint (`envoy-listener`), on the bus the reading is about: the `NATS_URLS` of the
  `envoy-listener` Deployment, or a `NATS_URLS` named with `--bus-alias`. A listener container on
  another bus (a load-test stack's, on its own NATS) is named (`SKIP`), with its machine and its
  `NATS_URLS` (any user, password or token in it masked: `user:***@`, `***@`), and not read. Each
  is read from its pod's log: a listener logs the two metrics, as `/metrics` serves them, on a
  `listener legacy subjects` line every minute, and the gate takes the newest of the last five
  minutes, which must be at most three minutes older than
  the reading. The log and not `/metrics`, because the operator may read every listener pod's log
  and may not reach Dispatch's listener's `/metrics`: the API server's pod proxy is refused in
  namespace `dispatch`, and that listener's NetworkPolicy admits its port from Dispatch's own pods
  alone. A listener outside the cluster, such as a VM hub's, is named with
  `--listener <machine>=<url>`, the machine being its `ENVOY_MACHINE_ID`, and read at
  `<url>/metrics`. Each reading is held to the machine it was read as: an outside listener's gauge
  must name the machine the operator gave, and a pod's must name its container's
  `ENVOY_MACHINE_ID` when it names one, so a URL serving another listener prints `UNKNOWN` rather
  than counting for that machine. Every listener with its durable on the bus (`listener-<machine>`),
  bound now or not, must be one of those: one that is not prints `UNKNOWN` by name, so a listener
  nobody named, or one offline, asleep or restarting at the reading, is never left out of the count
  while its durable lasts (7 days unbound); the line says to name it with `--listener` if it runs
  outside the cluster, or its `NATS_URLS` with `--bus-alias` if it runs in the cluster and dials the
  bus by another address. For a listener of an earlier build with `ENVOY_CONSUMER_NAMES=fresh` the durable is
  `listener-<machine>~<random>`, and the gate reads its machine from its metadata `envoy.logical`,
  which names the durable `listener-<machine>`, never from the name past its `~`; a fresh name
  whose `envoy.logical` is missing or names another durable than the one before its last `~` prints
  `UNKNOWN` by its name, since no listener takes such a consumer. A Legion daemon's
  `legion-go-<project>-dispatch` is read the same way under a fresh name. A listener container on
  another bus that serves as the machine of a listener the reading read prints `UNKNOWN`, naming
  both: that machine's durable can be either's, so the one read does not show what the other
  counted. So does one whose `ENVOY_MACHINE_ID` is no
  literal value (set through `valueFrom` or `envFrom`, holding a `$(VAR)` reference Kubernetes
  expands, or not set), whose machine the gate cannot read; set it as a literal value. A literal
  machine is read trimmed of white space, as the listener reads it. A listener container that lists
  `ENVOY_MACHINE_ID` or `NATS_URLS` more than once prints `UNKNOWN`, naming every value: the
  kubelet takes the last entry of a name, and the gate would read the first.
- **Over NATS**, from a one-off Job in namespace `envoy` that connects as the in-cluster listener
  does (`lib/legacy-subjects-gate-nats.sh`): who the server says the connection is
  (`$SYS.REQ.USER.INFO`, which the in-cluster listener's static grant refuses, so the gate then
  names the credential: the seed's nkey user, or the token's subject); the stream's info; every
  consumer of the stream (`$JS.API.CONSUMER.LIST`, which the listener's grant holds, where `nats
  consumer ls` asks `CONSUMER.NAMES`, which it does not); the stream's subjects under
  `notifications.dispatch.issue.>`, `notifications.agent.>`,
  `notifications.envoy.exceptions.notifications.agent.>` and `notifications.envoy.kept.>`; the
  last message of each of those subjects in an old form (`$JS.API.STREAM.MSG.GET` by
  `last_by_subj`: its subject, stream sequence and time alone, never its content; at most 1000 of
  them, the rest counted, since they only name the newest old-form message and decide no verdict);
  and every record of the interest store `envoy_interests`. A list longer than one answer is read
  page by page, each page from the last item of the page before, and a refused or empty answer
  ends that list's reads at once.

The first reading shuts on no old-form name. The stream keeps the old-form messages published
before every producer moved, and interest records and consumer filters may still be in an old
form, so the first reading names each it finds (`FOUND`) and records the stream's last sequence,
the newest old-form message and every old-form counter. The second reading shuts on any old-form
message the stream still holds (one published after the first reading's last stream sequence named
apart); a listener whose count rose
under any kind; a consumer one of whose filters only an old-form name matches and whose new form
the same consumer does not also filter under every project its names carry (a Legion daemon's
`legion-go-<project>-<kind>` or any other; a session consumer filters both forms of its topics
until the old form is refused, so its old filter loses nothing; a new form under one project,
beside an old filter whose names carry any, covers that project alone); an interest record holding
an old-form topic other than its session's own agent subject, which the listener writes into every
record itself until the old form is
refused; a reading named with `--since` that shut the gate; less than 180 s between the two, or a
listener whose counter line is no newer than the one the first reading read; and a fact read false.
The old form is the gate's own
rule (`lib/legacy-subjects-gate-forms.jq`, `old_form`, which the gate also hands the Job to choose
the subjects whose last message it reads), so the gate stays right once the code that reads both
forms is deleted. It takes as old a filter that matches some old-form name of a family the rename
moved and no new-form name of it, even where it names no key: `notifications.dispatch.issue.*.comment.created`
has the old form's length, one token short of every new-form issue event's name, so it hears the
old form alone; the listener's counter takes it as old too (`contracts.LegacyIssueFilter`). A filter
that reaches a family through a wildcard in the family's own tokens
(`notifications.dispatch.*.*.comment.created`, `notifications.*.reviewer`, `*.role.reviewer`,
`notifications.envoy.kept.*.x`) is held to the same rule; the counter holds an issue filter to it,
and is narrower on the agent, role and kept families' wildcards.

What it cannot see prints `UNKNOWN`, never `GATE OPEN`: a surface it could not read or that
answered nothing (no listener, no Legion daemon consumer, no issue or agent subject on the stream,
no interest record, which a production bus always holds), a refused read named by its request, a
list whose pages do not join (the server's count changed between them, a page does not start at
the last item of the one before, or fewer distinct items were read than the server counts), an
answer that is no JSON object, a listener that is not running or whose newest counter line is
stale, a build that logs or serves no old-form counter, a reading whose start-time gauge names
another machine than the one read (or none, outside the cluster), a listener that restarted between
the readings (its pod's restart count or its start-time gauge moved, or it is a new pod), a
listener of the first reading that is gone, a listener on another bus that serves as the machine of
a listener read or whose `ENVOY_MACHINE_ID` is no literal value, a start-time gauge served at one
reading only, a record that cannot be written,
and at the second reading: a first reading that did not read every surface, a stream that is not the
one the first reading read (its `envoy_stream_id` changed), readings further apart than a
listener's durable outlives its listener, and a fact it could not read. A listener read at two
readings is compared only while both readings show it is the one process. A judgement that fails
on what it was given prints `UNKNOWN` and writes its record too.

The Job takes the ServiceAccount, the NATS URL, and the NATS seed file (or, with `--token-file`,
the projected token) and the volume holding it from the listener Deployment `envoy/envoy-listener`
as deployed, runs the nats-box image the deployment pins for its own NATS Jobs as nobody (65534)
with every capability dropped, no Kubernetes API token mounted and a scratch directory in memory,
with `backoffLimit: 0`, `activeDeadlineSeconds: 300`, `ttlSecondsAfterFinished: 600`, and labels
`created-by: legacy-subjects-gate` and `owner: <your login>` (`unknown` for a uid with no name).
The gate reads the Job's log, deletes it and reads back that no Job or pod of its name is left;
one it could not delete prints `UNKNOWN` with the command that deletes it, and one it could not
create is never deleted. The Job's log holds what the gate judges and no more: of an interest
record, its session id and its topics, never its directory, machine or title; of a stored message,
its subject, stream sequence and time; of a seed `nsc` could not read, a fixed line. The cluster
keeps that log in its logging backend after the Job is deleted, as it keeps the listener's own,
which already logs every topic it delivers, so the Job adds no kind of text the namespace does not
log.

It prints `IDENTITY` (whom the NATS reads ran as), `READ`, `SKIP` (a listener container on another
bus, with its machine), `PASS`, `FOUND` (an old-form name a first reading found), `GATE SHUT` or
`UNKNOWN` per surface, the Job's creation and deletion, and the
verdict alone on the last line; no line of a reading prints a URL's user, password or token
(`user:***@`, `***@` in its place), whether a `NATS_URLS` or a `nats` error naming its server holds
it. The last line is `GATE OPEN` (exit 0) at a clean second reading, `GATE SHUT` (exit
1), `UNKNOWN` (exit 3), and at a first reading that read every surface `FIRST READING`, naming its
`FOUND` count, the stream sequence the second reading reads after, and when to read again (exit 4).
It writes the reading to `--record` in every case, as a new file in a directory that exists when
the gate starts: a file made at that path meanwhile is left as it is, and the reading prints
`UNKNOWN`. A second reading that opened is a first reading for the next one. A usage error exits
2 and reads nothing. It
needs `kubectl` signed in to the cluster as an account that may list pods in every namespace, read
the logs of the listener pods in each namespace that runs one, read the listener Deployment, and
create, read, read the logs of and delete Jobs and pods in `envoy` (a developer box's account: list
through its `container.viewer` role, the rest through its `edit` role in `envoy` and its `pods/log`
read in `dispatch`), plus `jq`, `curl`, `base64` and `sha256sum`; at a second reading, `gh` (read access to
cybermonklabs/legion), read of the hub StatefulSet and of the ConfigMaps its pods mount in `envoy`,
with `--broker` read of that Deployment in its namespace, and what `daemon-release-gate.sh` needs.

## Measuring search on a corpus database

These scripts measure search on a disposable database that holds a corpus.
`search-smoke.sh` and `search-reads-compare.sh` take a seeded one (`cmd/dispatch-seed`) or one you restore yourself from production data.
`search-latency-compare.sh` takes only a restored one.

`search-smoke.sh` prints, for each query in `--queries` (for example, `search-smoke-queries.txt`), totals, a `took_ms` line, and one `pos kind owner id` line per hit, from the database that `DATABASE_URL` names.
With `--no-snippets`, it omits snippets and delete marks, so its output carries no item text.
If the server fails to start, the flag makes the script report the server log's path and line count instead of its contents.
Without the flag, the script prints up to 60 characters of each snippet or the delete mark.

The script starts `envoy-dispatch` from its checkout unless you pass `--binary`.
The server uses a temporary `HOME`, a made-up agent token, a trusted identity header and no NATS.
The server migrates its database at startup. Give it only a disposable database.

`search-latency-compare.sh` compares this checkout with a base checkout on the database that `DISPATCH_BENCH_DATABASE_URL` names.
Give it a database restored from production data.
Its benchmark searches ten fixed terms chosen for that data and does not fail on a search that finds nothing, so on a seeded database it would time searches that find nothing.
The script alternates the restored-corpus benchmark from each checkout for five rounds by default, prints
every run's p50 and p95, and exits 1 when this checkout's median p95 is more than 10% above the
base's. A database answers in whatever time the machine and its load allow, so the bound is relative,
never a fixed number of milliseconds.

```bash
DISPATCH_BENCH_DATABASE_URL=<database> packages/envoy/scripts/search-latency-compare.sh <base-checkout> [rounds]
```

`TestSearchLatencyOnCorpus`, in the shards of `internal/dispatch/api/tests/search`, uses its own seeded test database instead.
It samples the same queries without needing a corpus database and does not stand in for the comparison on one.

`search-reads-compare.sh` compares the same two checkouts' shared buffer reads on the one database
that `DISPATCH_BENCH_DATABASE_URL` names. It copies this checkout's
`TestSearchReadsOnCorpus` into the base, so both are measured by the same test, runs it from each,
and puts the base's own copy back. For a common, a medium and a rare word, a five-word question and
a 30-word sentence chosen from the database's own words (words as written, none of them a stop word), the
test runs a full search and a `keywords_only` search for a page of 20 and reads, under
`explain (analyze, buffers, serialize)`, the shared hit and read blocks of the fused statement and
of the keyword statement that ran. It replays each statement in a transaction with the settings the
server sent before it, and stops if any setting of that build's own `searchMeaningScan` or
`searchKeywordScan` does not hold there. Every query's meaning half uses one stored vector, so the
test serves a comparison of two builds, not a measure of meaning search. The script prints both
checkouts' blocks for each statement and query, and exits 1 when this checkout reads more than the
base for any of them or the two did not read the same queries. It prints numbers, query classes and
salted query hashes only, never a query's words or an item's text. It is check `ce-placement-reads`
of dispatch://INFRA-5540.
No CI target selects `TestSearchReadsOnCorpus`; a run by hand skips it when `DISPATCH_BENCH_DATABASE_URL` is unset, and that skip is not an executed measurement or a passing comparison.

```bash
DISPATCH_BENCH_DATABASE_URL=<database> packages/envoy/scripts/search-reads-compare.sh <base-checkout>
```

## Measuring the card on a fixed set of questions

`card-questions.sh` measures the command bar's card on a fixed set of questions with the real chat
model: how long each answer takes, its model calls, searches and tokens, and whether a fresh reader
finds it useful. The question set is kept on the Dispatch issue that measures the card, as a TSV
with a header row and the columns `kind`, `project`, `words` and `where`, the last a link to the
item that holds the answer, which the grader never sees; a row with other columns is UNKNOWN. This
repository is public: it holds only the five questions the grading controls quote, which the
investigation of the card published, and no item's text.

```bash
packages/envoy/scripts/card-questions.sh read --questions <card-questions.tsv> --out <corpus> \
  --meaning-query <words> --meaning-project <key> --meaning-hit <href> [--reads 3]
DATABASE_URL=<empty local database> packages/envoy/scripts/card-questions.sh load --corpus <corpus> [--binary <envoy-dispatch>]
DATABASE_URL=<that database> DISPATCH_ANSWERER=endpoint DISPATCH_CHAT_...=... packages/envoy/scripts/card-questions.sh ask \
  --questions <card-questions.tsv> --frozen-hits <corpus>/frozen-search.jsonl [--binary <envoy-dispatch>] \
  [--tries 3] [--bar 5000] [--delay-first-text 6000] [--need-thinking] [--out <dir>]
packages/envoy/scripts/card-questions.sh grade-file --out <dir> <dir>/runs.jsonl
packages/envoy/scripts/card-questions.sh score <dir>/runs.jsonl <grades.tsv>
```

The corpus is a slice of production, not a copy of it: a copy of the whole database runs only
where no model can be called, and production's embedder does not answer a developer's box.

- `read` reads it once through Dispatch's API with the operator's own `dispatch api`, so it holds
  only what that account may read. For each question it keeps production's search answer to the
  words (`keywords_only=false`, limit 20), read `--reads` times with each read's time and
  `took_ms`; every item those hits and the `where` column name, as the card reads each kind (an
  issue with its status, assignee, claim, children and primary document; a document's newest text
  with its blocks; a comment, an ask or a message); and each project. A read that answers degraded
  is read again, up to three tries. One that stays degraded makes the corpus UNKNOWN (exit 2), and
  so does an item the hits or `where` name that could not be read (a hit of a kind the card reads no
  body of is not one), and a failed meaning control: one query whose hit production finds with
  `keywords_only=false` and does not find with `keywords_only=true`. `manifest.json` says which
  projects, how many items of each kind, and when they were read.
- `load` migrates the empty database by starting the server once, writes the slice into it with
  production's keys, ids, block ids and read times, each block's text cut by its byte range of the
  markdown's UTF-8, and then starts the server again and reads each issue, document, comment and message back through it. The
  slice goes in in one transaction, from the plan `card_questions.py load-plan` writes, a
  statement or a document version a line. Where the database the binary migrated has the version
  accessor (its function `artifact_version_text`), the binary's own `envoy-dispatch
  load-card-corpus` writes the plan, each version through the accessor's writer (`versions.Insert`),
  with a form row holding the schema version its text needs; a binary with no such command is
  UNKNOWN there. Where it has none, as a database a build from before the accessor migrated has
  none, `card_questions.py plan-sql` writes the plan as SQL with each version a whole row, the one
  form such a build stores, so the harness still loads a corpus for such a build, unless it is older than migration `20261211023000`, whose queue the plan clears.
  A block's text goes to the view `document_block_text_store`, or to its table `document_block_texts` where the build's migrations made no such view.
  It also takes the loaded documents out of the server's re-index queues, clearing `refs_one_source_owed` where it exists after the delete from `refs_forms_owed` relays into it.
  It records each as indexed and stated at its version: the server's block and references passes would otherwise cut each
  document again from a tree the slice does not hold, give its unnamed blocks new ids and write
  production's as deleted. Each block's stored text is checked against the database's own rows
  once the server has run, not read back through it: the card reads those rows, no route serves
  them, and the text route renders the document service's tree, which answers an empty document
  here. That check reads the view `document_block_history`. Where the build's migrations made none,
  it makes the view from the migration's own file and rolls that back, so a later build can still
  migrate the database. A status, assignee, claim holder, child's status, document text, block
  text or body that differs from production's read is UNKNOWN.
- `ask` first checks that the frozen answers can seed every question as the server takes them: a
  line with no words or no read, a degraded read, a read with no `took_ms` of zero or more, a
  question named twice, and a question with no answer are UNKNOWN before any server starts. It
  then starts the server, this checkout's build with `-tags testhooks` or the `--binary` given,
  with no embedder (`DISPATCH_TEST_EMBEDDER_OFF=1`) and `DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE`
  naming the corpus's frozen answers. It passes the same path as
  `DISPATCH_TEST_GOING_FROZEN_SEARCH` too, the only name that older builds read, and
  `DISPATCH_TEST_HOOKS=1`, since a build that lists that setting refuses the others without it. A run's first
  search with the question's words takes production's answer, held for that read's `took_ms`, and
  the server logs which read it served the run; the n-th such search of a question takes read
  ((n - 1) mod the question's reads) + 1. Every other search of a run, a later one with the same words included, is
  the local keyword search on a server that the harness started. The server's environment is `PATH`, `TMPDIR` where it is set, the
  harness's own settings and the caller's chat-model settings (`DISPATCH_ANSWERER*`,
  `DISPATCH_CHAT_*`, `DISPATCH_COMMAND_BAR_MODEL_*`), and nothing else of the caller's.
  It asks each question `--tries` times, one run after another, and writes one line per run to
  `runs.jsonl`:
  - the client's time to the first text that stays (a `replace` frame voids the text before it) and
    to the end frame;
  - the answer, its citations, the seed's hits, the read the server served and the `where` item;
  - what the run's record (`dispatch: model aid run`) and steps line (`going: the short answer's
    steps`) logged.

  It prints first text p50 and p90 over every run, a failed run counted as the 30 s window, and
  exits 1 when p90 is above `--bar`, and for nothing else. It also splits each run's first text
  into its two parts: the held seed, which is the seeding search step of its steps line
  (production's search time, which no change to the card's answer moves), and the answer's part,
  which is the rest. It prints both p90s. Where p90 misses `--bar`, it says the held seed puts it
  over when the answer's part has p90 within `--answer-share` (default 3,000 ms: the bar less
  production's 2,000 ms median search once its speed work is live). Otherwise it says the answer's
  part is over its share. `--delay-first-text` holds each stream's read that long: the control that
  shows the harness can see a slow card. A run line with no time, no held seed, no frozen read the
  server logged, or no input and output tokens makes the whole run UNKNOWN, and so does an answered
  run whose input or output tokens are 0, since the run record writes a count its provider never
  reported as 0; so does a line with no thinking tokens under `--need-thinking`, or a set with no
  question. `--server <url>` and `--server-log <file>` use a server already running instead. Since
  `--binary` and `--server` can name any build, `ask` reads the log in each form, through
  `scripts/e2e/lib/dispatch_log_line.py`: slog's text line, slog's JSON object or the JSON object of
  `logging.NewCloudHandler`.

Before `load` or `ask` starts a `--binary`, it runs that binary's `settings` command, with no
database address in its environment. The settings must list `DISPATCH_TEST_EMBEDDER_OFF` and, for
`ask`, one of the two frozen-search names. A binary that lacks one, such as a production build that
lists no test setting, is UNKNOWN before any server starts or any database is read, and so is a
binary whose `settings` command fails. `go build -tags testhooks -o <envoy-dispatch> ./cmd/dispatch`
in `packages/envoy` builds one that passes. A build from before the `settings` command answers that
the subcommand is unknown, and starts unchecked. `ask --server` checks no binary.

Any subcommand that cannot measure is UNKNOWN (exit 2): a server that does not build, start or
answer, a missing tool or `DATABASE_URL`, a corpus that does not load, or any other failure. Exit 1
is a missed bar alone.

Every file goes to `--out`, a `mktemp -d` directory when not given, never the repository, and only
its user may read it.

`grade-file` writes `grading.tsv`, one line per answer: a random id, the words, and the answer as
the bar shows it, which is its text with markdown's escapes rendered, then the items it links.
Nothing else goes in: no kind, build, time, hit or `where`. The lines are shuffled with eleven
controls of the same shape: seven production answers that must grade `nothing`; one reply whose
words only list links to two items and say nothing about what they hold, which must grade
`nothing`, so a grader that counts links as an answer fails it; and three answers that state the
fact asked and link the item that holds it, which must grade `answers`.
`grading-key.tsv` beside it joins the ids back and is never shown to the grader. `score`
reads a grades file of `id<TAB>grade` lines and prints the useful rate overall and by kind; it is
UNKNOWN (exit 2) when a control has the wrong grade or an answer has none, and a new reader grades
again.

### The grading rule

The grader is a fresh reader: a model given only `grading.tsv` and this rule, with no repository,
Dispatch, plan or code, of another model family than the one that answered. For each line it
writes one grade, and the grade follows what the reply's words say, not the links it carries:

- `answers`: the words state the fact the question asks for (a count, a status, a name, what a
  thing is, a pull request), with a link to an item.
- `points`: the words do not state that fact but say where the answer is and why, such as
  "INFRA-1588's plan, task s3, holds the bar".
- `nothing`: any other reply, whatever links it carries, such as a reply that says Dispatch holds
  no answer or that the question needs another surface, a reply of links whose words say nothing
  about what they hold, a reply to another question, or no reply.

A reply is useful when it grades `answers` or `points`. The reader does not judge whether a fact
is true: the server's check holds each number to an item or a read, and the set's `where` column
lets a later reader check a fact.

## build-dispatch-build.sh

Builds one Dispatch build from a commit of this repository into a directory, for the two-build
test (`cmd/dispatch/twobuild_*_test.go`, `go test -tags twobuild,testhooks`), which runs it beside this tree
on one Postgres and one NATS, and for the browser suite's cross-build run
(`packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`), which drives one build's page against
the other build's server. It extracts `git archive <commit>` into `<dir>/src`, so it makes no
worktree or branch, and runs `bun install --frozen-lockfile --ignore-scripts`, the contracts'
generation (`gen:go:envoy-web`, or `gen:go` at a commit without it) and `build`, `bun --bun run build:web`, the commit's own
`packages/envoy-client/scripts/build-dispatch-cli.sh`, and `go build -tags testhooks ./cmd/dispatch`
with `GOTOOLCHAIN=auto` and `-ldflags "-X main.buildCommit=<sha>"`. The install, the codegen and
the web app take the steps of that commit's own image build. The server does not: the image builds
it untagged, as production runs it, and a two-build test starts the testhooks build, as every
launcher of a server for a test does.
The install runs no lifecycle hook; the later commands generate and build their own inputs.
`bun --bun run build:web` runs Vite on Bun, as the image does, whatever the commit's script says, and is stamped with `DISPATCH_BUILD=<sha>`, so each commit builds the same web app wherever it runs.

```bash
packages/envoy/scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous" [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> [--web-only] --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha> --archive <tar> [--node-modules <tar>] [--web-only | --gotags <tags>] --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --repo <git-dir> --web-only --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh (--commit <sha|tag> | --previous-release) --resolve
packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve-tag
```

`--previous-release` builds the newest public `legion-envoy-v*` release whose tag is an ancestor of the merge base of `HEAD` and `origin/main`.
`newest-public-release.sh` reads each tag's GitHub release with `gh`, newest first, and skips absent releases, drafts and prereleases.
Any other failed read ends the script rather than selecting an older release.
Bare reservation tags therefore never become comparison builds.
`GITHUB_REPOSITORY` names the repository to read, or `cybermonklabs/legion` when unset.
`--commit` reads no release.
`--commit HEAD` builds the current branch the same way.
Without `--repo` or `--archive`, the script refuses a commit that is not an ancestor of `HEAD`.
A full build also refuses a commit older than the release `legion-envoy-v67.4.1`, the rollback floor and so the oldest build that either test takes as the earlier side; a release before `legion-envoy-v51.5.9` also reads tables that this tree's migrations drop, so it does not start on the database the two share.
`<dir>` must be absent or empty, or already hold a complete build of the same commit in the requested mode, which the script leaves as it is.
A full build holds `envoy-dispatch`, `web/` (the web app), `dispatch.js` (the `dispatch` command, run as
`bun dispatch.js`), `pmdoc/testdata/corpus/`, `pmdoc/schema/blocks.json` and `text/testdata/` from
the commit, and `COMMIT`, the full sha, written last.
Point `DISPATCH_PREVIOUS_BUILD` at `<dir>` to run the two-build test.

`--web-only` builds only `web/` and `COMMIT`, without `go`, the server binary, the CLI bundle, or the server rollback-floor check.
`COMMIT` marks completion only for the requested mode: web-only can reuse a full build's web output, but a full request refuses web-only output as nonempty and incomplete.

`--repo <git-dir>` needs `--web-only`: it reads `--commit` from that repository instead of this
checkout, and makes neither check that reads this checkout's history (an ancestor of `HEAD`, the
rollback floor), for a caller that pins the commit and fetches it alone into a scratch repository
first (`packages/dispatch/scripts/build-legacy-web-dist.sh`). A full build from `--repo` would skip the rollback-floor
check, so the script refuses it as a usage error. `--archive <tar>` reads the commit's tree from
that tar (`git archive`'s output) instead of a repository, for a build with no git at all:
`--commit` then gives the sha `COMMIT` records, and the history checks are skipped as with `--repo`.
[`release-source.sh`](release-source.sh) makes the tar
and checks the pin before installing dependencies: the pin must be a commit of main, and `FLOOR_COMMIT` of
`dispatch-build-pins.txt`, the commit of `legion-envoy-v30.11.0`, must be its ancestor or the pin
itself. `--node-modules <tar>`
extracts that tar of the commit's install, every `node_modules` directory at its path from the root,
into the archive in place of `bun install`, so the build reads no package registry
(`node_modules.tar` from the same script). `--gotags <tags>`, a comma-separated list, adds Go
build tags to `testhooks`; it needs `--archive` and a full build. `go build` takes `GOTOOLCHAIN` from
the caller, `auto` where it sets none. `--repo`, `--archive`, `--node-modules` or `--web-only` with
`--resolve` is a usage error.

The script's last lines on standard error, its receipt, say that `<dir>` holds the build.
The first says that the script built the commit into `<dir>`, or that `<dir>` already held that build.
Each after it is `sha256sum`'s line, `<sha-256 in hex>  <path from <dir>>`, for one part a later test reads, in this order: `envoy-dispatch`, `dispatch.js`, `web/index.html`, and the entry chunk `web/assets/<name>.js`, the one `<script type="module" crossorigin src="/assets/<name>.js"></script>` that `web/index.html` names.
So a caller that reads only the receipt can compare those parts with another digest of them.
A `--web-only` request lists only `web/index.html` and the entry chunk, also when `<dir>` holds a full build.
A `web/index.html` that names no entry chunk, or more than one, fails the run without a receipt.
`--receipt <file>` first retains a byte-exact snapshot of every immediate regular file in `web/assets/` whose name ends in `.js`, including empty files, in a new `<file>.scripts/` directory under the same base names.
It excludes nested files and non-`.js` assets, and refuses an immediate `.js` symlink or other non-regular member, or an entry outside that immediate population.
Both fresh and reused builds, including `--web-only`, write the snapshot before writing the unchanged receipt lines, each with its newline, to exactly `<file>` and then printing them.
An existing `<file>.scripts`, a failed copy, or an unwritable receipt fails the run without printing a success receipt; the script creates no parent directory.
Without `--receipt` it writes neither a receipt file nor a snapshot, since callers that build in parallel must not share one.
`--resolve` rejects `--receipt`.

`--resolve` in place of `--out <dir>` builds nothing.
It applies the same validation and prints the full commit that it would build.
`--resolve-tag`, with `--previous-release` alone, prints the selected public release tag instead.

```bash
packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve
```

## The two-build scenarios

`dispatch-build-pins.txt` gives the commit of each release that `MODULE.bazel` declares with a `pin`, and `FLOOR_COMMIT`, the oldest commit that a fetched pin may be.
The `@dispatch_build_pins` repository and `dispatch_release_sources` read it.
A pin stays in the file while `MODULE.bazel` declares its release, even when no target builds that release: `dispatch_release_sources` fails when a declared pin is missing.

The Go two-build tests read their builds as Bazel outputs. On Linux,
[`dispatch_release_archives.bzl`](../../../bazel/dispatch_release_archives.bzl) pins a published
archive for each release: the commit's tree, its locked Bun dependencies and the Go modules it pins.
`dispatch_release_fetch` downloads that archive in a build action and checks its SHA-256.
`dispatch_release_build` unpacks it in its own work directory, then runs `build-dispatch-build.sh`
with no registry or Git access. The action cache holds both results, so a runner that finds them
there stores neither the archive nor the unpacked files.
`cgo_gotags` of `dispatch_release_build` compiles the server with cgo and those Go build tags,
through `bazel/tools/zig-cc.sh`; without it the server is compiled without cgo. The base release
takes `pgquery_cgo`: its migration loader parses SQL with `go-pgquery`, which otherwise compiles the
parser from WebAssembly at each start.
For a commit with no published archive, `dispatch_release_source` runs `release-source.sh` in a build
action of its own. The script fetches the commit, archives its tree, installs its locked Bun
dependencies without lifecycle scripts, adds the cyclic bin links, and downloads its Go modules. It
tries each download at most three times. A try ends after eight minutes, because a transfer can stand
still without an error, and no try starts after 20 minutes. Each failed try names its step and seconds.
Bun exits 0 when an optional package fails to download, so a try of the install also fails when an
installed package lacks an optional one that `bun.lock` gives for the machine.
The release targets include `//packages/envoy/scripts:dispatch_previous_release`,
`:dispatch_rollback_floor_release` and `:dispatch_base_release`.
`dispatch_tree_build` lays out this tree's own build the same way, from Bazel outputs of this tree:
`//packages/envoy/cmd/dispatch:dispatch_current_build`. `dispatch_next_release_build`
(`packages/envoy/cmd/dispatch/server_variants.bzl`) links release N+1, this tree's server with shipped
migrations edited, the edits written by `//packages/envoy/cmd/dispatch/nextrelease`.
`.github/workflows/release-envoy-listener.yaml` moves `PREVIOUS_RELEASE_COMMIT` to each published
release's commit on the branch `release-pin` (`release-push.sh push-pin`, with the deploy key).
When checkout lacks the release tag, the helper fetches its exact remote object and verifies its commit before creating the pin-push key.
A rerun of an older release leaves the branch at a later release's pin.
The helper checks that pin against the release tags on origin, so the checkout needs no tags of its own.
If it cannot read a tag or a pins file it needs for that check, or the checkout holds one of those tags at another object, the command fails and the branch stays where it is.
INFRA's controller opens or updates the one pull request from that branch.

`dispatch_build_test` (`defs.bzl`) starts the target's services and runs `dispatch-build-test.sh`.
The script exports each build's runfiles path and runs the inner Go test binary through
`bazel/go/wrapper.sh`. It selects either the build tag's tests or one test, whose pass
`require-one-go-test-pass.sh` checks in `$TEST_UNDECLARED_OUTPUTS_DIR/go-test-events.jsonl`.
When a tagged test target lists tests in `DISPATCH_TWOBUILD_DEDICATED_TESTS`, each listed test
runs on its own shard, and the remaining shards exclude those tests.

In `//packages/envoy/cmd/dispatch`, `dispatch_twobuild_previous_test` pairs this tree with
the pinned previous release and includes the step rows against the pinned rollback floor. It,
`dispatch_twobuild_same_test` (this tree beside its own build), `dispatch_previous_schema_test`
(the pinned previous release alone on this tree's schema) and `dispatch_basebuild_test`
(`TestNoReadReachesTheDecisionsDocument` beside the pinned base release, which `--base-build` links
as `$TMPDIR/base-dispatch`) hold every build, run in the sandbox with a Postgres server of their
own, and are cacheable.
On the release route, `TWO_BUILDS_PREVIOUS` selects the full earlier commit in place of
`PREVIOUS_RELEASE_COMMIT`. A build action fetches that release, before the offline build.

## capture-stored-formats.sh

Captures the `artifact_versions` rows that one Dispatch release stores, for the stored-format
fixtures of `internal/dispatch/api/testdata/stored-formats/` (its `README.md` names each fixture's
release, commit and command), which `TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase` reads.
It builds the release's server alone from `git archive <tag>`, with the tag's own `go.mod` and
`GOTOOLCHAIN=auto`, boots it on the empty database `CAPTURE_DATABASE_URL` names, signs in as that
release's own local harness does, and drives it with `curl`: a project, an issue, a document, its
replacement and a named version. Once the server has stopped it writes
`select to_jsonb(v) - 'search' from artifact_versions v order by number` to `<out-dir>/rows.jsonl`.

If another socket takes the server's port before it binds, the script starts it again on another
port on the same database, up to five starts in all.
Before sign-in or writes, readiness requires `GET /api/v1/projects` to reject a different bearer
with 401 and accept the capture's fresh `DISPATCH_AGENT_TOKEN` with 200.
The probes give `curl` their bearer headers on standard input, not in process arguments.
An unauthenticated `/healthz` 200 alone cannot pass this check.
Each start has a 600-second readiness deadline.
Only an address-in-use bind error permits another start.

```bash
CAPTURE_DATABASE_URL='postgres://<user>@127.0.0.1:5432/<empty database>?sslmode=disable' \
  packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v<version> <out-dir>
```

It needs `git`, `tar`, `go`, `curl`, `jq` and `psql`, and a clone that holds the tag. A capture of every release builds one server for each fixture, which is heavy work: run it in a Kubernetes Job, not on a
machine that runs other work.

## build-released-scalar-client.sh

Builds a small scalar introspection client from the source of an actual released Envoy, and with
`--with-broker` that release's broker too.
Run the build and the compiled-process tests on CI or a build Job, not in a shared issue pod.
Give that runner `TMPDIR` on its build storage and a dedicated test Postgres server in `LEGION_TEST_PG_DSN`.
The tests create isolated databases through the broker's existing `storetest` fixture.
They never use a session-store database.

The script takes one of two selections:

- `--previous-release` takes the newest public `legion-envoy-v*` release in the history of `git merge-base HEAD origin/main`, through `build-dispatch-build.sh --previous-release --resolve-tag` and its ancestry rule.
  `RELEASE` records that exact tag even when a newer bare tag points at the same commit.

- `--commit <release-tag-or-sha>` takes an explicit release: a commit that at least one
  `legion-envoy-v*` tag points at.
  It need not be an ancestor of the checkout, so a release that production serves can be tested
  from any candidate.
  The script refuses a commit that no release tag points at.
  Fetch the tag by its exact name first: `git fetch --no-tags origin "refs/tags/<tag>:refs/tags/<tag>"`.

`--resolve` prints the selected commit and builds nothing.
The script extracts the release's Envoy sources and any root `go.mod` and `go.sum` with `git archive`.
It materializes the test-only driver from `cmd/cipherd/testdata/released-scalar-client/main.go` using the selected release's module-derived import prefix.
Only parsed import literals change; comments, other string literals and executable statements retain their original bytes.
`GOWORK=off` keeps the build from substituting this checkout's packages.
The driver links that release's `ciphertoken.New`, `Verifier.Verify` and `Verifier.Lapsed`,
including actual HTTP introspection, OAuth response checks and DPoP verification.
There is no copied decoder, Dispatch build, web build or JavaScript install.
The driver records spent proof IDs and targets in memory rather than accepting every proof.
Its source lives under `testdata`, not in an ordinary Go package, and no CI job runs it.

Run these commands from the repository root on that runner.
Run them once for each release that a production caller of the introspection route serves, and
once for the fixed pre-expansion release `legion-envoy-v35.132.0`.
A production caller's release is the commit its Ready backends' image digests name, read from the
deployment, not a tag name:

```sh
root=$PWD
release=${DEPLOYED_RELEASE:?Set the measured deployed release tag}
export GOCACHE=${GOCACHE:-$TMPDIR/go-build} GOMODCACHE=${GOMODCACHE:-$TMPDIR/go-mod}
git fetch --no-tags origin "refs/tags/$release:refs/tags/$release"
released=$(mktemp -d "$TMPDIR/released-scalar-client.XXXXXX")
captures=$(mktemp -d "$TMPDIR/scalar-captures.XXXXXX")
bash packages/envoy/scripts/build-released-scalar-client.sh --commit "$release" --with-broker --out "$released"
BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" BROKER_TEST_RELEASED_CLIENT="$released" \
  BROKER_TEST_SCALAR_CAPTURE_DIR="$captures" \
  go -C packages/envoy test $(packages/envoy/scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -parallel=1 -timeout=10m ./cmd/cipherd \
  -run '^(TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer|TestThePreviousScalarProducerResponse)$'
```

A pass prints `--- PASS` for both tests.
`ok`, a compiled binary or `SKIP` is no evidence.
Omit `--with-broker` when only the candidate-broker compatibility test is needed.
With that flag the directory also holds the selected release's real `envoy-broker`.
The output directory must be empty and under `TMPDIR`.
The script removes only its extracted `src` directory.
It defaults unset Go caches to `TMPDIR/go-build` and `TMPDIR/go-mod`.
`COMMIT` and `RELEASE` identify the source linked into the probe and are checked against its output.

The first test starts this tree's compiled broker on an isolated database.
It confirms that the response contains bounded `valid_for`, then sends live and revoked tokens
through the released client's real verifier.
The live row must preserve the session's identity, projects and scope, and the revoked row must
return `not_active`.
A second compiled broker, with the project-access check on, answers three people: one with a future
not-held deadline, one held, and one whose deadline passed.
The released verifier verifies the future-deadline and held callers and reports the held caller as held.
For the passed deadline, it must either verify with its own `Lapsed` judging the caller lapsed or refuse with `standing_lapsed`.
Neither outcome admits a fresh caller.
The test logs the candidate binary's VCS revision and modified flag, and the client's version and commit.

The second test starts the released broker on another isolated database and captures four of its
actual scalar answers: live, inactive (a revoked token), held, and a future not-held deadline.
It uses `projectaccesstest.NewReleasedServer` for every release, so both `/api/v1/projects/{key}/membership` and the old `/api/v1/access/projects/{key}` read the same mutable rows and people through one authenticated fixture handler.
The first test uses the strict `NewServer` fixture, which refuses the old route.
Both starts wait for the released broker's listening and token-exchange lines, then poll an authenticated inactive-token read at a one-second pace (retrying `503 ISSUER_UNAVAILABLE`) so the broker has read its issuer's keys before registration and before the six-second future-hold window starts.
It logs, for each, whether `valid_for` is present, and holds the released verifier to its own
producer's live, held and deadline answers.
A release that omits validity does not thereby satisfy a strict reader.
Read the reported release and commit, and count a skipped test as no evidence.

With `BROKER_TEST_SCALAR_CAPTURE_DIR` set, the tests write each answer they capture to that
directory as JSON: `candidate-live.json` from the first test, and `previous-live.json`,
`previous-inactive.json`, `previous-held.json` and `previous-deadline.json` from the second.
Each holds `producer_release`, `producer_commit`, `candidate_commit`, `shape`, `request`,
`sent_unix` (the measured send time of that request, in seconds), `http_status`,
`validity_present` and the whole decoded `response`.
An answer holds no token, caller credential, proof or key.
Give each release a capture directory of its own.
Never make an old answer by deleting `valid_for` from a current one.
With the variable unset, the tests write nothing.

The probe accepts one JSON object on standard input: `broker_url`, `account_token`,
`key_pkcs8` (base64-encoded PKCS8 DER), and `tokens` (an array of access-token strings).
The Go fixture generates those values and supplies them only through an in-memory stdin pipe.
It creates no credential file and passes no credential in arguments or logs.
Do not save or print this input, or put it in shell arguments.
The executable writes only release stamps, outcome names, nonsecret caller identities and the
release's own `Lapsed` judgment.

### The negative controls of the scalar validity checks

Each control runs one named command against a copy of one source file, which a Go overlay puts in
place of the file, in a scratch directory of its own.
No checkout file changes.
`ENVOY_TEST_GO_OVERLAY` reaches the broker binaries the `cmd/cipherd` tests build
(`internal/cmdtest`), so the tests' own expectations stay as written.
The oauth boundary test takes Go's own `-overlay`.
Define these once, from the repository root on the build runner:

```sh
root=$PWD
# mutate <dir> <source> <old> <new>: write <dir>/<file> with the one copy of <old> replaced by <new>,
# and <dir>/overlay.json naming it. It refuses a source that holds <old> other than once.
mutate() {
  python3 - "$@" <<'PY'
import json, pathlib, sys
out, source, old, new = sys.argv[1:]
text = pathlib.Path(source).read_text()
if text.count(old) != 1:
    sys.exit(f"mutate: {source} holds {text.count(old)} copies of the text to replace, want exactly one")
copy = pathlib.Path(out, pathlib.Path(source).name)
copy.write_text(text.replace(old, new))
pathlib.Path(out, "overlay.json").write_text(json.dumps({"Replace": {source: str(copy)}}))
PY
}
introspect=$root/packages/envoy/internal/cipher/oauth/introspect.go
wire=$root/packages/envoy/internal/cipher/oauthwire/oauthwire.go
scalar_api() {
  BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" go -C "$root/packages/envoy" test $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags testhooks -count=1 -v -parallel=1 -timeout=10m \
    ./cmd/cipherd -run '^(TestTheBinaryBoundsScalarValidity|TestTheBinaryRevokesOneOfItsOwnAccessTokens)$'
}
boundary() {
  go -C "$root/packages/envoy" test -tags testhooks "$@" -count=1 -v ./internal/cipher/oauth \
    -run '^TestALiveAnswerHoldsUntilItsSoonestBoundRoundedDown$'
}
released_live() {
  BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" BROKER_TEST_RELEASED_CLIENT="${released:?}" \
    go -C "$root/packages/envoy" test $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags testhooks -count=1 -v -parallel=1 -timeout=10m ./cmd/cipherd \
    -run '^TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer$'
}
```

Each control makes its copy, runs its command, which must fail, and removes its directory.
A build, setup or transport failure is not the witness: read the failing assertion's line.
Each command must pass again without the overlay.

```sh
# No validity: the post-check assignment is gone. The live session, machine and personless rows
# carry no valid_for and fail.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\tanswer.ValidFor = new(validFor(answer, time.Now()))\n' ''
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" scalar_api; echo "exit $?"
rm -rf -- "$m"

# The deadline ignored: validFor drops the not-held deadline bound. The earlier-deadline row keeps
# its exact not_held_until but holds longer than it.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\tif answer.NotHeldUntil != 0 {\n\t\tleft = min(left, time.Unix(answer.NotHeldUntil, 0).Sub(now))\n\t}\n' ''
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" scalar_api; echo "exit $?"
rm -rf -- "$m"

# Counted before the hold: an answer that names a person is counted before the hold gate's
# verdict is mapped onto it. The earlier-deadline row holds six seconds, and the passed-deadline
# row holds more than zero.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\treturn HoldAnswer(answer, p.exchange.Hold.Decide(ctx, person))\n' \
  $'\tanswer.ValidFor = new(validFor(answer, time.Now()))\n\treturn HoldAnswer(answer, p.exchange.Hold.Decide(ctx, person))\n'
python3 - "$m/introspect.go" <<'PY'
import pathlib, sys
path = pathlib.Path(sys.argv[1])
text = path.read_text()
old = "\tanswer.ValidFor = new(validFor(answer, time.Now()))\n\treturn answer, nil\n}"
if text.count(old) != 1:
    sys.exit("expected one post-check assignment")
path.write_text(text.replace(old, "\tif answer.ValidFor == nil {\n\t\tanswer.ValidFor = new(validFor(answer, time.Now()))\n\t}\n\treturn answer, nil\n}"))
PY
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" scalar_api; echo "exit $?"
rm -rf -- "$m"

# Rounded up: a positive fraction of a second counts as a whole one. The 3.999-second rows hold 4
# and the half-second rows hold 1.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\treturn int64(left / time.Second)\n' $'\treturn int64((left + time.Second - 1) / time.Second)\n'
boundary -overlay="$m/overlay.json"; echo "exit $?"
rm -rf -- "$m"

# A missing old member: the producer writes jkt under another name. The released verifier refuses
# the live row with its own key_mismatch, through the unchanged probe. It needs $released from
# the commands above.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$wire" '`json:"jkt,omitempty"`' '`json:"missing_jkt,omitempty"`'
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" released_live; echo "exit $?"
rm -rf -- "$m"

scalar_api; echo "exit $?"
boundary; echo "exit $?"
released_live; echo "exit $?"
```

After every run, remove the release's two exact directories created above:

```sh
rm -rf -- "$released" "$captures"
```

## revocation-check.sh

Runs token, airlock and tenfold scenarios against isolated `cmd/cipherd` processes on a test
Postgres. The `production` mode is client-only; `production-proof` proves that command against
the isolated airlock stack.
Run it from `packages/envoy` on CI or an authorized build machine or Job, never in a shared issue
pod: it builds Go, and tenfold mode offers 2,712.5 validations a second for over two minutes, or
about 3,616.7 with `REVOCATION_CHECK_SCALAR_SECONDS=6`.
In every mode, before it builds the probe, it runs the probe's own unit tests from `packages/envoy`:
`go test -tags testhooks -count=1 ./scripts/testdata/revocation-probe`, which starts no broker and opens no database.
A failure ends the run with exit 1 and a line that names each failed test.

```sh
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  CIPHER_BASELINE_BINARY="$CIPHER_BASELINE_BINARY" CIPHER_BASELINE_COMMIT="$BASELINE_SHA" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/tokens.jsonl" \
  bash scripts/revocation-check.sh tokens
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/airlock.jsonl" \
  bash scripts/revocation-check.sh airlock
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/tenfold.jsonl" \
  bash scripts/revocation-check.sh tenfold
```

### Inputs

Every input is a variable; the script takes no option and refuses a wrong input (exit 2) before it
creates anything.

| Variable | What it is |
| --- | --- |
| `CIPHER_BINARY` | The candidate `cipherd`: a Go build of `cmd/cipherd` that records its commit (`-ldflags "-X main.buildCommit=<sha>"`, else `vcs.revision`) and was not built from a changed tree. A stub, a build of another command, or a build that records no commit or two different ones, is refused. |
| `CIPHER_COMMIT` | The commit the caller says `CIPHER_BINARY` is. The binary's recorded commit and this checkout's `HEAD` must both be it, and `packages/envoy` must hold no change, since the probe and the candidate's holder are built from this checkout. |
| `CIPHER_BASELINE_BINARY`, `CIPHER_BASELINE_COMMIT` | The baseline `cipherd` and its commit, held to the same rules. Tokens mode and airlock's `baseline` control need them. The baseline may not be `CIPHER_COMMIT`. Tokens mode builds the baseline's holder from that commit, so this checkout's history must hold it. |
| `BROKER_TEST_DATABASE_URL` | A dedicated test Postgres server, `postgres://<user>[:<password>]@<host>:<port>/<database>`, whose login may create and drop databases. It is never passed as an argument (`lib/pg-url.sh`). |
| `REVOCATION_CHECK_SUMMARY` | Where the JSON-lines summary is written: a path that does not exist yet, or an empty file. |
| `REVOCATION_CHECK_CONTROL` | Optional: the negative control to run instead of the check (below). |
| `REVOCATION_CHECK_SCALAR_SECONDS` | Optional, tenfold mode alone: the seconds from one single validation of a token to its next, 8 or 6. The default is 8. Six is how often programs ask, since they use an answer for at most six seconds. |
| `REVOCATION_CHECK_RUN_SECONDS` | Optional: the bound on the probe's run. The defaults are 2400 for tokens, 1500 for airlock, 3600 for tenfold, 900 for production and 1200 for production-proof. |
| `TMPDIR` | Where the work directory is made. |

Candidate command identity comes from this checkout's Go module metadata.
Tokens mode derives the baseline command identity from the baseline commit's metadata and builds its holder with that commit's module files.
Other modes accept a binary-only baseline without its commit in local history only when Go build information names either the old Envoy `cmd/cipherd` or the root module's `packages/envoy/cmd/cipherd`, together with the matching owning module.
An unrelated command or unsupported build metadata is refused even when its commit stamp matches.

It needs `go`, `git`, `jq`, `psql`, `curl` and `python3` 3.9 or later on `PATH`, `tar` in tokens
mode, and `patch` for the `receipt-validity`, `json-jws`, `edge-gate-verify`, `edge-trust-hint`,
`bucket-moves-back`, `shared-bucket`, `undercounted-peak`, `short-steady` and `watch-16s` controls.

### Production check and isolated proof

From `packages/envoy`, run `bash scripts/revocation-check.sh production` with these required
inputs. An absent input, and a `CIPHER_CHECK_PROXY_URL` that names no port, is refused with exit 2
and its variable name. None has a private default.
Production mode starts no server, opens no database, and never selects a local mode as a fallback.

| Variable | Required value |
| --- | --- |
| `CIPHER_CHECK_API_URL` | The deployed broker's HTTP or HTTPS origin, without credentials or a query. |
| `CIPHER_CHECK_PROXY_URL` | Its HTTP CONNECT proxy origin, `http://<host>:<port>` with the port written out, without credentials. The probe dials the proxy at that address, and adds only its test grant's password in memory. |
| `CIPHER_CHECK_SESSION_DIR` | A dedicated test enrollment's directory containing `key.pem` (PKCS#8 ECDSA PEM) and `enrollment`. Its live-grant list must be empty. Use no live worker's enrollment. |
| `CIPHER_CHECK_SECRET` | An automatically permitted GitHub-read profile behind the airlock. |
| `CIPHER_MONITORING_PROJECT` | The actual deployed project's id. |
| `CIPHER_MONITORING_FILTER` | The actual deployment's resource selectors in Cloud Monitoring filter syntax. The probe adds each metric's type. |

`REVOCATION_CHECK_SUMMARY` and `TMPDIR` are also required. `REVOCATION_CHECK_RUN_SECONDS` defaults
to 900. This mode needs `go` and `timeout`, not a broker binary or a Postgres login.
`CIPHER_CHECK_TARGET` optionally supplies a whitespace-separated GitHub account or repositories
to narrow a profile that requires a target, using the same grammar as the client's `--target`.
The read is `GET https://api.github.com/rate_limit` by default. `CIPHER_CHECK_GITHUB_HOST` and
`CIPHER_CHECK_GITHUB_PATH` can name an authorized GitHub-read destination, including the isolated
proof's stand-in. The release supplies the proxy's trusted root certificates.

The empty enrollment obtains two distinct grants for 600 and 660 seconds. The driver warms each
through its own kept proxy connection. It records one client monotonic start immediately before
submitting the test grant's revocation. After the successful response, it repeats the identical
call with the same placeholder over the same established connection. `production.eviction`
requires 407 and exactly `Cipher-Proxy-Values-Removed: 1` within fifteen seconds of that start.
`production.unaffected` requires the other grant still to complete a forwarded 200 on its kept
connection. An unknown-placeholder CONNECT must receive 407 without a removal header. Teardown
revokes only the two grants the driver obtained.

The monitoring reader uses Google application default credentials with the monitoring-read
scope. Each fully paginated query combines the supplied selectors with
`prometheus.googleapis.com/<metric>/gauge` for `broker_airlock_carried_calls`,
`broker_airlock_carried_grants` and `broker_airlock_value_entries`, or
`prometheus.googleapis.com/broker_airlock_github_calls_total/counter`. It checks the returned
metric kind and numeric points, and waits up to six minutes for a point newer than its initial
reading. A later gauge point is metric evidence only, never the eviction timestamp. Each
monitoring row's observation names the base URL its reads went to. Missing observations fail.
No response body, token, proof, placeholder or proxy password is printed.

Before merge, prove the production command in an isolated build Job:

```sh
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  REVOCATION_CHECK_SUMMARY="$TMPDIR/production-proof.jsonl" \
  bash scripts/revocation-check.sh production-proof
```

This mode uses the same stand-ins and compiled-broker stack as airlock mode. It gives the
production child a dedicated empty enrollment and every required input. It runs the shell
entry point once per missing input, requiring exit 2, then runs the complete production command.
When that command ends, the proof copies its rows, whose mode is `production`, into the proof's own
summary, so they are kept after the work directory is removed.
An explicit `CIPHER_MONITORING_API_URL` points that child at a local Monitoring stand-in which
reads numeric samples from the isolated broker, returns the typed Cloud Monitoring wire shape,
and makes every query follow an empty first page. The proof requires all four metrics to be read
through their later pages at least twice. An API override receives no Google access token; omit
it for the authorized production read. No private address is committed.

The isolated proof must exit 0. With `REVOCATION_CHECK_CONTROL=baseline` and the baseline binary
inputs, it must exit 1: the removal-header check and deployed metric observations cannot pass.
The airlock `header-shim` run must also fail its header-versus-gauge and unknown-placeholder
checks before using the production command.

### What a run does

The scenarios are `scripts/testdata/revocation-probe`, a probe the script builds from this checkout.
The script stamps the probe with this checkout's `HEAD` (`-ldflags "-X main.buildCommit=<sha>"`).
It is under `testdata` so that `go list ./...` does not list it, so the probe needs no entry in
`release.yaml`.
The probe serves the stand-ins. The module's own test packages give the cluster's and the
sign-in's OIDC issuer (`oidctest`) and the GitHub App and the airlock's upstream
(`proxyrulestest`). The Dispatch that answers the hold gate is the probe's own (`stack.go`).
It drives the brokers over HTTP with `ciphertoken.Verifier`, the module's production holder, and
with the probe's own renewer of `POST /v1/oauth/introspect/batch`. That renewer reads `oauthwire`'s
types and counts each answer's `ciphertoken.ValidFor` from the call's send.
It does not re-implement token verification, and it runs no package test.
Tokens mode also runs two scalar holders, `cmd/cipherd/testdata/released-scalar-client`: one built
from this checkout, and one built on the baseline commit's own module, as
`build-released-scalar-client.sh` builds a release's.

1. The script checks every input, makes a work directory under `TMPDIR`, runs the probe's own
   tests, and builds the probe, the holders and a control's broker.
2. It creates one database for each broker role: tokens has a candidate and a baseline database,
   airlock one, and tenfold one that its two candidate processes share.
3. It starts the probe. The probe writes each role's settings (`broker-<role>.env`, `BROKER_` lines
   only) and a `ready` mark.
4. It starts each broker, one at a time, on loopback ports of the kernel's choice, in an environment
   of those settings and its own. No `BROKER_`, `KUBERNETES_`, `CIPHER_` or `REVOCATION_` variable
   of the caller's reaches the broker. It waits for the broker's own `broker listening`,
   `broker metrics listening`, (airlock mode) `airlock proxy listening` and (tokens mode's
   candidate) `broker edge listening` lines and for `/healthz`, then names every broker to the
   probe in `brokers.json`.
5. It waits for the probe within `REVOCATION_CHECK_RUN_SECONDS`, and notes any broker that exits
   during the run.
6. It stops every process, drops every database it created, and removes the builds. After a run
   that passed it removes the work directory. After any other run it keeps the directory with every
   process's log.

Every wait is bounded and fails with a message.
The candidate brokers of tokens and tenfold mode are given
`BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE`, a file holding a Go duration that the broker adds to
its clock when it computes an answer's `valid_for`. The broker reads the file again at each
reading, so the probe moves that clock while the broker runs: tokens mode sets it 1 s ahead for the
whole run, and tenfold mode sets it 1 s ahead during its failover phase.
The setting is refused in a cluster (`KUBERNETES_SERVICE_HOST` set) and on a production start, as
its sibling `BROKER_PROXY_TEST_CLOCK_OFFSET_FILE` is.
A baseline broker is given no clock file.

### Output

Each row is one JSON object on one line of `REVOCATION_CHECK_SUMMARY`:
`{"mode", "row", "pass", "expected", "observed", "control", "at", "detail"}`.
`control` is present only under a control, and `detail` only when the row has numbers to report.
Each row is also one `PASS <row>: <observed>` or `FAIL <row>: <observed> (expected: <expected>)`
line on standard output.
In tokens, airlock, tenfold and production-proof mode the script writes `<mode>.probe-tests` (the
last line of the probe's own tests' output, or the tests that failed), `<mode>.identity` (the head,
the baseline, the control, each role's binary, commit, database and clock file, and the Go
version), `<mode>.run-bound`, `<mode>.brokers-lived` and `<mode>.verdict`. It writes `<mode>.stack`
when the stack cannot be set up.
The probe writes the rows below. It writes `<mode>.setup` when it stops early, and a FAIL for each
of its rows that it never reached, so a run that was cut off never reads as a pass.
A production-proof summary also holds the rows of the production run it starts, whose mode is
`production`.
In production mode the script writes no row. The probe writes every one: `production.grants`,
`production.warm`, `production.eviction`, `production.unaffected`,
`production.unknown-placeholder` and a `production.monitoring.<metric>` for each of the four
metrics; `production.setup` when it stops early, `production.cleanup` when it cannot revoke one of
its grants at teardown, and a FAIL for each row it never reached. Production mode removes its work
directory after every run.
The script exits 0 when every row passed, 1 when any row failed or the probe's own tests failed,
and 2 when it refused an input. Production mode exits 124 when its bound runs out.
No line holds a credential. Tokens, proofs and stand-in secrets stay in files under the work
directory that only their owner can read, and in the probe's memory.

### Tokens rows

The candidate runs refresh60/access900/device900, with its introspection clock 1 s ahead.
It asks the probe's Dispatch stand-in about holds with `BROKER_HOLD_REQUIRES_DEADLINE=true`, as an
IAP deployment's broker does. The stand-in answers every person not held until an hour after the
answer's `as_of`, except lee, whom it answers not held with no deadline once lee's token is
issued, so the gate holds lee uncheckable. The in-process batch test sets up its uncheckable
person the same way.

The candidate alone also has the broker's edge. The script sets `BROKER_EDGE_LISTEN_ADDR` to a
loopback port of the kernel's choice, `BROKER_EDGE_URL` to `http://edge.broker.example` (an origin
other than `BROKER_PUBLIC_URL`'s) and `BROKER_EDGE_MACHINE_LOGIN_URL` to
`http://dispatch.edge.broker.example/credentials/machine`. It reads the edge's address from the
`broker edge listening` line and names all three in `brokers.json` (`edge`, `edge_url`,
`edge_machine_login_url`). The edge rows send `POST /v1/oauth/device_authorization` to that
listener, with compact request objects signed for `BROKER_EDGE_URL`. Each request object has a key
and a `jti` of its own. Each request carries `X-Forwarded-For: <client>, 10.0.0.1`, so the client is
the second-to-last entry, where the edge reads its caller's address. A corrupted signature is the
signature's first bit flipped, as the shared JWS table's `bad signature` row makes it. The
Workspace is `BROKER_SIGNIN_DOMAIN`, `example.com`. The edge rows run seconds after the stack is up,
before any row enrolls a pod or opens a request. They read every table in the current schema of
the candidate's database through `REVOCATION_PROBE_DATABASE_URL`, each by its row count and the
MD5 of its rows' text, right before and right after the requests a row judges. `broker_serving`
is read by its row count alone, because the serving clock moves its beat every
`BROKER_SWEEP_SECONDS` whatever any caller does.

| Row | Passes when |
| --- | --- |
| `tokens.issuer-keys.add` | `issuer-keys add` stages a key, and `list` reads it as staged beside the active key. |
| `tokens.issuer-keys.eligibility` | The staged key is eligible 2 minutes after it was created, and `activate` refuses it before then. |
| `tokens.issuer-keys.activate` | `activate` makes it the signer. The key it replaces verifies until the latest end of the credentials it signed, which includes the old access token's `exp`. |
| `tokens.continuity.refresh-while-live` | The old key's refresh token, used right after activation, renews into a live access token. An answer of 500 `server_error` is the generation fence's retryable refusal (`oauth.issuerRefusal`), so the row sends a new request with a new proof, a second apart, up to 10 requests. The observation names the first answer and the number of requests. |
| `tokens.continuity.approved-code-redeemed` | A device code approved before activation redeems after it into a live access token, with the same retries on 500 `server_error`, which are recorded the same way. |
| `tokens.continuity.access-at-120s` | The old key's pod access token is live and admitted 120 s after activation. |
| `tokens.continuity.pending-code-at-120s` | The old key's pending user code, approved 120 s after activation through the real routes, redeems. |
| `tokens.cross.candidate-holder-baseline-broker` | Direct introspection at the baseline broker first answers its token 200, `active=true`, with no `valid_for` member. The candidate's strict holder then reports `broker_unreachable` and admits nothing. A baseline 401, 429, outage or inactive answer is not this witness. |
| `tokens.cross.baseline-holder-candidate-broker` | The baseline's holder, against the candidate broker, reads its additive answer: `verified`. |
| `tokens.proof.json-refused` | `GET /v1/enrollments/self`, whose first reader of the `Proof` header is Cipher's shared JWS routine (`proof.Verifier.Verify` calls `jws.Verify` before it reads any claim, enrollment or jti), refuses a session proof of an enrollment the probe makes itself in each JSON serialization, flattened and general: 401 `PROOF_INVALID`, `proof invalid: not a single compact ES256 JWS`. The compact control of the same enrollment on the same route answers 200. Each of the three proofs is fresh and otherwise valid, with a jti of its own, so a broker whose shared routine takes JSON answers the JSON forms 200. The token endpoint's refusal of a JSON DPoP proof is the OAuth library's, made before Cipher's reread, so the row sends none. |
| `tokens.proof.compact-accepted` | That compact control, sent after the two JSON forms, answers 200 naming its own pod enrollment. It replaces the token endpoint's compact exchange, which every exchange of the run already sends, because the JSON row's control must be on the JSON row's route and enrollment. |
| `tokens.edge.workspace-corrupt` | 11 compact requests for `ada@example.com`, a person of the Workspace, each with its signature corrupted, all from client `203.0.113.21`, all answer 400 `invalid_request` `EDGE_WORKSPACE_LOGIN`, never `REQUEST_INVALID` or 429. The edge's gate reads the hint with the compact parse alone, so it refuses them before any bucket is spent. No table changes between the snapshots before and after them. 11 is the literal per-address burst, 10, plus one, written in the probe and not read from the broker's limits. |
| `tokens.edge.workspace-valid` | 11 valid compact requests for `ada@example.com` from the same client are refused the same way, and no table changes. Then 10 valid requests from that client, each for an outside person of its own (`after-refusal-<i>@outside.example`, so no person's own bucket of 5 runs dry), all answer 200 with a device code, a user code and the edge's `verification_uri`. So neither Workspace row spent the address's bucket. |
| `tokens.edge.outside-forged` | A compact request for `forged@outside.example`, outside the Workspace, with its signature corrupted, from client `203.0.113.22`, passes the gate and fails the device handler's full verification: 400 `invalid_request` `REQUEST_INVALID`, its description `signature does not verify`, not `EDGE_WORKSPACE_LOGIN`. No table changes between the snapshots right before and right after it, so it creates no device authorization, credential or other authority state. |
| `tokens.edge.outside-valid` | A valid compact request for `valid@outside.example` from that client reaches the device-authorization flow: 200 with a device code, a user code of the provider's shape and `verification_uri` `BROKER_EDGE_MACHINE_LOGIN_URL`. `credential_requests` and `oauth_device_codes` each hold one row more after it. |
| `tokens.principal.person` | A pod that `BROKER_POD_OPERATORS` maps to ada acts for ada: her agent-tier secret granted, her human-tier one pending, the service's denied, and its enrollment names her. |
| `tokens.principal.workload` | A pod that `BROKER_SERVICES` binds acts for its service: the service's secret granted, ada's pending, and its enrollment names no person. |
| `tokens.principal.baseline-parity` | The same flows on the baseline broker give the same outcomes. |
| `tokens.validity.delay-0s`, `-3s`, `-4.9s` | With each answer delayed that long, the revoked token is last admitted at most 10 s after the revocation was sent. The answer in flight across the commit is kept until its send plus `valid_for` and no longer. No admission comes at or after its answer's send plus `valid_for`. The kept token is still admitted 12 s later. |
| `tokens.validity.waiters` | Eight requests on a cold token share one introspection, and each is admitted before its send plus `valid_for`. |
| `tokens.validity.exhausted` | A live answer that carries `valid_for` and arrives after its send plus `valid_for` admits neither its opener nor any waiter: each is refused as the broker unreachable because that answer ran out. A refusal for another cause, or an answer with no `valid_for`, fails the row. |
| `tokens.validity.cache-expiry` | A live token probed every 100 ms for 18 s is introspected again each time its answer's deadline passes, and every probe is admitted. |
| `tokens.bucket.drained` | Introspections from one source address run their own bucket dry (429) only past the literal burst 22,400: the first 429 answers request 22,336 or later, the burst less the 64 concurrent senders. |
| `tokens.bucket.bounded` | The drain's 200s stay within the bucket from above. Up to each 200's arrival, the 200s number at most the literal burst 22,400 plus the literal rate 2,800 for each second from the first request's send to that arrival, and at least one 200 arrives. Every 200 of the drain counts, those that arrive while the controls are in flight among them. Of 200s that arrive at the same time, the last carries the full count. The observation names the count, the time from the first send to the last 200, and the largest excess over the bound, or else the smallest headroom under it, with the 200 and the time it is at. |
| `tokens.bucket.approval-control` | The drain continues while controls are in flight and receives at least one 429 then. From that address, `GET /v1/pending?approver=<person>` answers 200, lookup of a real pending machine-login code answers 200, and an unsigned approval-page GET answers 302 to sign in. |
| `tokens.bucket.signin-control` | With the drain still running during the controls and answered 429, `GET /signin/status` from that address answers 200. |
| `tokens.batch.mixed` | One 200 with one item per position, in order: live, inactive, inactive for an unknown string, a duplicate, 503 `HOLD_UNCHECKABLE` for lee, and a job's live answer. No token is echoed. The scalar route also answers lee's token 503 `HOLD_UNCHECKABLE`. The observation names lee's scalar answer and says whether a mismatch is the batch path's or the stack's. |
| `tokens.batch.duplicates` | A token named twice gets the same answer at each of its positions. |
| `tokens.batch.oversize` | A batch of 50,001 tokens is refused whole, 400. |
| `tokens.batch.whole-query-failure` | While the database takes no connections, a batch is refused whole, 503 `DATABASE_UNAVAILABLE`, with no partial result, and it is answered 200 again afterward. |

### Airlock rows

The WebSocket rows phase each revocation on the watch's grid.
Each socket's grant has no other open call, so the socket's upgrade makes the grant's watch entry,
and `broker_airlock_carried_grants` must rise by one across it.
The entry's grid starts between the upgrade request and the 101.
On its monotonic clock, the probe reads that window from just before the request is written (the
trace's `TLSHandshakeDone`) to the 101's first byte (`GotFirstResponseByte`).
While the window is longer than 100 ms, the probe closes the socket, waits for the gauge to fall
back, and opens it again, up to 10 times.
The grant's first watch read begins one watch interval after the window. The intended send
moment is that read's latest moment plus 300 ms. The probe measures the send on its monotonic
clock and requires it between that moment and 200 ms later. A setup or wait that overruns
sends nothing and fails the row with a reason. Every WebSocket predicate requires that phase.
Even with the 100 ms upgrade window and 200 ms tolerance, the `watch-16s` control leaves at
least 15.4 s until the next read, so a late send cannot make it pass. Each row records its
phase and tolerance. The revoked socket is read continuously
from its last exchange through the send; an end before revocation fails. Every received close
frame, including 1008, 1011 and a frame without a status, is not a proxy transport cut.
The interval is the candidate role's own: the script reads `watchInterval` from
`internal/cipher/proxy/proxy.go` in the source that role's broker is built from, and passes it as
`--watch-interval`.
That source is this checkout, or the `watch-16s` patch's copy under the control.
The `baseline` control phases on this checkout's interval.

Two rows hold the watch read after the revocation in the run's own database.
The probe connects through `REVOCATION_PROBE_DATABASE_URL`, and goes on only when the server
names the database `REVOCATION_PROBE_DATABASE`, the one the script made for the run.
One second before the read's earliest moment, the probe takes `lock table airlock_placeholders in
access exclusive mode` in a transaction of its own.
That is the one lock mode that a plain select waits on, and that table is the first that the
connection read of every watch read reads (`requests.Machine.AirlockConnection`).
On a second connection, the probe then reads the backends that wait on its lock
(`pg_blocking_pids`) whose statement is that connection read.
The delayed-read row lets the lock go 1.5 s after it first sees the read wait.
The failed-read row cancels the waiting statement (`pg_cancel_backend`), so the broker's read
answers an error that says nothing of the grant, and then lets the lock go.

| Row | Passes when |
| --- | --- |
| `airlock.mint.approved-creation` | A GitHub-profile request that a person must approve costs one check mint and one revoke when it is created. |
| `airlock.mint.approved-release` | From the approval on the broker's page, through the release and two calls, the grant costs one mint and no revoke. |
| `airlock.mint.automatic-one-mint` | The release of a request nobody is asked about mints nothing, and its two calls cost one mint and no revoke. |
| `airlock.mint.concurrent-first-use` | The release mints nothing, and eight concurrent first calls on eight connections share one mint. |
| `airlock.mint.new-generation` | After the probe writes a new version of the App secret into the memory secrets file the broker follows (the same App and key, its JSON members reordered, so the store's version moves) and rereads the name, the grant's next two calls cost exactly one mint. The reread's own mints are reported. |
| `airlock.ws.open-both` | Two grants' RFC 6455 WebSockets open through the proxy, each grant with no other open call. Across each upgrade, `broker_airlock_carried_grants` rises by one, and each upgrade's window is 100 ms or less. Each upgrade reaches the service with its grant's real value, and each socket carries a message both ways. |
| `airlock.ws.revoked-closes` | Grant A's revocation meets the measured phase and tolerance above. Its socket is still open at the send and ends with no close frame of any code at most 15 s afterward. |
| `airlock.ws.other-stays` | The other grant's socket still carries a message after that. |
| `airlock.ws.delayed-read-closes` | A new grant's socket is opened and its revocation meets the same phase check. The next watch read waits 1.5 s on the lock, taken before that read's earliest moment. The continuously observed socket is still open at revocation and ends with no close frame at most 15 s afterward. |
| `airlock.ws.failed-read-next-closes` | A new grant's revocation meets the same phase check. The next watch read waits on the lock and its statement is cancelled. A second after the lock is released, the socket still exchanges a message. The following grid read ends it with no close frame, no earlier than that read's earliest moment and within 2 s of its latest. |
| `airlock.protocols.both-versions` | Over HTTP/1.1 and over HTTP/2 inside the proxy's TLS, every answer is in that version's `Proto` (`HTTP/1.1`, `HTTP/2.0`). The HTTP/2 client offers `h2` alone, as the proxy's own HTTP/2 rows do, so a proxy that does not answer h2 fails its handshake. The revoked grant's kept connection opened with a 200 before the revocation, and the live grant's call is forwarded. The revoked grant's next call is refused with 407 on its kept connection, or at the CONNECT of a new connection where the proxy closed the kept one. |
| `airlock.evict.http1`, `airlock.evict.http2` | Every answer is in the row's version's `Proto`. On the kept connection, the first call after the revocation is refused with 407 `GRANT_NOT_LIVE` and `Cipher-Proxy-Values-Removed: 1` within 15 s. The `broker_airlock_value_entries` gauge loses exactly that one entry, and the next call, on the same connection, is refused with no header and no change. |
| `airlock.evict.unknown-placeholder` | A CONNECT with a placeholder that no grant holds is refused with 407, has no removal header, and leaves the gauge unchanged. |
| `airlock.outside-profile.refused` | A GitHub profile's `allow` is narrower than its kind's. A read inside it is forwarded. A write, and a read that the kind allows and the profile does not, are refused with 403 `REQUEST_NOT_ALLOWED` without being forwarded, and the upstream receives neither. |
| `airlock.etag.grant-isolation` | Two grants of one installation token share no validator: each grant's second GET carries its own grant's ETag. After GitHub's 304 each grant receives the body GitHub stored under its own ETag, which the row compares. |
| `airlock.etag.repeats` | `broker_airlock_github_calls_total` counts the four GETs of `GITHUB_READ` on installation 7 as two repeats and two first calls. |

### Tenfold rows

Two candidate processes share one database.
The probe registers 21,700 distinct unaffected tokens and validates each once every 8 s, staggered
across the two processes, which is 2,712.5 validations a second.
With `REVOCATION_CHECK_SCALAR_SECONDS=6` it validates each once every 6 s, about 3,616.7 a second.
After one warm-up cycle of that length, the normal phase runs for 64 s, with two renewers of 10,850 tokens each
calling every 4 s.
The failover phase then runs for 64 s, with one renewer holding all 21,700 tokens, the other
stopped, and the broker's clock 1 s ahead. It includes one 50,000-position call.
In each phase, a scalar sample and a batch sample are revoked under the load. Each sample's answer,
written before the commit, is held on its way.
Each process's scalar verifier introspects the way Dispatch's and the listener's verifiers do. They
pass `ciphertoken` no HTTP client, so it introspects on a client with a 5 s timeout over
`http.DefaultTransport`. The probe uses a clone of that transport with `Proxy` nil and nothing
else changed. The batch renewers keep a transport with up to 1,024 idle connections per host,
because no production consumer of the batch route exists in this tree to model.
The batch encoder supplies the same ordered token slice to the transport's observation metadata.
The transport does not read or decode the batch request again.
Each call reports `send_to_transport_seconds` and `body_read_to_decoded_seconds`, with exact
nanosecond values beside them.
The first includes client work before the underlying transport starts.
The second includes transport bookkeeping, any intentional hold and the real response decoding.
Continuity is checked after that decoding, using validity from the caller's pre-Do send.
Every fourth renewal's answer is held, once the broker has answered it, until 1 s below the
earliest deadline its positions' previous answers installed, and never past that point.
A call whose round trip alone has passed that point is held 0 and counted as such.
A renewer that calls every 4 s cannot promise continuity for an answer held past the deadline its
previous answer installed, so the unaffected renewals' holds end below it.
The answers that arrive late on purpose are the revocation samples' and the negative controls'.
Each phase's renewals row judges only its own phase.
A lapse is a position that arrives at or after the deadline its token's previous answer installed.
It belongs to the phase whose interval holds the send of the renewal call it arrived in, which is
the call that ended the lapse.
The tokens held by no live answer are read from the renewers' shared ledger at the phase's end.
`tenfold.report`'s detail keeps the run-wide lapse total, its split by phase, and the tokens held
by no live answer at the run's end.

| Row | Passes when |
| --- | --- |
| `tenfold.population` | The 21,700 tokens and the samples are registered, all distinct, before the schedule starts. |
| `tenfold.warmup` | One complete cycle of 21,700 validations runs before the steady phases, and every one is admitted. |
| `tenfold.<phase>.scalar.offered` | The phase offers exactly 173,600 validations, or 231,467 at one every 6 s, each issued within 1 s of its moment. |
| `tenfold.<phase>.scalar.completed` | Every scheduled validation is admitted within its 5 s deadline. The observation and the detail name the three most frequent causes of broker-unreachable outcomes, with their counts; each cause is the error after `ciphertoken.ErrBrokerUnreachable`, with every address written `<addr>`. Each validation that ran out (`errRanOut`) is classed from its token's latest flights on its verifier's transport: "cached answer at its deadline" (no introspection during the validation, and the last one before it within 1 s of its `valid_for` old at the start), "flight slower than its validity" (one during it took at least its `valid_for`), or "other", each with min/median/p99/max of the age or round trip. Each verifier process's introspection round trips in the phase are named the same way. |
| `tenfold.<phase>.batch.renewals` | The renewers make every scheduled call (32, then 16), with 347,200 positions in each phase, every one live. No position of a renewal call sent in the phase arrives at or after the deadline that its token's previous answer installed; a call, held or not, that does so fails the row of the phase that holds its send, and no other. At the phase's end, every one of the 21,700 tokens is held by a live answer; a run that does not reach that end fails the row. Every fourth call's answer is held until 1 s below the earliest deadline its positions' previous answers installed, and never past that point, or 0 where its round trip alone passed it. A held call that waited 0 proves no delay, so the row also fails where every one of them did. The observation names the calls' round trips, how many were held and how many held 0, each kind's arrival before the earliest deadline, the calls sent in the phase that arrived late, at how many positions (the phase's lapses) and how far past its deadline each one's latest position arrived, and the tokens held by no live answer at the phase's end. The detail lists each call's round trip, deadline, hold point, hold applied, arrival before the deadline, late positions and lateness. |
| `tenfold.<phase>.no-capacity-429` | No caller is answered with a capacity 429 or a 5xx. |
| `tenfold.<phase>.revocation.scalar`, `.revocation.batch` | The sample, probed every 100 ms beside the load, is last admitted at most 10 s after its revocation was sent. An answer written before the commit is kept on its way 3 s past it, and no admission comes at or after its answer's send plus `valid_for`. In the failover phase the broker's clock must have been set 1 s ahead. |
| `tenfold.bulk-50000` | The 50,000-position call answers every position live, for its own session. |
| `tenfold.capacity` | Each verifier's `LivePeak` is at least the probe's own floor for that verifier, and that floor is above 0. `ciphertoken.CacheCapacity` is at least twice the sum of the two peaks. The floor is the most distinct unaffected tokens whose live answers the verifier held at one moment, from the probe's records of the verifier's latest four introspections of each token. Each live answer counts from 250 ms (`windowSlack`) after the transport read the whole answer to 250 ms before the transport's send plus `valid_for`. The verifier reads its own send just before the transport does, and keeps the answer just after the transport has read it, so its cache counted every token that the floor counts at a moment, and its peak is never below the floor. A peak of 0, or a gauge that counts fewer tokens than the verifier held live at once, fails the row. The observation names both peaks, both floors and the capacity. |
| `tenfold.report` | Every fact the row reads holds, and its observation names each one that is missing or wrong. The head is a full 40-hex commit. The probe's stamped commit and each broker process's commit, read from its executable (`/proc/<pid>/exe`) by the rule of the script's identity check, are the head. 21,700 distinct unaffected tokens are registered. Each steady phase's schedule places 2,712.5 validations a second, or 231,467 validations in its 64 s at one every 6 s. Each steady phase holds at least 64 s, from its start to the probe's reading of the clock once its end has passed, and its error counts and renewal lapses are read at that end. Both brokers' pids are read, and the CPU seconds of the probe and of each broker are numbers at each phase's start and end. Each scalar verifier made introspections and recorded a `valid_for`. The clock offset file was set 1 s ahead for the failover phase and back to 0 s after the run, each without error. The probe holds these facts to figures it keeps apart from the schedule's own constants, so a build whose schedule differs from the check fails the row. The detail gives the head, the probe's and the brokers' commits, the pids, replicas, population, schedule, intervals and caller classes. For each steady phase it gives the scheduled, offered and successful counts and rates, the late, timeout, broker-unreachable, not-active and other counts, and the renewal calls, failures and lapses. It also gives each verifier process's round trips, `valid_for` values and new against reused connections over the whole run, the CPU seconds of the probe and of each broker (from `/proc/<pid>/stat`) at each phase's start and end, and whether each write of the clock offset file was made and succeeded. It also gives each phase's tokens held by no live answer at its end, and under `renewal_lapses` the run-wide lapse total, read once every renewal call has ended, how many of them were counted in a steady phase and how many outside every one, and the tokens held by no live answer at the run's end. |

### Negative controls

`REVOCATION_CHECK_CONTROL` selects one. A control run must exit 1 with the rows named here failing.
A failed probe test, or a build, setup or transport failure (`<mode>.probe-tests`, `<mode>.stack`,
`<mode>.setup`), is not the negative witness.

| Mode | `REVOCATION_CHECK_CONTROL` | What changes | Rows that must fail |
| --- | --- | --- | --- |
| tokens, tenfold | `receipt-validity` | The probe is built with `testdata/revocation-probe/controls/receipt-validity.patch`, applied to `internal/ciphertoken` through `go build -overlay`, and with `-X main.renewerValidity=receipt`. The probe's `ciphertoken.Verifier` and its batch renewer then count validity from the answer's arrival. | tokens: `tokens.validity.delay-3s`, `tokens.validity.delay-4.9s`, `tokens.validity.exhausted`. tenfold: `tenfold.*.revocation.scalar`, `tenfold.*.revocation.batch`. |
| tokens | `json-jws` | The candidate's broker, and the `cipherd` the probe runs `issuer-keys` with, are built from this checkout with `controls/json-jws.patch`, applied to `internal/cipher/jws` through `go build -overlay`. They take `CIPHER_BINARY`'s place, and the identity row names them `<CIPHER_COMMIT> with controls/json-jws.patch`. The shared compact parser that `jws.Parse` and `jws.Verify` both call then parses with `jose.ParseSigned`, which takes either JSON serialization, in place of `jose.ParseSignedCompact`. The baseline broker and both holders are unchanged. | `tokens.proof.json-refused`, while `tokens.proof.compact-accepted` still passes. |
| tokens | `edge-gate-verify` | The candidate's broker, and the `cipherd` the probe runs `issuer-keys` with, are built as for `json-jws`, with `controls/edge-gate-verify.patch` applied to `internal/cipher/record`. `record.ClaimedLoginHint` then reads the hint through `verifiedRequest`, so the edge's gate verifies the signature before it refuses: a Workspace request with a corrupted signature passes the gate, spends the address's bucket and is refused `REQUEST_INVALID` by the handler. | `tokens.edge.workspace-corrupt`. `tokens.edge.workspace-valid` fails with it, since the corrupted requests spent the bucket its burst needs. |
| tokens | `edge-trust-hint` | The same, with `controls/edge-trust-hint.patch` applied to `internal/cipher/api`. The device handler then opens a device authorization for every request whose login hint the compact parse reads (`record.ClaimedLoginHint`), without calling `Deps.DeviceLogin`, which verifies the request object: a forged outside-Workspace request answers 200 and writes a row to `oauth_device_codes`. | `tokens.edge.outside-forged`. `tokens.edge.outside-valid` fails with it, since its login then writes no `credential_requests` row. Rows that approve a machine login opened under this build can fail too. |
| tokens | `bucket-moves-back` | The candidate's broker, and the `cipherd` the probe runs `issuer-keys` with, are built as for `json-jws`, with `controls/bucket-moves-back.patch` applied to `internal/ratelimit`. A take or a change of rate stamped before a bucket's last update then moves that update back to its own stamp, so the next take refills the time between the two a second time, and concurrent senders from one address can be answered 200 faster than the bucket's 2,800 a second. | `tokens.bucket.bounded`. |
| airlock | `baseline` | `CIPHER_BASELINE_BINARY` runs in the candidate's place. | One or more of `airlock.mint.*`, `airlock.evict.*` and `airlock.etag.grant-isolation`. |
| airlock | `header-shim` | The probe adds `Cipher-Proxy-Values-Removed` to every 407 that has none, and deletes nothing. | `airlock.evict.http1` and `airlock.evict.http2`: the call after the eviction then carries a removal header that the `broker_airlock_value_entries` gauge did not fall by. `airlock.evict.unknown-placeholder`: its 407 then carries a removal header, where the row requires none (`airlock.go`, `unknownPlaceholderRow`). |
| airlock | `watch-16s` | The candidate's broker is built from this checkout with `controls/watch-16s.patch`, applied to `internal/cipher/proxy` through `go build -overlay`, so its watch reads each carried grant every 16 s. The probe phases on that interval the same way, so the read after the revocation begins more than 15 s after its send. | `airlock.ws.revoked-closes`. |
| tenfold | `shared-bucket` | Both brokers are built from this checkout with `controls/shared-bucket.patch`, so token reads spend the shared 50/s account bucket. | `tenfold.*.scalar.completed` and `tenfold.*.no-capacity-429`. |
| tenfold | `undercounted-peak` | The probe is built with `controls/undercounted-peak.patch`, applied to `internal/ciphertoken` through `go build -overlay`. Each verifier's `LivePeak` then counts half the tokens it holds live at once, which is below the probe's floor. | `tenfold.capacity`. |
| tenfold | `short-steady` | The probe is built with `controls/short-steady.patch`, applied to its own `tenfold.go` through `go build -overlay`. Each steady phase is then scheduled for 56 s, not 64. The offered, completed and renewals rows count against figures from the same constant, so they need not fail. | `tenfold.report`. |
| tenfold | `introspect-503`, `introspect-timeout` | After the warm-up, the probe answers every hundredth unaffected introspection with 503, or holds it past its deadline. The offered schedule is kept. | `tenfold.*.scalar.completed`. |

The tokens check's other two negative controls are rows of every run. The baseline broker, with the
candidate's strict holder, must give `broker_unreachable`
(`tokens.cross.candidate-holder-baseline-broker`). A JSON-serialized session proof must be refused
at a route Cipher's shared JWS routine reads first while the compact one succeeds there
(`tokens.proof.json-refused`, `tokens.proof.compact-accepted`); the `json-jws` control is the broker
whose shared routine takes JSON.
The script, like `approve-check.sh`, never writes the checkout: a control's patch is applied to
copies of the files it changes, under the work directory.

## Measuring the related-item check on a project's duplicates

`related-recall.sh` copies one project's pairs of issues closed one into the other, and every other
issue of the project they compete with, from a Dispatch server into a JSONL file.
A pair is a done issue whose close
reason names one other issue that covers it: `Duplicate of`, `Duplicate:`, `Folded into`,
`Covered by` or `Superseded by`, in any case, followed by a Dispatch issue reference
(a Dispatch link to `<KEY>`, a bare `<KEY>` of one of the server's projects, or an `/issues/<KEY>` link).
The close reason is the issue's last top-level message posted at or before its close, the message
`dispatch issue-update --status done --reason` posts just before the close; the `issue.closed`
event carries no reason. A reason naming only a pull request, several issues or the issue itself
is not a pair. A reason its author deleted since has no words left and is counted as deleted,
never as no reason. Two closes naming the same two issues make one pair, by the first close.

Each pair's query is its later-filed issue as filed: its first title and first spec version. That
is the closed issue when the issue its reason names came first (forward), and the named issue
when that came later (reversed). The target, the issue the check should list, is the earlier one,
its title and spec as of the query's filing. Pairs naming another project's issue, or one that
does not exist, are counted and left out. It reads with the caller's own token, sends only
`GET`s, one at a time, and prints counts only: done issues read, close reasons with a wording,
close reasons deleted since, those that are not a pair by what they name (`no_reference` is a
wording followed by no issue or pull request), pairs found and kept per wording with forward and
reversed, pairs left out by reason, chains (a pair's named issue itself closed into another), and
issues copied.

```bash
DISPATCH_URL=<server> DISPATCH_TOKEN_FILE=<token file> \
  packages/envoy/scripts/related-recall.sh <project> "$TMPDIR/recall.jsonl"
```

The file is production data: it is written with mode 600 and never committed.

Both exports, this one and `near-copy-replay.sh`, read each spec version through
`lib/dispatch-export.sh`. Its `get` refuses a 2xx that is an attachment (`Content-Disposition:
attachment`, in any letter case and with any parameters), a stored file's bytes: the export then
stops, naming the read, and writes no file. So does a version answer with no `markdown` string; a
version whose markdown is `""` is exported as `""`. `dispatch-export.test.sh` holds both rules to a
fake Dispatch, with the real curl, in about a second; the `test-x86_64` legs run it as
`dispatch_export_test`, and `cd packages/envoy && bash scripts/dispatch-export.test.sh` runs it locally.

## Measuring Dispatch's statements and its write routes on the seeded database

These are INFRA-325's own measurements: every changed statement's plan and time (A8), and the
median wall time of the six write routes the new triggers slow (A9). Both run against the seeded
measurement database `cmd/dispatch-seed` fills, never against a test database and never against
production. `DISPATCH_BENCH_DATABASE_URL` is the one gate: CI leaves it unset, so CI runs no
measurement.

### The statement timings

`internal/dispatch/benchtime` is the runner, and each package that owns statement texts carries
its own `statement_timing_test.go`, named `TestStatementTimings`: `internal/dispatch/refs` and
`internal/dispatch/sessionanswers`.
`Pair` takes a named pair of statement texts with their arguments, runs `EXPLAIN (ANALYZE, BUFFERS)` of each alternately on one connection, reports planning plus execution as the median of runs 2 to 12, prints both plans and fails when the after text's median is not below the before text's.
`Report` is that same two-sided reading with no bound, for a statement whose gain is real but smaller than the run-to-run spread of the parts it shares a statement with: the gate then sits on the piece whose text differs, as a pair of its own.
`PairBuffers` reads the shared buffers of each side's top plan node, under the plan made for its values and under the generic plan, prints each count with its plan, and fails when the after text does not read fewer under each plan.
The runner records the server settings it found and the subjects it bound (the largest project, its most heavily linked issue, the most anchored document, five sessions, an embedding, three words, and the start of the agents' answers window with its three sessions), each read from the database at run time, so a re-seed moves them with it.
A database seeded before the seed wrote deliveries holds no answers subjects, so every package's `TestStatementTimings` then fails when it binds its subjects: seed the database again with this checkout's `cmd/dispatch-seed`, except for `internal/dispatch/legion/metrics`.

```bash
cd packages/envoy && DISPATCH_BENCH_DATABASE_URL=<seeded database> \
  go test $(scripts/nats-server-stamp.sh) -tags testhooks -run TestStatementTimings -v -count=1 -timeout 90m \
  ./internal/dispatch/refs ./internal/dispatch/sessionanswers
```

`bazel run //packages/envoy/internal/dispatch/refs:refs_measurements` and `bazel run //packages/envoy/internal/dispatch/sessionanswers:sessionanswers_measurements` run the same tests from Bazel, with `DISPATCH_BENCH_DATABASE_URL` from the shell; the refs binary also runs `TestExcerptStatementPlans`.
Neither is a test target, so no test run selects them, and `refs_test` and `sessionanswers_test` leave these tests out with `-test.skip` (`go_test_by_hand`, `docs/testing/bazel-test-tools.md`).

A statement whose gain needs a table a migration of this release adds has no such pair, because one schema cannot hold both sides of it.
`Before` and `After` measure one side of such a statement alone, with its plan and no bound, each line naming the side it read: the after side on a database at this release's schema, the before side on one migrated from the release before it.
Running this same test against each of the two databases is what puts the two sides together.
A statement whose gain needs only an index is a pair all the same, except in `internal/dispatch/legion/metrics`: its before side's `Setup` drops that index, or puts back the one the release before read through, in the measuring transaction, which the run rolls back, so one database holds both sides.

`TestRelatedTermsRefreshTiming`, in `internal/dispatch/api`, measures the related-terms refresh,
which has no statement pair: it times one whole pass of the release before this one, one whole
pass of this build with no change, and eleven rounds each preceded by a hundred item writes
outside the timed part, and reports the median of the eleven. It writes 1,100 items to the
database it measures and leaves them there, so run it after the statement timings.
Its verdict is the wall time of those passes, which a loaded machine moves as much as the code
does, so it also needs `DISPATCH_BENCH_TIMING` set, and it skips without it.

```bash
cd packages/envoy && DISPATCH_BENCH_DATABASE_URL=<seeded database> DISPATCH_BENCH_TIMING=1 \
  go test $(scripts/nats-server-stamp.sh) -tags testhooks -run TestRelatedTermsRefreshTiming -v -count=1 -timeout 90m ./internal/dispatch/api
```

### The write routes

`route-timings.sh` times the six write routes against one running server: the median wall time of
50 requests to each of `POST /api/v1/issues/{key}/comments`, `.../asks`, `.../messages`,
`.../artifacts` under a name that already exists, that same upload over a 100-660 KB document,
and `PATCH /api/v1/issues/{key}` with a title alone. It prints one tab-separated line per route -
the label, the route, the median in milliseconds and every reading - so a reader sees the spread.

The caller gives it the base URL and the issue key, so one command measures the base server and
the head server, and the plan's three base-and-head pairs are a loop:

```bash
for round in 1 2 3; do
  packages/envoy/scripts/route-timings.sh --url "$BASE_URL" --issue SEED1-1 --label "base-$round" >>runs.tsv
  packages/envoy/scripts/route-timings.sh --url "$HEAD_URL" --issue SEED1-1 --label "head-$round" >>runs.tsv
done
packages/envoy/scripts/route-timings.sh --summarise runs.tsv
```

`--summarise` prints each route's runs, the highest base run - what a rise is judged against,
since a rise inside the spread of the base runs is no rise - and each head run against it.
`DISPATCH_USER` names the caller (default `bench`), and the server must take it as a human
identity. The script writes 50 comments, 50 asks, 50 messages, 100 document versions and 50 title
edits for every run, which is what A9 measures: run it after the statement timings, and re-seed
before anything reads a row count again. `--requests`, `--body-bytes`, `--artifact` and
`--large-artifact` are the knobs; `--help` lists them.

## coverage-scale.sh

Times the coverage counts' recount (`CountsDeps.recount`, the statements of the counts that read every row they count) at production's size and a larger scale,
first over counts that hold nothing and then in six states of `embeddings`, four of its visibility map and statistics and two after an embedder change,
and judges it against the bound the counts loop holds it to:
four times the longest whole recount at the largest scale must stay within `coverageRecountTimeout`.
The route reads the kept counts and never `main`'s coverage statement, so the test does not time that statement as the route's.
It runs `TestCoverageStatementScale` (`internal/dispatch/embedqueue`), which builds a synthetic corpus in a database of its own at each scale:
`testdata/coverage_corpus.sql`, production's counts and proportions of 2026-11-17 times the scale
(11,151 issues, 216,414 document versions and 984,012 window rows at scale 1),
with texts cut from this repository's `docs/` and `skills/` and each issue's spec of a size sampled from real specs.
The load runs with its tables' triggers off, so no count holds anything of the corpus.
Autovacuum is off on `embeddings`, so nothing but the test sets its visibility map or its statistics.
Once the corpus is loaded and the record step has run, it drops the two window indexes, `embeddings_window_embedded_since` and `embeddings_window_unembedded_since`, and builds each again with its migration's own statement, read from its file under `internal/dispatch/store/migrations` and run outside a transaction as the migration runner runs it,
timing each build and reading each index's size:
the downtime a deploy of those migrations takes, since Dispatch migrates before it serves.
It then times the initial recount, whose refresh computes every issue's state row, since the counts hold nothing.
On each corpus it then times the whole recount in six states in turn:
`fresh`, every table vacuumed and analyzed;
`third`, one row of every third heap page of `embeddings` updated and the table analyzed, so about a third of its pages are not all-visible;
`all`, one row of every page updated and the table analyzed, so no page is all-visible;
`stale`, the table vacuumed, one row of every even page updated and the table analyzed, then one row of every odd page updated with no analyze after it,
so no page is all-visible while the statistics still record about half of them all-visible;
`embedder`, the configured embedder changed to another identity, whose identity step (`dropForeignVectors`, over every covered kind) drops every vector the corpus holds, with no analyze after it, so the statistics are the `stale` state's;
and `embedder-analyzed`, the same table analyzed.
The test fails the `stale` state unless its statistics record at least 0.3 of the pages all-visible (`laggingVisibleShare`), the share from which an earlier version of `main`'s coverage statement read the windows by index-only scans, which fetched every window row from the heap one at a time in such a state,
and the `embedder` state unless the identity step dropped a vector; it logs how many it dropped.
Each recount runs under a bound of 3 hours rather than its own, so it is timed to its end, on a pool whose statements a tracer times, so each group statement's time is read too:
the refresh of the issues' state rows, then the issue's group, the window kinds' group and each not-indexed kind's.
After the recount of each state it checks that the kept counts and `main`'s two statements answer the same rows in one snapshot, for the state's configured identity (the new one from `embedder` on).
It drops the database before the next scale.
`bazel run //packages/envoy/internal/dispatch/embedqueue:embedqueue_measurements` runs the same test from Bazel against the server `DISPATCH_COVERAGE_SCALE_URL` names in the shell; it is no test target, and `embedqueue_test` leaves the test out with `-test.skip` (`go_test_by_hand`, `docs/testing/bazel-test-tools.md`).

It runs as a Job in the cluster's `builds` namespace, never in an issue pod.
It starts a Postgres of its own on 127.0.0.1:5433 with `legion-testpg ensure`, where an issue pod's own test server already listens,
and a corpus of production's size is more disk than an issue pod may use;
the script refuses to start where a server already answers on that port.
It needs the worker image, which carries Go, the PostgreSQL 18 server with pgvector and `legion-testpg`,
and a scratch disk of about 10 GB for scales 1 and 2:
one scale's database at a time, the write-ahead log, the Go caches and the clone.
The Job runs it from `packages/envoy` of a clone:

```bash
cd packages/envoy && COVERAGE_SCALE_SCRATCH=/scratch scripts/coverage-scale.sh
```

`COVERAGE_SCALE_SCRATCH` (default `/scratch`) names the scratch disk.
The server's data directory (`LEGION_TESTPG_DIR`), `GOCACHE`, `GOTMPDIR`, `GOMODCACHE` and `coverage-scale.log` go under it.
`DISPATCH_COVERAGE_SCALES` (default `1 2`) lists the scales, space-separated, and reaches the test as it is.
The fit needs two scales, so a run names at least two.
The script sets `LEGION_TEST_PG_DSN` and `DISPATCH_COVERAGE_SCALE_URL` itself,
both to `postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable`.

It prints the server's version and the settings the times depend on
(`shared_buffers`, `work_mem`, `maintenance_work_mem`, `jit`, `max_parallel_workers_per_gather`, `effective_cache_size`),
then the test's output: for each scale the corpus's counts, each window index's build time and size, the initial recount's time, the report kind by kind and the items;
and for each state how many vectors its embedder change dropped, how many pages of `embeddings` the statistics record as all-visible and that share, the database's size,
and the whole recount's time with each of its statements'.
Each scale ends with a line that starts `coverage-scale: scale`, which names its items, the initial recount and each state's whole recount, each with its statements' times.
Read the result from the last line that starts `coverage-scale:`, which the script prints again, after every scale's line, as its last line.
It names the scales and S, the largest of them, with its items;
the longest whole recount at S, its state (`initial` for the initial recount), and four times it against `coverageRecountTimeout`;
each window index's build time and size at every scale;
then, for each state, the vectors dropped where the state changes the embedder, the share of pages the statistics record as all-visible and the whole recount, at the two smallest scales,
and the item count at which the whole recount would reach `coverageRecountTimeout` by a linear fit and by a power law `t = a × s^k` through the two points,
with the smaller of the two as a multiple of the 1 × corpus's items.
It ends with the slowest state, the one with the smallest multiple, with the corpus size in items at which its whole recount would reach `coverageRecountTimeout` and that size's multiple,
or the states where the recount did not grow between the two scales and no fit is defined.
`pass` means four times the longest whole recount at S is within `coverageRecountTimeout`, and `FAIL` that it is not.
The script exits with the test's own status, and with 1 when the test printed no `coverage-scale:` line.
CI never runs it: the test skips while `DISPATCH_COVERAGE_SCALE_URL` is unset.

## going-smoke.sh

Proves, on a booted server, that the real `envoy-dispatch` binary answers a question over HTTP and
streams it. It builds `./cmd/dispatch`, starts the fake Anthropic Messages model it serves itself,
boots the binary against `DATABASE_URL` with the command bar's model group
(`DISPATCH_COMMAND_BAR_MODEL_*`) pointed at that model, reads `GET /api/v1/going/capability` and
refuses anything but `{"model_configured":true,"answer":{"configured":true,"model":"going-smoke-fake"},"can_change":false}`,
seeds a project and an issue whose own text is worth citing through the API as the identity
header's person, asks a question of that issue over `POST /api/v2/going-requests` and prints the
run's id and `ends_at`, then prints every frame of `GET /api/v2/going-requests/{id}/stream` as
`<elapsed ms> <event> <data>` as it arrives, so two builds' runs diff, with the first `text`
frame's arrival on a line of its own. It ends `going-smoke: OK` only when the stream carried at
least one `text` frame, exactly one `item` frame naming the seeded issue and exactly one terminal
frame, and the first `text` frame arrived before the stream ended; any refusal names what was
missing and prints the server's and the model's logs. It needs `curl`, `jq`, `python3` and `psql`,
and names the one it cannot find.

No cloud model is called: the model is a fake the script starts. It serves plain HTTP on
`127.0.0.1`, which the group's endpoint takes for a loopback host. The fake answers a streamed
message that links the seeded issue by the href the server gave it, in several deltas with a
pause between them, and refuses any call that does not present the key
`DISPATCH_COMMAND_BAR_MODEL_KEY_FILE` holds, or that asks for reasoning, so a run that reports OK
is one whose key file reached the call and whose card asked for none. The server runs with a
throwaway `HOME`, a made-up agent token and a trusted identity header, so it reads no operator
configuration and holds no credential, and with NATS off. `DATABASE_URL` names the Postgres server
rather than one database: the run makes a database of its own on it, which the binary migrates as
every start does, and drops it at the end.

```bash
legion-testpg ensure
cd packages/envoy && DATABASE_URL="$LEGION_TEST_PG_DSN" bash scripts/going-smoke.sh
```

Options:

- `--binary <envoy-dispatch>` — run this binary instead of building `./cmd/dispatch` from this
  checkout.
- `--model-status <code>` — answer every call to the fake model with that status instead of a
  completion. `--model-status 401` is one negative control: the stream carries
  `error ANSWER_FAILED` and nothing else, and the run exits 1 naming the frames it did not get.
- `--no-model` — boot the server with no `DISPATCH_COMMAND_BAR_MODEL_*` setting. That is the
  other negative control: the capability route answers that no model is configured and the run
  exits 1 naming it.

No CI job runs this one, and none should: it builds the binary, boots a server and reads an answer
as it streams, which takes a machine with a Postgres server and the better part of a minute, and
what it proves is that a reader gets an answer on a real deployment's own path — a thing a person
reads rather than a status a job reports. Run it by hand, or as the role proving a change to
`going/`, to the command bar's model group in `cmd/dispatch`, or to the three `going` routes, and
paste its output: the frame lines are the evidence.
