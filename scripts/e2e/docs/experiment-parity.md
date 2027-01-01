# experiment-parity.ts

`experiment-parity.ts` sends the same signed-in experiment request to Dispatch and to the prototype.
It compares the item by source and the collection as one page.

```sh
bun scripts/e2e/experiment-parity.ts \
  --dispatch http://127.0.0.1:18080 --prototype http://127.0.0.1:8787 \
  --project SBX --label experiment:exp-xb \
  --from 2026-12-26T19:00:00Z --to 2026-12-27T01:00:00Z --include sessions \
  --expect grades=unavailable --expect record=known --expect membership=proved
# → "PASS experiment-parity: 7 verdicts EQUAL over <n> compared members", exit 0
```

Use the Bun release pinned in `.bun-version` on a host that reaches both bases over HTTP.
It starts nothing: both servers are already running, and the script only reads them.

The read is `GET /api/v2/activity?project={project}&by=experiment&label={label}`, with `from` and `to` as a half-open UTC window and `include` as `numbers` followed by the members given.
The script sends no other query key, so it sends no `session`.
It sends the label unchanged, encoded as a query value.
The item it compares is the answer's one row for the label: the row's `numbers`, with the row's `sessions` beside them.
An answer that holds no such row is compared no further, and the run ends `UNKNOWN`.
Neither answer carries a run key, so a launch whose run key differs from its experiment ID compares like any other.
Each base gets its own credential through `--dispatch-header` and `--prototype-header`, which may be repeated.

For the collection, pass `--collection` in place of `--label`.
The script reads `GET /api/v2/activity?project={project}&by=experiment` with `from` and `to`.
Pass `--limit` or `--offset` to compare a selected page.
They default to 50 and 0.
The collection does not take `--include`, `--cutoff` or grade and record expectations.
If you pass `--expect membership=unproved`, both replies must withhold membership figures.
The script also checks this when a reply gives the membership reason.

Each item below names an input and its default, then what it means.

- `--dispatch` — required

  the base URL of the Dispatch server that serves the route

- `--prototype` — unset

  the base URL of the prototype serving the same route shape.
  Unset, the script reads Dispatch alone, prints every member of its answer by pointer, and exits 2 with `UNKNOWN`: one answer is no comparison

- `--project` is required on both routes.
  `--label` is required for the item.

  Each is passed in the query unchanged.

- `--from`, `--to` — required

  the window, exact RFC 3339 times, half-open, `from` inclusive.
  `from` must be before `to`; a bound that is no RFC 3339 time, or a `from` at or after `to`, is a usage error

- `--cutoff` — the time immediately before the two requests start

  an optional RFC 3339 instant for a fixed replay or an earlier comparison.
  The script uses one cutoff for both answers and keeps it local to the command.

- `--expect grades=<state>`, `--expect record=<state>` — required, both

  the state the run expects of the grades and of the record, `known` or `unavailable`.
  A run that does not name a state for each of the two is a usage error

- `--expect membership=<state>` defaults to `unproved`

  Use `proved` for a fixture where the Store proves membership complete through the window’s end.
  A membership reason from either reply still requires both replies to withhold the affected figures.

- `--include` — unset

  the `include` members beside `numbers`, which the script always sends, comma separated, such as `sessions`

- `--dispatch-header`, `--prototype-header` — unset

  one `<name>: <value>` header for that base, repeatable

## What the script compares

Numbers, booleans and identifiers compare exactly.
Numeric comparison uses the original JSON number tokens, so distinct 64-bit integer values stay distinct and equivalent decimal spellings compare equal.
Timestamps compare as instants to the nanosecond.
For example, `2026-12-27T00:59:38Z` equals `2026-12-27T00:59:38.000Z`.
The `version` of `sources.grades` and `sources.record` compares as an instant.
The `version` of `sources.merges` is the store's opaque publication identifier and compares as text, even where it reads as a time.
The `published_at` of `sources.merges`, `sources.grades` and `sources.record` also compares as an instant.
Each response's `window.from` and `window.to` must match the requested instants.
Two responses that agree on a different window fail the `item` verdict.
A member present in one answer and absent from the other differs,
except the members that the script checks on each side alone, below.

The collection compares the reported window, total, total reason code, page bounds and labels in
order, with the session count and presence of a reason for each label.
It checks Dispatch's `issues`, `pages` and `telemetry` separately.
Dispatch cannot confirm a label whose only session ties end before the requested window.
On a complete prototype page, the comparison allows a prototype-only label with zero sessions
and a null reason if Dispatch read the Store, omitted the label, and reported a null total with
`unverified_candidate`.
Dispatch's `total_unknown.detail` must then give the number of omitted labels, as
`1 linked experiment candidate has no confirmed session in this window` or
`2 linked experiment candidates have no confirmed session in this window`.
Another number, or a detail without one, differs.
It still compares the remaining labels and their session counts.
When the prototype cannot cover the window, the collection verdict is `UNKNOWN` and names
the reported coverage gap.
A malformed reply is `DIFFERENT` even if the other reply has a coverage gap.

Prose compares only by whether it is null:
each `reason` and `note`, each member whose name ends in `_reason` or `_unknown`, and so each `parts_unknown[].reason`.
The `reason` of each `changed_paths` item of `delivered.pulls` and `delivered.commits` is not prose: it compares exactly, as the design asks.
The candidate count in Dispatch's collection `total_unknown.detail`, above, also compares exactly.
`notes` compares by its count.

The script skips the members that only Dispatch sends, and says so once:
`issues`, `pages`, `telemetry`, and `found_by` and `tie_version` of each session row in `sessions` and in `roles[].top`.

Each `sources.*.observed_at` is the time of that server's own read, so the two may differ.
The script checks on each side that the window ends before it.

## Members checked on each side alone

While membership is unproved, each reply must withhold session totals, role splits and rankings, cost,
the other-issue summary, and work and cost per proof.
The script checks each reply before it checks source availability.
A missing reason or a figure returned as known makes its verdict `DIFFERENT`.
Published session rows, delivered proofs, grades and records retain their own coverage.

A notice beside known open time must use the shared sentence `time also tied to an issue not proved to be in the project is left out`.

Each server's `sources.sessions.version` and `sources.calls.version` must be at or before the comparison cutoff.
A valid version is required when that side has a known number for the source, including zero.
`published_at` must name that same instant on that side.
Dispatch names the newest publication of the session-hour rows it read, and the prototype can name a whole generation.
The servers can therefore send different valid publication times.

Until the session hours give model time net of failed requests and each tool class's share of tool work,
Dispatch sends these members as null beside a fixed reason, while the prototype sends a number:

- `model_work` and `failed_request_in_model`, in every `parts`

  each named once in that object's `parts_unknown` beside `session hours give no model time net of failed requests`

- each tool class's `work_ms`, in every `tools` list of `total`, `roles`, `roles[].top`, `sessions` and `others`

  beside that object's `tools_work_unknown`, `session hours give no tool work by class`

The script does not compare these members across the servers, nor their `parts_unknown` entries, nor `tools_work_unknown`.
It checks them on each side alone, in every session, older sessions too:

- On Dispatch's side, any other value fails `sessions` as `DIFFERENT`:
  a number, an absent member, or a null beside another reason or no reason.

- On the prototype's side, a number passes, and is not compared with Dispatch's null.
  A null beside the prototype's own reason makes `sessions` `UNKNOWN` with that reason, not a pass.
  A null beside no reason fails `sessions` as `DIFFERENT`.

Each tool class's `ms` and `starts` still compare exactly.

`parts_may_include` is not compared across the servers either, since Dispatch runs no rule that fills it.
In each object that holds `parts`, on each side, it must be a list,
and each listed part must be known, a number in that object's `parts`;
listed once;
and given a reason that is not empty.
Any other list fails `sessions` as `DIFFERENT`.

A fault of these members on either side fails `sessions` whatever the cutoff.

## The verdicts

Each verdict line is `verdict <name> <EQUAL|DIFFERENT|UNKNOWN>: <detail>`.
The collection has one verdict, `collection`.
The item prints the verdicts below in order.
Under a `DIFFERENT` line, up to 20 differing members print as `<pointer>: Dispatch <value>, prototype <value>`.

- `item` — the members of no source:
  `experiment`, `label`, `window`, the count of `notes`, and any member that no other verdict owns

- `sessions` — `total`, `roles`, `sessions` and `others`, without their cost members,
  with the members checked on each side alone

- `calls` — `cost` and the `usd`, `usd_unknown`, `model_calls`, `unpriced`, `uncosted` and `calls_unknown` fields in `total`, `roles`, `sessions` and `others`.
  This includes role `top` rows.

- `merges` — `delivered`, and `sources.merges.published_at`

- `per_proof` — `per_proof`, compared only when `sessions`, `calls` and `merges` are not `UNKNOWN`

- `grades` — `grades`, with `sources.grades.version`, `sources.grades.published_at` and `sources.grades.reason`

- `record` — `record`, with `sources.record.version`, `sources.record.published_at` and `sources.record.reason`:
  `run_id`, `run_name`, `repository`, `metrics`, and each reading's `at`, `step` and `values`

For `sessions`, `calls` and `merges`, the window must end before that source's `observed_at` on both sides, and both source reasons must be null.
`sessions` and `calls` also require the per-side publication checks above.
`merges` requires the same nonempty version on both sides and a parseable `published_at` on each side.
A source that fails any of these checks gives `UNKNOWN` with the cause, and the script still compares the other sources.
A merges answer read from more than one publication of the merge facts, or from an answer that does not agree with itself, names it in `sources.merges.reason`,
so `merges` is `UNKNOWN` even when both servers are right.
With two publications, each server sends the newest one's `version` and the oldest one's `published_at` beside that reason,
so a window that one side reads from two publications and the other from one is `UNKNOWN` too, never `DIFFERENT`.
Two answers with no comparable payload leave that source `UNKNOWN`.
Matching publication metadata, null values and empty containers alone provide no payload evidence.
At least one matching number, boolean or nonempty string inside the payload suffices for this check, including a numeric zero or a reason for an unavailable value.
Empty arrays in a populated payload still compare by their JSON pointers.
A payload member present on only one side gives `DIFFERENT` when the source passes its checks.
`per_proof` stays `UNKNOWN` while `sessions`, `calls` or `merges` is `UNKNOWN` or fails its source checks.
With comparable sources, `per_proof` also needs a matching payload value for `EQUAL`.

`grades` and `record` always compare, against the state that `--expect` names, and the two servers must agree.
Each of these fails the verdict as `DIFFERENT`, with its cause:

- `known` is expected, and a side sends no value

- a side's `observed_at` is not after the window's end, or is null while `known` is expected

- `unavailable` is expected, and a side sends a value

- a side sends no value and gives no nonempty reason

- one side sends a number, such as 0, where the other sends null

A value of `record` is a reading or a `sources.record.version`.
A null `record` is `unavailable` when `sources.record.reason` gives a nonempty explanation.
A `record` object takes its reason from `record.reason`, and one that gives readings and a reason fails.

`grades` is `{measures, reason}`, with one item of `measures` for each measure.
A value of `grades` is a count of `before` or of an item of `runs` that is not null, or an `added` that is not null.
A run's counts are `build_functions`, `build_proofs`, `build_links` and `points`.
A null `grades` takes its reason from `sources.grades.reason`, and an empty `measures` list takes its reason from `grades.reason`.
When measures are present and none has a known value, each measure gives its own reason.
On each side, whatever `--expect` names, each null of the grades needs its own reason:

- a null count of `before` or of an item of `runs` needs a nonempty reason on that run

- a null or absent `added` needs a nonempty reason on the same measure

- a null field of `added` needs the measure's `reason`, and that reason must name the field,
  so an `added.build_functions` that is null under a reason that names only `points` fails

A run's other fields, such as `decision_url`, `release_slug`, `loaded_at` and `totals`, compare as each server returns them, null included, and need no reason.

## What a run means

- `PASS`, exit 0 — every verdict is `EQUAL`.

- `FAIL`, exit 1 — at least one verdict is `DIFFERENT`.
  The last line names each `DIFFERENT` and each `UNKNOWN` verdict.

- `UNKNOWN`, exit 2 — no verdict is `DIFFERENT`, and at least one is `UNKNOWN`;
  or the script compared nothing: no `--prototype` base, an answer that holds no number, such as `{}`, an answer that is no JSON, an answer with no row for the label, or a read that failed or was refused.
  An answer with no number is not a pass.

- A usage error, such as a bound that is no RFC 3339 time or a missing `--expect`, exits 2 and prints the usage.

When a server refuses the read, the script prints each server's status and `code`.
When both refuse, `verdict refusal` compares the two statuses and codes:
`EQUAL` ends the run `UNKNOWN`, exit 2, and `DIFFERENT` ends it `FAIL`, exit 1.
