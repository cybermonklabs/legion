# plan-guidance.sh

- `plan-guidance.sh`

  Checks the system prompts the whole daemon supplies at launch against real scratch Dispatch.
  The first owner receives the boot copy, the next owner receives the edited file without a daemon restart, and the planner receives no guidance.
  The daemon's settings and `legion config check` report the configured file.
  The control runs first with the setting unset.

```sh
LEGION_OMP_PATH=/absolute/path/to/pinned/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/plan-guidance.sh             # → "plan guidance control e2e: PASS in <n>s", then "plan guidance e2e: PASS in <n>s", exit 0
LEGION_OMP_PATH=/absolute/path/to/pinned/omp LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/plan-guidance.sh --control   # the control alone → "plan guidance control e2e: PASS in <n>s", exit 0
```

The live proof that a deployment's plan guidance (`plan_guidance` in `legion.yaml`) reaches the launch of an owner and of no other agent.
It needs `go`, native `git`, `gh`, `tmux` and `jj` 0.38 or later, `awk` and `python3`, and a loopback `LEGION_TEST_PG_DSN` whose role may create and drop Dispatch's database, on a server that offers `pgvector`.
It needs no `bun`.
`LEGION_OMP_PATH` must name the real Oh My Pi build `.omp-pin` pins, not a launcher script or mise shim.
The script uses [`lib/process-tree.sh`](./lib/process-tree.md#libprocess-treesh)'s `native_program` for that path and `first_native` for `git`, `jj`, `gh` and `tmux`, exporting the native tools as `LEGION_<TOOL>_PATH`.
`LEGION_E2E_NATS_BIN` may name a `nats-server`; otherwise the shared driver builds its pinned version.
It makes [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s run twice, each with its own broker:
first the control, a test binary of `TestPlanGuidanceControlLive`, then the proof, one of `TestPlanGuidanceLive` (both in `internal/daemon/plan_guidance_live_test.go`, `-tags e2e`).
The control is the script again, run as a shell of its own with `--control`, so that run's exit trap and end mark are its own ([`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh)), and a control that fails ends the script with its status before the proof starts.
Any other argument is refused with exit 2.

The owner-steps fixture (`seededOwnerStepsRig`) creates a project and issue in scratch Dispatch and seeds the admitted issue before the daemon boots.
The daemon launches its architect from that record.
The test uses the operator claim API to launch the planner and the next issue's architect.
The runtime records each launch specification and captures the composed system prompt during the launch.

| step | read back as |
| :--- | :--- |
| `owner-has-guidance` | The architect's launch names `<state_dir>/plan-guidance.md`. Its system prompt holds the complete headed copy once between the launch addressing and the deployment instructions. |
| `owner-after-edit-has-new-guidance` | The next architect's prompt holds the edited copy and omits the old text. The first architect's captured prompt stays the same, and the daemon has one boot. |
| `worker-has-none` | The planner's launch has no guidance path, and its system prompt has no guidance heading or planted text. |
| `settings-serve-the-key` | `GET /legion/v1/state`, the route `legion state --json` prints, serves `settings.plan_guidance`, the guidance file's path |
| `check-config-names-it` | `legion config check`, built from this checkout, on a `legion.yaml` that names the same file, exits 0 and prints `plan_guidance: <path> — each owner's system prompt carries this guidance after its addressing; Legion requires none of it` |

The config-check child uses `tmuxBootEnviron` with the same `state_dir` that its YAML names, so its own launcher directory leads its `PATH`.
It inherits the real OMP and native tool paths that the script supplied and keeps the daemon's config validation unchanged.

With `plan_guidance` unset, `control-owner-has-none` and `control-worker-has-none` inspect both launches and their system prompts.
The owner check also requires the copy to be absent from the state directory.
`control-settings-omit-the-key` requires the state response's settings object to omit `plan_guidance`.
`control-check-config-omits-it` requires a successful config check with no `plan_guidance:` line.

The run uses a native NATS server, a standalone Dispatch server, and the fixture's local GitHub and Envoy stand-ins.
The runtime observes the launched system prompt at composition. Agent execution is outside this check.
`PLAN_GUIDANCE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps, under `control/` and `run/`, each run's transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
