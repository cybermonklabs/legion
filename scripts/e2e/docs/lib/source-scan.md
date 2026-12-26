# lib/source-scan.ts

`scanSources(tree, scripts, assumptions)` reads each of `scripts` as bash parses it, and names, for every `.` or `source` command a script runs, the file the shell reads there.
Where it cannot name the file, it refuses the command by name and says why.
It answers `{ read, readByScript, refused }`: every file it read, the files each script's walk read, and each refusal as `<path>:<line>: <command>: <why>`, or `<path>: <why>` for a script it cannot parse.
A refusal is never a skip: a source whose file is not known fails the row that asks for no refusal, so a library the scan could not read is never read as clean.

It reads shell through the syntax tree that `shfmt --to-json` prints.
A source is therefore a command in any command position: after `;`, `&&` or `||`, in a branch, a loop, a block or a function, in a substitution or a test, behind `builtin` or `command`, and in the text of a trap.
Text inside quotes or a heredoc is no command.
The scan walks the scripts in the order the shell runs them and carries what each variable, each argument of the running function, `$0`, `${BASH_SOURCE[0]}` and the working directory hold, so a source is read through what the shell holds at that line, and not through an assignment below it or in a subshell.
The header of `lib/source-scan.ts` lists each rule.
`lib/source-scan.test.ts` holds each one on scripts planted in a tree of its own, laid out as the checkout is, and its "known limits" rows show what the scan does not follow.
`parseShellFile` and `parseShellText` expose that same cached parser to the start scan.

Joined-state equivalence governs both loop convergence and deferred-function revisits.
It preserves JSON value serialization and ordered function IDs, together with working-directory state, positional arguments and the reason bindings were forgotten; map insertion order does not affect equivalence.
A loop reports change after widening, because widening can restore the prior unknown value.
Changing that relation can skip a reachable source or prevent convergence.
Bindings and function-alternative lists are replaced, not mutated, when a shell changes them.
A join can reuse an unchanged binding shared by every branch, or a shared function list with at most one entry.
Other bindings still use structural equality, and function alternatives keep their first-seen ID order.
The destination can also be the first input branch: the join reads each name and compares its old destination value before writing that name.
Within one scan, syntax-only substitution lists and local-declaration names are cached by their AST node.
Each visit still evaluates them in its own shell; the caches hold no bindings, source reads, refusals or memo dependencies.

Value joins retain concrete strings and paths beside unknown alternatives, up to the same eight-value bound.
Safety facts about an unknown alternative apply only to that alternative.
String and path transforms map each alternative before joining their results.
Commands expand alternatives where a command name or option controls an effect.
Ordinary operands retain their values for the function or source that consumes them, without multiplying unrelated argument coordinates.
A source's known alternative is read even when another alternative is refused.
When widening loses command effects, an effect-sensitive use is refused and uncertain bindings are invalidated.
An unknown callback invalidates the caller's bindings even when the callback may run no times.
Unread trap text remains a named refusal and does not erase bindings before a later direct source.
Deferred calls retain at most eight complete argument lists, with exact duplicates removed; argument coordinates are not joined.

`assumptions` says what the scan takes as given about the environment its scripts run in.
`unset` names variables of the environment to read as unset, so a script's `${NAME:-default}` reads its default.
`programs` names variables that name a program to run, so a command named by one is that program and never `source`.

## What it needs

`//scripts/e2e/lib:bun_test` supplies `shfmt` as a Bazel tool in `LEGION_TEST_SHFMT` (`shfmt` in `bazel/tools/defs.bzl`).
The scan runs that executable and fetches nothing.
A `LEGION_TEST_SHFMT` that names no executable file fails the scan, naming the variable.

Without `LEGION_TEST_SHFMT`, the scan fetches `shfmt` through `scripts/fetch-ci-tool.sh`.
The `shfmt` row of `.github/ci-tools.yaml` (`shfmt-aarch64` on arm64) pins the release and its SHA-256 digest.
The fetch needs `curl`, `python3`, and the GitHub release or its registry mirror.
A failed fetch fails the scan.

The scan reuses the binary in the same directory until it is removed.
A test file can supply its own temporary directory with `fetchShfmtIn`; otherwise the scan makes one and removes it at exit or when a fetch fails.

## The start scan

`lib/start-settings.test.ts` checks that a start does not put a secret-named `NAME=value` setting in a process's arguments, which every user of the machine can read while that process runs.
Its rows are of three kinds.

- The first group drives `lib/rig.sh`'s `start_with_settings`, and `start_held` with `--setting`, with a sentinel password.
  It reads, for each, every argument vector of the chain (a `python3` and an `env` first on `PATH` record theirs and exec the real programs), the live `/proc/<pid>/cmdline` of the service and of what it started, and the service's own `/proc/<pid>/environ`.
  The service must hold the password in its environment, and no other of the driver's, and no argument vector may hold it.
  The service writes its pid last, from the program it then waits in, and execs nothing after it: a pid written before an exec could be read while that exec's environment still reads empty.
  The same two starts written with `env -i NAME=value` in their arguments (after `start_process`, or after the `--` of `start_held`) are the controls, which must leak the sentinel, so a clean reading is known to mean something.
  The rows run on Linux with `bash`, `python3`, `env`, `sleep` and `mkfifo`, and a host without them fails each by name under `GITHUB_ACTIONS` and skips outside it.

- The second reads every script of `scripts/e2e` and `scripts/e2e/lib`, and every file a source in one of them reaches, through the scan.
  It visits every simple command and assignment in the syntax tree, in functions, branches, loops and substitutions too.
  Its claim has three parts: the forms it reads, the forms it refuses by name, and the [named limits](#limits-and-the-real-scripts) below.
  It is not a complete shell interpreter.

- The third plants trees of its own and holds the scan to the shapes it must find and the ones it must leave alone, with one planted control for each refusal class.

### The reader of the second kind

`lib/start-reader.ts` owns the per-script reading; `lib/start-settings.test.ts` and `lib/start-reader.test.ts` use the same exported scan functions.
Its values join setting-name, cased-name, tail and unread-word sets by union, the evaluator bit by OR and channel-shape proofs by intersection.
Conflicting nameref targets widen to unknown.
The atoms come from the script's finite syntax, so each variable and function argument has one joined value without a concrete-command-value tracker.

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
Each script and the libraries its source walk reaches share one variable namespace.
Independent scripts are read separately; a variable declared `local` is its function's own.
A function's body is read only where that script's group may run it: where a command calls it by its literal name or a literal word names it (a forwarder may run its arguments), from a trap's or a command string's text, or wherever a command word the reader cannot bound may name any function.
A command word is bounded by its own text (a fixed piece such as `/bin/claude` names only a function whose name holds it), by a local array's literal first word where nothing can write the array before the use, by a guard on its basename, or by the words a forwarder's callers place there; never by a variable's assignments alone, since the reader does not see every write of a variable (`read`, `printf -v`, `for`, a nameref, an inherited value).
A word that may name an evaluator, including a built one such as `"${x}al"`, leaves every function of the group reachable, since its text is unread.
The source walk takes into each script's group what such a function's body sources, and refuses a source it cannot name there.
The source walk and the start reader share evaluator and runner recognition in `lib/shell-evaluators.ts`, below both consumers.
The source walk reads shell command text after `-c` and callback text after `mapfile -C` or `readarray -C`; a program it cannot name or parse is refused at its invoking file and line.
Child shells receive their own `$0`, positional arguments, deferred traps and possible-call state, and their writes never change the parent.
Inherited child-shell variables are unknown because the source walk does not track export attributes.
Callbacks keep the caller's positional arguments and append an unknown index and input line to the callback command.
Their possible repeated writes join with the caller's state.
The start reader also reads quoted declaration assignments.
It follows `builtin`, `command` (including `command -p`), and the command positions of `env`, `exec`, `nice`, `nohup`, `setsid` and `timeout`.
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
| `start_with_settings NAME K=V… -- COMMAND…` | each word before `--` is exported | `lib/rig.sh:175-183`, through `exec_with_env` |
| `exec_with_env K=V… -- COMMAND…` | each word before `--` is exported | `packages/envoy/scripts/lib/exec-env.sh:50-56`, the export at `:111` |
| `start_held` and `start_kept NAME … --setting K=V… -- COMMAND…` | the word after each `--setting` before `--` is exported | `lib/rig.sh:222-225`, `:291-293`, `_held_exec` at `:238-247`, `:267` |
| `setting_flags K=V…` | each word becomes a `--setting` value of the array `setting_flags` | `lib/rig.sh:190-194` |
| `isolated_exec KEEP K=V… -- COMMAND…` | each word before `--` is exported | `envoy-session-delivery.sh:888-898`, the export at `:895` |
| `isolated K=V… -- COMMAND…` | each word before `--` is exported | `nats-callout-sessions.sh:559-568`, the export at `:563` |

A command is a settings channel only when its script's source walk finds exactly one definition of its name, in the file the table cites.
Another definition in that script's source context makes its arguments ordinary process arguments.
The channel ends at its first literal `--`, or earlier at a word that may make no word or more than one.
That is a word with an unquoted expansion, glob or brace expansion, or with a quoted splice that gives each value a word of its own, alone or inside a longer word: `"$@"`, `"${a[@]}"`, the keys `"${!a[@]}"`, the names `"${!prefix@}"`, or an indirect `"${!x}"`, which bash expands as `"${a[@]}"` where `x` holds `a[@]`.
A quoted scalar, count or `*` join (`"$x"`, `"${#a[@]}"`, `"$*"`, `"${a[*]}"`) is one word.
A held start's channel also ends at a word that can itself become `--`: one with an expansion before any text other than `-`.
These checks cover a `--setting` value and each leading service-name, port or descriptor operand, and a leading operand that fails them leaves no channel.
An exporting wrapper's channel word must also have a literal `NAME=`.
A whole quoted `[@]` array splice stays in the channel only if every write the reader sees is a list of such settings, or, for held starts, `--setting` pairs or a call of the cited `setting_flags`.
For a list with a quoted `"$@"`, the reader also proves that every direct call supplies settings in the forwarded positions, after at most one unconditional literal `shift`.
It makes no such proof for an unknown call, a moved or unplaceable argument, or a word that might be `--`.
`setting_flags` (lib/rig.sh's function, which fills the array `setting_flags`) is read through each call in that script's source context.
A copied array or any other write ends the channel at the splice, so its contents are read as arguments.
Shell text a heredoc writes to a file is data, not a program of its writer.

### Forms refused by name

The reader names each refusal with its file, line, unread word and reason.
It refuses expansion-built setting names, including names built in a write, and carries those refusals to each use.
It refuses `eval`, prompt expansion (`@P`), escape decoding (`@E`), replacements that write an `=` or can join one to a secret-named name, and words with more than 64 texts.
A secret-named name followed by an expansion that can supply its `=` is refused, including a name a variable holds and an array's `[*]` join with IFS.
An indirect expansion it cannot name, `$_` and `BASH_REMATCH` are unread, in writes as well as arguments.
A function's own arguments are known from its callers only where the script's source context holds exactly one definition of the function, the reader sees a call of it by its literal name, its name is no other word there, and every one of those calls stands in a scope the reader reads.
One rule (`argumentsResolved`) answers that question for a forwarded command word, an indirect `${!N}` and a forwarded settings list.
An indirect expansion of a function's own argument, `${!N}`, is then the variable that argument names where every call gives it as a variable's name in literal text, no earlier word of the call may make no word or more than one, and the function moves no argument: `psql_env LEGION_TEST_PG_DSN …` reads `${!1}` as `$LEGION_TEST_PG_DSN`.
A tainted write or declaration with an unread target, an unread nameref target, or unread builtin options is refused.
A declaration option that may be `-n` makes the declared nameref's target unread.
A simple-command `coproc` is refused because shfmt can represent its argument settings as prefix assignments.
A command string that is not literal or does not parse is refused, as is a computed command whose writes name a shell, `eval`, `trap`, `mapfile`, `readarray` or `xargs`.
A computed command built from a function's own arguments (`"$@"`, `"$1"`, `${!N}`) is read through its callers' words only where those arguments are known, as above; elsewhere it is refused whatever its callers give, and a resolved word is read as the command or function it names.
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
Its separate row permits only the refusals it names with a reason, so an unread source elsewhere fails.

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
The password-formatting command at `lib/tmux-deployment.sh:82` writes a private file, not an argument substitution; the environment-entry readers inspect process metadata rather than use those entries to start a service.
These limits are not refusals and are not evidence that arbitrary shell forms are safe.

A script gives a service a secret through its environment: `start_with_settings` and the `--setting` list of `start_held` and `start_kept` ([`lib/rig.sh`](./rig.md#librigsh)), or `exec_with_env` for a program that is no service of the rig.
A program that keeps the rest of the script's environment, as `go test` of `dispatch-served-addresses.sh` does, takes its settings as assignments in front of its command (`NAME=value go test …`), which bash puts in its environment and in no process's arguments.
A `docker run` gives a container a generated password through `--env-file`, a file of the run's own that only its user reads (`umask 077`).

### Secret-named settings whose value is no credential

The scan finds these settings in a process's arguments, and each name matches the secret pattern, but no value is a credential.
The row that asks for no finding matches this table by file and finding, not by source line.

| Site | Name | Why the value is no credential |
| --- | --- | --- |
| `scripts/e2e/lib/tmux-deployment.sh:101` | `GH_TOKEN (through $run_gh)` | The word is wrapper-script text (`GH_TOKEN="$<var>" exec gh "$@"`), not a token: `run_gh` (`:99`) holds that text, which `single_quoted` quotes for the wrapper written at `:101-102`. |
| `scripts/e2e/pack-memory-probe.sh:318` | `JJ_RANDOMNESS_SEED (through $label)` | `measure` shifts its arguments, so the reader reads them together and `label` carries the seed too; callers give `measure` fixed test randomness seeds, not credentials. |
| `scripts/e2e/pack-memory-probe.sh:318` | `JJ_RANDOMNESS_SEED (through $@)` | `measure` gives its arguments to `python3 "$peak"`; its callers supply fixed test randomness seeds. |
| `scripts/e2e/pack-memory-probe.sh:1273` | `JJ_RANDOMNESS_SEED` | `$((300 + n))`, where `n` counts the provision steps. |
| `scripts/e2e/lib/pane-user-box.sh:161` | `LEGION_E2E_PG_DSN` | The value is `postgres://<daemon user>@127.0.0.1:5432/<daemon user>`, the loopback address of the cluster that `pane_user_box_provision` makes in its throwaway container, with a user and a database and no password; the password is in that user's `~/.pgpass` (`:128`), and `pane_user_box_become_the_daemon_user` passes the URL through `sudo … env`, whose arguments carry a name across sudo's environment reset. |

## The line reader

`lib/script-functions.ts` has a line reader of its own, `sourcedLibraries`, which finds the libraries whose functions a harness extracts from a script.
It takes a `. ".../lib/<name>.sh"` line that stands alone as a library of `scripts/e2e/lib`, and skips one that names a library under `packages/`, such as the line `rig.sh` writes for `exec-env.sh`, which `scanSources` reads.
A library it misses leaves its helpers out of the names `nameMissingHelpers` knows, so a call of one ends as a bare exit 127.
It is no guard for secrets: the scan above reads what that reader cannot.
