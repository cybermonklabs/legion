# lib/released-plugins.sh

`released-plugin-once.sh` and `released-plugin-late-btw.sh` source it, and it does what they share.

- `released_packages` downloads each package that `released-plugins/pins.json` names, checks its integrity, and unpacks it.
  The file is the only place that names a version and its hash.

- `released_programs` finds the three programs.
  `LEGION_TEST_OMP` defaults to `/opt/omp/bin/omp`.
  Without `LEGION_TEST_CLAUDE` and `LEGION_TEST_CODEX`, it downloads the releases in `.claude-code-pin` and `.codex-pin` for x86-64 and checks them against the integrities in `bazel/tools/tools.MODULE.bazel`.

- `released_builds` builds the listener and the rows, and `released_dispatch_builds` builds Dispatch and the dashboard.
  `RELEASED_PLUGINS_LISTENER` names a listener that is already built.

- `released_arguments` reads `--control <name>`, and `released_control_fails` names the control's rows and the words with which each must fail.
  The control's patch goes on a copy of the two files that it can change, and the listener builds with that copy as an overlay.

- `released_rows` runs each case on each plugin as a run of its own, with a timeout of its own (`RELEASED_PLUGINS_ROW_TIMEOUT`), so one row that waits in vain leaves the others their time.
  For a row that fails, it prints the lines of the test and the last 40 lines of the row's log.
  `RELEASED_PLUGINS_ONLY` takes comma-separated case numbers, plugins, or `<number>/<plugin>`.
  `RELEASED_PLUGINS_EVIDENCE_DIR` names the directory of the logs.

The rows are Go tests of `packages/envoy/cmd/dispatch` with the build tag `e2e`.
Each one starts `released-plugins/host.ts`, which runs one program on a stand-in model and takes commands as JSON lines:

| Program | How it runs | What counts as shown |
| --- | --- | --- |
| Oh My Pi | `omp --mode rpc` with the package's `dist/envoy.js` | the `envoy-message` cards and the user messages of the session file |
| Claude Code | `claude -p` on a JSON stream with `--plugin-dir` | the user rows of the transcript |
| Codex | the terminal program with `--no-daemon`, and the package installed from a local marketplace | the user messages of the rollout, and what the plugin's hooks put into a turn |

Two kinds of text do not count, since they are no delivery.
One is the list of what people wrote in the last 72 hours.
The other is the prompt in which `claude-envoy` quotes a message again that arrived while a request ran.
A comment's words count once for each time that they stand in what is left, since one text of Codex can hold several messages.
The stand-in model makes the calls that a row asks for in the first turn, such as `envoy_subscribe`, and answers every other turn with a word.
`kill`, `pause` and `end` act on the program and all processes under it, since Claude Code and Codex run the plugin's server as a child.
