# lib/source-scan.ts

`scanSources(tree, scripts, assumptions)` reads each of `scripts` as bash parses it, and names, for every `.` or `source` command a script runs, the file the shell reads there.
Where it cannot name the file, it refuses the command by name and says why.
It answers `{ read, refused }`: every file it read, and each refusal as `<path>:<line>: <command>: <why>`, or `<path>: <why>` for a script it cannot parse.
A refusal is never a skip: a source whose file is not known fails the row that asks for no refusal, so a library the scan could not read is never read as clean.

It reads shell through the syntax tree that `shfmt --to-json` prints.
A source is therefore a command in any command position: after `;`, `&&` or `||`, in a branch, a loop, a block or a function, in a substitution or a test, behind `builtin` or `command`, and in the text of a trap.
Text inside quotes or a heredoc is no command.
The scan walks the scripts in the order the shell runs them and carries what each variable, each argument of the running function, `$0`, `${BASH_SOURCE[0]}` and the working directory hold, so a source is read through what the shell holds at that line, and not through an assignment below it or in a subshell.
The header of `lib/source-scan.ts` lists each rule.
`lib/source-scan.test.ts` holds each one on scripts planted in a tree of its own, laid out as the checkout is, and its "known limits" rows show what the scan does not follow.

`assumptions` says what the scan takes as given about the environment its scripts run in.
`unset` names variables of the environment to read as unset, so a script's `${NAME:-default}` reads its default.
`programs` names variables that name a program to run, so a command named by one is that program and never `source`.

## What it needs

The scan builds its parser, `shfmt`, with `go install mvdan.cc/sh/v3/cmd/shfmt@v3.14.1`, into a directory of its own, once per process, and removes that directory when the process exits.
So `bun run test:e2e-lib` (`bun test --parallel=8 --timeout 200000 scripts/e2e/lib`), where `lib/source-scan.test.ts` and `lib/start-settings.test.ts` use the scan, needs `go` on `PATH` (`SOURCE_SCAN_GO` names another binary) and the Go module proxy, or a module cache that already holds that version.
Go checks the module against its checksum database, and the build runs with `GOTOOLCHAIN=local`.
Where it cannot build `shfmt`, the scan throws, naming the `go install` command and why it failed, and every row that scans fails by that name.
In the Bazel layout, `//scripts/e2e/lib:bun_test` runs outside the sandbox with the host's Go, as `lib/held-port.test.ts` does, and holds the shell libraries of other packages that the e2e scripts source: `packages/envoy/scripts/lib/exec-env.sh`, which `lib/rig.sh` sources at its first start with settings, and `packages/pi-envoy/scripts/role-takeover/clients.sh`.

## The start scan

`lib/start-settings.test.ts` holds one rule: no start of an e2e script gives a service a secret in its command line, which every user of the machine reads for as long as the process runs.
Its rows are of three kinds.

- The first group drives `lib/rig.sh`'s `start_with_settings`, and `start_held` with `--setting`, with a sentinel password.
  It reads, for each, every argument vector of the chain (a `python3` and an `env` first on `PATH` record theirs and exec the real programs), the live `/proc/<pid>/cmdline` of the service and of what it started, and the service's own `/proc/<pid>/environ`.
  The service must hold the password in its environment, and no other of the driver's, and no argument vector may hold it.
  The same two starts written with `env -i NAME=value` in their arguments (after `start_process`, or after the `--` of `start_held`) are the controls, which must leak the sentinel, so a clean reading is known to mean something.
  The rows run on Linux with `bash`, `python3`, `env` and `sleep`, and a host without them fails each by name under `GITHUB_ACTIONS` and skips outside it.

- The second reads every script of `scripts/e2e` and `scripts/e2e/lib`, and every file a source in one of them reaches, through the scan, for a start whose arguments carry a secret-named setting.
  A start is a `start_held`, `start_kept` or `start_process`, a `held-port.py exec`, an `env`, whatever options come before its settings (`-i`, `-u NAME`, `-C DIR`, `-`), or a `docker run` or `docker create`.
  A name is a secret's where it ends in `DATABASE_URL`, `DSN`, `TOKEN`, `PASSWORD`, `SECRET`, `PEM`, `PEM_B64`, `SEED` or `_KEY`; a name that ends in `_FILE` is a path.
  A `--setting NAME=value` among the options of `start_held` or `start_kept`, before their first standalone `--`, gives its value through the environment, and `--pass NAME` gives the name alone, so they pass, and so does a `docker run -e NAME` whose value docker reads from its own environment.
  A `--setting NAME=value` after that `--` is the service's own argument, and a `--pass NAME=value` gives `held-port.py` the value as its own argument, so each counts.
  A value is read as the shell reads its word, quotes and backslashes included, and one written whole in the script's text, with no `$` or backquote in it, is in the repository already, so it counts nowhere.
  A settings array spliced into a start (`"${settings[@]}"`) counts as each setting it holds, at every splice and written where the splice stands: a `--setting` it holds passes among the options of `start_held` or `start_kept` and counts after their `--`.
  An array is read from what its own file assigns it, every assignment counting at every splice, through each array of that file it splices, and through each call of `lib/rig.sh`'s `setting_flags`, which fills `setting_flags` with a `--setting` for each word it is given.
  The row names each start by its file and line.
  A splice of an array its own file does not write out, or of one whose words come at run time (a command substitution, `"$@"`, an expansion outside quotes, a setting whose name is a variable such as `"$name=$value"`, a splice of an array the file does not write out, or a fill by `mapfile`, `readarray`, `read -a` or the assignment of one element), cannot be read, and neither can an expansion outside quotes or a setting whose name is a variable among an `env`'s settings, so each is refused by name, every one of a start and not only its first.
  A second row holds the refusals the tree has, in the order of their text, as another holds the scan's refusals, and the scan reads the scripts in the order of their names, so no row depends on the order in which a file system lists them.
  Another row holds that the scan refuses nothing but the one `eval` of `plan-pointer-drive.sh`, which reads a stand-in's recorded arguments back by design, so a new library that the scan cannot read fails the suite.

- The third plants trees of its own and holds the scan to the shapes it must find and the ones it must leave alone.

A script gives a service a secret through its environment: `start_with_settings` and the `--setting` list of `start_held` and `start_kept` ([`lib/rig.sh`](./rig.md#librigsh)), or `exec_with_env` for a program that is no service of the rig.
A program that keeps the rest of the script's environment, as `go test` of `dispatch-served-addresses.sh` does, takes its settings as assignments in front of its command (`NAME=value go test …`), which bash puts in its environment and in no process's arguments.
A `docker run` gives a container a generated password through `--env-file`, a file of the run's own that only its user reads (`umask 077`).

## The line reader

`lib/script-functions.ts` has a line reader of its own, `sourcedLibraries`, which finds the libraries whose functions a harness extracts from a script.
It takes a `. ".../lib/<name>.sh"` line that stands alone as a library of `scripts/e2e/lib`, and skips one that names a library under `packages/`, such as the line `rig.sh` writes for `exec-env.sh`, which `scanSources` reads.
A library it misses leaves its helpers out of the names `nameMissingHelpers` knows, so a call of one ends as a bare exit 127.
It is no guard for secrets: the scan above reads what that reader cannot.
