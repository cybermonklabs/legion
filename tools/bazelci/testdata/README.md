# tools/bazelci/testdata

The fixtures of `tools/bazelci/execlog`, `tools/bazelci/bep` and `tools/bazelci/cmd/bazel-cache`, captured from real Bazel and Playwright runs.
Each captured fixture directory holds `command.txt`, the exact commands that made it, including setup commands.
The native and Playwright captures remain in `tools/bazelci/cmd/bazel-capture`.
The artifact collector, uploader, sweep, replay simulator and S3 request recorder are removed.
Their exclusive fixtures are removed too.
The retained `artifacts/` and `uploads/` results exercise the surviving invocation and report readers, not a cache writer.
Their retired generators' original commands remain as provenance in their `command.txt` files.

## The workspaces the captures run

| Directory | What it is |
| --- | --- |
| `capture-ws/` | A separate Bazel workspace (`MODULE.bazel`, `.bazelversion` 8.9.0; also captured under 9.3.3). It has passing, failing, timed-out, sharded and flaky tests; `reports_test` writes XML and Playwright reports; `browser_retry_test` embeds `playwright/report.json`; `gen` is a genrule. `inputs_test` exercises source content, data directories, unresolved and runfiles symlinks, empty directories and files, arguments, environment and platform properties, with values in `variant.bzl` and rules in `defs.bzl`. |
| `capture-ext/` | The module `ext`, which `capture-ws` takes by `local_path_override`. Its test has no main-workspace file in its runfiles tree, so its compact log has a `_main/.runfile` input without a digest. |
| `capture-playwright/` | A browser-free Playwright spec that fails without its marker, writes the marker, and passes on its retry (`retries: 1`). |
| `capture-playwright-projects/` | A browser-free spec with the named projects `chromium` and `firefox` and a nested `describe` suite. One chromium row fails and then passes on retry; other rows pass or are skipped. |

These are test data, not packages of the repository's own build.

## Native and Playwright captures

The original captures installed the two Go tools under a scratch directory:

```sh
GOBIN=/legion/scratch/tmp/infra-7803/bin go install github.com/bazelbuild/bazelisk@v1.31.0
GOBIN=/legion/scratch/tmp/infra-7803/bin go install github.com/buchgr/bazel-remote/v2@v2.6.4
```

From the repository root:

```sh
go -C tools run ./bazelci/cmd/bazel-capture playwright --scratch=/legion/scratch/tmp/infra-7803/capture
go -C tools run ./bazelci/cmd/bazel-capture playwright-projects --scratch=/legion/scratch/tmp/tmp.mvbQgK3MKm
go -C tools run ./bazelci/cmd/bazel-capture bazel --scratch=/legion/scratch/tmp/infra-7803/capture --bazel=/legion/scratch/tmp/infra-7803/bin/bazelisk --bazelisk-home=/legion/scratch/tmp/infra-7803/bazelisk --output-user-root=/legion/scratch/tmp/infra-7803/bazel-root --bazel-remote=/legion/scratch/tmp/infra-7803/bin/bazel-remote
go -C tools run ./bazelci/cmd/bazel-capture bazel --bazel-version=9.3.3 --scratch=/legion/scratch/tmp/infra-7803/capture --bazel=/legion/scratch/tmp/infra-7803/bin/bazelisk --bazelisk-home=/legion/scratch/tmp/infra-7803/bazelisk --output-user-root=/legion/scratch/tmp/infra-7803/bazel-root-9 --bazel-remote=/legion/scratch/tmp/infra-7803/bin/bazel-remote
```

Each capture's `command.txt` records its commands in order.
The native shapes use these commands, after the common flags below:

| Shape | Commands |
| --- | --- |
| `cold` | `bazel clean`; `bazel test <cache> //:pass_test //:reports_test @ext//:ext_test //:gen` with a new disk cache and empty bazel-remote; copies of the disk cache and testlogs. |
| `disk-hit` | `bazel clean`; the cold command on the cold run's disk cache. |
| `remote-hit` | PUT the cold disk cache into bazel-remote's HTTP API, CAS before AC; `bazel clean`; the cold command with a new disk cache. |
| `failure` | `bazel test <cache> //:fail_test` (exit 3). |
| `timeout` | `bazel test <cache> --test_timeout=3 //:timeout_test` (exit 3). |
| `sharded` | `bazel test <cache> //:sharded_test`. |
| `flaky` | Empty the marker directory; `bazel test <cache> --flaky_test_attempts=2 --test_env=CAPTURE_MARKER_DIR=<it> --sandbox_writable_path=<it> //:flaky_test`. |
| `audit` | `bazel clean`; the cold targets with `--nocache_test_results --noremote_accept_cached`. |
| `action-cache-hit` | `bazel shutdown`; the cold command again, served by Bazel's persistent action cache. |
| `expanded` | `bazel clean`; cold targets plus `//:sharded_test` without a cache; repeat after clean with `--execution_log_json_file` instead of the compact log. |
| `cut` | No Bazel invocation: decompress the cold log, cut inside its last spawn entry, and compress it again. |
| `variants/<name>` | Copy the capture workspaces, then change one input of `//:inputs_test`: source content, data, empty directory, symlink target, runfiles mapping, empty file, argument, environment or platform. Baseline, cached and audit runs establish equal keys; the changed-input runs establish different keys. |
| `bazel-9.3.3/<shape>` | Capture `cold`, `disk-hit`, `audit` and `expanded` with `USE_BAZEL_VERSION=9.3.3` and a separate output user root. |
| `query` | `bazel query 'deps(//...)' --output=streamed_jsonproto` over capture-ws, and `bazel query 'buildfiles(deps(set("//:fail_test")))'` (the BUILD file, `defs.bzl` and `variant.bzl` it loads, and the external files they load), by hand, not by bazel-capture: the graph and the package loads the failed-target writer's tests read (its `command.txt`). |
| `symlink`, `symlink-dirs` | By hand, not by bazel-capture, in their own small workspaces: a test whose data is a symlink to a file, and two whose data are symlinks to one directory, each failing after only the file the link reaches changed, with the failed run's BEP and `bazel query 'deps(...)'` (each `command.txt`). |

The Playwright captures install `@playwright/test@1.64.1` in a scratch directory and run the copied spec with `bunx playwright test --reporter=json`, `PLAYWRIGHT_JSON_OUTPUT_FILE` and an empty marker directory.
Neither spec opens a browser.

Without `--bazel` or `--bazel-remote`, the capture runs the pinned Go tools through `go run`.
The Bazel captures end with `bazel shutdown`.
Every Bazel command has `--output_user_root=… --host_jvm_args=-Xmx1536m` and an environment of `PATH`, `HOME`, `USER` and `TMPDIR` plus the explicit tool settings, because build events record the client environment.
Invocations use `--jobs=1 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048`, `--nozip_undeclared_test_outputs` and `--nobuild_event_json_file_path_conversion`.
The capture cache flags are `--disk_cache=<directory> --remote_cache=grpc://127.0.0.1:<port> --remote_upload_local_results=false --remote_download_minimal --remote_download_regex=.*testlogs/.*`.
These are fixture-capture flags, not the current CI cache policy.
The local bazel-remote uses uncompressed storage and loopback ports 19092 (gRPC) and 19093 (HTTP).

## The retained fixtures

| Fixture | What it holds |
| --- | --- |
| `playwright/report.json` | Playwright 1.64.1's real report of one flaky row: failed, then passed. |
| `playwright-projects/report.json` | The real multi-project report: nested suites, one retried chromium row, passing rows and skipped rows. |
| `bazel/<shape>/bep.json`, `execution-log.binpb.zst` | Native build events and compact logs for the shapes above. `expanded/execution-log.json` is Bazel's expanded log from a second invocation of those targets. |
| `bazel/cut/execution-log.binpb.zst` | The cold log cut inside its last spawn entry; `cut/command.txt` gives the cut. |
| `bazel/variants/<name>/execution-log.binpb.zst` | Real input-key equality and changed-input controls. |
| `bazel-9.3.3/<shape>/` | Native events and logs from Bazel 9.3.3, including its expanded log. |
| `bazel/cold/disk-cache/`, `disk-cache.txt` | The cold run's disk cache, retained for the execution-log reader's digest checks. |
| `bazel/cold/testlogs/` | Captured reports used by native-path and report-access security tests. |
| `artifacts/<case>/results/` | Captured results from the retired collector: `executed`, `served`, `sharded`, `retry` and uncached `audit`. They preserve manifest, UUID and report-association compatibility coverage. The served case is a remote hit of the executed case. |
| `artifacts/{executed,served,audit}/cache/invocation-id.txt` | Captured UUIDs retained for the readers' association checks. The audit cache originally held its UUID alone, with no action digest or disk-cache payload. All other writer-only cache files are removed. |
| `artifacts/served-proof.txt` | Each served report compared with the executed report by bytes and SHA-256. |
| `uploads/<case>/results/` | Captured `build`, `browser-retry`, `flip-pass`, `flip-fail` and `daily-fail` invocations. Ran, input-key diff, daily and Playwright reader tests still use them. Their writer-only cache payloads are removed. |

The artifact and upload captures originally used the retired `bep.Bundle` collector after real Bazel invocations at head `d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd`.
Their `command.txt` files describe that historical collection, not commands available today.
The retry, shard and audit captures preserve results that cannot be replaced with a passing invocation.
Git keeps no empty directory, so testlogs copies hold no `test.raw_splitlogs/` directory.
The local `.gitignore` re-includes captured `*.log` reports that the root `.gitignore` ignores.
