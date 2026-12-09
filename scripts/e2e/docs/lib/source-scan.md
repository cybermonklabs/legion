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
`parseShellFile` and `parseShellText` expose that same cached parser to the start scan, and `walkShell` visits every syntax node, including commands and assignments in branches and functions that the source walk need not run.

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
  A start is a `start_held`, `start_kept` or `start_process`, a `held-port.py exec`, an `env`, or a `docker run` or `docker create`.
  A name is a secret's where it ends in `DATABASE_URL`, `DSN`, `TOKEN`, `PASSWORD`, `SECRET`, `PEM`, `PEM_B64`, `SEED` or `_KEY`; a name that ends in `_FILE` is a path.
  A `--setting NAME=value` among the options of `start_held` or `start_kept`, before their first standalone `--`, gives its value through the environment, and `--pass NAME` gives the name alone, so they pass, and so does a `docker run -e NAME` whose value docker reads from its own environment.
  A `--setting NAME=value` after that `--` is the service's own argument, and a `--pass NAME=value` gives `held-port.py` the value as its own argument, so each counts.
  Its reader accepts a small grammar and refuses every word or array-name mention outside it, by file and line.
  A setting's name, before its first `=`, must be literal text; its value may be opaque, but an expansion that can split into additional words is refused.
  An option is read from the whole shell word, including all quoted pieces, and the next word is consumed only when that whole option word takes a separate argument.
  An `env` command must be literal text or a quoted scalar proved by the file's leading literal `readonly` declarations.
  Every Docker invocation is read: the known global options are skipped to a literal subcommand, a subcommand other than `run` or `create` is no start, and an unread global option or subcommand is refused rather than read as no start.
  Among a wrapper's own options, a word that is neither an option it knows, that option's argument, nor a whole array splice is refused.
  An array a start splices is clean only when every mention of its name belongs to a literal assignment, a `setting_flags` fill or a whole, unmodified, quoted array splice.
  A name used elsewhere, including a command argument, index, count or nameref target, refuses that array at every start that splices it.
  A writer whose target name is computed rather than literal text (a `read`, `mapfile`, `readarray`, `printf -v`, `getopts`, `unset` or declaration target, a nameref's target, an `eval`, or an expansion in an arithmetic expression) may write any array, so it refuses every splice of its file.
  Every assignment in the file counts at every splice, and copied arrays are read through the arrays they splice.
  `setting_flags` (lib/rig.sh's function, which fills the array) is read through each call of it in the file that splices it.
  A `--setting` in an array passes among a wrapper's own options and counts after its first standalone `--`.
  Shell text inside a heredoc is data: the guard reads the starts of the script itself, not the script a heredoc writes.
  The rows name every refused word, not only the first, and hold the tree's exact exceptions in sorted order with a reason for each.
  The source scan reads scripts in name order, so the rows do not depend on file-system order.
  Another row holds that the scan refuses nothing but the one `eval` of `plan-pointer-drive.sh`, which reads a stand-in's recorded arguments back by design, so a new library that the scan cannot read fails the suite.

- The third plants trees of its own and holds the scan to the shapes it must find and the ones it must leave alone.

Each review round of the guard found a form that the reader of its day read as clean, and each fixed the forms it named.
Round one stopped exempting a `--setting` or `--pass` word wherever it stood on the line.
Round two read a `--setting` array where it is spliced and took an `env` with options before its settings as a start.
Round three read the scripts in name order, read `setting_flags` calls and copied arrays, refused arrays filled at run time, and listed every refused word of a start.
Round four replaced the line reader with the syntax-tree walk and refused names in quoted pieces or built from expansions, `env -S`, glued setting options, unread builtin options and unread splice operators.
Round five found that the reader still read a word it did not model as clean: an unresolved quoted `env` command, a Docker option with quoted pieces, a Docker global option before `run`, and an array written by a command the reader did not model.
So the reader now accepts only the grammar above and refuses everything else, and a reviewer checks the grammar's default rather than a list of spellings.

A script gives a service a secret through its environment: `start_with_settings` and the `--setting` list of `start_held` and `start_kept` ([`lib/rig.sh`](./rig.md#librigsh)), or `exec_with_env` for a program that is no service of the rig.
A program that keeps the rest of the script's environment, as `go test` of `dispatch-served-addresses.sh` does, takes its settings as assignments in front of its command (`NAME=value go test …`), which bash puts in its environment and in no process's arguments.
A `docker run` gives a container a generated password through `--env-file`, a file of the run's own that only its user reads (`umask 077`).

## The line reader

`lib/script-functions.ts` has a line reader of its own, `sourcedLibraries`, which finds the libraries whose functions a harness extracts from a script.
It takes a `. ".../lib/<name>.sh"` line that stands alone as a library of `scripts/e2e/lib`, and skips one that names a library under `packages/`, such as the line `rig.sh` writes for `exec-env.sh`, which `scanSources` reads.
A library it misses leaves its helpers out of the names `nameMissingHelpers` knows, so a call of one ends as a bare exit 127.
It is no guard for secrets: the scan above reads what that reader cannot.
