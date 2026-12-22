# lib/dispatch-driver.sh

Shared checkout evidence, work isolation and commands for [`dispatch-task-form-rows.sh`](../dispatch-task-form-rows.md) and [`dispatch-witness-classes.sh`](../dispatch-witness-classes.md).
Sourced, never run: it defines the `dispatch_driver_*` functions below.
The caller supplies `root`, `out`, `allow_dirty` and `pg_bin`.

```bash
. "$root/scripts/e2e/lib/dispatch-driver.sh"
dispatch_driver_record scripts/e2e/dispatch-witness-classes.sh
dispatch_driver_isolate_work
```

`dispatch_driver_record PATH` resolves `out` to an absolute path and sets `commit` to the checkout's `HEAD`.
It refuses an output directory that already holds `statuses`.
It writes the caller's repository path, checkout commit, committed blob hash, executed file hash and dirty-run flags to `driver.txt`, and the checkout's porcelain status to `checkout-status.log`.
A dirty checkout or mismatched driver hash is refused unless `allow_dirty` is nonzero.
`PATH` is the driver's own path, not this helper's.
It derives the driver's error prefix from `PATH` and passes it explicitly to `dispatch_driver_refuse PREFIX MESSAGE...`, which prints it and exits `2`.

`dispatch_driver_isolate_work` sets `work` to `$out/work` and puts `HOME`, `TMPDIR`, the XDG directories, Go and Bun caches and `PLAYWRIGHT_BROWSERS_PATH` under it.
Before it moves `HOME` it puts links to the real `bun`, `bunx` and `python3` first on `PATH` ([`lib/host-tools.sh`](./host-tools.md#libhost-toolssh)), since every later step starts them by name under that `HOME`.
It sources `host-tools.sh` from `root` only where `host_tools` is not yet defined, which is the one use it makes of `root`.
It preserves supplied `GOMAXPROCS`, `GOGC` and `GOFLAGS`, defaulting to `6`, `60` and `-p=6`.
It unsets inherited database URLs, deployed-server selection and alternate-process builds.
It defaults an empty `pg_bin` to `pg_config --bindir` and exports it as `DISPATCH_E2E_PG_BIN`.
The task-form driver saves its optional Go database URL before this call, and separately unsets `DISPATCH_E2E_WITNESS`.
Each Job of `scripts/e2e/structural-witness-job.sh` runs this call first, before it clones, from the text of `lib/host-tools.sh` and this library that the driver writes into the Job's script, in that order, and holds to their blobs: the Job has no checkout and no `root`, and `host_tools` is already defined.
The Job unsets `CI` itself, which this call leaves.

`dispatch_driver_log_check NAME COMMAND...` writes the command's output to `$out/NAME.log`, appends `NAME=exit` to `statuses` and returns that exit status.
Each driver's own check function applies its failure policy: the task-form driver records any step failure as final status `1`; the witness driver preserves the first failed step's status.
Argument parsing, source reconstruction, assertions and result layouts stay in each driver.

`dispatch_driver_in_dir DIR COMMAND...` runs the command in a subshell in `DIR`.
`dispatch_driver_fetch_history` fetches main and release-tag history from origin, unshallowing a shallow checkout.

`dispatch_driver_playwright DIR REPORT PROJECT SPEC PATTERN` runs the selected spec from `DIR`, the dispatch package, with `PLAYWRIGHT_JSON_OUTPUT_NAME=REPORT`.
It uses `--config=e2e/playwright.config.ts`, the explicit project, `--workers=1`, `--max-failures=0` and `--reporter=list,json`.
A nonempty pattern becomes `--grep PATTERN`; an empty one adds no narrowing argument.
The task-form caller intersects its fixed row pattern with the user's pattern before this call, and the witness caller passes the user's pattern directly.

`dispatch_driver_keep_results DIR DEST` creates `DEST` and copies JSON files, `error-context.md` and `trace.zip` from `DIR/e2e/test-results` with `cp --parents`.
A failed creation of `DEST` or a failed copy returns nonzero, which the caller records.
The task-form driver chooses `results/<name>/`; the witness driver chooses `results/`.
Each caller runs it before another Playwright run can replace the results.
`dispatch-driver.test.ts` runs it as the drivers' check function does, on the left of `||`, over a temporary package's results, a `DEST` path through a regular file and a `DEST/e2e` that is a regular file.

Every function has a driver-specific or helper-specific prefix so the settings reader's single shell namespace does not combine it with another proof's function.
The settings reader's exception at `scripts/e2e/lib/start-settings.test.ts` describes the check runner's literal programs and the absence of secret-named settings in their arguments.
It reads the in-directory runner through its callers' literal `bun`, `bunx`, `go` and `env` programs, so that site needs no exception.
