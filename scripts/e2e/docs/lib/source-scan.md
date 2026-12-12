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

The scan builds its parser, `shfmt`, with `go install mvdan.cc/sh/v3/cmd/shfmt@v3.14.1`, once per build directory, and builds it again where that directory has changed or the binary is gone.
A test file names its own `temporaryDirectory` to the scan in a `beforeAll` (`buildShfmtIn`), and its `afterAll` removes it, since `bun test` runs no `exit` handler; any other caller gets a directory of the scan's own, which the process's exit removes, or the scan removes at once when the build fails.
So `bun run test:e2e-lib` (`bun test --parallel=8 --timeout 200000 scripts/e2e/lib`), where `lib/source-scan.test.ts` and `lib/start-settings.test.ts` use the scan, needs `go` on `PATH` (`SOURCE_SCAN_GO` names another binary) and the Go module proxy, or a module cache that already holds that version.
Go checks the module against its checksum database, and the build runs with `GOTOOLCHAIN=local`.
Where it cannot build `shfmt`, the scan throws, naming the `go install` command and why it failed, and every row that scans fails by that name.
In the Bazel layout, `//scripts/e2e/lib:bun_test` runs outside the sandbox with the host's Go, and holds the shell libraries of other packages that the e2e scripts source: `packages/envoy/scripts/lib/exec-env.sh`, which `lib/rig.sh` sources at its first start with settings, and `packages/pi-envoy/scripts/role-takeover/clients.sh`.

## The start scan

`lib/start-settings.test.ts` checks that a start does not put a secret-named `NAME=value` setting in a process's arguments, which every user of the machine can read while that process runs.
Its rows are of three kinds.

- The first group drives `lib/rig.sh`'s `start_with_settings`, and `start_held` with `--setting`, with a sentinel password.
  It reads, for each, every argument vector of the chain (a `python3` and an `env` first on `PATH` record theirs and exec the real programs), the live `/proc/<pid>/cmdline` of the service and of what it started, and the service's own `/proc/<pid>/environ`.
  The service must hold the password in its environment, and no other of the driver's, and no argument vector may hold it.
  The service writes its pid last, from the program it then waits in, and execs nothing after it: a pid written before an exec could be read while that exec's environment still reads empty (`untilExecDone`, [`lib/own-group.ts`](./own-group.md#libown-groupts)).
  The same two starts written with `env -i NAME=value` in their arguments (after `start_process`, or after the `--` of `start_held`) are the controls, which must leak the sentinel, so a clean reading is known to mean something.
  The rows run on Linux with `bash`, `python3`, `env`, `sleep` and `mkfifo`, and a host without them fails each by name under `GITHUB_ACTIONS` and skips outside it.

- The second reads every script of `scripts/e2e` and `scripts/e2e/lib`, and every file a source in one of them reaches, through the scan.
  It visits every simple command and assignment in the syntax tree, in functions, branches, loops and substitutions too.
  Its claim has three parts: the forms it reads, the forms it refuses by name, and the [named limits](#limits-and-the-real-scripts) below.
  It is not a complete shell interpreter.

- The third plants trees of its own and holds the scan to the shapes it must find and the ones it must leave alone, with one planted control for each refusal class.

### The reader of the second kind

A name is a secret's where it ends in `DATABASE_URL`, `DSN`, `TOKEN`, `PASSWORD`, `SECRET`, `PEM`, `PEM_B64`, `SEED` or `_KEY`; a name ending in `_FILE` is a path.
A word is read with its quoted pieces joined and its `$'…'` quotes decoded.
Where it holds an `=`, brace expansions and `${x…word}` alternatives are read too, up to 64 texts.
A secret-named literal `NAME=` followed by an expansion is a finding, including glued `-eNAME=` and `--env=NAME=` forms.
A setting whose value is written wholly as literal text is not a finding, whether that value is empty or not: the repository holds it already.
A write of an empty `NAME=` still carries the name, since a later join can give it its value.
A variable, array or function argument carries the findings and unread words of every write the reader sees, and each argument that expands it reports the carrier (`NAME (through $x)`) or the unread word.
One word reader serves both writes and process arguments.
The writes include assignments, declarations (`typeset` included), `for` variables, `${x:=word}`, `${x=word}`, `read`, `mapfile`, `readarray`, `printf -v`, `set --`, namerefs and function arguments.
The reader parses builtin option clusters to find the variables that `read`, `mapfile` and `readarray` fill.
Their input includes their own and enclosing redirects, the left side of a pipe, and a function caller's input.
Substitution output and input data are approximated by the words of their commands or redirects, not by executing them.
All scanned files share one variable namespace; a variable declared `local` is its function's own.
The same walk reads literal shell programs after `bash -c` or `sh -c`, after their `--`, in `trap` or `mapfile -C` text, and in quoted declaration assignments.
It follows `builtin`, `command` (including `command -p`), and the command positions of `env`, `exec`, `nice`, `nohup`, `setsid` and `timeout`.
It also reads a shell's literal `-c` text among a wrapper's arguments.
A function argument that names a shell keeps that fact even beside `-c`, since the function may reorder its arguments.
A quoted scalar argument binds one word to its own positional parameter, with that word's taint.
Splits, `"$@"` and `"${@:N}"` remain argument lists, never single-word positional bindings.
In a function, a plain `${@:N}` (quoted or unquoted) with a positive decimal safe-integer literal `N` (1 through 9007199254740991, with no leading zero) and no length carries only the arguments from that position onward when every scanned call's preceding words each have a known width of one.
The included words keep their findings and unread origins, even when a splice makes the suffix's width unknown.
A zero, negative, out-of-range or computed offset, a slice length, a preceding split or splice of unknown width, or a function with no known call keeps the combined argument taint instead.
A function containing `shift` or a `set` that may reset its arguments, including through `builtin` or `command`, also keeps their combined taint rather than using stale call positions.
For `set`, only literal option-only words or one `-o`/`+o` option with a single-word operand are known not to reset arguments; other forms carry their words into the combined argument taint.
If one call cannot bind the suffix, its taint remains in the combined fallback even beside precise calls.
A by-name positional read (`"${!N}"`, including its `-` and `:-` defaults) reads each variable whose literal name a call binds to `N`, carrying that variable's own findings and unread words.
A computed or absent name remains refused even when another call supplies a literal name.
`printf -v "$N"` writes the variable when that call supplies its literal name; a computed destination still refuses a tainted write.
A by-name target uses the callee's local first, then the nearest local along each known caller path, otherwise the global variable.
A caller path whose scope cannot be established, including an uncalled or recursive function, remains refused.
The reader settles these bindings before carrying taint, so one unread quoted argument does not become every other positional parameter.
Parameter defaults and array splices carry the variable's settings.
Case operators also carry names that upper-casing makes secret-named; `${NAME@A}` reports a secret-named variable's assignment, and replacement words are read as words.
These commands put no arguments in a new process because bash runs them itself: assignments before commands, declarations, `read`, `echo`, `printf -v`, and `printf` written as the bare command word.
The reader still follows their writes.
`command printf`, `env printf` and a path to a printf are read as other commands.
A word of a settings channel goes to the service's environment alone, so the reader does not read it as an argument:

| Command | Where a setting goes | Wrapper code |
| --- | --- | --- |
| `start_with_settings NAME K=V… -- COMMAND…` | each word before `--` is exported | `lib/rig.sh:175-183`, through `exec_with_env` |
| `exec_with_env K=V… -- COMMAND…` | each word before `--` is exported | `packages/envoy/scripts/lib/exec-env.sh:50-56`, the export at `:111` |
| `start_held` and `start_kept NAME … --setting K=V… -- COMMAND…` | the word after each `--setting` before `--` is exported | `lib/rig.sh:222-225`, `:291-293`, `_held_exec` at `:238-247`, `:267` |
| `setting_flags K=V…` | each word becomes a `--setting` value of the array `setting_flags` | `lib/rig.sh:190-194` |
| `isolated_exec KEEP K=V… -- COMMAND…` | each word before `--` is exported | `envoy-session-delivery.sh:607-617`, the export at `:614` |
| `isolated K=V… -- COMMAND…` | each word before `--` is exported | `nats-callout-sessions.sh:559-568`, the export at `:563` |

A command is a settings channel only when the scan finds exactly one definition of its name, in the file the table cites.
Another definition, in that file or elsewhere, makes its arguments ordinary process arguments.
The channel ends at its first literal `--`, or earlier at a word that may make no word or more than one.
That is a word with an unquoted expansion, glob or brace expansion, or with a quoted splice that gives each value a word of its own, alone or inside a longer word: `"$@"`, `"${a[@]}"`, the keys `"${!a[@]}"`, the names `"${!prefix@}"`, or an indirect `"${!x}"`, which bash expands as `"${a[@]}"` where `x` holds `a[@]`.
A quoted scalar, count or `*` join (`"$x"`, `"${#a[@]}"`, `"$*"`, `"${a[*]}"`) is one word.
A held start's channel also ends at a word that can itself become `--`: one with an expansion before any text other than `-`.
These checks cover a `--setting` value and each leading service-name, port or descriptor operand, and a leading operand that fails them leaves no channel.
An exporting wrapper's channel word must also have a literal `NAME=`.
A whole quoted array splice stays in the channel only if every write the reader sees is a literal list of such settings, or, for held starts, `--setting` pairs or a call of the cited `setting_flags`.
`setting_flags` (lib/rig.sh's function, which fills the array `setting_flags`) is read through each call of it in every scanned file, since all scanned files share that one array.
A copied array or any other write ends the channel at the splice, so its contents are read as arguments.
Shell text a heredoc writes to a file is data, not a program of its writer.

### Forms refused by name

The reader names each refusal with its file, line, unread word and reason.
It refuses expansion-built setting names, including names built in a write, and carries those refusals to each use.
It refuses `eval`, prompt expansion (`@P`), escape decoding (`@E`), replacements that write an `=` or can join one to a secret-named name, and words with more than 64 texts.
A secret-named name followed by an expansion that can supply its `=` is refused, including a name a variable holds and an array's `[*]` join with IFS.
An indirect expansion it cannot name, `$_` and `BASH_REMATCH` are unread, in writes as well as arguments.
A tainted write or declaration with an unread target, an unread nameref target, or unread builtin options is refused.
A declaration option that may be `-n` makes the declared nameref's target unread.
A simple-command `coproc` is refused because shfmt can represent its argument settings as prefix assignments.
A command string that is not literal or does not parse is refused, as is a computed command whose writes name a shell, `eval`, `trap`, `mapfile`, `readarray` or `xargs`.
`env -S` and `--split-string` are refused because env splits their text into words.
An `xargs` command, and a shell that the reader places and that reads its program from standard input, are refused, rather than interpreting their input as arguments or shell.
Behind a runner word the reader cannot place, such as an option it cannot read or a setting that may be no word or many, every later word may be the command, so a shell word there that may read its program from standard input is refused too.

A row matches every real-tree refusal to its named exception by file, unread word and reason, not line.
The reason either explains why no secret-named setting reaches process arguments or identifies a value outside this `NAME=` rule.
`psql_env` passes its caller's DSN to `pg_url_run`, which gives psql the URL without its password and sets `PGPASSWORD` for that command alone.
The scan reads these functions' writes and arguments as it reads any other function; it treats none as a sanitizer.
Its `NAME=value` rule does not detect a password carried only inside a bare DSN.
A new refusal or an exception no longer refused fails the row.
Resolving a reviewed write's destination moves its named exception to the reads that now carry the same origin, under the same reason; it does not make the value clean.
Another row compares each complete finding, its carrier included, with the [no-credential list](#secret-named-settings-whose-value-is-no-credential); a new carrier at a listed line fails it too.
The source scan reads scripts in name order.
Its separate row permits only `plan-pointer-drive.sh`'s eval of a stand-in's recorded arguments, so an unread source elsewhere fails.

The composed command strings used by `shared-review-kind.sh` are named exceptions, not programs the reader follows.
The namespace entry comes from `lib/role-namespaces.sh`; `agent_bash` replays the actual captured agent environment and `agent_proc_bash` reads process metadata.
Their listed refusals are no claim that these programs were read or that the agent environment is credential-free.

### Limits and the real scripts

An expansion with no write in a scanned file carries nothing known to this reader.
Thus `env "$x"` can hide a setting from an inherited value, and a computed command can name a shell whose program is unseen when no write identifies it.
The real starts write their settings arrays in the scanned files and use the listed exporting wrappers for credentials, not an inherited word holding a complete setting or shell program.
A clean write to a target the reader cannot name is not followed and could put `--` into a channel array.
The real computed clean targets assign ports, pids, timestamps or names; they do not insert delimiters into the arrays used as settings channels.
Command output and file contents are not evaluated.
A name and `=` assembled only by output, such as `$(printf '%s=%s' NAME "$v")`, or a setting read from a file can therefore be unseen.
The reader also reads the following forms as clean; in the scanned scripts, none of them carries a secret-named setting or runs a shell.
A shell behind a command that is not one of the reader's runners, such as `stdbuf -oL bash <<<"…"`, is not read, so its standard input is not refused.
A shell option that a variable holds, as in `f=-c; bash "$f" '…'`, stops the reader at that word, so the command string after it is not read.
Standard input that an earlier `exec <<<"…"` sets for later commands is not followed into their `read`.
A literal value that a later word extends, as in `p=DATABASE_URL=a; env "$p$t"`, is not followed: only an empty `NAME=` carries its name to a join.
A replacement that deletes characters, such as `${s/X/}` on `s="DATABASE_URLX=$t"`, is not read as making a secret-named name.
An assigning default behind an indirect name, such as `${!n:=…}`, is not read as a write.
A format string that supplies `NAME=`, as in `printf -v x 'DATABASE_URL=%s' "$t"` or `printf 'DATABASE_URL=%s\n' "$t" | { read -r x; …; }`, is not read, so the variable it fills carries no name.
The password-formatting command at `claude-backend-tmux.sh:325` writes a private file, not an argument substitution; the environment-entry readers inspect process metadata rather than use those entries to start a service.
These limits are not refusals and are not evidence that arbitrary shell forms are safe.

A script gives a service a secret through its environment: `start_with_settings` and the `--setting` list of `start_held` and `start_kept` ([`lib/rig.sh`](./rig.md#librigsh)), or `exec_with_env` for a program that is no service of the rig.
A program that keeps the rest of the script's environment, as `go test` of `dispatch-served-addresses.sh` does, takes its settings as assignments in front of its command (`NAME=value go test …`), which bash puts in its environment and in no process's arguments.
A `docker run` gives a container a generated password through `--env-file`, a file of the run's own that only its user reads (`umask 077`).

### Secret-named settings whose value is no credential

The scan finds these settings in a process's arguments, and each name matches the secret pattern, but no value is a credential.
The row that asks for no finding matches this table by file and finding, not by source line.

| Site | Name | Why the value is no credential |
| --- | --- | --- |
| `scripts/e2e/claude-backend-tmux.sh:500` | `GH_TOKEN (through $run_gh)` | The word is wrapper-script text (`GH_TOKEN="$<var>" exec gh "$@"`), not a token: `run_gh` (`:497`) holds that text, which `single_quoted` quotes for `:499`'s bare `printf`. |
| `scripts/e2e/pack-memory-probe.sh:530` | `JJ_RANDOMNESS_SEED (through $label)` | The reader combines a function's positional arguments, so `label` carries the seed too; callers give `measure` fixed test randomness seeds, not credentials. |
| `scripts/e2e/pack-memory-probe.sh:530` | `JJ_RANDOMNESS_SEED (through $@)` | `measure` gives its arguments to `python3 "$peak"`; its callers supply fixed test randomness seeds. |
| `scripts/e2e/pack-memory-probe.sh:1498` | `JJ_RANDOMNESS_SEED` | `$seed` is `shim_rows`'s fifth argument (`:1493`), which its two callers give as `104` (`:1530`) and `203` (`:1635`). |
| `scripts/e2e/pack-memory-probe.sh:1501` | `JJ_RANDOMNESS_SEED` | `$((seed + 1))`, one past the fixed seed of `:1498`. |
| `scripts/e2e/pack-memory-probe.sh:1731` | `JJ_RANDOMNESS_SEED` | `$((300 + n))`, where `n` counts the provision steps from `0` (`:1700`, `:1722`). |

## The line reader

`lib/script-functions.ts` has a line reader of its own, `sourcedLibraries`, which finds the libraries whose functions a harness extracts from a script.
It takes a `. ".../lib/<name>.sh"` line that stands alone as a library of `scripts/e2e/lib`, and skips one that names a library under `packages/`, such as the line `rig.sh` writes for `exec-env.sh`, which `scanSources` reads.
A library it misses leaves its helpers out of the names `nameMissingHelpers` knows, so a call of one ends as a bare exit 127.
It is no guard for secrets: the scan above reads what that reader cannot.
