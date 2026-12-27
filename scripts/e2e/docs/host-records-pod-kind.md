# host-records-pod-kind

Run this proof on native amd64 Linux with privileged Docker. An ordinary build Job or this repository's gVisor issue pod does not provide that Docker daemon. The driver uses the existing kind, Agent Sandbox and gVisor helpers. It creates its own cluster and PostgreSQL container. It deletes only its own resources and retains evidence outside the checkout.

## Candidate image

The worker must contain the selected source commit and production packed plugin. The script checks the OCI revision label, `legion version`, the plugin's `dist/build-commit` and the worker's Claude lockfile pin. Claude must be 2.1.311. Every launched native executable is checked again.

For a published test image, use the immutable digest from the workflow summary. `release.yaml` on a non-main ref builds test images. The publisher on main publishes `test-<full commit SHA>` after that build succeeds. See `docs/deployment.md` for the exact release procedure.

```sh
LEGION_E2E_IMAGE='ghcr.io/cybermonklabs/legion-worker@sha256:<digest>' \
  bash scripts/e2e/host-records-pod-kind.sh \
  --host claude --case conformance \
  --evidence-dir /work/out/claude-pod-conformance
```

A read-only scratch workflow can build the normal worker image locally instead. Set its OCI revision label and production `LEGION_REVISION` build argument to the candidate's full SHA. The local tag must end in that SHA. Supply the normal worker Dockerfile's other release build arguments and `worker-notice-sources` context from the selected source. This script does not invent a second worker build.

```sh
LEGION_E2E_LOCAL_IMAGE="host-records-worker:$commit" \
  bash scripts/e2e/host-records-pod-kind.sh \
  --host claude --case conformance \
  --evidence-dir /work/out/claude-pod-conformance
```

Set exactly one image variable. The local route loads the image into kind, checks the node's image ID and records the image/cluster preflight. The published route pulls by digest. Neither route writes to a registry.

## Prerequisites

Required executables are Docker, Go, Bun, npm, psql, jq, curl, Python 3, socat, setsid, sha256sum, sha512sum, tar, Git, kubectl, zstd and timeout. Install the checked-out frozen Bun workspace before the run. The helpers download pinned kind, Sandbox and gVisor releases. The worker pod installs the committed pinned Claude npm lockfile into its disposable directory.

## Conformance

```sh
bash scripts/e2e/host-records-pod-kind.sh \
  --host claude --case conformance --schedule effect-before-record \
  --evidence-dir /work/out/claude-pod-one
```

The complete conformance case runs five schedules:

1. `store-unavailable`: block new effects on an unavailable initialized record store, keep progress and recover queued mail.
2. `read-failure`: apply the same rule to real row lookup.
3. `effect-before-record`: hold after the transcript row is in SQL but before completion, kill the actual executable, delete the pod and its emptyDir, and resume once at a new UID.
4. `replacement-fence`: keep the old pod/keeper alive, restore in another pod and reject old capability/save requests. An old local row must not enter authoritative SQL.
5. `queue-operation-only`: replace the completed SQL row with a queue-only entry, retain the byte frontier, delete the pod and require a new real eligible row after replay.

The launcher is the production `legion launcher`, controlled through its real launcher protocol. Its keeper receives the isolated session database. The proof never substitutes direct store code for launcher persistence. Resume reads the transcript and HostRecords from SQL alone. The root PostgreSQL connection remains loopback on the VM. Pods receive the separate container-network address and port.

## Other cases and status

Options are `--host pi|claude`, `--case conformance|handled|lost-record|follows|rollback|receipt-time|all`, optional `--schedule`, `--base-image` and `--evidence-dir`. Pi is currently refused. Unknown and inapplicable schedules are refused before cluster creation. `--base-image` must be immutable and is required by `rollback` and `all`.

The checkpoint also contains Claude SQL deletion/restart, record loss, follows and receipt workload paths. It has no passing run recorded. `quoted-native-line` and `new-old-new` are explicit refusals. The rollback schedule is not implemented, so `all` cannot pass. The full required new→old→new, listener absence/outage and old-keeper rollback captures remain unimplemented.

`receipt-time` needs the measured workload JSON described in [host-records-relay](host-records-relay.md). Its periodic-only control is production-opt-in and preserves exact SQL readback. A keeper unit result is not the ten-minute latency distribution.

## Evidence

Keep the evidence directory private. It contains source identity, OCI image metadata and ID, package pins, preflight, raw launcher frames, pod UIDs and image IDs, local and SQL transcript/record copies, sanitized source boundaries, relay frames/replies, negative controls and per-schedule verdicts. `report.json` reports failure or refusal without treating either as a pass. Failure evidence includes remaining pod and cluster state. No production database, pod or session is used.
