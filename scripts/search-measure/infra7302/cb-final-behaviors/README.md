# Final-head native behavior proof preparation

This directory prepares eleven existing API behavior tests and eighteen separate code-mutation controls for the final search head.
It extends `../cb-totals/run.sh` and reuses the existing `../cb-totals/local-mutation.sh` and `../cb-totals/summarize.sh`.
`census.tsv` maps the required behaviors and controls to their assertions and pending evidence.
Nothing here is runtime-pass evidence.

## Repaired source and pending bindings

The source readings are from the working copy at `/legion/scratch/tmp/ws-search-r5`, over `cec62c7d00bba768f7f602e178f810bfc998d88e`.
That commit alone does not contain the three repaired witnesses.
The parent must commit the integrated source, bind every native run to its full final SHA, and repeat source, patch and shard-deal checks there.
Source repair is not runtime proof.

`names.txt` preserves the original eight names and adds these unchanged test names:

- `TestOnePassDrainsAQueueDeeperThanOneBatch`: 2,000 separate committed comment writes; the real keyword-worker drain; an incremental term refresh; whole-table queue counts bounded by 500 before the retained zero-backlog and full-rebuild checks.
  `term-queue-drain-stopped.patch` prevents only the incremental term-queue deletion.
  Its required failure reports 2,000 retained rows, not an earlier setup or worker error.

- `TestAWritesRelatedCheckAnswersByKeywordsAtItsDeadlineWhileTheEmbedderIsLate`: issue create, ask create and new ask block each run on an injected clock.
  Both provider calls stay held while the test checks one tick before 200 ms and waits for the keyword response at exactly 200 ms.
  The response, committed state and `related_checks` assertions run before provider release.
  The two controls replace the short meaning wait with the meaning allowance, or join the held embedding before the handler answers.
  Both require the issue-create receive's own labelled failure; a generic timeout, compile error or refusal does not count.
  The join control targets the prestarted issue/ask embedding, not the new-block path.

- `TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen`: both `/api/v1/search` and `/api/v1/search/results` compare fixed kind, identity, order, full float64 rank and snippet for four query cases, four callers and a cut token, before and after later writes.
  The known-match control empties nonempty fixed answers while retaining separately declared fixture matches.
  The live-comment control changes only the body supplied to the past-time headline stage.
  Both controls require their specific own assertion, not an HTTP refusal or an unrelated comparison failure.

### Current-base fixed-answer capture

The retained rank `0.0014903130101375892` and snippets come from test blob `8d3a8f5e5458138c36f3abe6cfe87192b7cc3f5f` at `5390a9c0462b014b5304aea5955a1bf0d4a24de6`, whose capture used base `822822ab72a30bb428c28b28f91d015550f136ef`.
They have not been validated against current production base `5642750f9ce7a0e3aa77277f7024b2687357fdd9`.
The capture source is pinned at `1fb8528795c2a4e3879dfe9a9d5228b622c83f84`.
Run that current-base capture and inspect its records before any final-head as-of proof.
Its pin is not runtime evidence; the native capture remains required before accepting the literals:

1. Make a capture revision on the current production base with only the repaired `packages/envoy/internal/dispatch/api/as_of_equality_test.go` copied from the integrated final source.
   Restore the base-compatible `asOfWrite(t *testing.T, ...)` signature; copy no production source.
   Record the full capture commit/tree and its one-file diff against the base.
2. Log the actual response before `checkSearchAtCut` asserts it, without changing expected values.
   Each record must bind the production-base SHA, repaired-fixture SHA, retained-literal SHA/base, route, target, phase, caller/login, cut, status, headers, raw body and fixture identity map.
   Use the existing named-test runner without controls on the pinned capture revision, with the separate `../cb-asof-base/names.txt` input, in the external native runner.
3. Retain and read all 80 records: two routes × four queries × five callers × two phases.
   Compare generated identities through the fixture map.
   Preserve full rank precision and the two trailing spaces in the resolved ask's snippet.
   A mismatch remains a failure and leaves its actual response available.
   Change literals only from observed current-base responses, then require separate final-head positive and control evidence.

## Native method

The shared runner queries the current race-shard universe and its configured arguments, then requires the same binary's successful native declaration/partition census.
No shard count or another head's census is an execution input.
The source declarations keep these eleven names in the ordinary race binary; the final-head identity check must confirm none belongs to an explicit part target or the no-database exclusions.
No assertion, expectation, test source or deadline is changed by this manifest integration.
Seventeen patches change production behavior only in the remote runner's temporary local mutation.
The known-match control alone changes the temporary test's fixed-answer value; it leaves all assertions and separately declared known matches intact.
The mutations leave admission, schema boot, fixture writes and registry visibility unchanged by source inspection; native assertion reachability remains unproved.

The shared summarizer requires each positive test's own RUN and PASS exactly once, its authentic single membership entry, its successful dealt owning target and no selected-root or subtest skip.
For each patch, the runner selects only the tests named for that patch in the supplied controls file and requires each to belong to the supplied names file.
It runs the mutation through the existing local-mutation helper only on targets owning affected roots.
Each owning target receives its own exact anchored whole-root `-test.skip` complement of native membership, including the target's original exclusions.
Declared inclusions remain in effect; roots outside the target's effective declared selection are refused.
No caller `-test.run` or TESTBRIDGE inclusion is passed, so the normal wrapper retains modulo ownership and writes real `declared-tests.txt` and `shard-tests.txt`.
Those lists describe declaration and membership, not observed completion.
The summarizer requires the named test's own `--- FAIL` line and matching assertion output attributed to that top-level test by Go's RUN, CONT, NAME and PAUSE records.
The patterns name the assertion file and behavioral failure, or the exact as-of continuation assertion; an unrelated failure is not a witness.
The refresh-error predicate intentionally matches the first assertion line because the PostgreSQL error can contain a newline before the assertion's final explanatory clause.
The queue predicate requires exactly 2,000 retained rows at the 500-row bound assertion.
The deadline predicates require the source-attributed `testwait` failure at the keyword-response receive, with the injected clock frozen at 200 ms.
They intentionally do not accept an earlier embedding-start, clock-arm or keyword-statement wait failure.
Their elapsed diagnostic wait is the existing test-binary give-up rule, not a permitted extension of the write deadline.
The as-of predicates match continuation lines because `checkSearchAtCut` reports its route/caller/target/phase on the preceding line.
The summarizer attributes these lines to the top-level test, not to individual routes.
The parent must inspect the raw log and require each as-of control's assertion on both route subtests; the live-comment failures must be in the after-later-writes phases.
All controls require a retained nonzero `raw.exit` and zero `restore.exit`; a missing or failed restore stops later controls.
The shared mutation helper keeps the commit id, tree, commit object, binary diff, object pack and both exit files under each control directory, without pushing the mutation.
After each successful restore, the runner verifies the checkout's HEAD and tracked source against the pinned head, then runs the same affected tests under a distinct `restored-<patch-stem>` step.
Each step retains its actual executed-target `targets.txt` separately from the queried universe and deal.
Every target command retains exact argv, BEP, raw log, raw exit and collection receipt under `<step>/<target>/command/`.
All BEP-referenced XML, case-cap records, inner/default logs and service-start/PostgreSQL metadata are retained alongside the target log; unavailable bytes are explicit and fail collection.
Its `names.txt` contains the selected subset; `restored-proofs/<step>/` links that run and the retained deal outputs into a separate summary view with no controls.
The summarizer checks each restored test in its exact dealt shard and requires raw command and collection success; unexecuted targets have no verdict.
The runner additionally requires the test's own RUN in its PASS log, rejects selected-test and subtest skips, and checks source identity again after the restored run.
`<step>-identity.log`, `<step>-proof.log` and the per-restored summary retain that evidence.
The final summary preserves the initial positive/control verdict and appends a mutation-exit/restored-proof table and combined verdict.
A failed initial positive, control, raw-exit check or restored proof cannot become a combined pass.
Both-route as-of assertion coverage and live-comment after-later-writes attribution still require the parent's raw-log review; the summarizer does not establish them.

## Parent preparation checks

Run these only after all writers stop.
They do not build or test Go.

```bash
MEASURE=/legion/scratch/tmp/measure-branch
SOURCE=/legion/scratch/tmp/ws-search-r5
PROOF=$MEASURE/scripts/search-measure/infra7302/cb-final-behaviors
bash -n "$PROOF/launch.sh"
bash -n "$PROOF/../cb-totals/run.sh" "$PROOF/../cb-totals/local-mutation.sh" "$PROOF/../cb-totals/summarize.sh"
NATIVE_WRAPPER_ROOT="$SOURCE" python3 -B "$PROOF/../cb-totals/summarize_test.py" -v
python3 -B "$PROOF/../cb-degraded/tests/verify-rows_test.py" -v
bash "$SOURCE/bazel/go/wrapper.test.sh"
(
  for patch in "$PROOF"/*.patch; do
    git -C "$SOURCE" apply --check "$patch" || exit
  done
)
```

At the integrated final head, point `SOURCE` at its checkout and repeat patch checks there.
Confirm eleven unique central names, eighteen distinct central patch rows with five tab-separated fields each, each control's test present in `names.txt`, and each referenced central patch present beside `controls.tsv`.
The five group names files must form exactly the central names union, without duplicates.
After removing only the `../../` patch prefix, the group control rows must form exactly the central controls union, without duplicates or other field changes.
Resolve every group patch path to its original central patch and require every control test to belong to its group's names.
Preserve the original eight names and thirteen control rows as well as the full central eleven-name/eighteen-control manifests.
Read `census.tsv` and the actual final test/part declarations before accepting native evidence.
The central census is retained unchanged; its old two-batch/19-invocation arithmetic does not describe the groups and restored runs below.
A successful patch check is not proof that a control compiles or reaches its assertion.
The parent must inspect the full diff and runtime artifacts.
The shared offline fixture exercises native ownership selection, the real wrapper seam and collector refusal paths without a database or Go build.

## Test-specific groups and forecast inputs

The committed inputs are under `groups/cb-final-behaviors-<group>/`.
They partition all eleven central names and eighteen controls.
Group control rows retain every heading, description, test and expected-failure predicate; only the patch path gains `../../` to reference the original central patch.
No patch is copied.

| Group | Positive names | Central controls | Mutation invocations | Restored invocations | Positive + mutation + restored | With one deal invocation |
| --- | ---: | --- | ---: | ---: | ---: | ---: |
| `prewarm` | 3: starts, larger graph, metrics | (a), (b), both (c), (g) | 5 | 5 | 11 | 12 |
| `cold` | 2: cold walk, worst record | (d), (e), (f), (h) | 4 | 4 | 9 | 10 |
| `refresh` | 3: missing inputs, document removal, deep queue | missing-input error, repeated outcome, term drain | 3 | 3 | 7 | 8 |
| `writes` | 2: cross-project record, write deadline | removed leg, fallback leg, meaning allowance, handler join | 4 | 4 | 9 | 10 |
| `asof` | 1: fixed answers on both routes | empty fixed answer, live comment | 2 | 2 | 5 | 6 |
| Total | 11 | 18 independent controls | 18 | 18 | 41 | 46 |

Each group has one initial positive invocation over all its names.
Each of its controls currently selects one test, and each restored invocation selects that same test.
The document-removal and worst-record tests remain in their groups' initial positives even though no independent patch names them.
Across the five groups, the inputs select 11 initial-positive test occurrences, 18 mutation occurrences and 18 restored-positive occurrences: 47 top-level test occurrences, before their subtests.
The initial positive step uses one Bazel command per distinct owning target, between one and the group's name count.
Each control and restoration currently requests one root and therefore one target command.
Across the five groups this is 41–47 named-target commands plus five deal commands, or 46–52 Bazel test commands.
The exact count comes from the current binary's census and each step's executed-target manifest, not the universe size.

The native envelope remains 16 CPU, 48 GiB memory and 128 GiB work disk, with PostgreSQL at 1 CPU, 2 GiB memory and 2 GiB data disk.
Bazel plans within 36,864 MiB.
The runner is `build-nosandbox`, one-shot, owned by `engineering` in project `infra`.
The hard Job deadline remains 21,600 seconds.

The supplied prior totals run was 585 seconds and 19.56 GiB peak; the prior create run was 1,458 seconds and 17.99 GiB peak.
Those are supplied prior observations, not measurements of these test-specific groups, their restored positives or their peak memory.
The 1,458-second per-invocation estimate is an input for the parent to assess, not a launch forecast.
Do not reuse the old `EXPECT_SECS=20700`, the full-manifest invocation or the old two-batch split.
The frozen-clock controls can wait until the existing test-binary give-up point.
Retained refresh and as-of steps include the 2,000-write fixture and fixed-answer test, but ran duplicate copies across 48 targets and failed their ownership proofs.
Those durations are not repaired-selection timings or successful proof evidence.

A per-group forecast must include checkout and sidecar setup, pinned Bazel downloads, Bun installation, the universe query, configured-argument query, native deal and initial cold race-binary build.
Each separate Job starts with its own work directory and Bazel cache.
Do not assume a warm build or price setup as another fixed-duration named-test invocation.
Each mutation and each restore can require a rebuild; include both, plus log/BEP collection and per-restored summarization, without changing the resource envelope or deadline.
There are 18 local-mutation helper calls and 18 source-identity checks before restored runs; the proof checks source identity again after each restored run.
The five final group summaries and eighteen restored summaries are local shell work, not additional Bazel test invocations.
Selection refusal, source-identity checks, per-target Bazel startup/analysis, every referenced-output copy and every restored/final proof must be included in the forecast.
Per-target commands are serialized within a step; reduced target copies do not justify dividing old elapsed times by the old shard count.

The separate current-base capture uses the pinned capture source, one name and no controls.
It adds one deal and one positive invocation, plus its own setup, shard query and cold race build.
The capture requests one owning target and one deal target, for two Bazel test commands; its 80 response records are not runner invocations.
Together, capture and the five groups require six runner executions and 48–54 Bazel test commands, depending on how the current census assigns each group's positive roots.
These are complete-work command counts, not elapsed-time forecasts; each Job is cold and every mutation and restoration can rebuild.
Capture must precede final-head as-of proof and does not replace the final-head positive or either control.

## Explicit group launcher

`launch.sh` requires one of `prewarm`, `cold`, `refresh`, `writes` or `asof`, followed optionally by `--dry-run`.
It maps the names file, controls file, artifact directory, local output log and title to that group.
The group directory basename gives the shared runner its distinct `/work/out/cb-final-behaviors-<group>` directory.
The launcher requires the reviewed deployment-runner digest, full pushed measurement SHA, full final source SHA and a fresh group-specific `EXPECT_SECS`.
Its digest check, 21,600-second forecast guard, deadline and resource requests remain unchanged.

After recording the per-Job duration/cost forecast and binding those inputs, the parent can render a group with:

```bash
bash scripts/search-measure/infra7302/cb-final-behaviors/launch.sh prewarm --dry-run
```

Only after reviewing and approving that exact rendered Job can the parent use the same group command without `--dry-run`.
Repeat separately for each approved group; no launcher call here was executed.
A forecast above $50 or twelve hours still needs the architect under A33.
This preparation grants no launch authority and records no launch.

Even successful native behavior proofs do not establish whole `cb-keyword-upkeep` or `cb-create-steps` acceptance.
The analyzer, ten-times, seed/load/backlog/timing and other measurement requirements in `census.tsv` remain separate.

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
