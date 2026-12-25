# Final-head native behavior proof preparation

This directory prepares eight existing API behavior tests and thirteen separate code-mutation controls for the selected search head.
It reuses `../cb-totals/run.sh`, `../cb-totals/local-mutation.sh` and `../cb-totals/summarize.sh` unchanged.
`census.tsv` maps the required behaviors and controls to their assertions or an explicit missing prerequisite.
Nothing here is runtime-pass evidence.

## Selected source and missing prerequisites

The preparation read search head `cec62c7d00bba768f7f602e178f810bfc998d88e`.
The unchanged verification requires three witnesses that this head does not supply:

- The write deadline test must use an injected clock and an embedder that never answers, test one tick before and at the deadline, and prove all three writes answer while embedding remains unanswered.
  The existing similarly named test uses wall-clock timing and a cancellable five-second embedder.
- The queue control must make 2,000 writes through the head's drain with the term-queue drain stopped, then observe more than 500 rows.
  The nearby deep-queue test inserts 150 comments, drains normally and expects zero.
- The two past-time search rows must compare fixed known-match answers.
  The existing equality test collects its own reference dynamically and explicitly suppresses body comparisons for both search routes.

Those tests are not in `names.txt` and are not silently replaced by weaker tests.
The parent owns their repair and any new source-head selection.
`names.txt` contains all five prewarm tests, the missing-input refresh test, the document-removal test and the cross-project record test.

## Native method

The selected head declares 48 race shards, not the eight in the older verification example.
The shared runner queries every actual shard and uses the shard-deal test to identify which one owns each named test.
None of these eight names belongs to an explicit part target at the selected head.
No assertion, expectation, test source or deadline in the source tree is changed by this preparation.
The patches change production behavior only in the remote runner's temporary local mutation.
The mutations do not change server admission, schema boot, fixture writes or registry visibility, so this batch needs no separate bootstrap-isolation runner.

The shared summarizer requires each positive test's own `--- PASS` line in its dealt target and that target's success.
For each control, it requires the named test's own `--- FAIL` line and matching assertion output attributed to that top-level test by Go's RUN, CONT, NAME and PAUSE records.
The patterns name the assertion file and the behavioral failure; an unrelated failure is not a witness.
The refresh-error predicate intentionally matches the first assertion line because the PostgreSQL error can contain a newline before the assertion's final explanatory clause.
All controls also require remote review of their stored raw exit and restoration exit; restoration failure is an infrastructure/harness failure, never a caught control.
The shared mutation helper keeps the commit id, tree, commit object, binary diff, object pack, `raw.exit` and `restore.exit` under each control directory, without pushing the mutation.

## Parent preparation checks

Run these only after all writers stop.
They do not build or test Go.

```bash
MEASURE=/legion/scratch/tmp/measure-branch
SOURCE=/legion/scratch/tmp/ws-search-r5
PROOF=$MEASURE/scripts/search-measure/infra7302/cb-final-behaviors
bash -n "$PROOF/launch.sh"
bash -n "$PROOF/../cb-totals/run.sh" "$PROOF/../cb-totals/local-mutation.sh" "$PROOF/../cb-totals/summarize.sh"
(
  for patch in "$PROOF"/*.patch; do
    git -C "$SOURCE" apply --check "$patch" || exit
  done
)
```

For a new production head, point `SOURCE` at its checkout and repeat patch checks there.
Read `census.tsv` and the actual new test/part declarations before changing the selected names.
A successful patch check is not proof that a control compiles or reaches its assertion.
The parent must inspect the full diff and runtime artifacts.
No new parser tests or source-wording tests are added.

## Launch proposal, not authorization or an executed run

The proposed native envelope is 16 CPU, 48 GiB memory, 128 GiB work disk, with PostgreSQL at 1 CPU, 2 GiB memory and 2 GiB data disk.
Bazel plans within 36,864 MiB.
The runner is `build-nosandbox`, one-shot, owned by `engineering` in project `infra`.
The hard Job deadline remains 21,600 seconds.

Forecast: 20,700 seconds, 5 h 45 min, for one positive batch plus thirteen separately recompiled controls.
This is an inference from the supplied prior totals run, 585 seconds and 19.56 GiB peak, and prior create run, 1,458 seconds and 17.99 GiB peak.
Fourteen runs at the latter duration total 20,412 seconds; the proposal rounds up to 20,700 seconds.
The 48 GiB limit exceeds both supplied prior peaks, but this combined batch has not been measured.
At the deployment runner's documented list rates, 17 CPU and 50 GiB for 5.75 hours are about $4.77 before disk, I/O and any additional runner-container requests.
The rendered Job's own resource and cost annotations decide the final forecast.
The parent must record that forecast in the spend log before any launch and reconsider the batch if the rendered forecast exceeds the existing deadline.
A forecast above $50 or twelve hours needs the architect under A33; this preparation grants no new authority.

After the parent reviews, commits and pushes the measurement source, use its exact commit for `MEASURE_REF`.
Use the exact approved search commit for `HEAD_REF`.
The explicit runner digest below is the previously reviewed deployment runner recorded by the parent; review again if the file changed.
The dry run must be reviewed and server-admitted before the real command.

```bash
export LEGION_REMOTE_TEST=/opt/legion-remote-test/legion-remote-test.sh
export RUNNER_SHA256=509b7a522d7f2e63ac4f8ae71e3c9e0179fd04306599d50e55cf912a73c641f9
export MEASURE_REF="${APPROVED_PUSHED_MEASUREMENT_SHA:?Set the reviewed pushed measurement commit}"
export HEAD_REF=cec62c7d00bba768f7f602e178f810bfc998d88e
export EXPECT_SECS=20700
bash /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-final-behaviors/launch.sh --dry-run
```

Only after the forecast is recorded and the parent approves that exact rendered Job:

```bash
bash /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-final-behaviors/launch.sh
```

This proof remains a reachable subset when run at the selected head.
It cannot make `cb-keyword-upkeep` or `cb-create-steps` wholly pass while the listed behavior prerequisites or their measurement parts are missing.

## Existing analyzer route

Use the existing exact-head native CI evidence for these commands, not a new database runner:

```bash
bazel test --config=ci //packages/envoy:code_rules_vet
bazel test --config=ci //packages/envoy/internal/lint/searchitemswriters:searchitemswriters_test
bazel test --config=ci //packages/envoy/internal/lint/searchlabel:searchlabel_test
```

The analyzers' planted `analysistest` inputs remain their controls.
The one exact-head checks read during preparation returned aggregate `ci` failure at run `51829012061`, with `merge-window` and `private-names` successful.
It did not expose per-target analyzer results, so none is claimed passing or pending here.
The parent must use that run's per-target evidence to decide their status; this worker neither reran nor polled CI.
