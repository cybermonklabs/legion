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
`parseShellFile` and `parseShellText` expose that same cached parser to the start scan.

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

- The second reads every script of `scripts/e2e` and `scripts/e2e/lib`, and every file a source in one of them reaches, through the scan.
  It reads every simple command of those files in any command position, behind `builtin` or `command` (and `command -p`), and every literal text that bash parses as shell: the text of `bash -c` or `sh -c`, of `trap`, of `mapfile -C` or `readarray -C`, and a declaration's quoted `NAME=…` (`declare 'NAME+=(…)'`).
  A name is a secret's where it ends in `DATABASE_URL`, `DSN`, `TOKEN`, `PASSWORD`, `SECRET`, `PEM`, `PEM_B64`, `SEED` or `_KEY`; a name that ends in `_FILE` is a path.
  The rule is that a form the reader does not read exactly is refused, by file and line, and never read as clean.
  A word is read as the texts bash makes of it: its quoted pieces joined, each `$'…'` decoded, each brace expansion expanded, and each `${x…word}` both as the variable and as its word.
  A word whose text holds a secret-named `NAME=` followed by an expansion is a finding, glued forms such as `-eNAME=` and `--env=NAME=` included; a value written whole is in the repository already, so a `NAME=` of literal text is none.
  A word where an expansion builds the name before an `=` is refused, since it may be any name at run time.
  A variable, an array or a function's argument list that a write the reader sees fills with such a word carries it, and every argument that expands it is a finding (`NAME (through $x)`) or a refusal.
  The writes it reads are an assignment, before a command or in a declaration, a `for` variable, `read`, `mapfile`, `readarray`, `printf -v`, `set --`, a nameref, and the words a call gives a function of the scanned files.
  The value of a command substitution, and what `read` or `mapfile` takes from a here-string, a heredoc or a redirect, is read as the words of its commands or of that redirect.
  The reader reads all scanned files as one namespace, as one bash process does with the libraries it sources; a variable a function declares `local` is that function's own.
  It also refuses an `eval`, an expansion whose variable it cannot name (`${!x}`), a write or a declaration whose target name it cannot read of a value that carries a secret or an unread word (a `printf -v` glued to an expansion among them), a write of such a value through a nameref whose target it cannot name, and a word with an `=` that makes more than 64 texts; a nameref whose target it cannot name makes its variable unread, and so does a declaration option it cannot read, which may be `-n`.
  These commands put nothing in a process's arguments, since bash runs them itself, so the reader passes over them: an assignment before a command (`NAME=value cmd`), a declaration (`export`, `local`, `declare`, `typeset`, `readonly`), and the builtins `read`, `echo`, `printf -v`, and `printf` written as the bare command word.
  `command printf`, `env printf` and a path to a printf are read as any other command.
  A word of a settings channel goes to the service's environment alone, so the reader does not read it as an argument:

  | Command | Where a setting goes | Wrapper code |
  | --- | --- | --- |
  | `start_with_settings NAME K=V… -- COMMAND…` | each word before `--` is exported | `lib/rig.sh:175-183`, through `exec_with_env` |
  | `exec_with_env K=V… -- COMMAND…` | each word before `--` is exported | `packages/envoy/scripts/lib/exec-env.sh:50-56`, the export at `:111` |
  | `start_held` and `start_kept NAME … --setting K=V… -- COMMAND…` | the word after each `--setting` before `--` is exported | `lib/rig.sh:222-225`, `:291-293`, `_held_exec` at `:238-247`, `:267` |
  | `setting_flags K=V…` | each word becomes a `--setting` value of the array `setting_flags` | `lib/rig.sh:190-194` |
  | `isolated_exec KEEP K=V… -- COMMAND…` | each word before `--` is exported | `envoy-session-delivery.sh:584-594`, the export at `:591` |
  | `isolated K=V… -- COMMAND…` | each word before `--` is exported | `nats-callout-sessions.sh:559-568`, the export at `:563` |

  A word counts as a channel's only where it stands before the command's first literal `--` and before any word that may itself be `--`, one that is only an expansion: bash ends the wrapper's settings at such a word, and each word after it is read as an argument.
  A whole quoted splice of an array stays in the channel only where every write of that array the reader sees is a literal array assignment of settings with literal names and no expansion outside quotes, or, for `start_held` and `start_kept`, of `--setting` pairs or a `setting_flags` call.
  Any other write of the array (`read`, `mapfile`, `printf -v`, a word that is only an expansion, a copy of another array) ends the channel at that splice.
  Shell text inside a heredoc is data: the guard reads the commands of the script itself, not those of a script a heredoc writes.
  A row holds the tree's exact refusals, each a named exception with the reason its words hold no secret in a process's arguments, and a new refusal or an exception the tree no longer refuses fails it.
  Another row holds the findings to the list under "Secret-named settings whose value is no credential", and a finding off the list or a listed site the scan no longer finds fails it.
  The source scan reads scripts in name order, so the rows do not depend on file-system order.
  Another row holds that the scan refuses nothing but the one `eval` of `plan-pointer-drive.sh`, which reads a stand-in's recorded arguments back by design, so a new library that the scan cannot read fails the suite.

- The third plants trees of its own and holds the scan to the shapes it must find and the ones it must leave alone, with one planted control for each refusal class.

These are the limits of the reader.
A word that only expands a variable, such as `env "$x"`, is read through the writes of `$x` the reader sees, so a setting in a variable that no scanned file writes, such as one of the environment the scripts start in, is unseen.
A write whose target name the reader cannot read, of a value that carries nothing, is not followed, so it could put a `--` into an array that a channel splices.
A value that a command makes is read as that command's words, so a setting whose name and `=` only a command's output joins, such as `$(printf '%s=%s' NAME "$v")` or a line of a file that `mapfile` reads, is unseen.

A script gives a service a secret through its environment: `start_with_settings` and the `--setting` list of `start_held` and `start_kept` ([`lib/rig.sh`](./rig.md#librigsh)), or `exec_with_env` for a program that is no service of the rig.
A program that keeps the rest of the script's environment, as `go test` of `dispatch-served-addresses.sh` does, takes its settings as assignments in front of its command (`NAME=value go test …`), which bash puts in its environment and in no process's arguments.
A `docker run` gives a container a generated password through `--env-file`, a file of the run's own that only its user reads (`umask 077`).

### Secret-named settings whose value is no credential

The scan finds these settings in a process's arguments, and each name matches the secret pattern, but no value is a credential.
The row that asks for no finding holds the scan to exactly this table.

| Site | Name | Why the value is no credential |
| --- | --- | --- |
| `scripts/e2e/claude-backend-tmux.sh:500` | `GH_TOKEN` | The word is the text of a wrapper script (`GH_TOKEN="$<var>" exec gh "$@"`), never the token: `run_gh` (`:497`) holds only that text, which `single_quoted` quotes for the wrapper that the bare `printf` of `:499` writes. |
| `scripts/e2e/pack-memory-probe.sh:530` | `JJ_RANDOMNESS_SEED` | `measure` hands its arguments to `python3 "$peak"`, and its callers below give it jj's test randomness seed, a fixed number. |
| `scripts/e2e/pack-memory-probe.sh:1498` | `JJ_RANDOMNESS_SEED` | `$seed` is `shim_rows`'s fifth argument (`:1493`), which its two callers give as `104` (`:1530`) and `203` (`:1635`). |
| `scripts/e2e/pack-memory-probe.sh:1501` | `JJ_RANDOMNESS_SEED` | `$((seed + 1))`, one past the fixed seed of `:1498`. |
| `scripts/e2e/pack-memory-probe.sh:1731` | `JJ_RANDOMNESS_SEED` | `$((300 + n))`, where `n` counts the provision steps from `0` (`:1700`, `:1722`). |

## The line reader

`lib/script-functions.ts` has a line reader of its own, `sourcedLibraries`, which finds the libraries whose functions a harness extracts from a script.
It takes a `. ".../lib/<name>.sh"` line that stands alone as a library of `scripts/e2e/lib`, and skips one that names a library under `packages/`, such as the line `rig.sh` writes for `exec-env.sh`, which `scanSources` reads.
A library it misses leaves its helpers out of the names `nameMissingHelpers` knows, so a call of one ends as a bare exit 127.
It is no guard for secrets: the scan above reads what that reader cannot.
