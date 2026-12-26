# Production web output parity

This directory prepares one bounded comparison of the independently replayed production Bun wrapper and the image tree derived from the route-budget producer.
It does not replay CI selection, alter production sources, publish a build, or establish CI sandbox, scheduling, timing, storage, or merge equivalence.
The parent reviews the sealed input, duration/cost forecast, and server dry run before the one invocation.

## Identities and inputs

- `C` is the locally committed integrated candidate; `T` is its complete Git tree.
- `B` is the reviewed CI comparison base.
- `M` is the committed measurement revision holding exactly these five harness files.
- `R` is the pushed commit supplied as the deployment runner's `--ref`.
  It can be a pushed base commit or a measurement commit; it need not contain the harness.
- The parent supplies the deployment runner path and its reviewed SHA-256, the input object URI, owner/project labels, and forecast inputs.
  No deployment bucket, account, endpoint, or credential is stored in these files.

`R` and `C` must have identical presence and bytes for `.github/ci-images.yaml`, `.bun-version`, `go.work`, and `.bazelversion`.
This proof requires `.github/ci-images.yaml` absent on both.
A measurement branch that retains that file cannot serve as `R` merely because it holds the harness.
The source object pack carries `C`, `B`, their complete trees/blobs, and their raw commit/tree/listing records; parent histories are deliberately absent and both commits are marked shallow boundaries.
Missing local source objects fail preparation instead of fetching new bytes silently.
No source archive or overlay is installed over either production bundle's source tree.

`prepare` requires all five local harness files to equal their blobs at `M`.
It writes `seal.json`, canonical file checksums, `SHA256SUMS`, the source object pack, raw source identities, and a deterministic gzip tarball.
`stage` uploads create-only, reads generation/size, reads back that generation, and binds the read-back SHA-256.
The existing runner fetches that generation and verifies the input hash before executing the command.
The command extracts the pinned input and checks its actual `SHA256SUMS`, then reconstructs a clean candidate checkout with `git init`, `git index-pack --stdin`, shallow boundaries, and `git checkout --detach C`.
`materialize` repeats the exact member checks, source pin checks, raw commit/tree/listing comparisons, runner-HEAD check, and bootstrap comparison before `job.sh` starts.

## Parent-only local checks

Run after all writers stop, under the parent's existing pod lock.
These commands do not run Bazel, Bun, cloud clients, or the deployment runner.
The fixture process makes only private temporary Git repositories and owned temporary directories.

```bash
P=/absolute/path/to/measurement/scripts/search-measure/infra7302/web-parity
C_SOURCE=/absolute/path/to/sealed-candidate-checkout
bash -n "$P/job.sh"
PYTHONDONTWRITEBYTECODE=1 python3 -c 'import ast,pathlib,sys; [ast.parse((pathlib.Path(sys.argv[1])/n).read_text(), filename=n) for n in ("launch.py","proof.py","local_checks.py")]' "$P"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" --help
PYTHONDONTWRITEBYTECODE=1 python3 "$P/proof.py" --help
PYTHONDONTWRITEBYTECODE=1 python3 "$P/local_checks.py" --helper "$C_SOURCE/packages/dispatch/web-dist.bzl"
```

The fixtures execute the actual shell extracted from the supplied helper using Python's parser, not a rewritten packaging loop.
A valid fixture contains a root dotfile, nested asset, source map, compressed asset, notice, and symlink; the destination must contain all nonmetadata bytes and no symlink.
Missing metadata and additional hidden metadata must return nonzero before creating a destination.
The comparator controls include a same-length hidden-file byte mutation, missing compressed file, changed notice extraction, derived symlink, and extra hidden route metadata.
Other controls refuse action argv/environment/input drift, malformed input pins, changed runner digest, changed local payload, changed reviewed Job, and bootstrap presence/bytes drift.
BEP fixtures reject missing, duplicate, or failed summaries, preventing a filtered-out target from becoming a pass.
The command stub checks the actual runner argv and preserves its nonzero exit; it calls no deployment binary.

No fixture run or parser check is claimed by the source-preparation handoff.

## Seal, stage, render, and invoke

The parent commits and makes `M` reachable, seals `C/T` locally without first pushing counts, selects a pushed bootstrap-compatible `R`, and records `B` from the intended CI comparison.
Supply live values through the environment; the commands below refuse missing values rather than choosing deployment identifiers.
`PACK` must be a nonexistent directory in a fresh parent-owned `mktemp -d` directory.
`EXPECTED_USERNS_EXIT` is `0` or `1`, reviewed from the existing route's observed environment.
Expected `1` retains Bazel's default strategy exactly; expected `0` installs the candidate's sandbox rc.
An observed exit different from the sealed value refuses the run.

```bash
: "${P:?}" "${C_SOURCE:?}" "${M_SOURCE:?}" "${R_SOURCE:?}"
: "${C:?}" "${T:?}" "${B:?}" "${M:?}" "${R:?}"
: "${RUNNER:?}" "${RUNNER_SHA256:?}" "${PACK:?}" "${PARITY_INPUT_URI:?}"
: "${EXPECTED_USERNS_EXIT:?}" "${PARITY_CLASS:?}" "${PARITY_OWNER:?}" "${PARITY_PROJECT:?}" "${EXPECT_SECS:?}"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" prepare \
  --source "$C_SOURCE" --measurement-repo "$M_SOURCE" --runner-repo "$R_SOURCE" \
  --candidate "$C" --tree "$T" --base "$B" --measurement "$M" --runner-ref "$R" \
  --base-kind pull-request --registry-mode head --expected-userns-exit "$EXPECTED_USERNS_EXIT" \
  --runner "$RUNNER" --runner-sha256 "$RUNNER_SHA256" --destination "$PACK"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" stage \
  --prepared "$PACK/prepared.json" --uri "$PARITY_INPUT_URI"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" invoke dry-run \
  --runner "$RUNNER" --binding "$PACK/binding.json" --log "$PACK/dry-run.log" \
  --runner-class "$PARITY_CLASS" --owner "$PARITY_OWNER" --project "$PARITY_PROJECT" \
  --expect-secs "$EXPECT_SECS"
```

The runner's dry run performs its existing server admission dry run and writes `$PACK/dry-run.job.json`.
Review that rendered Job, its runner/input bindings and complete command, and its resource/cost annotations.
The launch wrapper retains the unchanged route resource envelope: one-shot, requests equal limits, 32 CPUs, 96 GiB memory, 400 GiB work disk, a 21,600-second safety deadline, and `/work/out` artifacts.
The reviewed expected duration is a required positive input no larger than that deadline; it is not inferred from the deadline.
Deployment runner class, optional namespace, owner, and project labels are supplied by the parent as flags, not stored as repository constants.
Use the same optional `--namespace "$PARITY_NAMESPACE"` flag on dry-run and run when the deployment requires a nondefault namespace.
The parent selects the approved native class; the flag's existence grants no choice of another execution route.

After recording the reviewed forecast and rendered Job hashes, invoke once:

```bash
: "${FORECAST_FILE:?}" "${FORECAST_SHA256:?}" "${REVIEWED_JOB_SHA256:?}"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" invoke run \
  --runner "$RUNNER" --binding "$PACK/binding.json" --log "$PACK/run.log" \
  --runner-class "$PARITY_CLASS" --owner "$PARITY_OWNER" --project "$PARITY_PROJECT" \
  --expect-secs "$EXPECT_SECS" --forecast "$FORECAST_FILE" \
  --forecast-sha256 "$FORECAST_SHA256" --reviewed-job-sha256 "$REVIEWED_JOB_SHA256"
```

The wrapper requires the prior successful dry-run record, unchanged input/runner/owner/project/duration/Job bytes, and forecast digest.
It creates an exclusive `run.started.json` marker before calling the deployment runner and refuses a second call using that packet.
It does not automatically retry.
A runner failure, missing artifact, action-shape refusal, or comparison mismatch is not permission to launch another invocation.
The parent judges the actual remote exit and retained artifacts before any counts push.

## Command and output contract

`job.sh` uses the candidate's own setup-bazel home configuration, pinned tool-fetch helper, pinned Bazel/Bazelisk rows, host Go setup, and change-base staging.
It uses a fresh HOME and records exactly which user-namespace branch ran.
It adds no shared remote-cache credential or endpoint; the proof explicitly disables remote cache/execution and uploads no local action result.
Repository/download caches remain the source setup's content-addressed caches.
The parent must include cold downloads in its forecast.
No Docker or database is needed by the named targets, so no isolated test Docker is started.

The shared Bazel flags include `--config=ci`, `--jobs=32`, 32 local CPU slots, 49,152 MB local action-memory budget, complete output download, source/base registry metadata, and source commit metadata.
The test command preserves `--test_timeout=60,300,900,4200`, runs at most four local tests, refuses a nonzero Bazel exit, and requires exactly one `PASSED` BEP summary for each named test.

- Build only: `//packages/dispatch:route_budget_web_dist`, `//packages/dispatch:envoy_image_web_dist`, and `//packages/envoy:smoke_web_notice`.
  `smoke_web_notice` is a notice-extraction genrule, not a test.
- Build and test: `//packages/dispatch:route_budget_test`, `//:gazelle_test`, and `//scripts:bun_test_semantic_line_breaks_guides`.
- Query only: the one route `BunBuild` action, each output path, and Bazel's execution root.

The action parser requires the inspected 16-argument wrapper shape, exactly one route action/output tree, declared wrapper/tool/install/listing inputs, empty script/overlay fields, and exactly `DISPATCH_BUILD=bazel` plus `PATH=/usr/bin:/bin`.
It refuses test hooks, extra environment, different argv, param files, or absent inputs.
The independent invocation retains argv entries 0–9 except for the script field (`build:web`) and a new execution-root-relative output; it drops the command branch's six manifest arguments.
This is the original wrapper's independent `bun --bun run build:web` path, not a copy of the derived or route tree.
It records the pinned Bun/wrapper/publisher/install/listing hashes and publisher sibling files, plus the sorted source listing and per-source hashes.
It checks that listed paths belong to `C` and that tracked source bytes remain unchanged.

Let `O` be the independent original output, `D` the derived image output, and `R` the route output.
The comparator walks hidden paths, sorts regular-file relative paths as bytes, records file sizes and SHA-256 values, and then actually compares every matching file in 1 MiB chunks.
It requires `paths(O) == paths(D)` and `paths(R) == paths(D) union {".vite/manifest.json"}`.
It requires byte equality for all `O/D` and `D/R` files, exactly one regular route manifest in `.vite`, no derived `.vite` entry or symlink, and notice equality with the genrule output.
Maps, compressed files, hidden files, and notices have no exclusions.
Nonregular entries are inventoried; special entries, unreadable/disappearing entries, and directory cycles fail.

Artifacts under `/work/out` include:

- `seal.json`, `SHA256SUMS`, raw candidate/base commits, trees and complete Git listings, and runner/input/pod/Job/image bindings;
- setup argv, raw exits, tool pins, client environment, actual home rc, expected/observed user-namespace result, and cache policy;
- complete build/test BEP and execution logs, per-command stdout/stderr/raw exits, test summaries, and retained test log/XML files;
- original and replay argv/environment, action input digests, frozen-install publisher siblings, sorted source listing and all source hashes;
- `comparison/{original,derived,route}.manifest.jsonl` with each manifest's own SHA-256, nonregular-entry inventories, route-only manifest/hash, route manifest bytes/hash, byte-comparison records, and comparison verdict;
- `result.json`, `command.exit`, and any failure record.

The first real nonzero command exit wins over artifact collection and shutdown failures.
The expected metadata-refusal fixture exits and sealed user-namespace probe exit are separately recorded expected outcomes, not suppressed production failures.
Artifact upload belongs to the existing runner; it does not change the command's exit, so the parent must also require successful artifact publication and inspect its generation/hash.

## Forecast inputs and limits

Before launch, record the sealed identities and input bytes/hash/generation; runner digest and bootstrap pins; prior route setup measurements; expected cold repository/install download sizes; the one production route build, three focused tests, one independent wrapper build, hashing/comparison bytes, and artifact upload allowance.
Use the rendered Job's summed container requests for CPU-hours, GiB-hours and the deployment's price calculation, including any runner sidecars/toolchain copies.
The fixed 21,600-second deadline is a failure bound, not a runtime estimate or authorization to spend it.
The 32-CPU/96-GiB/400-GiB envelope is reused, not newly sized or a measured improvement.
No upstream elapsed-time saving transfers to `C`, and this packet establishes no timeout fix.

The direct replay proves outputs on the same source/tools/install/environment, not the deleted target's Bazel sandbox scheduling or action timing.
Expected missing user namespaces further prevents a CI-sandbox-equivalence claim.
A future action shape or extra Vite metadata intentionally stops the proof instead of guessing or changing the shipped file set.
