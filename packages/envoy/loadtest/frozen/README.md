# Frozen verification tools

## Private runtime inputs

Export `COPY_BUCKET` before creating a run, rendering a shaped Job, or starting either run process.
Use the bucket name alone, without `gs://` or an object prefix.
There is no default.
Keep the value in private runtime configuration, not in a committed params file.

`new-run.sh` records a SHA-256 identity in the private run directory's `copy-bucket.sha256`.
`submitter.sh`, `poller.sh`, and `analyze/climits.sh` require the same input before they access a manager or bucket.
A missing identity or a different input refuses the run.
Create a new run directory when the bucket changes.
Do not invent an identity for an old run.

The shaped renderers pass `COPY_BUCKET` to each Job.
The object reader, uploader, evidence trap, submitter log locator, and local storage stub use that input.
The selected deployment runner must write its logs to this same bucket.
Keep generated Job specifications, receipts, logs, run directories, and caches private.
They can contain deployment configuration.

Export `GKE_PROJECT` before starting a poller that uses the default Cloud Logging reader.
The log reader and `quotas.sh` require that private cloud project input.
Neither command has a project default.
They refuse a missing input before creating output or calling cloud APIs.
When `CLOUDLOG` is unset or empty, the poller checks and exports `GKE_PROJECT` before loading or changing run state.
An explicit `CLOUDLOG` override keeps its own input contract.
The log reader uses that input in every paged request's `resourceNames`.
The quota reader uses it in both cloud CLI calls and both project API URLs.
Keep quota output and downloaded logs private.
Pass `quotas.sh` an output directory outside the checkout.

`FROZEN_REMOTE_TEST_DIR` must name the external runner bundle.
The runner and its adjacent `pkgcache-env.json` must match the independent digests in `runtime/frozen-remote-test.sh`.
The tools do not select a newer runner or accept digest overrides.
Never copy those external files into this source tree.

## External limits cache

The cache root must resolve outside the owning checkout root reported by Git.
Cache preparation refuses when Git cannot establish that root, including a non-colocated jj workspace.
Root discovery ignores inherited `GIT_DIR`, `GIT_WORK_TREE` and `GIT_COMMON_DIR`.
An existing staged entry and its descendants must contain no symbolic link.
Both limits renderers and the limits analyzer require `FROZEN_LIMITS_CACHE`.
They stage `packages/envoy/loadtest/limits-job` from the exact `LIMITS_SCRIPTS` commit into a temporary sibling directory.
An atomic rename publishes each staged cache entry.
Reuse requires that the pinned source files match both the staging manifest and their Git blobs.
The archive remains byte-identical.
Before invoking any archived script, the tools compare `COPY_BUCKET` with the bucket in its `lib.sh` and `stage.sh`.
An absent or different input refuses rendering and analysis without printing either value.
These pinned scripts cannot use another bucket without a new `LIMITS_SCRIPTS` pin.

Use a private scratch directory for this cache.
Do not copy it into `frozen/limits-scripts/` or include it in a source commit.
Set `REPO_GIT` when the pinned source objects are not in the deployment's default repository cache.
The params retain the source commits, copy generations, checksums, selectors, deadlines, and resource sizes.

## Local fixtures

The storage and cache fixtures call the actual commands with temporary inputs.
They do not create cluster Jobs or run product measurements.
Run them from a writable test scratch area with `PYTHONDONTWRITEBYTECODE=1`.
The smoke fixture also checks the shaped payload, declared arguments, resources, labels, and admission behavior.

- `python3 -B tests/copy-bucket-test.py`
- `python3 -B tests/limits-cache-test.py`
- `python3 -B tests/cache-boundary-test.py`
- `python3 -B tests/bucket-collect-test.py`
- `python3 -B tests/project-input-test.py`
- `bash tests/poller-log-test.sh`
- `bash tests/smoke-test.sh`
- `bash stub/stub-test.sh`
- `bash tests/poller-patterns-test.sh`
- `python3 -B tests/external-runner-test.py`

The limits fixture exercises both renderers and the analyzer's `CLIMITS-WAITING` path.
It does not execute an archived analysis report.

## Source collection

Synchronize active private source files before recollecting them.
The collector refuses a shaped storage helper that accepts a missing bucket or replaces the caller's bucket.
`inputs/SOURCES` records the active source digest and the committed copy digest.
The synchronization command preserves these checks and excludes external runtime bundles and generated cache entries.

Publish selected source paths on clean product ancestry.
Do not publish a commit whose parents contain private source, even when its final tree is sanitized.
