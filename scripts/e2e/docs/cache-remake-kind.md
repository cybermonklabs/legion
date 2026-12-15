# cache-remake-kind.sh

On sequential throwaway kind clusters under gVisor, the restarted daemon updates two issue pods' boot Secrets after their shared cache is remade.
The head must recover an issue pod that already loops on the old token.
The actual merge-base runtime overlay runs independently, with the expectation selected by the named fake-client remake case.
When that overlay already recovers, a separate current-source fault must leave both replacement pods on real cache 401 responses.

```sh
bash scripts/e2e/cache-remake-kind.sh --preflight
bash scripts/e2e/cache-remake-kind.sh     # → "cache remake kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml --ref <branch> -f script=cache-remake-kind
```

Run it on amd64 Linux with `go`, `git`, `curl`, `jq`, `python3` and `sha256sum`.
The full proof also needs `docker`, `kubectl`, `zstd`, `sha512sum` and a tar that supports `--zstd`.
The checkout's `HEAD` must be on `cybermonklabs/legion`.
The script installs kind and uses the pinned node image as `shared-clone-kind.sh` does.
All live arms use the same checkout driver, configuration, two-pod inputs, and head worker image by digest, unless `LEGION_E2E_IMAGE` names another image by digest.
The hosted proof is `dispatch_only` because the image is built for the branch's head: before the proof starts, e2e.yaml's `head-worker-image` job waits on a `worker-image.yaml` run dispatched on the branch at that head (dispatching one when none is queued, running or succeeded), which publishes the head's image.

## Sources and arm expectations

The head driver builds from the checkout.
The base driver builds from the same checkout with `go test -overlay`, restoring only merge-base versions of changed non-test files in `internal/runtime/sandbox`.
This qualifies the listed runtime overlay, not the whole base source.
An unchanged file, including `ghcredential.go` when it is absent from the change list, remains the checkout's source.
The script records every overlay path and its base and checkout SHA-256 hashes in `base-overlay-sources.json`.
It separately records whether the base overlays `ghcredential.go` and the hash of the source it actually uses in `control-sources.json`.
The script reads the actual merge-base SHA from GitHub's anonymous compare and fetches it from `origin` only if the checkout lacks it.
It refuses an empty change list or a base equal to head; it never selects a historical base.
A 403 or 429 from the compare ends the run void with exit 2.

| Named remake case on the actual-base runtime overlay | Live arms, in order | Driver expectations |
| :--- | :--- | :--- |
| Retains the old cache token without refresh records | `base`, `head` | Negative, positive |
| Propagates the new cache token with refresh records | `base`, `head`, `cache-refresh-disabled` | Positive, positive, negative |

Arm identity is separate from `LEGION_E2E_EXPECT`, whose existing `head` and `base` values select the positive and negative driver expectations respectively.
A positive base is reported as `ARM base ... pass`, never as the head's result.
It substitutes for neither the head result nor the current-source causal control.
Every negative live arm must complete the entire negative driver successfully and supply both `401 recover-a` and `401 pod-b` observations.
A build, setup or arbitrary driver failure supplies no control result.

The `cache-refresh-disabled` arm overlays only `internal/runtime/sandbox/ghcredential.go` in scratch space.
It requires exactly one replacement of `cacheChanged := cacheToken != "" && bootToken != cacheToken` with `cacheChanged := false`.
This removes only cache-token propagation into boot Secrets.
It leaves ownership checks, cache-token reads, provisioning-lease refresh, update retries, maintenance and the default refresh interval intact.
The production source and the live Go driver remain unchanged.
`cache-refresh-disabled.patch` and `control-sources.json` retain the exact fault and its input and output source hashes.

## Cheap preflight

Before building live drivers or creating any cluster, each applicable source arm runs:

```sh
CGO_ENABLED=0 go -C packages/daemon test \
  -overlay <arm-preflight-overlay.json> -count=1 -parallel=1 -timeout=2m -json \
  -run '^TestEveryWayACachesTokenChangesReachesEveryLivePod$/^the_cache_is_made_again$' \
  ./internal/runtime/sandbox
```

A scratch-only test overlay adds token-equality and refresh-count observations after the existing refresh tick.
It leaves every existing assertion intact and prints no token value.
`preflight-observer.patch` and `control-sources.json` record that observer and its hashes.
Go's JSON events are kept in `<arm>-preflight.jsonl` and its stderr in `<arm>-preflight.stderr.log`, so module-download and compiler diagnostics never enter the JSON parser.
The script requires the named case and its parent to execute without skips.
For a positive result, all five boot Secrets must hold the new token and the case must pass with five refresh records.
For a negative result, all five must retain the old token with zero refresh records, unchanged provisioning leases and exactly the same two data keys.
The case must fail only on its existing new-token and missing-refresh assertions.
Missing cases, compilation failures, setup failures, empty tokens and unrelated failures stop the proof rather than selecting a different expectation.

`--preflight` stops after these cases and source records, without Docker, kind, an image lookup or a live recovery verdict.
Its final line says `cache remake kind preflight: PASS`, not `cache remake kind e2e: PASS`.
The full proof always runs these cases first; preflight never replaces the live windows below.

## Live recovery oracles

Each driver launches two issues on `octocat/Hello-World` (`master`) once, under `runtimeClassName: gvisor`.
The runtime before the restart uses a one-hour refresh interval, so it never ticks.
The runtime after the restart uses the default one-minute interval and keeps the same worker stream.

| Phase | Check | Event | Positive expectation | Negative expectation |
| :--- | :--- | :--- | :--- | :--- |
| 1 | `launch` | Launch issue pods A and B, with the first launch making cache C1 | Both pods are Ready and both boot Secrets hold C1's token | Same |
| 1 | `remake` | Delete C1's Sandbox with foreground propagation, wait for it and its token Secret to disappear, and make C2 | C2 is Ready and has a new Sandbox UID and a different token | Same |
| 1 | `stuck-a` | Delete A's pod so Agent Sandbox replaces it without a launch | Within 8 minutes the new pod has the same Sandbox owner and two distinct `workspace-init` exits of 3 with the cache's 401 line | Same |
| 2 | `restart` | Cancel the first runtime, start the second, and sample both boot Secrets every 5 seconds through `secret-b` | No sample finds an empty cache token | Same |
| 2 | `recover-a` | Watch the same replacement pod for 15 minutes from the restart. | `workspace-init` exits 0 on that UID within the wait. | It never exits 0 during the wait, and its latest termination logs the 401. |
| 2 | `secret-b` | Check B's boot Secret against the three-minute deadline from the restart. | B holds C2's token by the deadline. | B still holds C1's token at the deadline. |
| 2 | `pod-b` | Delete B's pod so Agent Sandbox replaces it without a launch | The replacement exits `workspace-init` with 0 and no restart | It exits `workspace-init` with 3 and the 401 line within 8 minutes, with no exit 0 during that window |
| 2 | `log` | Read the second runtime's output. | One cache token refresh line for A and one for B, both naming the cache Sandbox and dated after the restart. | No cache token refresh line. |
| | `verdict` | Print each arm's source scope, commit identity, expectation and shared image, plus the negative arm's two real 401 observations. | `ARM head ... pass` and, when already repaired, `ARM base ... pass` | `ARM base ... 401` for a pre-fix runtime overlay, otherwise `ARM cache-refresh-disabled ... 401` |

The proof prints token comparisons, not token values.
The untagged test in `internal/daemon/cache_remake_kind_test.go` checks the configuration and the one-hour `GitHubRefreshInterval` override without a cluster.
Each driver retains its 45-minute context and 46-minute binary timeout; the hosted timeout remains 120 minutes.
Issue pods retain CPU limit/request `2`/`500m`, memory `4Gi`/`2Gi`, and ephemeral-storage limit/request `20Gi`/`2Gi`.
The cache retains CPU `1`, memory `2Gi`, and ephemeral-storage limit/request `4Gi`/`1Gi`.
The driver container retains `--cpus 2 --memory 2g`.
Clusters run one at a time, with the same Agent Sandbox and gVisor installation in every arm.

`CACHE_REMAKE_EVIDENCE_DIR` defaults to a fresh directory under `${TMPDIR:-/tmp}`.
It keeps the transcript, source manifests, overlay maps and patches, named-case JSON logs and classifications, and each live arm's `legion.yaml` and driver log.
On failure it also keeps cluster diagnostics.
The script deletes its clusters, driver containers and scratch overlays on exit.
