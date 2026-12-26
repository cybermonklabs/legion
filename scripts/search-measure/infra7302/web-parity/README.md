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
The seal and staged binding require the complete `resources` profile defined in `proof.py`.
The launcher, materializer, setup preflight and proof use its one validator; missing, malformed, extra or changed settings refuse.
The command binds the profile's canonical SHA-256, which materialization checks before reconstructing source.
The sealed `purpose` is either `parity` or `capture`.
It binds preparation, the rendered command, materialization, setup and the proof entrypoint; changing only the command cannot select another purpose.
An existing packet without that field remains historical evidence, not an input to the changed harness.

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
Capture controls require an explicit sealed producer-install digest and refuse a changed install before reference comparison, publication or attribution while retaining all output.
Resource controls cover each missing or changed setting, malformed profiles, runner requests/limits, proof process flags, rendered-Job resources/runtime/command drift and dry-run/run resource mismatches before the one-shot marker.
Metadata controls reject missing or changed Job/pod kinds, misplaced or changed sizing provenance and Guaranteed CPU labels before that marker.
BEP fixtures reject missing, duplicate, or failed summaries, preventing a filtered-out target from becoming a pass.
The command stubs observe actual launcher and proof argv, preserve nonzero exits through collection/shutdown, and call no deployment or Bazel binary.

No fixture run or parser check is claimed by the source-preparation handoff.
Use `--check TEST_METHOD` repeatedly to select only the affected fixtures.
The bounded capture correction reaches the methods below.
The capture fixtures now carry an explicit install expectation; their successful matches concern synthetic fixture bytes only.
Run only this affected selection, not the unrelated comparator and helper suites:

```bash
PYTHONDONTWRITEBYTECODE=1 python3 "$P/local_checks.py" \
  --helper "$C_SOURCE/packages/dispatch/web-dist.bzl" \
  --check test_launcher_rejects_bad_pins_before_calling_runner \
  --check test_runner_stub_receives_bound_argv_and_its_exit_is_preserved \
  --check test_run_refuses_a_changed_reviewed_job_before_calling_runner \
  --check test_missing_malformed_or_changed_profile_refuses_launcher_and_proof_before_work \
  --check test_capture_builds_only_route_and_retains_hidden_manifest_maps_and_all_bytes \
  --check test_capture_analysis_failure_keeps_complete_output_and_raw_nonzero \
  --check test_capture_failed_build_keeps_available_output_and_failure_precedence \
  --check test_capture_missing_output_is_not_success \
  --check test_capture_refuses_command_input_or_reference_drift_before_attribution \
  --check test_capture_refuses_wrong_install_before_reference_match_or_attribution \
  --check test_capture_requires_expected_install_pin_before_launcher_or_producer_work \
  --check test_capture_purpose_is_bound_to_the_rendered_command_and_proof_entrypoint \
  --check test_capture_reference_rejects_missing_duplicate_or_incomplete_inventory \
  --check test_rendered_job_refuses_resource_runtime_and_proof_binding_drift \
  --check test_run_refuses_changed_or_missing_workload_metadata_before_one_shot_marker \
  --check test_dry_run_records_authored_job_and_unparsed_manager_acknowledgement \
  --check test_dry_run_and_run_compare_effective_resources_before_one_shot_marker \
  --check test_sealed_pack_reconstructs_candidate_without_harness_in_runner_ref
```

These checks use stub executables and private fixture repositories.
They do not establish a production build, a route-budget result or parity.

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

The runner's dry run performs its existing server admission dry run, whose response is a textual acknowledgement, and copies its authored Job to `$PACK/dry-run.job.json`.
That file is not the manager's admission response or an admitted Job object.
The wrapper labels it `job_evidence: runner-authored` and retains the runner's complete stdout/stderr with hashes under `manager_admission`, labelled `unparsed runner output`.
The ordinary route supplies no full admission object, so the record states `object_available: false`; server-mutated fields and actual admitted resources remain unobserved.
Review the authored Job, its runner/input bindings and complete command, and its resource/cost annotations alongside the retained acknowledgement.
The runner receives explicit CPU request 5 / limit 7, memory request and limit 96 GiB, 400 GiB ephemeral-storage request/limit and work disk, the unchanged 21,600-second deadline, one-shot, and `/work/out` artifacts.
It uses `--cpu-request 5 --cpus 7 --mem-request 96Gi --mem 96Gi --work-disk 400Gi`, without `--request-limits`, which conflicts with the separate CPU request.
The launcher also supplies `--kind dispatch-web-parity --size-source placeholder` for parity, or `--kind dispatch-web-output-capture --size-source placeholder` for capture.
One purpose-to-kind mapping supplies both argv and metadata validation.
Both Job and pod require that exact kind; only the pod carries `size.theorem.dev/source: placeholder`.
Neither metadata scope may carry `size.theorem.dev/test` or a `theorem.dev/cpu-qos` label.
These flags require the corrected runner through its normal distribution; the earlier deployed runner is not a usable substitute.
The CPU profile is burstable rather than a Guaranteed timing allocation.
The completed old-tree run's mean 3.30 cores and busiest one-minute 6.32 cores propose `ceil(1.25 * 3.30) = 5` requested and `ceil(6.32) = 7` limited cores.
One same-kind native sample is fewer than the sizing procedure's default five runs, so memory stays at 96 GiB; absent ephemeral-use evidence leaves disk at 400 GiB.
Those observations size a proposal, not a measurement or pass for a new tree.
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
After dry run and again before run, it checks that the authored Job has the required purpose/sizing metadata, exactly the sealed test-container requests/limits, no init containers or sidecars, the bounded work volume, native runtime, selected class, one-shot backoff and unchanged Job/pod deadlines.
It checks the rendered runner CPU setting, pinned input and complete proof command, including the profile hash.
The dry-run record stores both sealed and rendered effective resources, including Bazel settings; run refuses absent or different records before writing its marker or calling the runner.
The unchanged reviewed runner and generated argv determine the same resource settings when run re-renders the Job; this is not a read of a running pod's cgroup or a server-mutated Job.
It creates an exclusive `run.started.json` marker before calling the deployment runner and refuses a second call using that packet.
It does not automatically retry.
A runner failure, missing artifact, action-shape refusal, or comparison mismatch is not permission to launch another invocation.
The parent judges the actual remote exit and retained artifacts before any counts push.

## Separate production-output capture diagnostic

This purpose builds only `//packages/dispatch:route_budget_web_dist`.
It runs no focused tests, derived-image build, notice extraction or independent-wrapper replay, and cannot qualify delivery.
It leaves the full parity purpose's build, focused-test summaries, action validation, independent replay and complete comparison in their existing order.
No diagnostic exit can replace the original failed packet's exit.

Before preparing new input, inspect exact-source retained output and existing CI artifacts.
A recorded output digest is not a retained blob, and helper-fixture manifests are not production manifests.
If exact production blobs exist, recover them instead of launching this diagnostic.

Capture preparation requires the decoded failed producer's complete output inventory, the original artifact archive's SHA-256 and the historical producer's install archive SHA-256.
The seal records every expected relative path, byte count and SHA-256, together with the inventory file's SHA-256, candidate/tree identity and required `capture_reference.expected_install_sha256`.
For the pinned producer below, supply `a663d31311d5e65c639bcb754f0433183c1d635ed764dbab546a88055b60de7b` as `--expected-install-sha256`, after the parent confirms it against the original packet's input manifests.
Use the reviewed pinned candidate/tree and base/runner values, not a newer integrated tree.
The parent must confirm that the inventory and install expectation came from that failed packet; supplying digests does not itself prove provenance.
Capture packets without the required install field refuse at staging, invocation, materialization and proof entry rather than inheriting a default.
Parity has no historical producer-install restriction and keeps its existing source/tool checks and gate order.

After the parent commits the changed five harness files at a new `M`, use a fresh `PACK` and input object.
The old packet seals different harness bytes and no capture purpose, so reusing its input pin or one-shot marker would bypass the seal.
Existing immutable candidate/base Git objects and the runner source remain reusable through the same validated source export and runner route.
Do not change production flags, frozen installation, toolchain, budgets, features or side-effects handling.

```bash
: "${P:?}" "${C_SOURCE:?}" "${M_SOURCE:?}" "${R_SOURCE:?}" "${M:?}"
: "${RUNNER:?}" "${RUNNER_SHA256:?}" "${PACK:?}" "${CAPTURE_INPUT_URI:?}"
: "${CAPTURE_INVENTORY:?}" "${FAILED_ARTIFACT_SHA256:?}"
: "${PARITY_CLASS:?}" "${PARITY_OWNER:?}" "${PARITY_PROJECT:?}" "${EXPECT_SECS:?}"
C=c19379a3b42859fde53f88f23740b4105778dcc2
T=72fc3936e5c2ecc23d97a0c3e833b6bf8922dc68
B=b4eafeaaed5f29b6a2d45ed2f98567e8511fdff6
R=$B
EXPECTED_INSTALL_SHA256=a663d31311d5e65c639bcb754f0433183c1d635ed764dbab546a88055b60de7b
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" prepare --purpose capture \
  --source "$C_SOURCE" --measurement-repo "$M_SOURCE" --runner-repo "$R_SOURCE" \
  --candidate "$C" --tree "$T" --base "$B" --measurement "$M" --runner-ref "$R" \
  --base-kind pull-request --registry-mode head --expected-userns-exit 1 \
  --runner "$RUNNER" --runner-sha256 "$RUNNER_SHA256" --destination "$PACK" \
  --capture-inventory "$CAPTURE_INVENTORY" --failed-artifact-sha256 "$FAILED_ARTIFACT_SHA256" \
  --expected-install-sha256 "$EXPECTED_INSTALL_SHA256"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" stage \
  --prepared "$PACK/prepared.json" --uri "$CAPTURE_INPUT_URI"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" invoke dry-run \
  --runner "$RUNNER" --binding "$PACK/binding.json" --log "$PACK/dry-run.log" \
  --runner-class "$PARITY_CLASS" --owner "$PARITY_OWNER" --project "$PARITY_PROJECT" \
  --expect-secs "$EXPECT_SECS"
```

The commands above are a parent-owned preparation route, not permission to stage or perform a dry run.
Use the same optional namespace on dry-run and run.
Only a separate execution decision, reviewed forecast and newly rendered Job authorize this command:

```bash
: "${FORECAST_FILE:?}" "${FORECAST_SHA256:?}" "${REVIEWED_JOB_SHA256:?}"
PYTHONDONTWRITEBYTECODE=1 python3 "$P/launch.py" invoke run \
  --runner "$RUNNER" --binding "$PACK/binding.json" --log "$PACK/run.log" \
  --runner-class "$PARITY_CLASS" --owner "$PARITY_OWNER" --project "$PARITY_PROJECT" \
  --expect-secs "$EXPECT_SECS" --forecast "$FORECAST_FILE" \
  --forecast-sha256 "$FORECAST_SHA256" --reviewed-job-sha256 "$REVIEWED_JOB_SHA256"
```

The diagnostic first retains the whole output at `/work/out/retained-output/route`, including `.vite`, JavaScript, maps, compressed files, notices and other hidden paths.
`retained-output/{produced-route,route}.manifest.jsonl` records paths, bytes and SHA-256 values before and after copying; the collector also compares every copied file's bytes.
It writes `retained-output/capture.json` only after complete retention.
It then applies the existing production action parser and source/install/tool validation.
After retaining the real action-input digests and publisher siblings, it requires the actual `install.tar` SHA-256 to equal the explicit sealed capture expectation before reference comparison, install publication or static attribution.
Only then does it compare the complete inventory with the sealed failed-run inventory.
Any missing, extra or changed file writes `reference-comparison.json` and stops attribution; rebuilt bytes are not relabelled as the original run.
The retained blobs remain available if that comparison, validation or later analysis fails.

Only after an exact match does the diagnostic publish the declared frozen install into the clean candidate checkout and run its pinned Bun on `web/scripts/page-weight.ts static`.
That existing command reuses `readLayout`, `moduleBytes`, `addInto`, `packageOf` and `largest` from `page-weight-readings.ts`; it introduces no alternate bundler, graph plugin or analysis framework.
`page-weight-static.stdout` and `.stderr` retain its reports.
The diagnostic does not request `chains`, which requires a module graph absent from the unchanged production build.
`capture-result.json` always records `parity: false`, `route_budget_pass: false` and `delivery_qualified: false`.
Its zero exit concerns capture, binding, identity comparison and static reporting only.

## Command and output contract

`job.sh` uses the candidate's own setup-bazel home configuration, pinned tool-fetch helper, pinned Bazel/Bazelisk rows, host Go setup, and change-base staging.
It uses a fresh HOME and records exactly which user-namespace branch ran.
It adds no shared remote-cache credential or endpoint; the proof explicitly disables remote cache/execution and uploads no local action result.
Repository/download caches remain the source setup's content-addressed caches.
The parent must include cold downloads in its forecast.
No Docker or database is needed by the named targets, so no isolated test Docker is started.

The shared Bazel flags derive from the sealed profile: `--config=ci`, `--jobs=7`, 7 local CPU slots, 49,152 MiB local action-memory budget, complete output download, source/base registry metadata, and source commit metadata.
The 48 GiB action budget leaves 48 GiB of the container's 96 GiB outside it for Bazel's heap, setup/build tools and the independent production-wrapper replay.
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
- `setup/resources.json`, `effective-resources.json`, canonical resource-profile SHA-256 in runner/input and result records, and effective Bazel flags;
- setup argv, raw exits, tool pins, client environment, actual home rc, expected/observed user-namespace result, and cache policy;
- complete build/test BEP and execution logs, per-command stdout/stderr/raw exits, test summaries, and retained test log/XML files;
- original and replay argv/environment, action input digests, frozen-install publisher siblings, sorted source listing and all source hashes;
- `comparison/{original,derived,route}.manifest.jsonl` with each manifest's own SHA-256, nonregular-entry inventories, route-only manifest/hash, route manifest bytes/hash, byte-comparison records, and comparison verdict;
- `result.json`, `command.exit`, and any failure record.

The first real nonzero command exit wins over artifact collection and shutdown failures.
On a future full-proof failure after Bazel starts, collection queries and copies any existing route output before test-log collection and shutdown.
It runs no additional build and does not advance the failed proof to action validation, replay or comparison.
Missing output or failed collection remains evidence collection failure; it cannot replace the earlier raw nonzero exit.
The diagnostic likewise attempts collection after a failed build without running analysis.
The runner's existing `/work/out` artifact archive retains `retained-output/route` and its inventories on either route; publication still needs its own generation/hash receipt.

The expected metadata-refusal fixture exits and sealed user-namespace probe exit are separately recorded expected outcomes, not suppressed production failures.
Artifact upload belongs to the existing runner; it does not change the command's exit, so the parent must also require successful artifact publication and inspect its generation/hash.

## Forecast inputs and limits

Before launch, record the sealed identities and input bytes/hash/generation; runner digest and bootstrap pins; prior route setup measurements; expected cold repository/install download sizes; the one production route build, three focused tests, one independent wrapper build, hashing/comparison bytes, and artifact upload allowance.
Use the rendered Job's summed container requests for CPU-hours, GiB-hours and the deployment's price calculation, including any runner sidecars/toolchain copies.
The fixed 21,600-second deadline is a failure bound, not a runtime estimate or authorization to spend it.
The proposed 5-request/7-limit CPU profile retains the 96-GiB memory and 400-GiB disk bounds.
The one old-tree sample does not establish a new-tree duration, a memory/disk reduction, or a CPU-performance improvement.
The forecast must state sparse-sample uncertainty and include cold downloads, setup and transfer; the old unmeasured two-hour allowance is not a current measurement.
No upstream elapsed-time saving transfers to `C`, and this packet establishes no timeout fix.
For the pinned capture proposal, the retained focused build took 189.177141873 seconds, but built the full focused target set, not just the route producer.
The retained 286-second whole-command sample used mean 2.01 cores, busiest-minute 3.30 cores and peak 11.58 GiB; none is a target-specific measurement.
Keep the sealed 5-request/7-limit CPU, 96-GiB memory, 400-GiB disk and 21,600-second deadline ceilings unchanged.
The smaller target set gives no measured duration or resource reduction.
The parent's forecast must separately allow cold setup/downloads, full output copying/hashing, frozen-install publication, static attribution and larger artifact upload, with sparse-sample uncertainty.

The direct replay proves outputs on the same source/tools/install/environment, not the deleted target's Bazel sandbox scheduling or action timing.
Expected missing user namespaces further prevents a CI-sandbox-equivalence claim.
A future action shape or extra Vite metadata intentionally stops the proof instead of guessing or changing the shipped file set.
