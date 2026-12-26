# c-shaped's live sets in pairs

This directory holds the part of c-shaped's Job that runs the live sets as pairs of head and base
instances, and the SQL it runs between the head's starts. The Job's run script is the count Jobs'
pieces (`lib.sh`, `corpus.sh`, `copy.sh`, `gcs.sh`, `copy-restore.sh`, `copy-tools-h6.sh`,
`copy-restore-serial.sh`, `copy-templates-h6.sh`, `evidence.sh`) followed by `cshaped-v26.sh`.
`loadgen cshaped-plan`, `cshaped-start`, `cshaped-judge` and `cshaped-stored-trace`
(`../cshaped.go`) draw the schedule, record each server start, judge each set and judge each start
over the counts stored.

Set `COPY_BUCKET` to the private bucket name before rendering a Job.
Both shaped renderers require it and pass it to the Job.
The object helpers have no bucket default.
Keep generated Job files and evidence private.
The shared pieces come from `../frozen/inputs/freeze/shaped/jobs`.
`REPO_GIT` selects the repository that holds the pinned harness source.

## Roles

`ROLE` picks what one Job runs:

- `record`: first the sets with the counts stored, the new page's reads with no stored count (10 of
  each issue during a roster wait, 10 without it, and the first read of each on a process that has
  just started), a start from a cutover's state whose fill runs to its end, one sweep, and the
  first, third, fourth and sixth controls; then the live sets. The sets with the counts stored run
  soon after `copy_head`'s first start, because a server over those counts sweeps every issue at its
  start on a UTC day the lease has not served. Before each such start the Job logs the sweep lease's
  rows and whether they serve today (`sweep-lease.sql`, `SWEEP-LEASE` lines).
- `rerun`: the live kinds that `LIVE_KINDS` names, for a set that a Job found too noisy.
- `control`: the live sets against the second control's build, each read naming its delay in
  `X-Cshaped-Delay-Ms`, from the table in `CONTROL_DELAYS`.
- `calibration`: the live sets with the base in the head's place, reading until cuts drawn from
  the recorded ones.
- `diagnostic`: not a reading. The first and comment kinds alone (the first reads, the reads until
  the count, the reads after a comment), paired and judged as the record's, at the record's m.
  `loadgen cshaped-sample` samples every start of both sides alike, every 100 ms from before the
  server starts until its reads end: the cgroup's `cpu.stat`, the server's and each Postgres's CPU
  ticks, and both Postgres servers' non-idle sessions with their wait events
  (`sample-<start>.jsonl`). After the live sets, `loadgen cshaped-diag` names each start's sweeps
  and each head comment's lag to its issue's count commit, and a start from a cutover's state over
  the head's live database times its fill with no read beside it, then stays up until a sweep has
  ended and its leased pass ran, and reports it (`DIAG-FILL-SWEEP`: held attempts, start and end
  against the fill's end, issues compared). A sweep the definition's unended fill held (`sweep
  held`, which serves no day) is counted apart from one that began.
  With `DIAG_HEAD_WORKER=off` every timed start of the head runs with its worker off
  (`DISPATCH_TEST_BACKLINK_WORKER=0`): no count commits, so no start has a cut, both sides end
  their first starts after the first reads, the until sets get no pair, and no fill start runs.
  With `DIAG_HEAD_FILL_PASSES=<n>` every start of the head, the timed fill start's too, runs with
  `DISPATCH_BACKLINK_COUNT_PASSES=<n>`; `DIAG-PASSES` names each side's starts by the passes their
  server logged, and `DIAG-FILL-PASSES` the fill start's with the most slots it held at once and
  the most count transactions holding them at once (one count can hold several slots).

`SEED` fixes the order within each pair before the run. `DRY_RUN=1` runs every step of the
schedule at small sizes over a small copy that the Job seeds, for a check of the script only; in
the record role it also deletes the sweep lease's rows once before the stored start that
`DRY_SERVE_DAY` names (`minute` by default), so the day-serving start runs, and once before the
stored start that `DRY_OVERLAP` names (`warm` by default) after its day was served, so that start
sweeps and its set runs again.

`COMMENT_PER_START=one` (Verification v28's comment kind; `all`, the default, is v27's) gives each
start of the reads after a comment one comment, citing one issue, and that issue's one instance,
sent as soon as the process answers `/healthz`. The plan draws the issue and form of each pair
from the seed so that each issue has 16 starts in each form, and both sides follow that order:
160 starts a side at m = 30 (64 of the first reads and 96 after a comment), 240 at m = 45. A head
start of the reads after a comment then keeps its process up until its issue's count commits after
the comment, or for at most 2 s where none does (`live_await_count`, `comment_wait` in its record:
`committed` or `none-in-2s`), and stops before the other side's start. For each judged head
instance after a comment the judge writes `LIVE-COMMENT-OWN-COUNT` (its own issue's first count
after the comment, claimed and committed, from the count line's `claimed_at` and `committed_at`;
how the wait ended, `kept_up`; and whether its reads ended before that count's claim) and
`LIVE-COMMENT-OTHER-COUNTS` (the logged counts of the others of the three issues whose claim to
commit overlapped its reads, by the fill or the mark loop, a figure that gates nothing), with
their sums in `LIVE-COMMENT-COUNTS`. A count whose commit the stop cut off writes no line, so
neither figure names it.

## The query each read sends

`issue_query` gives every read of an issue, a warm-up's too, the query that the form's page sends at
the build it reads (`packages/dispatch/web/src/api/queries.ts`), wherever the base runs: on its own
side, in the head's place in the calibration, and in a BB pair of the attribution Job.

| Form | Page | At the head | At the base |
|---|---|---|---|
| `stored_or_live` | today's page | `artifacts=documents&versions=latest&referenced_by_count=stored_or_live` | `artifacts=documents&versions=latest` |
| `stored` | the new page, which reads the whole issue | `referenced_by_count=stored` | none; no set reads it there |
| `noform` | the read with no form | none | none |

The sets are paired and named by the form, never by the query.

## The new page's reads with no stored count

The three sets run over `cs_unfilled`, a clone of the copy that the head's first start on it
migrates, with every start's count worker off (`DISPATCH_TEST_BACKLINK_WORKER=0`), so no count of
an issue is ever stored there (`STORED unfilled` gives the rows). `unfilled-first-stored` is the
twin of `first-stored`, the first reads over the counts stored: one start for each of the three
issues and one read in it, in the issues' order, sent as soon as the process answers `/healthz`. It
runs after the other two sets, whose starts leave the database serving and warm.

Their `VERDICT` lines hold each issue's reads to three rules, with no comparison with the base: the
p90 is at most 200 ms with every read answered 200, each access line names `none` as the count's
source, and the statements hold no call of the count statement (one line for the whole set in the
two sets of 10 reads, one for each issue in `unfilled-first-stored`). A set that did not run has FAIL
on each of its lines, and the frozen tools' analyzer (`../frozen/analyze/cshaped.sh`) fails a record
whose log lacks a passing line of `unfilled-first-stored`. No seed draws these sets and m does not
count them: m is the number of live sets.

## Each server over its own Postgres

The head's databases are in one Postgres and the base's in another (port 5433, database names
ending in `_b`), started with the same settings; the Job stops if the two servers' settings
differ. Each side's database is restored from the pinned dump by the same `restore_copy`.

## The reset between the head's starts

Each start of the head begins in a cutover's state, made again in place with Postgres up and the
head's server stopped (`reset.sql`):

1. One transaction deletes the definition's stored counts and issue marks, then its row of
   `issue_backlink_count_definitions` (which removes its rows of `issue_backlink_mark_queue` and
   `issue_backlink_count_reports` by `on delete cascade`), empties `issue_backlink_count_claims`
   and `issue_backlink_marks`, and deletes the sweep lease's rows of `duty_passes`. The sweep
   records a served day under two keys, `backlink-count-sweep` and
   `backlink-count-sweep/<period in ns>`, and either one marks the day served, so both go. The
   transaction refuses a database with a second definition, and fails if any row of a definition
   is left.
2. `VACUUM (ANALYZE)` of the seven count tables and `duty_passes`, after the commit and before
   the start.
3. Before each start the Job logs each of those tables' rows, the definition row or `absent`,
   and the sweep lease's rows of `duty_passes` or `absent` (`reset-state.sql`, `RESET` lines).
4. Each side's server starts once before its first timed start, the head's with its worker off,
   and reads each issue in each form five times: the head's start applies its own migrations and
   the base's its migration and its start-up refresh. Then the database is vacuumed and analyzed.

Before and after each head start's reads the Job logs Postgres's autovacuum workers and each
reset table's autovacuum and autoanalyze counts and times (`autovacuum.sql`, `AUTOVACUUM` lines),
and names an overlap where a worker held a reset table at either reading or a count moved.

Nothing else holds the fill's or the sweep's state: the fill's slots are transaction advisory
locks, and the sweep's lease is a session lock, both gone with the server's connections.

## The starts over the counts stored

The fill, the sweep and the mark loop send the same count statement as a live read, so the reads
of a start over the counts stored are told apart from the worker's counts by the counts its server
logs:

1. Before the start, where the sweep lease serves no part of today's UTC day over the database,
   one start of the head runs until the duty logs `dispatch duty: leased pass ran` for the lease
   `backlink-count-sweep`, which it writes after the day's record (`serve_day`). A start on a
   served day starts no sweep.
2. After the start's reads, once its worker has stored nothing for 3 s, the Job takes the size of
   the start's log, then reads its calls of the count statement. Its limit is one call for each
   count logged within that size for the count's public part, plus one for each of the counted
   issue's candidate readers. The `STORED-TRACE` line (`loadgen cshaped-stored-trace`) gives the
   calls, the limit and the gap between them: calls at the limit pass, above it fail, and below
   it leave the rule unproven, since a read's call could hide in the gap. A `STORED-TRACE-COUNT`
   line names each logged count with its 1 + R. A count logged after the size was taken raises
   nothing, since its calls can only push the start over, and its line names it late. The
   candidate readers are counted by the head's own statement (`backlinkReadersSQL`), which the Job
   writes out of the head at its start (`readers_sql_test.go.txt`, `READERS` line).
3. A count that sends its calls and then does not commit logs no count line. Its calls are traced
   by `STORED-TRACE-ERROR` lines: the count loops' error lines of the server's log, and each error
   of the start's database in the head's Postgres log since the start, with its SQLSTATE (40001,
   40P01 and 23505 are the worker's retries), its statement and its parameters. The Job starts
   both Postgres servers with `log_line_prefix='%m [%p] %d %e '` and
   `log_parameter_max_length_on_error=-1` for this.
4. A start whose log shows a sweep, before, during or after its reads, is not judged. Its process
   stays up until the duty ends the sweep's leased pass, then its set runs again. After three runs
   that each met a sweep the Job stops, and the set goes to INFRA-7172's architect.

## The attribution Job

`ATTRIBUTION_BLOCKS=<n>` with `ROLE=rerun` and `LIVE_KINDS=minute` runs c-shaped's attribution Job
by the rule posted on INFRA-7290 before it ran. The pod's two Postgres instances each hold a head
database and a base database, restored from one copy and warmed alike: P1 (`/work/pg`) holds `live`
and `base_a`, P2 (`/work/pg-b`) holds `head_b` and `live_b`. `loadgen cshaped-plan
-attribution-blocks <n>` orders the three assignments inside each block of three minute pairs from
the seed: BB, the base over `base_a` against the base over `live_b`; H1, the head over `live`
against the base over `live_b`; H2, the head over `head_b` against the base over `base_a`. Only a
pair's two servers run during it, the head's with its worker off. Before each pair, after its
reset, both instances take a CHECKPOINT and the pair's servers start once neither has run an
autovacuum worker for 10 s in a row; a pair that waits more than 1,800 s starts anyway and is lost
(`BOUNDARY` lines, `quiet=no`; the judge reads them from `attribution-boundaries.log` and drops that
block in every set). A boundary that ends after its pair's first read was due moves the rest of the
schedule later (`SCHEDULE` lines), so each pair's reads stay a minute apart.

After the warm-ups, every statement on the four databases is logged with its duration
(`log_min_duration_statement = 0`, `STATEMENT-LOG` lines); the harness's own sessions opt out
through `PGOPTIONS`. Each read's client line carries curl's `time_total` in microseconds. `loadgen
cshaped-attribution` then reads both Postgres logs (kept in the evidence) and judges the Job: each
read's time is the sum of the logged parse, bind and execute steps (and simple-protocol
statements) of its own statements (`attribution-statements.txt`, normalized), on its database,
starting inside its window widened 1 ms each side, and a read counts only where its matched
executes and simple-protocol statements are as many as its access line's `db_calls`; then each
pair's d, each block's o_k and c_k per set, exactly (in sixths of a microsecond, printed with
fractions), the exact signed-rank tests of an offset on the failing set and on the pooled o_k, the
head's cost (Hodges-Lehmann, its 95% interval by inverting the same test, the one-sided p) with its
tolerance, v29's noise test on each instance, and the count loops' statements by pair: a loop's
write, and a count statement on a backend that ran no read's issue row statement inside its window
(`ATTRIBUTION-*` lines). `ATTRIBUTION-READS` gives, per side, the reads whose executes met
`db_calls` and the steps of no listed text on a read's own connection inside its window, a figure
that gates nothing. A Job that the noise test or an early end sends to a new Job gives no result and
no offset decision. `loadgen cshaped-statement-list` writes the list from the read's statements and
names the record's trace lines that hold each. The list holds the statements of the two builds that
`prepare-attribution.sh` names, whose servers answer the whole issue whatever `artifacts` and
`versions` say; a build that narrows them reads by other statements, so a Job of such a build needs
its list written again.

`prepare-attribution.sh <harness commit> <out dir> [smoke]` writes the Job, the record's timed Job
with preferences for the record's machine type and pool, or with `smoke` the run before it, one
block named not-a-reading; `place-attribution.sh <job.json> <out dir>` submits it in six tries at
most, deleting each of the first five, with the delete checked, where it lands on another machine
type before its first read or has no node after 30 minutes.

## The split into Jobs at once

`split.json` splits the check's run kinds into parts, each one Job: `a` the first reads (with the
reads until the count), `b` the minute reads, `c` the reads after a comment and the warm reads,
with the record's sets with the counts stored, its sets with none, its fill, its sweep and its
controls (`stored`). Each run kind is whole in exactly one part, so every set's pairs, its noise
test and its minute schedule stay in one Job on one node. A Job runs one part with `SPLIT` (the
split's JSON) and `SPLIT_PART`, in the record, the second control (`ROLE=control`) and the
calibration alike; `loadgen cshaped-plan -split -part` draws each of the part's kinds from the kind's
own stream of the seed, so the part's order is the whole plan's, and keeps m at the whole check's. A
change of the split is a change of `split.json` (or of the `SPLIT` a Job is given), not of code.

`loadgen cshaped-judge-split -job <evidence dir> ...` judges one check over every part's Job, each
directory holding the Job's `plan.json`, `live-starts.jsonl` and `live-reads.jsonl`: every set at
0.05/m with m every judged set of the check, the second control's passing sets counted over the
whole check, and no result where a part has no Job or two, or where the Jobs are not one check's
parts (another seed, role, split, or kinds other than the part's). A part's own `cshaped-judge`
names its part on its `LIVE-SUMMARY` line and gives no second-control count.

`PLACE_CPU` names the CPU platform, as `/proc/cpuinfo`'s model name gives it, that every Job of
the check runs on: a Job on another stops before any build or read (`PLACEMENT` line, exit 75)
and is placed again, which is no end of a Job. The node's machine type is checked from outside, by
the submitter that places the Jobs.

## What a settle and the sweep's verdict count

Every settle of a database (`settle_traced`, and `corpus.sh`'s `settle`) waits for the block index
that the block-index loop can drain. The loop leaves a document whose newest document version is 0
owed, as the seed's documents with blocks and no version are once a migration of main owes them,
so a settle leaves those out, prints their count (`OWED-UNVERSIONED`) at its start and its end, and
stops where the two differ. Before a start migrates the copy, `boot_settle`'s `owed_before` counts
every owed row, since the dump's schema has no `artifact_version_forms` to read a version's form.
The sweep's verdict reads its end line's `cut`, the issues whose comparison its statement bound
cut: such an issue was not compared, so `cut` above 0 fails the verdict, and a line that names no
`cut` is refused.

## Tests

- `go test ./loadtest -run '^TestCshaped'` (from `packages/envoy`): the schedule, the pairing,
  the seed's order, the cut drawing, the signed-rank and rank-sum tests, the shift, the noise
  rule, the record of a start, the judgement of a whole schedule and the rule of a start over the
  counts stored; the split's per-kind order against the whole plan's, the split judge's m and its
  refusal of a check with a part missing, the script's part and its placement guard, the sweep's
  verdict over its end line's `cut`, the settle's reads of the unversioned count at its start and
  its end, and each warm-up's one read of the loop's version of every document (`VERSION-READ`) on
  both sides; each read's query by form, side and role against an HTTP server, the record's sets
  beside the live sets in their order and sizes, each part's plan at the check's seed byte for byte,
  and the verdicts of the new page's first reads with no stored count.
- `reset-test.sh`, in a test pod with the tested head as its second ref: the reset over a
  definition that filled, swept and holds a row in each table, and a start after it; and the
  candidate readers that `readers.sql` counts against the head's own statement, and a start on a
  served day that starts no sweep.
