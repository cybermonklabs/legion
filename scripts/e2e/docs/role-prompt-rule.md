# role-prompt-rule.sh

- `role-prompt-rule.sh`

  every composition in `packages/daemon/internal/prompts/size_test.go` runs in a real Oh My Pi process.
  The driver reads each process's `/proc/<pid>/cmdline` and the prompt file it names, then measures its composed role text.
  The daemon launches eight compositions with the current roles.
  `legion controller start` launches the operator's controller at a pseudo-terminal.
  The five sub-owner compositions have no production launch path, so the driver starts those processes directly and reports that limitation.
  Tasks sent through the daemon must reach each workflow role with its assigned address, and the child architect's address must name the root architect.
  The `over-ceiling` and `within-ceiling` controls add exactly 501 and 499 bytes to the merger's prompt part in a scratch copy.
  Needs Oh My Pi (`LEGION_OMP_PATH`), `git`, `jj` 0.38 or later, loopback PostgreSQL and `/dev/ptmx`; no model route, cluster, Claude Code or tmux.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp.real \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  ROLE_PROMPT_RULE_EVIDENCE_DIR=/absolute/evidence/path \
  bash scripts/e2e/role-prompt-rule.sh
bash scripts/e2e/role-prompt-rule.sh --control over-ceiling
bash scripts/e2e/role-prompt-rule.sh --control within-ceiling
```

Export `LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` before running the control commands separately.
The first must name the native executable; an executable shell wrapper does not satisfy the driver's native-cache probe.
The proof needs Linux, `/proc`, `/dev/ptmx`, `go`, `git`, `jj` 0.38 or later, `awk`, `tar`, `bun` and `python3`.
Install the checkout's Bun dependencies first.
The PostgreSQL host must be loopback; `LEGION_E2E_NATS_BIN` can name the native `nats-server`, otherwise the library installs its pin.
Hosted runs use the executable installed by `.github/actions/install-omp` from `.omp-pin`.
No Docker, cluster, kube context, Claude Code, tmux or model route is used.

The driver, `TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive`, boots the whole daemon through `run`.
The root architect, planner, child architect, implementer, tester, reviewer, merger and daemon controller run under real `legion worker-shim` processes.
The operator controller runs through `legion controller start` at the driver's pseudo-terminal.
No production path starts a task sub-owner at this head: the driver starts those five Oh My Pi processes directly and prints a `departure:` line for each.
Those starts prove composition size, not daemon launch support for sub-owners.
The proof starts its own JetStream broker on a loopback address of the run's own.

For each process, the driver reads its own `/proc/<pid>/cmdline`, not the shim's arguments, and opens the file named by `--append-system-prompt`.
It compares that file with an independent composition snapshot plus the launch's repository, addressing and deployment parts.
It sends tasks through the daemon and checks each workflow role's address in the model request.
It also checks that the child architect's address names the root architect.
The final step prints a `composed size:` row for every composition in `size_test.go`: process, file bytes, composed bytes, ceiling and launch path.
Missing compositions fail at `every-composition`; excessive bytes fail at `within-ceiling`.

The controls copy the checkout into scratch storage and add exactly 501 or 499 bytes to `roles/merger.md`.
Both build and run the driver and `TestEachComposedRoleTextHoldsItsCeiling` from that copy.
`over-ceiling` succeeds only when the driver fails at `step9-every-composed-prompt-is-within-its-ceiling` / `within-ceiling` and the size test fails.
`within-ceiling` succeeds only when both pass.
The merger's recorded ceiling must therefore equal its unmodified composed size plus 500 bytes.
The assertions are not relaxed to accommodate earlier-head ceilings.

The run uses the whole-daemon harness's Dispatch board, a GitHub stand-in with no repository role file, a real NATS broker, placeholder App credentials and model stand-ins.
The controller's project lookup returns no default repository.
Seeded worker start tasks must finish delivery before the proof sends its own tasks.
`ROLE_PROMPT_RULE_EVIDENCE_DIR` keeps the transcript, broker and daemon logs, and driver output.
Work directories and compiled binaries use `TMPDIR`.
The entry script prints `role prompt rule e2e: PASS` only after all nine steps pass; each control reports its own expected outcome.
