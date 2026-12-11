# Daily ledger

This package reads issue steps, transcript turns, pull requests and checks into a local SQLite store. It computes a clock and bucket hours for each issue, then publishes one reading and sends a wake.

## Configuration

Create `~/.config/superv/config.json` outside the checkout:

```json
{
  "projects": [{"key":"ACME","host":"host-one","repo":"example/app"}],
  "readingIssue":"ACME-1",
  "wakeRole":"operator"
}
```

Each project entry maps a transcript-store host to a project key and its repository. The run reads the issue's resolved repository from the issue record. `readingIssue` is the issue that holds `ledger-reading.md`; `wakeRole` is the Envoy role that receives the wake. A missing or invalid configuration stops the run.

Install the dependencies with `bun install --ignore-scripts` at the repository root and run `bun packages/contracts/scripts/gen-api.ts` to generate the Dispatch client types. Check this package with:

```sh
bun test scripts/superv
bunx tsc --noEmit -p scripts/superv/tsconfig.json
```

## Run

```sh
bun scripts/superv/run.ts --day YYYY-MM-DD --dry-run
bun scripts/superv/run.ts --day YYYY-MM-DD
```

The dry run writes the store and a local reading but sends nothing. Inspect the reading before a live run. The live run uploads the reading and sends one wake. `--today` uses the current UTC date. `--issues ACME-1,ACME-2` reads only those issues and does not upload or send a wake.

The store is `~/.local/state/superv/superv.db`. A separate exclusive lock stops concurrent runs. GitHub reads share this package's 150-point rolling-hour budget and record their costs in the store. A source that is not read is unknown, not zero. Without slot observations, dependency waits and returns from slotless steps remain unknown until a gated start task proves a slot is held. Those hours do not enter another bucket; the reading shows idle-wake evidence beside them. An open child is treated as a possible wait, so the unknown interval can include time in the slotless awaiting-children phase.

Before a named-case verdict, read each dependency that appears open with `dispatch read --issue <KEY>`. Confirm its current status and parent. If it closed or moved, use its dated event to end the window, then recompute the case.

## Timer

The service reads `~/.config/superv/runtime.env`. Set `PATH`, `DISPATCH_HOST`, `DISPATCH_SESSION_ID`, `DISPATCH_STATE_DIR`, `ENVOY_CONFIG_FILE`, `ENVOY_MACHINE_ID`, and `SUPERV_RUN_SCRIPT` there. `SUPERV_RUN_SCRIPT` is the absolute path to this checkout's `scripts/superv/run.ts`; `PATH` must include the installed `bun`, `tq`, `dispatch`, and `gh` commands.

Link `units/superv-daily.service` and `units/superv-daily.timer` into `~/.config/systemd/user/`, run `systemctl --user daemon-reload`, and enable the timer with `systemctl --user enable --now superv-daily.timer`. The timer runs at 00:30 UTC and catches up after downtime.
