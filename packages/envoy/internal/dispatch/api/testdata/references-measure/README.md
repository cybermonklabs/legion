# References read measurement

The references read measurement (M0) consists of the `references_measure_*_test.go` files in `internal/dispatch/api`, the `closure_measure_*_test.go` files in `internal/dispatch/refs`, and the name-cache overlay in this directory.
The measurement entry points skip unless their environment inputs are set.
No production-copy timing or replay-key result is available; fixture checks are not a performance result.

## Prerequisites

The compile of package `api` needs more memory than a small agent container has, so build and run on a separate build host, one build at a time.
Run every command below from `packages/envoy`.
Use a committed, clean Git checkout: the whole-read harness refuses tracked or untracked changes and stamps `HEAD` into every read.
Keep all input JSON, SQL output, overlay JSON, profiles and test binaries outside the checkout.

Before making a measurement clone, obtain confirmation from the load-test copy's owner that its bench is paused and its source database has no connections.
Create only the measurement's own clone with `createdb --strategy=file_copy`; apply the measured head's migrations only there.
Obtain a fresh idle confirmation immediately before timing.
Do not start a Dispatch server or make authenticated requests: startup and token use can write.
The measurement tools open read-only connections, verify `default_transaction_read_only = on`, and the whole-read harness verifies SQLSTATE 25006 for its rolled-back write probe.
At the end, drop only the measurement clone; retain the source databases and volume, without restart or resize.

## Replay readers

Use the designated replay run's callers and credential metadata, not a newly minted token or an invented person.
The shared caller is `shared-token`, a scopeless agent credential with no person or listed projects.
The personal caller is `token`, resolved as an agent with the run's token owner, scopes and project list through `access.Resolve`.
Neither harness needs token plaintext, a hash or an authenticated request.

For the designated replay recipe, the token named `loadgen replay` belongs to the person that `select email from people order by email limit 1` answers, has scopes `person,approve,p0,settings,issue-create`, and has an empty project list.
The API input can resolve that owner on its read-only pool with `"owner_from": "people.first_email"`.
If the designated run has different mint inputs, use its explicit `"owner"`, `"scopes"` and `"projects"` instead; give both lists, including `[]` for an empty list.
Where its token row is present, its non-secret metadata can be checked read-only:

```sql
select owner, scopes, projects from agent_tokens
where name = 'loadgen replay' and revoked_at is null;
```

Match the row to the designated run; the name alone does not identify it if several rows exist.
For the statement printer, supply that same resolved owner in `token:<person>:<project,...>:<scope,...>`.
A completed whole-read run on the same clone records it in `<out>.run.json`:

```sh
owner=$(jq -r '.readers[] | select(.caller == "token") | .owner' '<out>.run.json')
readers="shared-token;token:$owner::person,approve,p0,settings,issue-create"
```

The empty field after the owner is the empty project list.
Alternatively, resolve the same owner with the first-email query before running the printer.
Do not substitute `server` or `all-seeing` for a replay caller.
Both callers become limited readers if any project is private; the whole-read output records the private-project and restricted-member census.
The replay's browser caller uses another request form and is not measured here.

## Statement printer

Write statement texts without a database:

```sh
texts=$(mktemp -d /tmp/references-texts.XXXXXX)
DISPATCH_CLOSURE_MEASURE_TEXTS="$texts" \
  go test -tags testhooks -count=1 -run '^TestClosureMeasureWritesTheStatementTexts$' ./internal/dispatch/refs/
```

This writes `<variant>.<out|in|held-in>.sql` for `today`, `S1`, `S2`, `S4`, `S1+S2` and `S1+S4`.
To print a key's bound arguments, SQL, psql scripts and generic/custom plans on the clone:

```sh
printed=$(mktemp -d /tmp/references-plans.XXXXXX)
DISPATCH_CLOSURE_MEASURE_DATABASE_URL='<clone URL>' \
DISPATCH_CLOSURE_MEASURE_KEYS='KEY-1,KEY-2' \
DISPATCH_CLOSURE_MEASURE_READERS="$readers" \
DISPATCH_CLOSURE_MEASURE_OUT="$printed" \
DISPATCH_CLOSURE_MEASURE_TIMEOUT=120s \
DISPATCH_CLOSURE_MEASURE_ANALYZE=1 DISPATCH_CLOSURE_MEASURE_COMPARE=1 \
  go test -tags testhooks -count=1 -timeout 0 -v -run '^TestClosureMeasureLinkStatements$' ./internal/dispatch/refs/
```

The database URL enables this test; the keys, readers, existing output directory and timeout are then required.
Keys are comma-separated, readers semicolon-separated, and the timeout must exceed 2 s.
`ANALYZE=1` executes the link statements under `EXPLAIN (ANALYZE, BUFFERS, SETTINGS)`.
`COMPARE=1` executes both directions of the row difference and fails on any difference.
Set both to `0` to print statements and unexecuted plans without running the link statements.
The `.psql` files always contain `EXPLAIN ANALYZE`, regardless of those switches.
Outputs include `readers.json`, `closure-measure.jsonl`, `closure-measure.md`, argument JSON, SQL, psql scripts, plan JSON and, when comparing, difference files.
The first token reader is named `token1` in filenames; variants identical to today's statement write no duplicate files.

The whole-read input accepts variants as objects with `name`, `from` and `to` SQL text.
For example, build an S2 array from the printed texts:

```sh
variant=S2
for part in out in; do
  cmp -s "$texts/today.$part.sql" "$texts/$variant.$part.sql" ||
    jq -n --arg name "$variant $part" --rawfile from "$texts/today.$part.sql" --rawfile to "$texts/$variant.$part.sql" \
      '{name: $name, from: $from, to: $to}'
done | jq -s . >"$texts/$variant.variants.json"
```

Use `held-in` instead of `in` for limited readers, or include both for a run containing both reader classes.
Include only differing statements that the run sends; an unfired variant fails the whole-read run.

## Name-cache overlay

The `.go.txt` payloads are not compiled as packages.
`refs_heads.go.txt` replaces `refs/heads.go` with the name-cache emulation; `api_references_measure_names_test.go.txt` adds the test-only initializer that connects it to the harness.
These are the files the tests call the m0-emulation overlay.
Generate the overlay on the build host, since its paths are absolute:

```sh
overlay=$(mktemp -d /tmp/references-overlay.XXXXXX)/overlay.json
bash internal/dispatch/api/testdata/references-measure/overlay.sh "$(git rev-parse --show-toplevel)" "$overlay"
```

The script locates the payloads beside itself and refuses an existing `references_measure_names_test.go` or a `refs/heads.go` whose SHA-256 differs from `86cf662142b60149a507844d46e354a33cbfab56500dd7578b76d42ba29295e9`.
A changed source needs a newly qualified payload, not removal of the guard.
Only `go test -overlay` applies this emulation; Bazel has no overlay.
The cache is process-wide and unbounded, keyed by excerpt kind, full text and origins; it is measurement tooling, not a production cache design.

Compile with the overlay, then run the fixture smoke:

```sh
go test -overlay "$overlay" -tags testhooks -count=1 -run '^$' ./internal/dispatch/api/
DISPATCH_TEST_DATABASE_URL='<isolated test server URL>' go test -overlay "$overlay" -tags testhooks -count=1 -v \
  -run '^TestReferencesMeasure(ReadsWhatTheRouteAnswers|PoolRefusesEveryWrite|NamesFromAFilledCacheAnswerAsTheRoute)$' ./internal/dispatch/api/
```

The smoke tests create fixture databases: use an isolated test server, never the production copy or the measurement clone's server.
Without the overlay, the name-cache test skips; with it, all three tests should pass.

## Whole-read profile

Write this JSON to an absolute path outside the checkout, substitute measured keys and origins, and choose an unused output prefix in an existing external directory:

```json
{
  "keys": ["KEY-1", "KEY-2"],
  "readers": [
    {"name": "shared-token", "caller": "shared-token"},
    {"name": "token", "caller": "token", "owner_from": "people.first_email",
     "scopes": ["person", "approve", "p0", "settings", "issue-create"], "projects": []}
  ],
  "reads": 10,
  "raised_bound": "5m",
  "origins": {"server": "<DISPATCH_SERVER_URL>", "served": [], "former": []},
  "build_commit": "",
  "variants": [],
  "emulate": {"list_form_scopes": false, "name_cache": false},
  "out": "<absolute external directory>/<run>"
}
```

`DISPATCH_REFS_MEASURE` enables the test and names that JSON; `DISPATCH_BENCH_DATABASE_URL` must name the clone.
Unknown JSON fields are refused.
`reads` defaults to 10, `raised_bound` to 5 minutes, and the raised bound must exceed today's 2 s.
`origins` contains the measured deployment's server URL, served origins and former origins; names depend on them.
`build_commit` changes only the ETag text, not the recorded checkout identity.

```sh
work=$(mktemp -d /tmp/references-profile.XXXXXX)
DISPATCH_REFS_MEASURE='<absolute external input JSON path>' DISPATCH_BENCH_DATABASE_URL='<clone URL>' \
  go test -tags testhooks -count=1 -timeout 0 -v -run '^TestReferencesMeasureWholeRead$' \
  -cpuprofile "$work/cpu.pprof" -o "$work/api.test" ./internal/dispatch/api/
go tool pprof -top -tagfocus 'stage=members' "$work/api.test" "$work/cpu.pprof"
```

For name-cache emulation, set `emulate.name_cache` to `true` and add `-overlay "$overlay"` to `go test`.
`emulate.list_form_scopes` independently enables list-form ask/message scope rewrites and refuses recognized loaders left unrewritten.
Put a generated variant array in `variants` to change link statements.
Use a separate process and output prefix for each emulation set.

The run creates `<out>.reads.jsonl`, `<out>.statements.jsonl`, `<out>.run.json` and `<out>.md`, refusing existing files.
It reads each key cold once with the first reader at the raised bound, then makes `reads` warm reads per reader at each bound.
Cold means first in the process; no cache is dropped, so only the first run on a fresh clone supplies its first-read rows.
Profile labels are `key`, `reader`, `bound` and `stage` (`gate`, `members`, `encode`, `etag`, `write`).
`-o` keeps the profile's test binary outside the checkout.
Times exclude HTTP, authentication and server startup; names and sorting are distinguished by profile functions, not separate wall-clock stages.
