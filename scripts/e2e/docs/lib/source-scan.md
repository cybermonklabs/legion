# lib/source-scan.ts

`scanSources(tree, scripts, assumptions)` reads each of `scripts` as bash parses it, and names, for every `.` or `source` command a script runs, the file the shell reads there.
Where it cannot name the file, it refuses the command by name and says why.
It answers `{ read, refused, sourcedAt }`: every file it read, each refusal as `<path>:<line>: <command>: <why>` or `<path>: <why>` for a script it cannot parse, and the `<path>:<line>` of every source command it ran.
A refusal is never a skip: a source whose file is not known fails the row that asks for no refusal, so a library the scan could not read is never read as clean.

It reads shell through `tools/shelltree`, which takes a JSON array of scripts and prints one line for each, in order: the typed JSON syntax tree from the `mvdan.cc/sh/v3` library that `tools/go.mod` pins, or the error.
Of the library's positions, the tree keeps each node's `Pos` offset and line and its `End` offset.
A source is therefore a command in any command position: after `;`, `&&` or `||`, in a branch, a loop, a block or a function, in a substitution or a test, behind `builtin` or `command`, and in the text of a trap.
Text inside quotes or a heredoc is no command.
A script whose text begins with `#!` runs in a shell of its own, and any other is a library, whatever its mode: Bazel's remote execution gives every input the executable bit.
So a library begins with `# shellcheck shell=bash` and no `#!`.
The scan walks the scripts in the order the shell runs them and carries what each variable, each argument of the running function, `$0`, `${BASH_SOURCE[0]}` and the working directory hold, so a source is read through what the shell holds at that line, and not through an assignment below it or in a subshell.
The header of `lib/source-scan.ts` lists each rule.
`lib/source-scan.test.ts` holds each one on scripts planted in a tree of its own, laid out as the checkout is, and its "known limits" rows show what the scan does not follow.
`parseShellFile` and `parseShellText` expose that same cached parser to the start scan.

`assumptions` says what the scan takes as given about the environment its scripts run in.
`unset` names variables of the environment to read as unset, so a script's `${NAME:-default}` reads its default and its `${NAME:+other}` is empty.
`programs` names variables that name a program to run, so a command named by one is that program and never `source`.

## What it needs

The targets `bun_test_source_scan`, `bun_test_start_settings` and `bun_test_start_settings_checkout` of `//scripts/e2e/lib` supply the `//tools/shelltree` binary from their runfiles in `LEGION_TEST_SHELLTREE`.
The scan uses that executable without building it.
A relative path is read under `TEST_SRCDIR`, which Bazel sets to the runfiles directory, or under the working directory where that is unset.
A path that names no executable regular file fails the scan and names the variable.

Without `LEGION_TEST_SHELLTREE`, or with it empty, the scan runs `go -C <checkout>/tools build -o <temporary-directory>/shelltree ./shelltree`.
This needs Go and the dependencies pinned by the checkout, which Go downloads into its module cache when they are absent.
A build that cannot run or exits nonzero fails the scan and names the command.

The scan reuses the built binary until its directory is removed or `buildShelltreeIn` names another.
A test file supplies its own temporary directory with `buildShelltreeIn`, in a `beforeAll`, and resets it in its `afterAll`.
Bun tests run no process `exit` handler, so the test's fixture removes that directory.
Other callers can leave the directory unset: the scan makes one and removes it at exit or when the build fails.
A parse error stays a refusal with the parser's own message; a script the scan cannot read never counts as clean.

## The start scan

`lib/start-settings.test.ts` checks that a start does not put a secret-named `NAME=value` setting in a process's arguments, which every user of the machine can read while that process runs.
Its rows are of three kinds.

- The first group drives `lib/rig.sh`'s `start_with_settings`, and `start_held` with `--setting`, with a sentinel password.
  It reads, for each, every argument vector of the chain (a `python3` and an `env` first on `PATH` record theirs and exec the real programs), the live `/proc/<pid>/cmdline` of the service and of what it started, and the service's own `/proc/<pid>/environ`.
  The service must hold the password in its environment, and no other of the driver's, and no argument vector may hold it.
  The service writes its pid last, from the program it then waits in, and execs nothing after it: a pid written before an exec could be read while that exec's environment still reads empty.
  The same two starts written with `env -i NAME=value` in their arguments (after `start_process`, or after the `--` of `start_held`) are the controls, which must leak the sentinel, so a clean reading is known to mean something.
  The rows run on Linux with `bash`, `python3`, `env`, `sleep` and `mkfifo`, and a host without them fails each by name under `GITHUB_ACTIONS` and skips outside it.

- The second reads every script under `scripts/e2e`, and every file a source in one of them reaches, through the scan.
  It also reads each file of the tree that a source command only names, in a script or in text that another shell or a callback runs.
  It takes the text after the last expansion of the command's word, from the repository's root and from the directory of the script's own file.
  So it reads a library that is sourced only in a function a computed name calls, though the source scan does not follow that call.
  It refuses a source command in a script's own text, or in a trap's text there, that the source scan never runs and whose word names no file this way: `nothing this scan follows runs it, and it names no file of the tree`.
  The rows of this kind that read the checkout run in a target of their own, `bun_test_start_settings_checkout`, which fails when its name pattern leaves one of them out.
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
A function's argument is read by its position: `$N` carries what each call gives at position N, and `${@:K}` what each call gives at K and past it.
A call's word at or past one that may make no word or more than one stands at no known position, so it is read at every position.
`$@`, `$*` and the last argument `${!#}` carry every argument, and so does every argument of a function that moves its arguments with `shift` or `set`.
One word reader serves both writes and process arguments.
The writes include assignments, declarations (`typeset` included), `for` variables, `${x:=word}`, `${x=word}`, `read`, `mapfile`, `readarray`, `printf -v`, `set --`, namerefs and function arguments.
The reader parses builtin option clusters to find the variables that `read`, `mapfile` and `readarray` fill.
Their input includes their own and enclosing redirects, the left side of a pipe, and a function caller's input.
Substitution output and input data are approximated by the words of their commands or redirects, not by executing them.
All scanned files share one variable namespace; a variable declared `local` is its function's own.
The same walk reads literal shell programs after `bash -c` or `sh -c`, after their `--`, in `trap` or `mapfile -C` text, and in quoted declaration assignments.
It follows `builtin`, `command` (including `command -p`), and the command positions of `env`, `exec`, `nice`, `nohup`, `setsid` and `timeout`.
A program's name is what follows the last `/` of its word, where that part is literal text.
So `"$dir/bash"` is a shell at a command position, after a runner such as `env`, and after a wrapper when a `-c` follows it.
The default in `"${SH:-bash}"` gives no name: where no scanned write gives `SH` a shell's name, that command is not read as a shell when it takes its program from standard input.
It also reads a shell's literal `-c` text among a wrapper's arguments.
A function argument that names a shell keeps that fact even beside `-c`, since the function may reorder its arguments.
Parameter defaults and array splices carry the variable's settings.
Case operators also carry names that upper-casing makes secret-named; `${NAME@A}` reports a secret-named variable's assignment, and replacement words are read as words.
These commands put no arguments in a new process because bash runs them itself: assignments before commands, declarations, `read`, `echo`, `printf -v`, and `printf` written as the bare command word.
The reader still follows their writes.
`command printf`, `env printf` and a path to a printf are read as other commands.
A word of a settings channel goes to the service's environment alone, so the reader does not read it as an argument:

| Command | Where a setting goes | Wrapper code |
| --- | --- | --- |
| `start_with_settings NAME K=V… -- COMMAND…` | each word before `--` is exported | `start_with_settings` in `lib/rig.sh`, through `exec_with_env` |
| `exec_with_env K=V… -- COMMAND…` | each word before `--` is exported | `exec_with_env` in `packages/envoy/scripts/lib/exec-env.sh`, the export in `exec_with_env_into` |
| `start_held` and `start_kept NAME … --setting K=V… -- COMMAND…` | the word after each `--setting` before `--` is exported | `start_held` and `start_kept` in `lib/rig.sh`, through `_held_exec` and `exec_with_env` |
| `setting_flags K=V…` | each word becomes a `--setting` value of the array `setting_flags` | `setting_flags` in `lib/rig.sh` |
| `isolated_exec KEEP K=V… -- COMMAND…` | each word before `--` is exported | `isolated_exec` in `envoy-session-delivery.sh` |
| `isolated K=V… -- COMMAND…` | each word before `--` is exported | `isolated` in `nats-callout-sessions.sh` |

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
An indirect expansion of a function's own argument, `${!N}`, is the variable that argument names where every call of the function gives it as a variable's name in literal text, no earlier word of the call may make no word or more than one, the function moves no argument, and its name is no other word of a scanned file, where a command the reader cannot place could run it: `psql_env LEGION_TEST_PG_DSN …` reads `${!1}` as `$LEGION_TEST_PG_DSN`.
A tainted write or declaration with an unread target, an unread nameref target, or unread builtin options is refused.
A declaration option that may be `-n` makes the declared nameref's target unread.
A simple-command `coproc` is refused because the shell parser can represent its argument settings as prefix assignments.
A command string that is not literal or does not parse is refused, as is a computed command whose writes name a shell, `eval`, `trap`, `mapfile`, `readarray` or `xargs`, or whose written part an expansion may complete to one of those names, as in `"${x}al"`.
A `.` or `source` in text that another shell or a callback runs is refused where its word names no file of the repository.
`env -S` and `--split-string` are refused because env splits their text into words.
An `xargs` command, and a shell that the reader places and that reads its program from standard input, are refused, rather than interpreting their input as arguments or shell.
Behind a runner word the reader cannot place, such as an option it cannot read or a setting that may be no word or many, every later word may be the command, so a shell word there that may read its program from standard input is refused too.

A row matches every real-tree refusal to its named exception by file, unread word and reason, not line.
The reason either explains why no secret-named setting reaches process arguments or identifies a value outside this `NAME=` rule.
A DSN in a process's arguments is not a `NAME=value` setting, so this check does not find one that holds a password.
`psql_env` gives psql its DSN without the password, which goes in `PGPASSWORD` for that command alone (`packages/envoy/scripts/lib/pg-url.sh`).
A new refusal or an exception no longer refused fails the row.
Another row compares each complete finding, its carrier included, with the [no-credential list](#secret-named-settings-whose-value-is-no-credential); a new carrier at a listed line fails it too.
The source scan reads scripts in name order.
Its separate row permits only the commands it names, each with a reason, so an unread source elsewhere fails.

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
A setting that a function writes to a variable its caller declares `local`, as in `add() { a+=("DATABASE_URL=$t"); }; run() { local -a a=(); add; env "${a[@]}" …; }`, is not followed back to the caller.
A command name built from several expansions and no written text, such as `"$a$b"`, is read by what each variable holds, not by what they spell together.
A shell behind a command that is not one of the reader's runners, such as `stdbuf -oL bash <<<"…"`, is not read, so its standard input is not refused.
A shell option that a variable holds, as in `f=-c; bash "$f" '…'`, stops the reader at that word, so the command string after it is not read.
Standard input that an earlier `exec <<<"…"` sets for later commands is not followed into their `read`.
A literal value that a later word extends, as in `p=DATABASE_URL=a; env "$p$t"`, is not followed: only an empty `NAME=` carries its name to a join.
A replacement that deletes characters, such as `${s/X/}` on `s="DATABASE_URLX=$t"`, is not read as making a secret-named name.
An assigning default behind an indirect name, such as `${!n:=…}`, is not read as a write.
A format string that supplies `NAME=`, as in `printf -v x 'DATABASE_URL=%s' "$t"` or `printf 'DATABASE_URL=%s\n' "$t" | { read -r x; …; }`, is not read, so the variable it fills carries no name.
The password-formatting `printf` in `lib/rig-services.sh`'s `start_docker_postgres` writes a private environment file, which `docker run` reads through `--env-file`.
The password is not an argument substitution passed to a process; the environment-entry readers inspect process metadata rather than use those entries to start a service.
These limits are not refusals and are not evidence that arbitrary shell forms are safe.

A script gives a service a secret through its environment: `start_with_settings` and the `--setting` list of `start_held` and `start_kept` ([`lib/rig.sh`](./rig.md#librigsh)), or `exec_with_env` for a program that is no service of the rig.
A program that keeps the rest of the script's environment, as `go test` of `dispatch-served-addresses.sh` does, takes its settings as assignments in front of its command (`NAME=value go test …`), which bash puts in its environment and in no process's arguments.
A `docker run` gives a container a generated password through `--env-file`, a file of the run's own that only its user reads (`umask 077`).

### Secret-named settings whose value is no credential

The scan finds these settings in a process's arguments, and each name matches the secret pattern, but no value is a credential.
The row that asks for no finding matches this table by file and finding.
A finding is the whole word as the script writes it, or the name with the expansion that carries it.
So a new value of a listed whole word is found again, and a new value behind a listed expansion is not.

| File | Finding | Why the value is no credential |
| --- | --- | --- |
| `scripts/e2e/lib/tmux-deployment.sh` | `GH_TOKEN (through $run_gh)` | The word is wrapper-script text (`GH_TOKEN="$<var>" exec gh "$@"`), not a token: `run_gh` in `route_proof_human_gh` holds that text, which `single_quoted` quotes for the bare `printf` that writes the wrapper. |
| `scripts/e2e/lib/daemon-go-job-script-client-refusals.test.sh` | `"DATABASE_URL=$base"` | The value is `$base`, which the script sets to a fixed commit id, in `--build-dispatch NAME=COMMIT`; the test expects the client to refuse that name. |
| `scripts/e2e/pack-memory-probe.sh` | `JJ_RANDOMNESS_SEED (through $label)` | `measure` shifts its arguments, so the reader reads them together and `label` carries the seed too; callers give `measure` fixed test randomness seeds, not credentials. |
| `scripts/e2e/pack-memory-probe.sh` | `JJ_RANDOMNESS_SEED (through $@)` | `measure` gives its arguments to `python3 "$peak"`; its callers supply fixed test randomness seeds. |
| `scripts/e2e/pack-memory-probe.sh` | `"JJ_RANDOMNESS_SEED=$((300 + n))"` | `n` counts the provision steps of `r10_provision` from `0`. |
| `scripts/e2e/lib/pane-user-box.sh` | `LEGION_E2E_PG_DSN="postgres://$daemon_user@127.0.0.1:5432/$daemon_user"` | The value is `postgres://<daemon user>@127.0.0.1:5432/<daemon user>`, the loopback address of the cluster that `pane_user_box_provision` makes in its throwaway container, with a user and a database and no password; `pane_user_box_provision` writes the daemon's password only to that user's `~/.pgpass`, and `pane_user_box_become_the_daemon_user` passes the URL through `sudo … env`, whose arguments carry a name across sudo's environment reset. |

### Written settings that hold no credential

All scanned files share one variable namespace, so a setting that one call gives a common helper would reach every script that uses the same argument names.
Each word below names a secret, ends in the name of one, or builds a name that could be one, and holds no credential, so the reader carries no setting of its text.
An entry clears that whole word in that file, as the script writes it, and nothing that a variable or a substitution brings to it.
The row fails when a listed word no longer stands in its file.

| File | Word | Why the word holds no credential |
| --- | --- | --- |
| `scripts/e2e/lib/daemon-go-job-script-client-refusals.test.sh` | `"DATABASE_URL=$base"` | The script sets `base` to a fixed commit id, the value of `--build-dispatch NAME=COMMIT`; the test expects the client to refuse that name. |
| `scripts/e2e/lib/daemon-go-job-script-client-refusals.test.sh` | `'a build over the runner-owned DATABASE_URL'` | The label of that test. |
| `scripts/e2e/lib/daemon-go-job-script-client-refusals.test.sh` | `DATABASE_URL` | The name the refusal must print. |
| `scripts/e2e/lib/daemon-go-job-script-client-refusals.test.sh` | `'--env of the runner-owned DATABASE_URL'` | The label of that test. |
| `scripts/e2e/lib/daemon-go-job-run.sh` | `"$build_name=$scratch/build-dispatch/bin/$build_name"` | The path of a program the Job built, under the name that `--build-dispatch` gave it; the client refuses the names the runner sets, `DATABASE_URL` among them. |
| `scripts/e2e/lib/daemon-go-job-script-runner-steps.test.sh` | `"$name=x"` | The value is `x`; the test expects the client to refuse each name. |
| `scripts/e2e/lib/daemon-go-job-script-step.test.sh` | `'^DATABASE_URL='` | A search pattern that `named` gives `grep` to read a step's log. |

## The line reader

`lib/script-functions.ts` has a line reader of its own, `sourcedLibraries`, which finds the libraries whose functions a harness extracts from a script.
It takes a `. ".../lib/<name>.sh"` line that stands alone as a library of `scripts/e2e/lib`, and skips one that names a library under `packages/`, such as the line `rig.sh` writes for `exec-env.sh`, which `scanSources` reads.
A library it misses leaves its helpers out of the names `nameMissingHelpers` knows, so a call of one ends as a bare exit 127.
It is no guard for secrets: the scan above reads what that reader cannot.
