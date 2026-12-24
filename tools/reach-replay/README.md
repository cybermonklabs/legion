# reach-replay

How many tests of CI's test population a one-file change makes Bazel run again, as a merge group's
`bazel test --config=ci` decides it from its test cache. `reuse.sh` runs in a build machine with
enough memory for the whole population (it was sized at 32 CPUs and 96 GiB); `count.py` reads the
runs' build event files and judges them.

## Inputs

Environment variables of `reuse.sh`:

| Variable | Meaning |
| --- | --- |
| `COMMITS` | The bases, as space-separated `label=sha` pairs. Each sha is a full 40-character commit id, each label is unique (`[A-Za-z0-9._-]+`). |
| `EDITS` | A file with one repository path per line, blank lines ignored. Each path gets one edit at each base. |
| `JOB_NAME` | The name of the run. In a Kubernetes Job it is the Job's name, which the cluster makes from the manifest's `metadata.generateName` (a fixed `metadata.name` is refused), so the pod reads it from its `job-name` label through the downward API. Every edit and the positive control carry it, so no cache holds their results from an earlier run. |
| `CHECK` | `1` for the cheap check below. |
| `OUTPUT` | Optional: a `gcloud storage` prefix that each output file is copied to as it is written. Without it, the output stays in the files and the log. |
| `SCRATCH` | Optional, default `/scratch`: `$SCRATCH/src` must be a git repository whose `origin` serves the bases (`git fetch --depth=1 origin <sha>`); output goes to `$SCRATCH/out`. |

`reuse.sh` and `count.py` sit in one directory outside `$SCRATCH/src`, since each base's checkout
rewrites that tree. `bazel`, `git` and `python3` are on `PATH`; `gcloud` only with `OUTPUT`. The
script adds `startup --host_jvm_args=-Xmx24g`, a repository cache under `$SCRATCH` and `--jobs=48`
to `$HOME/.bazelrc`.

## Method, for each base

1. Check out the base, and ask the population query: the expression that
   `.github/scripts/ci-targets/targets.py`'s `population()` builds over `//...` at that base (its
   `query_xml` is replaced so that nothing runs but the capture). That is every test without the
   held inner tests, the `ci-step` tests and the rig's executables, with no route's exclusions
   (`left_out`), and never only the tests whose graph reaches the edited file.
2. List external tags with `let p = (<population>) in attr(tags, "\bexternal\b", $p)`. Use
   `bazel cquery --config=ci` on the selected labels to identify targets whose configured
   graph has `IncompatiblePlatformProvider`. Keep a separate list of those targets. Every test
   phase uses the remaining population and its external subset. External tests run whether or
   not there is an edit.
3. `base`: `bazel test --config=ci --run_under="$SCRATCH/reach-replay-noop" --keep_going` over the population.
   Each test builds as for a real run, but the wrapper does not run the test body.
   When Bazel sets `TEST_SHARD_STATUS_FILE`, the wrapper touches that file so Bazel accepts the shard result.
4. `base-again`: the same command on the unchanged tree.
5. For edit `NN` of `EDITS`: make the edit, run (`eNN`), revert it with `git checkout`, run again
   (`rNN`).
6. `positive`: append `test:ci --test_env=REACH_REPLAY_NONCE=<JOB_NAME>` to `.bazelrc`, run, revert.

A count is the number of tests a run did not serve from a cache (the BEP marks the result neither
`cachedLocally` nor `cachedRemotely`), split into cacheable and external.

### Edits

Each edit appends a change that names `JOB_NAME` and that the file's compiler keeps. A Go linker and
a JavaScript bundler drop code that nothing reaches, so those edits run code at load time.

| Files | Appended |
| --- | --- |
| `*.go` | `var reachReplayNonce string` and `func init() { reachReplayNonce = "<name>" }` |
| `*.ts`, `*.tsx`, `*.mts`, `*.cts`, `*.js`, `*.jsx`, `*.mjs`, `*.cjs` | `Reflect.set(globalThis, "reachReplayNonce", "<name>");` |
| `*.d.ts`, `*.d.mts`, `*.d.cts` | `declare const reachReplayNonce: "<name>";` |
| `*.lean` | `def reachReplayNonce : String := "<name>"` |
| `*.py`, `*.bzl`, `*.star`, `BUILD`, `BUILD.bazel`, `*.BUILD`, `MODULE.bazel`, `*.MODULE.bazel`, `WORKSPACE`, `WORKSPACE.bazel` | `_REACH_REPLAY_NONCE = "<name>"` |
| `*.json`, `*.har` (a top-level object) | the first key `"reachReplayNonce": "<name>"` |
| `*.jsonl` | the line `{"reachReplayNonce": "<name>"}` |
| `*.sql` | `-- reach-replay nonce <name>` |
| `*.sh`, `*.bash`, `*.yaml`, `*.yml`, `*.toml`, `*.jq`, `*.txt`, `.bazelrc`, `*.bazelrc`, `*.cfg`, `*.ini`, `*.conf`, `Dockerfile`, `*.Dockerfile`, `*.dockerfile`, `Makefile`, `*.mk`, `.gitignore` | `# reach-replay nonce <name>` |
| `*.md`, `*.html`, `*.htm`, `*.xml`, `*.svg` | `<!-- reach-replay nonce <name> -->` |

A path that is not a tracked regular file at the base, a file of another kind, and an edit that
changes nothing are not run; their result is UNKNOWN with that reason. A comment in `.bazelrc` sets
no option: the positive control is what an option line reruns.

## Controls and the UNKNOWN rule

A full-population count requires every control of its base and edit to hold. The summary verdict
is otherwise `UNKNOWN: <reasons>`; any numbers beside it cover only labels with observed results.

The base is UNKNOWN, and with it every edit of the base, when:

- the checkout fails, the population query fails, or the population is empty;
- the external query fails, or the external list is empty or contains labels outside the population;
- the platform compatibility census fails, or a selected label has no unambiguous classification;
- the `base`, `base-again` or `positive` run cannot be counted (see below);
- `base-again` reruns a cacheable test that had a result in `base`: a key that changes with no change
  would add that test to every edit's count and to its revert's alike;
- any base phase lacks a selected label, reports a result outside the population, or serves an
  external label from cache; the summary lists the labels;
- the positive control falls short: its run must rerun every cacheable test of the population
  (population less external). The reason splits the shortfall into tests served from the cache and
  tests with no result, such as tests that do not build.

An edit is UNKNOWN, besides its base's reasons, when:

- it was not made (reason as above);
- its run or its revert's run cannot be counted;
- its run or its revert lacks a selected label, reports a result outside the population, or serves
  an external label from cache;
- the revert control fails: the revert's run must rerun exactly the cacheable tests the edit's run
  did, since Bazel's local action cache keeps one key per test, the last one run.

A run cannot be counted when its BEP file is missing or cut off, holds no `buildFinished` event,
ends with a Bazel exit code other than `SUCCESS`, `BUILD_FAILURE` or `TESTS_FAILED`, or holds no
`testResult`. Its count file then holds one `UNKNOWN:` line.
If a run is readable but the selected and observed label sets differ, or an external label was
cached, the count file prints `UNKNOWN` and names the affected labels instead of printing a count.

## Outputs

Under `$SCRATCH/out`, for each base label:

| File | Content |
| --- | --- |
| `<label>-status.txt` | `sha`, `checkout`, `population_exit`, `external_exit`, and `compatibility_exit` lines |
| `<label>-population.query`, `.err`, `<label>-unconfigured.txt` | initial selection query, stderr and labels before platform analysis |
| `<label>-external.query`, `.err`, `<label>-external-unconfigured.txt` | initial external tag query, stderr and labels |
| `<label>-compatibility.query`, `.err`, `.tsv` | configured query, stderr and each target's compatibility classification |
| `<label>-population.txt`, `<label>-external.txt` | compatible labels and the compatible external subset used by the replay |
| `<label>-incompatible.txt`, `<label>-compatibility-counts.txt` | incompatible labels and the counts of both classes |
| `<label>-<phase>.bep.json`, `.log`, `.count.txt` | each run's BEP, Bazel's output and its count, for the phases `base`, `base-again`, `eNN`, `rNN` and `positive` |
| `<label>-edits.tsv` | `NN`, path, and `applied` or why the edit was not made |
| `<label>-phases.tsv` | phase, Bazel exit code and elapsed Bazel wall seconds (includes building; no test bodies) |
| `<label>-summary.txt` | `count.py summary`'s output |

A count file starts `given <n> results <n> no-result <n>`, `run <n>: cacheable <n> (public <n>),
external <n>`, `cached <n>` and the statuses, then lists the labels that ran (cacheable, then
external) and the given labels with no result. Public labels are those not ending `_inner`, `_run`
or `_service`.

The log (stdout) shows each step as it runs. At the end it prints every count file, every summary,
then each summary's `BASE` and `RESULT` lines again, and last `== <time> done`:

```
BASE <label> <sha> population=<n> external=<n> cacheable=<n> built=<n> positive=<n>/<n> unchanged-rerun=<n> verdict=OK|UNKNOWN: <reasons>
RESULT <label> <sha> <path> cacheable=<n> public=<n> external=<n> revert=<n> verdict=<cacheable count>|UNKNOWN: <reasons>
```

A summary then lists the base's external tests and the labels behind each UNKNOWN reason.

## Cheap check

`CHECK=1` runs no build and no query. For each base it checks out the commit, prints the versions
of bash, git, python3, bazel (the client prints the version the base's `.bazelversion` pins and
starts no server) and gcloud, the CPUs, the memory limit and the free disk, prints the population
query, makes and reverts each edit, and prints one line:

```
RESULT CHECK <label> <sha> checkout=ok bazel=<version> population-rule=ok|failed edits=<made>/<listed>
```

## What the count does not see

The replay's command carries none of the inputs that only CI's legs give a test, so a change whose
reruns come through them is not measured here: `bazel/sh/test-path.sh` (replaced by the replay
wrapper), the option lines a leg writes into its frozen runtime bazelrc (the `LEGION_SERVICE_*`
identities and the stamp lines), `LEGION_RUNNER_TOOLS`, the sandbox options setup-bazel adds, and a
file a CI run executes.

## Tests

`python3 tools/reach-replay/count_test.py` checks that `count.py` reproduces
`testdata/count-sample.txt` from `testdata/bep-sample.json` (with a `buildFinished` event added), and
that each UNKNOWN rule above trips on a run made to break it.
