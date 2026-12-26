# Supplemental TC2 against exact37

Prepared source only. No script, build, test, syntax check, formatter, linter, remote job or CI run was executed for this deliverable. The procedure has not been observed working.

The architect accepted the procedure in [the recorded decision](dispatch://INFRA-7423/comment/a4f2972a-5156-4147-8e4b-5cd8dc8200b8), item 3. The tester and reviewer must inspect the frozen execution files, snapshot identities and commands before the parent submits either arm. This proves neither the ordinary preceding-release target nor full comparison qualification.

## Prepared files

- `run.sh`: executable remote entry, provenance, existing previous-build invocation, temporary BUILD adaptation, one Bazel test command, evidence capture and shutdown.
- `build.bzl`: one extraction rule; no server compilation or test supervision.
- `build.append.bazel`: the extraction input and a single named `dispatch_build_test`.
- `fixture.patch`: the parent's frozen common fixture move, copied byte-for-byte and bound by its exact SHA-256.
- `README.md`: source review, staging contract, commands and limitations.

These files are prepared at `/legion/scratch/tmp/i7423-repair-hWeFAoi2/singleton-procedure/` only. No repository file or VCS state was changed by this work.

## Snapshot contract

The parent stages identical procedure bytes at `scratch/infra-7423-singleton-procedure/` in each scratch snapshot. The script must be tracked mode `100755`; the remote runner refuses an untracked script, symlink or non-executable tree entry.

Each snapshot has exactly one parent:

| Arm | Parent / candidate source | Candidate tree |
| --- | --- | --- |
| Positive | `590a35fc61899d4e30a57a86ff2aa5f95510c913` | `2ab9e6114a93309458651439dc762edcb6e20f57` |
| Old-classifier control | `7e31c45a7cc280ce8d1488026fc2ddfd0468fbf8` | `c82e48bdbbe112d07e359242fe3506d066fbe160` |

The previous source is always `37d878d6cbc70cddcccbd6b65be60d495d1d9f6d`, tree `577d512d38e922d79574f99ec0f1782c9764052b`. The runner supplies its clean, independent second checkout with `--second-ref`. The script archives that checkout and compares it byte-for-byte with the same commit archived by the candidate repository.

The authoritative control is the sole child of590 and changes only `packages/envoy/cmd/dispatch/twobuild_documents_test.go`: it replaces the previous-only capability classification with `builds.build.commit != currentCommit`. This is an assertion-classifier mutation, not a product mutation. The actual complete590-to7e31 diff is saved in the artifacts.

The only source overlay is the parent's763-byte `fixture.patch`, SHA-256 `9c929fe0579fced94b41687e614e96ed0791f50c17c65e9303e6db958700756d`. It moves the existing `bus.ClickHouseDurableConfig` consumer creation from `newRollingPair` to `multiprocessNATS` in `packages/envoy/cmd/dispatch/processes_test.go`. Both scratch snapshots must contain that identical reviewed move. The script checks the tracked patch's frozen digest, requires that file to be the only changed tracked path outside the procedure directory, and compares its complete unified source delta with the frozen patch. It does not apply the patch itself. This binds the authorized common fixture overlay without representing it as part of the original590/7e31 trees. The parent owns its independent delivery proof. Additional delivery-proof sources or target adapters belong in different snapshots, not these TC2 snapshots.

Do not append this BUILD snippet to the committed package in a scratch snapshot. The script requires the original BUILD, then applies its temporary adaptation inside the remote pod. Both snapshots retain their original Go sources except for the explicitly bound common fixture patch.

## Declared input and output graph

1. `run.sh` fetches only the selected snapshot history, the known control object and the exact floor tag `legion-envoy-v30.11.0`. It unshallows once if needed; it introduces no catch-all retry. It requires37 to be an ancestor of the selected candidate and the floor tag to be an ancestor of37.
2. The script uses `.github/scripts/ci-tools.sh`'s verified `bazel` row directly, requiring its version to match `.bazelversion`. No Bazelisk installation is necessary to run that verified Bazel executable. The runner supplies the pinned Go and Bun; the script checks the Bun version and the equality of candidate/previous Bun pins, and records tool versions and the installed Bazel hash. Candidate dependency installation uses `/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts`.
3. `bash packages/envoy/scripts/build-dispatch-build.sh --commit 37d878d6cbc70cddcccbd6b65be60d495d1d9f6d --out <fresh-work>/previous --receipt <artifacts>/previous-build.receipt` executes the existing non-release build route once. A temporary Bun launcher sends only `bun install` through the existing `/work/bin/rt-npm-cache` and forwards every other command directly to the pinned Bun executable. The npm wrapper's registry fallback therefore cannot repeat the whole build after a compiler failure. The helper's blob is identical at37 and590. Its ancestry and floor checks stay enabled. It archives true37 source, installs its frozen dependencies, builds contracts, web, CLI and testhooks server, copies schema/corpus/text fixtures, and writes the real37 `COMMIT` and receipt.
4. The full output directory is packed without filtering as `previous-build.tar` and copied into the Dispatch Bazel package as source input `singleton-previous37.tar`. The source archive, complete build archive, per-file hashes, original receipt and JavaScript receipt snapshot are retained. The source/build identities are not substituted from candidate outputs.
5. The appended `singleton_previous37_build` label declares the archive with `attr.label(allow_single_file=[".tar"])`; `@tar//:tar` is a declared execution tool. Its only action extracts every archive member into one declared directory. `DefaultInfo` exposes that directory as both output and runfiles input. No action reads `<fresh-work>/previous` or another implicit host build directory.
6. `dispatch_build_test` maps this tree label to `DISPATCH_PREVIOUS_BUILD`. It reuses `:dispatch_twobuild_inner`, `_CURRENT_DATA`, `_CURRENT_ENV` and the existing `_CURRENT_DECLARE["DISPATCH_CURRENT_CLI"]` label. The snippet omits the unrelated broker and next/planted migration declarations because the full selected TC2 reads none of them. It still compiles the original inner test binary and declares its existing complete runtime data. `_inner_data` also includes `:all_files` from `go_tagged_inner`, so package files and the staged archive/adapter remain modeled inputs.
7. The script changes the one `_CURRENT_COMMIT` sentinel in the temporary BUILD from111 to the selected exact590/7e31 SHA. This changes both the existing `:dispatch_test_current` server's `x_defs` and `_CURRENT_ENV`'s `DISPATCH_CURRENT_COMMIT`/`ENVOY_TEST_BINARIES` flags together. It creates no second server build convention. `currentTwoBuildExecutable` consumes that existing declared server; the test records its executable SHA and health stamp. The existing candidate CLI bundle remains a declared Bazel input. The candidate web is not consumed by this Go case: the current side uses its existing lane-page fixture and schema, while the previous side consumes37's complete real web build.
8. The public target is exactly `//packages/envoy/cmd/dispatch:singleton_tc2_test`. It has `size="medium"`, `deadline=120`, `cpu:5`, `services=["postgres"]`, and `tools=["bun", "jq"]`. Its sole selection is `test="TestTwoBuildsReadAndEditEachOthersDocuments"`; it has no `tag`, `shard_count`, dedicated list, case exclusion, caller `test.run`, `test.skip`, shortened corpus or subtest filter. The original previous-target case-cap fragment still gives this top-level case120 seconds. All other named caps and underlying test waits remain unchanged.
9. The existing macro supplies `require_one_go_test_pass`, `wrapper.sh`, the case-cap checker and the rules_itest PostgreSQL service. `deadline.sh` bounds service setup, the Go binary and cleanup at120 seconds, sets the existing115-second budget, and the wrapper derives the remaining Go alarm with its existing margin. The service's existing settings, health-check bound and shutdown bound remain untouched. No pod-wide PostgreSQL URL or shared sessions database is supplied.
10. One `bazel test --config=ci --nocache_test_results` invocation runs that label with no retries, one run and five local CPU resources. `--nozip_undeclared_test_outputs` keeps all original outputs readable. The capture step copies the entire BEP-named test-log directory recursively, including `test.log`, XML, every `test.outputs` file, consumption/current-build receipts, case ledger and PostgreSQL/service logs. It hashes every captured file, checks the original ledger names one top-level TC2 case and checks the BEP names one non-cached target result. It does not decide whether a control failure is the right failure. The Bazel exit is saved before capture and remains the script exit when nonzero. An artifact-capture error can fail a passing test but cannot turn a failing test into success. An EXIT trap shuts Bazel down and retains shutdown status separately.

11. Like the ordinary remote Bazel route, the script stages the selected candidate's change-base snapshots with `bazel/stage-change-base.py` before analysis and leaves the change-base guard enabled. The Bazel JVM uses3072MiB, the ordinary route's quarter of the12GiB test container; test resources, caps and deadlines do not change.

## Parent commands after frozen-input review

These are templates for the parent's future execution, not commands executed by this worker. Replace only each scratch SHA and local log destination. `--script` consumes the rest of the command line, so every runner option is before it. The class must be native: script mode does not select Bazel's native class automatically, and a gVisor network namespace cannot run these sandboxed Bazel actions.

Both scratch snapshots include the same frozen fixture overlay:

```bash
"$LEGION_REMOTE_TEST" \
  --ref <POSITIVE_SCRATCH_SHA> \
  --second-ref 37d878d6cbc70cddcccbd6b65be60d495d1d9f6d \
  --class build-nosandbox-spot --cpus 5 --mem 12Gi --request-limits \
  --work-disk 100Gi --artifacts /work/out/tc2-positive37 \
  --out <POSITIVE_LOCAL_LOG> \
  --script scratch/infra-7423-singleton-procedure/run.sh positive tc2-positive37

"$LEGION_REMOTE_TEST" \
  --ref <CONTROL_SCRATCH_SHA> \
  --second-ref 37d878d6cbc70cddcccbd6b65be60d495d1d9f6d \
  --class build-nosandbox-spot --cpus 5 --mem 12Gi --request-limits \
  --work-disk 100Gi --artifacts /work/out/tc2-control37 \
  --out <CONTROL_LOCAL_LOG> \
  --script scratch/infra-7423-singleton-procedure/run.sh control tc2-control37
```


The exact Bazel argv, including the fresh output-base location and source metadata, is written to `bazel-command.txt` before launch. It selects only `//packages/envoy/cmd/dispatch:singleton_tc2_test` and does not pass `--test_arg` or override test timeout categories. The runner's existing Job deadline bounds the build phase; the120-second public-test deadline bounds test setup and cleanup. This procedure raises neither bound.

## Expected observations, not results

Positive: the original top-level case runs once, logs `previous build 37d878d6cbc70cddcccbd6b65be60d495d1d9f6d records document room state: true`, passes both resident-reader directions, keeps raw generation/removal/head/history invariants and socket state, completes both complete corpus directions plus approval/references/rebuilt edges, and passes the existing one-case checker and case-cap check. The solo capability read occurs before the candidate migration, from a database booted only by the measured37 server. No source flag supplies the capability answer.

Control: the same one top-level case runs with the same previous37 build and common adapter/fixture. Its old classifier enters the legacy-writer branch merely because37 and7e31 have different commit stamps. The required discriminator is the strict assertion beginning `the previous build's append left raw room state ... want the existing row unchanged and behind the stored history`. A setup failure, missing capability, timeout, corpus-only failure, skip, cached result or duplicate/absent ledger record is not an accepted negative. The script preserves the nonzero Bazel exit and all original failure evidence; reviewer/tester judge the actual assertion.

## Source review and prerequisites

Read directly: repository/Envoy/Dispatch agent guides; root and Envoy architecture; contributor guide; `packages/envoy/scripts/defs.bzl`, `dispatch-build-test.sh`, `build-dispatch-build.sh`, `require-one-go-test-pass.sh`; the Dispatch BUILD current/previous/inner declarations; `test_servers.bzl`; `twobuild_harness_test.go`, consumption records, TC2/resident/corpus/document-side helpers, pairs, solo database and current CLI helpers; Bazel deadline/service/case-cap/tool definitions; the pinned-tool setup convention; and `/opt/legion-remote-test/legion-remote-test.sh` script/second-ref/artifact/bootstrap paths. Codegraph exploration did not index the macro and was stale for TC2, so current source was used.

Observed local Git facts: the three exact commit/tree identities above;37 is an ancestor of590 and7e31;7e31's sole parent is590; the full authoritative delta is only the classifier change; all three commits share the reviewed non-release build-helper blob `be2949b4db745f28c755199db5ecb9c9de7b516b`, Bun pin and Bazel pin. The reviewed candidate BUILD blob is `5f7a78d7c8608f7598c38597d3188c89a67dfa27`; TC2 blobs are `8fdb6d5d35680cf82dfdfeea9400ae6385a9758b` at590 and `94eee5d8a8d5ed6a44a4292488d24052be91fe16` at7e31.

The local object store lacks the `legion-envoy-v30.11.0` tag, so its resolved SHA/floor ancestry was not observed here. The future script fetches that exact existing tag and refuses unless its unchanged floor check passes. Both remote scratch children and the control object must be reachable from origin. The runner must supply a native x86_64 worker, pinned bootstrap Go/Bun, Java, PyYAML, jq, the npm-cache wrapper and ordinary Bazel runtime prerequisites. The declared PostgreSQL binaries come from the existing Bazel service rather than absent runner sidecars. Network/source/tool availability and whether complete TC2 finishes within its existing budget are unobserved. No successful runtime is claimed.

The supplied fixture patch was source-reviewed against both existing insertion/removal sites; its tabs, context and filename are retained. Its actual delivery property is not claimed here. Parent review must confirm identical frozen procedure/fixture bytes for the two snapshots and retain both original candidate identities and overlay identity. Tester/reviewer inspection is still required before submission. No ordinary release pin or main-only release-source guard is changed or bypassed; that guard is simply not the interface used by this supplemental input build.
