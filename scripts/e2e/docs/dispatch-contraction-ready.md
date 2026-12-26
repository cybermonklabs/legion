# dispatch-contraction-ready.sh

Read the live Dispatch workload and its application database, then report whether the observations satisfy the prerequisites for table contraction.
The probe never writes to the database or the cluster, and it never authorizes a migration.
A passing run means the listed checks held during one bounded observation window.
It does not prove that contraction is safe to run.

## Invocation

```sh
DISPATCH_CONTRACTION_DSN_FILE='<path-to-file-containing-application-postgres-url>' \
bash scripts/e2e/dispatch-contraction-ready.sh \
  --context '<kube-context>' \
  --namespace '<namespace>' \
  --resource 'deployment/<name>' \
  --container '<container-name>' \
  --expected-commit '<full-40-hex-deployed-cutover-commit>' \
  --expected-image '<repository>@sha256:<64-hex-digest>' \
  --fills-manifest '<path-to-manifest.json>'
```

Every option is required.
`--resource` must name a Deployment.
`--expected-commit` is the full commit whose build performs every legacy-table cutover.
`--expected-image` is an immutable digest, not a tag.

Set exactly one of `DISPATCH_CONTRACTION_DSN_FILE` or `DISPATCH_CONTRACTION_DSN`.
The value is a `postgres://` or `postgresql://` URL for the Dispatch application database.
The URL is passed through `packages/envoy/scripts/lib/pg-url.sh`, which removes the password from the process argument list and supplies it through `PGPASSWORD`.
The probe refuses a value identical to `OMP_SESSION_SQL_DSN` or to the contents of `OMP_SESSION_SQL_DSN_FILE`.
A differently spelled alias of the sessions database is not detected, so the caller must select the correct database.
The probe reads `current_database()`, its OID and the server version so the operator can confirm the target in the report.

The database login needs read access to `schema_migrations`, `server_processes`, `server_build_announcements` and `key_fills`.
The Kubernetes identity needs `get` and `list` on the named Deployment, its ReplicaSets and the namespace's Pods.
`kubectl` and `psql` must be on `PATH`, together with `jq`, `sha256sum`, `date`, `mktemp` and `sed`.

## Fill manifest

The manifest names the fills that must be complete.
It is JSON with three fields:

```json
{
  "source_commit": "<full-40-hex-commit>",
  "source_path": "<canonical-fill-inventory-source-path>",
  "fills": ["<table_name>", "..."]
}
```

`fills` must be nonempty, free of duplicates and contain lower-case SQL identifiers.
The probe rejects an empty or duplicate list before it opens a database connection.
The report carries `source_commit`, `source_path`, the list and the SHA-256 of the manifest file.

The list must come from the canonical inventory in the source, not from the rows already present in `key_fills`.
A list derived from `key_fills` cannot detect a fill whose row was never created.
The probe checks only that every listed table has a row with `done_at` set.
It does not check that the list is the complete census; that is the manifest producer's obligation.

## What the probe reads

The database read runs in one `REPEATABLE READ READ ONLY` transaction with `statement_timeout = 5s`, `lock_timeout = 1s` and `idle_in_transaction_session_timeout = 5s`.
`ON_ERROR_STOP=1` makes any SQL error end the run.
The single query returns:

- the transaction timestamp in UTC and the snapshot identifier;

- database name, database OID, server version, `pg_is_in_recovery()`, and the transaction's read-only and isolation settings;

- every applied `schema_migrations` version, ordered;

- every `server_processes` row with its commit, start and heartbeat timestamps and heartbeat age measured against the database's `clock_timestamp()`;

- every `server_build_announcements` row with its commit and publication timestamp;

- one row per required fill, with `present`, `next_block`, `stale`, `filled` and `done_at`.

The cluster is read twice, once before and once after the database transaction.
Each pass reads the Deployment, the ReplicaSets it controls and the Pods selected by its selector or owned by those ReplicaSets.
The reads use `kubectl get --raw` so each list retains the API server's list resource version.
Each object is reduced to identity, resource version, images, replica counts and readiness.
Container environment variables, command lines, labels on containers and Pod annotations are not copied into the report.
Each read records its own start and completion timestamps.

## Checks

`observed_prerequisites_satisfied` is true only when every entry in `checks` is true.

| Check | Requirement |
| --- | --- |
| `observation_bounded` | The whole run finished within 45 seconds. |
| `database_primary` | `pg_is_in_recovery()` is false. |
| `database_read_only` | The transaction reports read-only, repeatable-read. |
| `database_identity_known` | Database name, OID and server version are present. |
| `schema_versions_known` | At least one applied migration version was read. |
| `workload_inventory_known` | Deployment, ReplicaSet and Pod identities, namespaces and resource versions are present, and every candidate Pod has exactly one controlling ReplicaSet owned by the Deployment. |
| `deployment_converged` | `observedGeneration` equals `generation`, the replica count is a positive integer, and updated, ready and available replicas all equal it with none unavailable. |
| `replicasets_converged` | Desired and actual ReplicaSet replica totals both equal the Deployment's replica count. |
| `pods_fully_serving` | The candidate Pod set is nonempty, its size equals the replica count, and every Pod is Running, not terminating, Ready, with the named container running and ready. |
| `pod_images_current` | The Deployment template and every candidate Pod spec name the expected image, and each candidate container's reported `imageID` has the expected digest. |
| `cluster_inventory_stable` | The two cluster passes returned identical observations. |
| `registry_nonempty` | At least one process heartbeat is inside the live window. |
| `registry_timestamps_valid` | No heartbeat is in the future. |
| `registry_builds_current` | Every process whose heartbeat is inside the legacy window serves the expected commit. |
| `registry_matches_serving_count` | The live process count equals the candidate Pod count in both passes. |
| `latest_build_announced` | The newest build announcement names the expected commit. |
| `required_fills_complete` | The returned fill set equals the manifest list and every entry is present with `done_at` set. |

The live and legacy windows are read from `processes.LiveWindow` and `store.OwnerLockLegacyWindow` in the checkout, not hard-coded.
The legacy window is ten minutes, so a process that stopped heartbeating up to ten minutes ago still blocks contraction.
A Pod that is Pending or terminating is still a candidate: its image is checked and it prevents `pods_fully_serving` from passing.
A Pod in `Succeeded` or `Failed` phase that is neither Ready nor running is not a candidate.

## Exit status and output

- `0`: every check passed.
  The report's `authorizes_contraction` field is still `false`.

- `1`: an observation failed, or a check refused.
  The report is printed when the observations were readable.

- `2`: an argument, the manifest or the database input was rejected.
  No cluster or database read occurs.

The report is one JSON object on standard output.
It contains the expected commit and image, the target coordinates, the manifest and its digest, the registry windows, the full database observation, both cluster observations, the individual checks and `evidence_limits`.
Diagnostics go to standard error with any `postgres://` or `postgresql://` URL replaced by `<database-url>`.
Temporary files are created under a mode-700 directory and removed on exit.

## Evidence limits

A passing run is not a production rollout proof and not permission to contract.

- The caller must establish that the expected commit really is the deployed all-cutovers build, and that the digest is the image of that commit.
  The probe compares strings; it does not establish the mapping.

- The manifest's provenance is recorded, not verified.
  The probe cannot tell whether the list is the complete canonical census.

- The cluster and database reads are sequential, not one atomic snapshot, and nothing fences a later rollout or rollback.
  `cluster_inventory_stable` only compares the two passes.

- Registry instance IDs do not identify Pods.
  Matching counts do not prove a process-to-Pod mapping, and they do not exclude Dispatch servers running outside the named workload.

- The probe proves nothing about the pin workflow, Git ancestry, schema compatibility or the original domain cutover facts.

- The two production zero-count comparisons and the qualified retirement of older builds are separate obligations.
  They are not read here.

- The current old deployed build is not cutover evidence.
  Do not supply its commit as `--expected-commit`.

## Fixture test

```sh
bash scripts/e2e/dispatch-contraction-ready.test.sh
```

The test runs the real probe against fake `kubectl` and `psql` executables in a temporary directory.
No cluster and no database is contacted.
The fake `psql` asserts that the password arrives through `PGPASSWORD` and that no argument contains the password or a URL with credentials.
Container environment values planted in the fixtures are asserted absent from the report.

| Case | Fault | Expected refusal |
| --- | --- | --- |
| `current-fleet-complete-fills` | none | exit 0, all checks true, `authorizes_contraction` false |
| `stale-serving-build` | a second registry row at another commit, heartbeat 60 seconds old | `registry_builds_current` false while the fill and count checks stay true |
| `stale-serving-build-legacy-boundary` | the same row with a heartbeat exactly 600 seconds old | `registry_builds_current` false |
| `stale-pod-image` | the serving Pod's spec and `imageID` name another digest | `pod_images_current` false while registry and fill checks stay true |
| `terminating-old-ready-pod` | an extra Ready Pod with a deletion timestamp and an old image | `pod_images_current` and `pods_fully_serving` false |
| `pending-old-ready-pod` | an extra Pending Pod carrying an old image | `pod_images_current` and `pods_fully_serving` false |
| `unfinished-fill` | one required fill has `done_at = null` | `required_fills_complete` false while registry and image checks stay true |
| `missing-fill` | one required fill has no row | `required_fills_complete` false |
| `unknown-serving-builds` | the registry is empty | `registry_nonempty` false |
| `stale-build-announcement` | the newest announcement names another commit | `latest_build_announced` false |
| `unobserved-deployment-generation` | `observedGeneration` lags `generation` | `deployment_converged` false |
| `empty-serving-pods` | no Pods | `pods_fully_serving` false |
| `database-error-redaction` | `psql` fails and echoes the URL | exit 1 with no credential in the output |
| `empty-fill-list` | `fills: []` | exit 2 before any database read |
| `duplicate-fill-list` | a repeated table name | exit 2 before any database read |

These fixtures exercise the probe's own logic against controlled responses.
They prove nothing about a real deployment.

## Bazel inputs

A `sh_test` for the fixture script needs both new scripts in `srcs`/`data`, plus these runtime data files:

- `packages/envoy/scripts/lib/pg-url.sh`, sourced by the probe;

- `packages/envoy/internal/dispatch/processes/processes.go`, read for `LiveWindow`;

- `packages/envoy/internal/dispatch/store/ownerlock.go`, read for `OwnerLockLegacyWindow`.

The test invokes the probe with `bash`, so the probe does not need to be executable in the sandbox.
`kubectl`, `psql`, `jq`, `sha256sum`, `date`, `mktemp` and `sed` must be available on the test's `PATH`; the test supplies its own fake `kubectl` and `psql`.
