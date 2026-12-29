# bun-test: a plug-in of `incremental-engine` for `bun test`

A unit is one TypeScript test file that `bun test` runs (`*.test.ts`, `*_test.ts`, `*.spec.ts`, `*_spec.ts`, and
the same with `.tsx`, `.mts`, `.cts`), named by its path from the root of the project, such as
`tests/t000.test.ts`. The engine keeps a test file's result while nothing that its run used has changed, and runs it
again otherwise. The result of a unit is whether `bun test ./<file>` passed (`done`) or failed (`failed`), and an
output `report`: the `(pass)`, `(fail)`, `(skip)` and `(todo)` lines that bun printed, without their times.

The plug-in is `bun-test-plugin.ts`, one file, run by `bun`. It needs `bun` (1.4.4 was used) on `PATH`. It
is written from the engine's texts and its messages only.

**Where the paths below point.** This directory is the `plugin/` of a trial directory that also held `bin/` (the
built engine), `project/` (made by `trial/make_project.py`) and `texts/` (the engine's README, the contract and the
design). `plugin/cases.md` is `cases.md` here, and so on. `tests/cases.py` needs that layout.

## How to run it

From the directory that holds `bin/` and `project/`:

```sh
env -i PATH=/usr/local/bin:/usr/bin:/bin \
  bin/incremental-engine run --watch \
    --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' \
    --store <store> --root project -- bun "$PWD/plugin/bun-test-plugin.ts"
```

- The path of the plug-in must be absolute: the engine starts it in the root of the project.
- `--jobs N` after the plug-in's path (default 4) is how many `bun test` processes run at once; it is also the
  plug-in's `takes`.
- Give each variable that the tests may read with `--give NAME` (for example `--give FOURTH_MODE`). The plug-in
  hands its whole environment to `bun`, and under `--watch` each variable that it got counts for every unit.
- `--watch` is required for records that a later run can use. The plug-in never vouches (`observed_by:
  "plug-in"`): a `bun test` file can read any file, start any program (here `sh bin/emit.sh` and
  `node bin/count.js`), and bun's own runtime reads more than the test names. A run without `--watch` makes no
  record that can be used; with the same `--accept` list it still keeps a unit on a record of a watched run
  (measured: kept 100 in 1.1 s), and with another list it runs every test (ran 100 in 18.2 s).

Measured on `project/` (100 test files), 2026-12-29, with the marks of that time (from `sh`, see "Known costs"): from
an empty store 26.1 s, exit 0, 100 ran; then with nothing
changed 2.2 s, exit 0, 98 kept and 2 ran for the `signal` gap below. An edit of `src/lib05.ts`, which 10 test files
import: 3.8 s, 10 ran (`{"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…`), 90 kept; the edit
undone: 1.1 s, 100 kept. (`plugin/log.md`.)

Measured on a machine with 30 CPUs, nothing else running, the sides in turn, 5 runs each, median (min–max) in ms, with
the marks as they are now and 4 test files at a time:

| Case | plain `bun test` | one `bun test` per file | this plug-in |
| --- | --- | --- | --- |
| from an empty store | 355 (351–361) | 330 (328–334) | 1,955 (1,937–1,973) |
| nothing changed | 361 (357–368) | 330 (326–340) | 46 (45–56) |
| one test file changed | 359 (351–370) | 330 (329–338) | 88 (88–95) |

With the older marks from `sh`, a run from an empty store took 255 to 484 ms less.

### What each `--accept` buys, and what it costs

- **`--accept plug-in`.** Without it, what the plug-in's own process reads outside the marks of a unit counts for
  every unit that ends after it (engine-README: "What your program and all that it starts use outside the marks
  counts for each unit that ends later"). The plug-in lists every directory below the root to find the test files,
  and reads each test file for `// @incremental never-keep`, so a new name in any directory of the project, or an
  edit of any test file, would run every test (seen in the first probe, whose record of `t000` held the plug-in's
  `{"dir": "tests"}` and its own Python files). With
  it, that counts only for units of the same family of processes, and the plug-in starts each unit as a family of
  its own (the mark program → `bun test`). Cost: the plug-in's arguments are no question (so a planted `--fault` also changes the
  plug-in's `version`), and what the plug-in hands to a unit is on the plug-in. It hands over only the file's path
  (the unit's own name) and its environment, whose variables the engine still names in each record
  (`{"variables": null}`, `{"variable": "PATH"}`).
- **`--accept 'dir: <scratch>'`.** `bun` lists every directory from `/` down to the project, to look for
  `package.json`, `node_modules`, `tsconfig.json` and `bunfig.toml`, and the engine puts each whole listing into the
  record. `<scratch>` (the machine's shared `$TMPDIR`) has names made and removed by others all the time, so
  without the accept every test ran in every run. With it, the engine does not compare the `dir` question of
  `<scratch>` and of each path below it that it names in full, which is each directory between it and the
  project. Paths inside the project are named from the root (`data`, `src`) and
  stay compared.

  **Cost: wrong keeps in module resolution itself.** bun finds `node_modules` only by listing the directories above
  the project (it opens no absent `node_modules` path), so a `node_modules`, `package.json` or `tsconfig.json` that
  joins in an accepted directory is not seen. Case `35a-outside` in `plugin/cases.md` shows it: a nearer
  `node_modules/fourpkg` joined in the directory above the project, the engine kept the test ("nothing that it used
  changed"), and `bun test` from nothing failed; without the accept the engine ran it for
  `{"dir":"…/mid"} was 308b16d9a105…, and is d1cf061a8927…`.

  **The rule for a user:** `--accept 'dir: <path>'` is safe only where no directory at or below `<path>` and above
  the project can give the project a module or a setting: no `node_modules`, no `package.json`, no
  `tsconfig.json`/`jsconfig.json`, no `bunfig.toml` can ever appear there. A project below `$TMPDIR` on this machine
  does not meet that, since anybody can make such a name there. **What to do instead:** put the project where
  nobody else makes or removes names (a directory of one's own, not below `$TMPDIR`), and accept no `dir` at all.
  Then each such change runs the tests, as it must, and nothing else does. For the given `project/`, which lies
  below `$TMPDIR`, I used the accept, with this cost.
- **`--accept 'moved: /proc/meminfo'`.** `node`, which 10 test files start (`node bin/count.js`), reads
  `/proc/meminfo`, whose content changes by itself. Without the accept those 10 are never kept ("moved:
  /proc/meminfo: its content changed while the work ran"). With it, `/proc/meminfo` is no question at all. Cost: a
  test whose result depends on the free memory is kept on an old result; none of these does.
- **Not accepted: `signal`.** See "Known costs".

## Known costs

- **A file that appears beside the project runs every test once more.** `bun` looks for `package.json` and
  `node_modules` in every directory from the file system's root down to the project, so each unit's record
  holds the listing of each directory **above** the project as well. One new file in any of them — a log, a
  copy of the last run's output, another checkout made beside this one — changes a listing that every unit
  asked about, and the next run runs all of them. Measured on 100 test files: with a harness that wrote its own
  output into the directory above the project, every run ran all 100 (`{"dir":"<the directory above>"} was …,
  and is …`); with the same harness writing nothing there, 60 runs over 12 settings kept all 100, and the one
  run where a file was made there on purpose ran all 100 again (1768 ms against 46 to 53 ms). Keep the project
  in a directory where nothing else writes while runs go on, or accept those directories by name and read the
  price of that accept above (case `35a-outside`).

- **A keep that a comparison of verdict and output cannot see.** A test that **passes either way** tries to write a
  file, catches the refusal and goes on. The engine at e75ed31748c keeps it when the file goes from `0444` to `0644`
  with the same bytes, though the run would now write the file. The engines from 1173fb71f81 on run it:
  `{"may":["data/perm.txt","write"]} was no, and is yes`. A search that compares a kept test with a run from nothing
  cannot see such a keep where the recorded output leaves out what differs, and this plug-in's `report` leaves out all
  that a test prints. So it needs a test of its own; `cases.py` has none. The other direction was not measured for
  such a test. Case 42 is the one where the test fails.

- **`signal`.** Now and then a unit is not kept: "its record may miss something: signal: one ended a call before
  the recorder took it, in a process whose handler has no SA_RESTART". The recorder cannot tell which call that
  was, so the gap is not accepted; the unit runs once more in the next run, and nothing wrong is kept. It comes in
  the second run after an empty store: with the `sh` marks, 0 in 600 unit runs over a store that already held
  records (`--force`, 6 times), and after a run that kept all, 10 runs with nothing changed kept 100 each time
  (`plugin/log.md`, 16:55Z).

  **Its main cause was the plug-in's own marks.** Until the change of 2026-12-29 (after 18:42:50Z, before
  18:46:20Z) the plug-in made the marks with
  `sh -c '[ -e begin ]; …; [ -e end ]'` around each unit. `sh` sets handlers of SIGINT and SIGCHLD without
  SA_RESTART (`strace -f -e trace=execve,rt_sigaction` of one unit; the lead found the same), so every unit had such
  a process in its own tree, also a test that starts no program. Now the plug-in file makes the marks itself in mark
  mode: `bun <plug-in> --mark <begin> <end> <command…>` looks at the begin mark (`access`), runs the test as its
  child and waits for it, then looks at the end mark. The same trace shows no handler of SIGINT or SIGCHLD there;
  only `bun`'s own handlers of SIGSEGV and SIGBUS lack SA_RESTART, with the old marks as with the new. Every case
  gives the same result with the new marks (`plugin/cases.md`). The texts do not warn of this: engine-README.md
  says how to make the marks ("look at `$INCREMENTAL_MARK/begin/<unit>` right before its work and at
  `$INCREMENTAL_MARK/end/<unit>` right after it") and what the gap is, but not that the process that makes the
  looks must set no handler without SA_RESTART, nor that `sh` sets two.

  `python3 -I plugin/tests/cold.py [--restart] [--plugin <path>] [stores]` measures it: for each store an empty
  store, a run of all 100, then a second run with nothing changed, whose `signal` units it counts. `--restart`
  first gives this Python process's SIGINT handler SA_RESTART (a control read the flag through `sigaction`: off
  before, on after); `--plugin` runs another copy of the plug-in. Four fresh stores for each line:

  | Marks | Process that starts the engine | `signal` units in the second run, per store | In all | First run, s |
  | --- | --- | --- | ---: | --- |
  | `sh` | Python, SIGINT without SA_RESTART | 8, 2, 7, 7 | 24 in 400 | 21.8, 25.1, 19.4, 25.0 |
  | `sh` | Python, SIGINT with SA_RESTART | 1, 3, 0, 8 | 12 in 400 | 24.7, 20.5, 21.2, 22.9 |
  | `sh` | Python, SIGINT with SA_RESTART | 3, 3, 2, 5 | 13 in 400 | 30.5, 28.5, 24.0, 20.5 |
  | `bun` | Python, SIGINT with SA_RESTART | 1, 1, 2, 0 | 4 in 400 | 44.1, 48.3, 38.5, 35.3 |

  The first two lines were run in turn from 18:24:45Z to 18:28:04Z; the last two from 18:46:20Z to 18:51:18Z, two
  stores at a time in the order `bun`, `sh`, `bun`, `sh`.

  - SA_RESTART in the process that starts the engine (the engine side's first reading) halved the gaps at most,
    and that process is outside the plug-in's tree. `cases.py` keeps the call.
  - Marks without `sh` cut the gaps from 13 to 4 in 400 in the same window. Each of the 4 left fell on a test that
    starts `sh` or `node` itself (t015 and t025 run `bin/emit.sh`, t039 and t099 run `node`), and 20 of the 100
    tests do that; with the `sh` marks, 9 of 13 fell on tests that start no program. The rest is the tests' own
    programs (`sh`: SIGINT, SIGCHLD; `node`, by the lead's trace: SIGINT, SIGSEGV, SIGTERM, SIGUSR1), which the
    plug-in cannot change.
  - Cost: a second `bun` process for each unit that runs. A run of all 100 took 35 to 48 s with the `bun` marks
    and 20 to 31 s with the `sh` marks, in this pod (8 CPUs shared by about 40 agents); each pair of `bun` stores
    was slower than the pair of `sh` stores run right after it. In the measured steady state the `sh` marks gave
    no gap, so by time alone they cost less; the `bun` marks give whole records. The two lines that made the old
    marks: `command = ["sh", "-c", '[ -e "$1" ]; shift; e=$1; shift; "$@"; s=$?; [ -e "$e" ]; exit $s', "sh",
    begin, end, ...command]`.
- **`bun test` lists `tests/` and `src/`.** To run one file bun lists the directory of the file and the directory of
  each module that it resolves without an extension (`../src/lib00` → it looks for `lib00.tsx`, `lib00.ts`, …). So
  a new test file runs every test, and a new file in `src/` runs every test that imports from `src/`. That is right
  in the case where the new name changes what bun loads (`lib00.tsx` beside `lib00.ts`: bun takes `.tsx`), and a
  run too many in every other case. There is no word for "used this listing only to look for some names"
  (questions.md, Q3).
- **Files that a test writes** (`out/t007.txt`) are no outputs of the unit: the engine looks at them after the run
  and makes them questions. An edit or removal of such a file runs the test again, which writes it anew, where an
  output would be restored from the store.

## What the plug-in leaves out of the contract, and why

- **Vouching.** See "How to run it": only watched runs make usable records. An unwatched run with the same
  `--accept` list keeps on them (measured: `run` without `--watch`, kept 100 in 1.1 s); with another list it runs
  every test (ran 100 in 18.2 s), and the records it makes cannot be used.
- **Optional words that it does not give:** `rests_on` on its answers (each of its answers is cheap: a listing,
  or one file read), a `standpoint` and askers (each test file is its own process), `parts` and `start` (bun runs
  each module that it loads as a whole), views (`sees`, `used`, `differs`), `places`, a `load`, `older` and
  `beside`. Leaving these out costs runs or time, never a wrong keep, with the two exceptions that the contract
  names, `older` and `beside`. Those two are left out because `bun test --changed`, bun's own reuse, keeps a test
  file on its import graph alone: a test whose code goes by the clock, by random numbers or by the order of
  threads is kept here on the way its last run took, as bun keeps it. No test file of `project/` does that.
- **Units side by side.** Each test file runs in a `bun` process of its own, several at once, as
  `bun test --parallel` (which implies `--isolate`) runs them. Plain `bun test` runs all files one after another
  in one process; a test that depends on what another file left in that process gives another result here, as it
  does under `--parallel`.
- **The cases of the contract:** `plugin/cases.md` says, for each, the test and its control, or why it cannot
  occur.

## What the cases found

`plugin/cases.md` has each case; `python3 -I plugin/tests/cases.py` runs them (one line each, about 10 minutes in
all, so run it in parts: `cases.py 1 2 3 8 9`). Three cases are red at this engine, with the plug-in doing its part
(it makes the marks and lets the engine watch):

- **42 and 42a, the write right.** `t007` writes `out/t007.txt`. After `chmod 0444 out/t007.txt`, same bytes, the
  engine keeps `t007` ("nothing that it used changed"), and `bun test` from nothing fails with `EACCES`. The record
  holds `{"file": "out/t007.txt"}` with its content only. Under `--watch` the plug-in does not learn which files a
  test opened for writing, so it cannot add a question of its own about that right, as the contract says the Lean
  plug-in did. The directory half of 42 holds: `chmod 0311 data` runs `t002` ("is not readable").
- **44, a whole path into the first checkout.** A test reads a whole path that it found in a file, into checkout 1.
  The record names that path from the root (`{"file": "data/target.txt"}`) and has no `{"place": ""}` question, so
  in checkout 2, with the same store, checkout 2's file of that name answers for it: kept, while `bun test` there
  fails.
- **35a-outside, the cost of `--accept 'dir: …'`.** See "What each `--accept` buys". Not an engine fault: the engine
  does what the accept says.

**All three of the engine's are repaired since, and this plug-in was run on the repairs** (by the lead, as uid
1000, each case with its planted-fault control):

- 42 and 42a: the engine asks `{"may": ["out/t007.txt", "write"]}` and runs the unit when the answer changes.
  Both PASS; their controls still fail.
- 44: the engine puts `{"place": ""}` into the record of a unit whose call named a file below the root by its
  whole path, and answers it with the root's own place, so checkout 2 runs the unit. PASS, control failing.
  Its price for `bun`, measured: **every** unit of the fixture carries that question, because bun makes whole
  paths itself, so a second checkout runs all 100 units once and keeps them from its second run on.
- With those engines the random search finds nothing: 1,200 judged steps, 0 wrong keeps, while the engine of
  this trial, in the same Jobs, shows its own again.

The lead's random search of edits on `project/` (600 judged steps, this plug-in unchanged, after three controls
that each fired at its first step) found 11 wrong keeps, all of the cause of 42a: a file that a test writes, made
read-only with the same bytes. Every other class was 0. The lead ran case 44 again in a copy of its own: FAIL, as
here.

One more thing that a reader of the engine's reasons should know: after an unwatched run without the accepts of the
records, an edit of `src/lib05.ts` ran its 10 importers with the reason "its record is not used: its record may miss
something: nobody said that it is complete", the reason of the unwatched run's record, not "`src/lib05.ts` changed".
The decision was right; only the reason named the wrong record (`plugin/log.md`, 17:3xZ).

## How many lines, and which any plug-in would write

`wc -l plugin/bun-test-plugin.ts`: **211**. Of them **159 are the same for a plug-in of any language** whose units
run as programs, and **52 are about `bun` alone**. Each line is counted once:

| Block | Lines | Any language | About `bun` |
| --- | ---: | ---: | ---: |
| The first line: `{"plugin": {"speaks", "name", "version", "takes"}}` (190–192) | 3 | 3 | |
| Options: `--jobs`, `--debug`, `--fault`, `$INCREMENTAL_MARK`, the version that changes with a fault (19–31) | 13 | 13 | |
| Reading requests: a JSON line in, `answer` or `run`; a JSON line out (`send` 32–37, the loop 193–204) | 18 | 18 | |
| Answering the four common questions: `units` (none below a unit), `asks`, `may_keep`, `null` for any other (80–99, and the two faults of `may_keep`, 70–71) | 22 | 22 | |
| The marks: mark mode, a process for each unit that looks at begin, runs the unit, looks at end (8–18); a unit's name as `%XX` (100–109); the unit's command put into mark mode (154–159) | 27 | 27 | |
| Running a unit: at most `--jobs` at once (118–136); start, collect, exit code (146–148, 153, 160–165, 175–179) | 34 | 34 | |
| The `ran` line: its type (137–145), `done`/`failed` and the output (166–174), a `ran` line for each unit and then `done` (180–189) | 28 | 28 | |
| The wait for the clock | 0 | 0 | |
| When the input ends: kill each unit and stop (205–211) | 7 | 7 | |
| Header and imports (1–7) | 7 | 7 | |
| Which files are units: bun's test-file names, a walk that skips `node_modules` and dot directories (38–67) | 30 | | 30 |
| `may_keep` from the file: the `// @incremental never-keep` comment (68–69, 72–79) | 10 | | 10 |
| The output: bun's `(pass)`/`(fail)` lines without their times (110–117) | 8 | | 8 |
| The command: `bun test --no-orphans ./<file>`, and the `--preload` fault (149–152) | 4 | | 4 |
| **Total** | **211** | **159** | **52** |

The wait for the clock has no lines. engine-README.md: "Before you write the `ran` line of a unit with a `path`
output, wait until the clock of each output's file system has moved past the unit's last write." This plug-in names
no `path` output; its one output is the `report` text (see "Files that a test writes" above). A plug-in that had
the written files restored would need the wait. Of the 159, 11 lines are planted faults (27–28, 70–71, 87–88, 153,
171–174), and 3 more lines hold a fault beside other work (30, 154, 168).

Candidates for the engine, from these: (1) **a unit that is a command.** If a unit could say
`{"unit": "tests/t000.test.ts", "command": ["bun", "test", "./tests/t000.test.ts"]}`, and the engine took the exit
code and the printed text as the result, the engine could start it itself under the marks, at its own `--jobs`, and
kill it when it ends: that removes the rows of the marks, running a unit, the `ran` line and the stop at the end,
96 of the 159. What stays for `bun` is the list of test files, `summary` and the command. (2) Short of that, **a
mark program from the engine** (`incremental-engine mark <begin> <end> -- <command…>`, with no handler of its own)
would replace the 11 lines of mark mode in every plug-in, cost less than a second `bun`, and keep each plug-in out
of the `signal` gap of "Known costs". (3) **The planted faults** (`hide`, `vouch`, `always-keep`, `never-keep`,
`failed-as-done`, a version per fault, the 14 lines above) are the same for every plug-in and belong in the
engine's test kit. (4) The conversation loop and `send` remain for any plug-in that answers questions of its own.

The suite, `plugin/tests/cases.py` (759 lines), is mostly the same for any language too: a copy of the
project per case, a store of its own, runs until kept, a run with a planted fault, the rights check. Only the test
files that each case writes are about `bun`. `plugin/tests/cold.py` counts the `signal` gaps of "Known costs".

## Writing a plug-in for another language

What this plug-in says and hears, for a reader who has no other text. The engine's README stays the full description.

- **Transport.** The engine starts the plug-in in the root of the project. Each message is one line of JSON, on standard
  input and output. Diagnostics go to standard error, and a child's output must never reach the plug-in's own standard
  output.
- **First line.** `{"plugin": {"speaks": 3, "name": "bun-test", "version": "1", "takes": 4}}`. `takes` is how many
  units it runs at once. Change `version` when the way a result is made or reported changes: under `--accept plug-in`
  the plug-in's own arguments are no question.
- **Questions.** `{"answer": {"questions": […]}}` gets `{"answers": […]}`, one for each question, in order:
  - `{"units": null}`: `{"value": [{"unit": "tests/t000.test.ts"}, …]}`, with names that stay the same from run to run.
  - `{"units": "<unit>"}`: `{"value": []}` where a unit makes no others.
  - `{"asks": "<unit>"}`: `{"value": {"asks": [{"file": "<unit>"}], "complete": false}}`. It is what is known before the
    run. Say `complete` only where nothing else can matter.
  - `{"may_keep": "<unit>"}`: a text that stays the same, such as `"yes"`, or `null` where it may not be kept.
  - Any other question: `null`.
- **Running.** `{"run": {"id": 17, "units": [{"unit": "…"}]}}` gets one line for each unit,
  `{"ran": {"unit": "…", "ended": "done", "outputs": {"report": {"text": "…"}}}}` (`"failed"` where it failed), and then
  `{"done": 17}`. Keep answering while units run, and stop them all when standard input ends.
- **Marks.** Under `--watch`, `INCREMENTAL_MARK` names a directory. For each unit look at `<mark>/begin/<unit>` right
  before its work and at `<mark>/end/<unit>` right after it, and before its `ran` line. Nothing is there; the look is
  what counts. Each byte of the name outside `A-Z a-z 0-9 . _ -` is written `%XX`, so `/` is `%2F`. Units that run side
  by side each make their marks from a process of their own. That process waits for the command and does not `exec` it,
  since it still has to look at the end mark.
- **Outputs.** Say what the output leaves out. A file that a unit writes is put back only if the plug-in names it as a
  `path` output, and then the plug-in must also wait for the file system's clock, as the engine's README says.
- **Accepts.** Choose them from what this runtime reads. The two for `dir` and `/proc/meminfo` above are for `bun` and
  `node`, and are no defaults.

## What no case shows

Each of these is said above or done by the plug-in, and no case with a planted fault stands behind it:

- which names are test files beyond `*.test.ts`, and what the walk leaves out;
- the form of `report`: times taken off, `(skip)` and `(todo)` lines, all other printed text dropped;
- keeping without `--watch` on a watched record, and what a different accept list does then (seen by hand, `log.md`);
- the limit of `--jobs`, two requests at once, unusual unit names, and stopping when the input ends;
- what the `dir` accept hides beyond a nearer `node_modules`: `package.json`, `tsconfig.json`, `bunfig.toml`;
- a test whose result depends on free memory, under the accept of `/proc/meminfo`;
- that one process for each file gives what `bun test` gives where a test leans on what another file left behind;
- a file beside the project, and the test that passes either way: each was run on its own, not as a case.

## What it would need to finish

- The engine: cases 42/42a and 44 above (the write right of a file that a unit opened for writing; a whole path
  into the root that the record names from the root).
- A word for "this listing was used only to look for some names" (questions.md Q3), so that a project below a
  directory that others write in needs no `--accept 'dir: …'`, and a new file in `src/` runs only the tests whose
  resolution it changes.
- Outputs with a path for the files that tests write, so that a removed `out/t007.txt` is restored and not run
  again; that needs the engine to tell the plug-in what a watched unit wrote, or a convention per project.
- The engine side: the `signal` gaps that the tests' own `sh` and `node` bring (4 in 400 unit runs with the `bun`
  marks, "Known costs"), and a mark program without handlers, as above.

## Planted faults, for the controls

`--fault <name>[,<name>…]` after the plug-in's path breaks one duty on purpose; `plugin/tests/cases.py` uses them.
Each also changes the plug-in's `version`, so that its records never meet those of the plug-in without the fault.

- `hide:<path>` — names `<path>` in `parts` with no question: the engine drops what it saw at that path.
- `vouch` — makes no marks and vouches for the test file alone.
- `always-keep`, `never-keep` — `may_keep` says yes, or null, for every unit.
- `failed-as-done` — a test that failed is reported `done`.
- `units-layer` — the list of units rests on the listings of `.` and `tests` alone.
- `preload:<file>` — bun loads `<file>` before the test, in the test's own process.
