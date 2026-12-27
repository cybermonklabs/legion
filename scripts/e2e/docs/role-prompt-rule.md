# role-prompt-rule.sh

- `role-prompt-rule.sh`

  every role composition runs in a real Oh My Pi process.
  The driver reads each process's `/proc/<pid>/cmdline` and the prompt file it names, then measures its composed role text.
  The daemon launches eight compositions with the current roles.
  `legion controller start` launches the operator's controller at a pseudo-terminal.
  Tasks sent through the daemon must reach each workflow role with its assigned address, and the child architect's address must name the root architect.
  The `unran-composition` control adds a role composition in a scratch copy that no process runs.
  Needs Oh My Pi (`LEGION_OMP_PATH`), `git`, `jj` 0.38 or later, loopback PostgreSQL and `/dev/ptmx`; no model route, cluster, Claude Code or tmux.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp.real \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  ROLE_PROMPT_RULE_EVIDENCE_DIR=/absolute/evidence/path \
  bash scripts/e2e/role-prompt-rule.sh
bash scripts/e2e/role-prompt-rule.sh --control unran-composition
```

Export `LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` before running the control command separately.
The first must name the native executable; an executable shell wrapper does not satisfy the driver's native-cache probe.
The proof needs Linux, `/proc`, `/dev/ptmx`, `go`, `git`, `jj` 0.38 or later, `awk`, `tar`, `bun` and `python3`.
Install the checkout's Bun dependencies first.
The PostgreSQL host must be loopback; `LEGION_E2E_NATS_BIN` can name the native `nats-server`, otherwise the library builds its pin.
No Docker, cluster, kube context, Claude Code, tmux or model route is used.

The driver, `TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive`, boots the whole daemon through `run`.
The root architect, planner, child architect, implementer, tester, reviewer, merger and daemon controller run under real `legion worker-shim` processes.
The operator controller runs through `legion controller start` at the driver's pseudo-terminal.
The proof starts its own JetStream broker on a loopback address of the run's own.
Each daemon-launched pane takes the tasks the daemon publishes to its role as Envoy cards from this checkout's Envoy listener, on a `natsd` of the driver's own (`paneEnvoy`); the daemon's notices go to the whole-daemon harness's `noticeListener`.

For each process, the driver reads its own `/proc/<pid>/cmdline`, not the shim's arguments, and opens the file named by `--append-system-prompt`.
It compares that file with an independent composition snapshot plus the launch's repository, addressing and deployment parts.
It sends tasks through the daemon and checks each workflow role's address in the model request.
It also checks that the child architect's address names the root architect.
The final step prints a `composed size:` row for every composition that ran: process, file bytes, composed bytes and launch path.
Each built-in issue role without a measured launch fails at `composition-ran`.

The control copies the checkout into scratch storage and adds `unran-proof-role` to the composer, using the merger's prompt parts.
The driver starts no process for that role.
The control builds and runs the driver from that copy.
The control passes only when `step8-every-composition-prints-its-composed-size` fails at `composition-ran` and names `unran-proof-role`.
It fails where the mutation finds no line to change, where the driver passes, and where the driver fails at any other step or assertion.

The run uses the whole-daemon harness's Dispatch board, a GitHub stand-in with no repository role file, a real NATS broker, a real Envoy listener for the panes' tasks, placeholder App credentials and model stand-ins.
The controller's project lookup returns no default repository.
Seeded worker start tasks must finish delivery before the proof sends its own tasks.
`ROLE_PROMPT_RULE_EVIDENCE_DIR` keeps the transcript, broker, Envoy listener, `natsd` and daemon logs, and driver output.
Work directories and compiled binaries use `TMPDIR`.
The entry script prints `role prompt rule e2e: PASS` only after all eight steps pass.
