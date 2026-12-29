# The contract's cases for the bun-test plug-in

`plugin/tests/cases.py` writes one entry here for each case as it finishes (`python3 -I plugin/tests/cases.py
[case …]`). Each case that a `bun test` file can meet runs in a copy of the project with only the test files it needs,
with a store of its own, under `--watch`, twice: as it is, and with a planted fault of the plug-in (the control). A
case is PASS only where it holds as it is and fails with the fault. N/A names why the case cannot occur. "A run
from nothing" is plain `bun test ./<file>` in the same copy after the engine's last run, without the engine.

The entries are appended in the order they ran, so the file is the history of writing them, word for word, red
results included. The last pass of every case, after the final heading below, is the one that stands; the summary
table is at the end of this file.

### case 1 — 2026-12-29T16:47:11Z

`case 1            PASS     control hide:data fails it | A list (the names in data/) gets an empty item before the others: the unit that lists it runs.`

What I did: A list (the names in data/) gets an empty item before the others: the unit that lists it runs.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t002.test.ts: {"dir":"data"} was 2289171ebc22…, and is 10662915fccb…
```

A run from nothing: `bun test ./tests/t002.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t002.test.ts: nothing that it used changed; the engine saw its run
```


### case 2 — 2026-12-29T16:47:19Z

`case 2            PASS     control always-keep fails it | The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.`

What I did: The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.

The engine's last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `always-keep`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 3 — 2026-12-29T16:47:30Z

`case 3            PASS     control always-keep fails it |`

What I did: 

The engine's last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `always-keep`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 4 — 2026-12-29T16:47:30Z

`case 4            N/A      the engine's own: the plug-in has no part in withdrawing, and nothing of bun can reach the moment between a decision and the giving out`

### case 5 — 2026-12-29T16:47:30Z

`case 5            N/A      no unit names an asker: each test file runs in a `bun` process of its own, so no answer depends on who asks`

### case 6 — 2026-12-29T16:47:30Z

`case 6            N/A      no unit needs another: test files have no order in `bun test`, and no unit reads another one's output`

### case 7 — 2026-12-29T16:47:30Z

`case 7            N/A      each test file runs in its own `bun` process (as `bun test --parallel --isolate` would), so no unit can use what an earlier one started`

### case 8 — 2026-12-29T16:47:36Z

`case 8            PASS     control failed-as-done fails it | A failed unit with every question unchanged runs again.`

What I did: A failed unit with every question unchanged runs again.

The engine's last run:

```
failed    tests/c08.test.ts: ; it ran, because its record is not used: it failed
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c08.test.ts` exits 1 (fail)

The control, with the planted fault `failed-as-done`; its last run:

```
kept      tests/c08.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 9 — 2026-12-29T16:47:45Z

`case 9            PASS     control hide:out fails it | A file that the test writes is edited by hand: the unit is not kept with the edited file left there.`

What I did: A file that the test writes is edited by hand: the unit is not kept with the edited file left there.

The engine's last run:

```
ran       tests/t007.test.ts: {"file":"out/t007.txt"} was 67a16b846b96…, and is df97460881f2…
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 0 (pass)

The control, with the planted fault `hide:out`; its last run:

```
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```


### case 11 — 2026-12-29T16:47:45Z

`case 11           N/A      no unit needs another (see 6), so no question is asked before a unit that it needs has run`

### case 12 — 2026-12-29T16:47:45Z

`case 12           N/A      the plug-in gives no part with `start`: one process for each test file, and bun's own binary counts whole`

### case 13 — 2026-12-29T16:47:45Z

`case 13           N/A      as 12: no part with `start``

### case 15 — 2026-12-29T16:47:45Z

`case 15           N/A      no warm process: each test file gets a new `bun`, so nothing is read at a start and shared`

### case 17 — 2026-12-29T16:47:45Z

`case 17           N/A      no `older`, for the reason of 16`

### case 10 — 2026-12-29T16:47:45Z

`case 10           N/A      the plug-in names no `parts`: bun runs a module whole, so a test uses each file it opens as a whole`

### case 16 — 2026-12-29T16:47:45Z

`case 16           N/A      no `beside`: `bun test --changed` (bun's own reuse) keeps a test on its import graph alone, and a test that takes another way each run is kept here on the way its last run took, as bun keeps it; README says so`

### case 14 — 2026-12-29T16:47:45Z

`case 14           N/A      as 12: no part with `start``

### case 18 — 2026-12-29T16:58:40Z

`case 18           PASS     control units-layer fails it | The list of units leaves out a directory that it cannot read; once it can, the unit there runs.`

What I did: The list of units leaves out a directory that it cannot read; once it can, the unit there runs.

The engine's last run:

```
ran       tests/sub/c18.test.ts: it has no record
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/sub/c18.test.ts` exits 0 (pass)

The control, with the planted fault `units-layer`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 19 — 2026-12-29T16:58:40Z

`case 19           N/A      the plug-in keeps no picture of the project: each answer lists or reads the files at the moment of its request, so no answer of one request can be older than another`

### case 20 — 2026-12-29T16:58:40Z

`case 20           N/A      no view: the plug-in gives no `sees`, `used` or `differs` (they are optional; without them a test runs on any change of a file that it opened)`

### case 21 — 2026-12-29T16:58:40Z

`case 21           N/A      no view (see 20)`

### case 22 — 2026-12-29T16:58:40Z

`case 22           N/A      no view (see 20)`

### case 23 — 2026-12-29T16:58:40Z

`case 23           N/A      no view (see 20)`

### case 24 — 2026-12-29T16:58:40Z

`case 24           N/A      no view (see 20)`

### case 25 — 2026-12-29T16:58:40Z

`case 25           N/A      no view (see 20)`

### case 26 — 2026-12-29T16:58:40Z

`case 26           N/A      no view (see 20)`

### case 27 — 2026-12-29T16:58:40Z

`case 27           N/A      no view (see 20)`

### case 28 — 2026-12-29T16:58:40Z

`case 28           N/A      no view, so no `differs` to repair (see 20)`

### case 30 — 2026-12-29T16:58:40Z

`case 30           N/A      no view (see 20)`

### case 31 — 2026-12-29T16:58:50Z

`case 31           FAIL     A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts).`

What I did: A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts).

The engine's last run:

```
failed    tests/c31.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
failed    tests/t000.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
```

A run from nothing: `bun test ./tests/c31.test.ts` exits 1 (fail)


### case 32 — 2026-12-29T16:58:50Z

`case 32           N/A      no view (see 20)`

### case 34 — 2026-12-29T16:58:59Z

`case 34           NO-CTRL  holds, but also with the planted fault hide:bunfig.toml: the test cannot fail | Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.`

What I did: Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
ran       tests/t001.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:bunfig.toml`; its last run:

```
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 4772aaaa0182…
ran       tests/t001.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 4772aaaa0182…
```


### case 29 — 2026-12-29T16:58:59Z

`case 29           N/A      no view (see 20)`

### case 33 — 2026-12-29T16:58:59Z

`case 33           N/A      no view (see 20)`

### case 31 — 2026-12-29T17:01:56Z

`case 31           NO-CTRL  holds, but also with the planted fault hide:src: the test cannot fail | A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts).`

What I did: A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts).

The engine's last run:

```
failed    tests/c31.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
failed    tests/t000.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
```

A run from nothing: `bun test ./tests/c31.test.ts` exits 1 (fail)

The control, with the planted fault `hide:src`; its last run:

```
failed    tests/c31.test.ts: ; it ran, because {"file":"out/c31.started"} was nothing, and is e3b0c44298fc…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 34 — 2026-12-29T17:02:04Z

`case 34           PASS     control vouch fails it | Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.`

What I did: Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
ran       tests/t001.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t001.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35 — 2026-12-29T17:02:11Z

`case 35           FAIL     One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)


### case 34a — 2026-12-29T17:02:17Z

`case 34a          FAIL     What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.`

What I did: What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)


### case 35-pkg — 2026-12-29T17:02:24Z

`case 35-pkg       FAIL     One name from two places: a package in node_modules above the project, and one joins inside the project.`

What I did: One name from two places: a package in node_modules above the project, and one joins inside the project.

The engine's last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)


### case 31 — 2026-12-29T17:07:24Z

`case 31           PASS     control hide:src fails it | A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the
next run runs it. The unit is settled first, then run with --force while the file appears.`

What I did: A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the
next run runs it. The unit is settled first, then run with --force while the file appears.

The engine's last run:

```
failed    tests/c31.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
failed    tests/t000.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
```

A run from nothing: `bun test ./tests/c31.test.ts` exits 1 (fail)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/c31.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 35 — 2026-12-29T17:07:32Z

`case 35           PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 34a — 2026-12-29T17:07:41Z

`case 34a          PASS     control hide:src fails it | What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.`

What I did: What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t003.test.ts: nothing that it used changed; the engine saw its run
```


### case 35-pkg — 2026-12-29T17:07:49Z

`case 35-pkg       NO-CTRL  holds, but also with the planted fault hide:node_modules: the test cannot fail | One name from two places: a package in node_modules above the project, and one joins inside the project.`

What I did: One name from two places: a package in node_modules above the project, and one joins inside the project.

The engine's last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)

The control, with the planted fault `hide:node_modules`; its last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
```


### case 35a — 2026-12-29T17:07:58Z

`case 35a          PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 36 — 2026-12-29T17:09:47Z

`case 36           PASS     control hide:src fails it | A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.`

What I did: A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 03628ea1e954…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 03628ea1e954…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t003.test.ts: nothing that it used changed; the engine saw its run
```


### case 37 — 2026-12-29T17:10:05Z

`case 37           PASS     control vouch fails it | A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.`

What I did: A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t009.test.ts: {"file":"<scratch dir>/pathbin/node"} was nothing, and is afb913c4c083…
```

A run from nothing: `bun test ./tests/t009.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t009.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35-pkg — 2026-12-29T17:10:13Z

`case 35-pkg       PASS     control vouch fails it | One name from two places: a package in node_modules above the project, and one joins inside the project.`

What I did: One name from two places: a package in node_modules above the project, and one joins inside the project.

The engine's last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35a-outside — 2026-12-29T17:10:17Z

`case 35a-outside  FAIL     The same where the nearer place is outside the project: node_modules joins in the directory above it.`

What I did: The same where the nearer place is outside the project: node_modules joins in the directory above it.

The engine's last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)


### case 35a-outside — 2026-12-29T17:11:00Z

`case 35a-outside  FAIL     The same where the nearer place is outside the project: node_modules joins in the directory above it.`

What I did: The same where the nearer place is outside the project: node_modules joins in the directory above it.

The engine's last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)


### case 35a-outside — 2026-12-29T17:11:09Z

`case 35a-outside  PASS     control vouch fails it | The same where the nearer place is outside the project: node_modules joins in the directory above it.`

What I did: The same where the nearer place is outside the project: node_modules joins in the directory above it.

The engine's last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"<scratch dir>/mid"} was 308b16d9a105…, and is d1cf061a8927…
ran       tests/t000.test.ts: {"dir":"<scratch dir>/mid"} was 308b16d9a105…, and is d1cf061a8927…
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


Note on the entries of case 35a-outside above, by hand: the first two (FAIL, 17:10:17Z and 17:11Z) ran with
`--accept 'dir: <scratch>'`, as every case does; the last (PASS, 17:11:09Z) ran the same body with
`CASES_NO_DIR_ACCEPT=1`, which drops that accept. With the accept, `tests/c35.test.ts` is kept and passes, while a
run from nothing fails (`bun` takes the nearer `node_modules/fourpkg`). Without it, the engine runs it for
`{"dir":"…/mid"}`. So the wrong keep is the cost of the client's accept, not of the plug-in: there is no word for
"bun listed this directory only to look for `node_modules` and `package.json`" (questions.md Q3). Sent to the lead.

### case 38 — 2026-12-29T17:15:45Z

`case 38           PASS     control never-keep fails it | A unit lists a directory in which it writes by a temporary name and a rename: it is kept.`

What I did: A unit lists a directory in which it writes by a temporary name and a rename: it is kept.

The engine's last run:

```
kept      tests/c38.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c38.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/c38.test.ts: {"may_keep":"tests/c38.test.ts"} was not known, and is not known
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
```


### case 39 — 2026-12-29T17:16:02Z

`case 39           PASS     control preload:<trial dir>/author/plugin/tests/unlock.ts fails it | A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.`

What I did: A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.

The engine's last run:

```
failed    tests/c39.test.ts: ; it ran, because it has no record
ran       tests/t000.test.ts: it has no record
```

A run from nothing: `bun test ./tests/c39.test.ts` exits 0 (pass)

The control, with the planted fault `preload:<trial dir>/author/plugin/tests/unlock.ts`; its last run:

```
failed    tests/c39.test.ts: ; it ran, because it has no record
ran       tests/t000.test.ts: it has no record
```


### case 40 — 2026-12-29T17:16:08Z

`case 40           PASS     control vouch fails it | The umask that the starting shell gives: kept when it is the same, run when it is another.`

What I did: The umask that the starting shell gives: kept when it is the same, run when it is another.

The engine's last run:

```
ran       tests/t000.test.ts: {"host":"identity"} was uid 1000 gid 1000 groups [995, 1000] umask 0022 capabilities 0000000000000000, and is uid 1000 gid 1000 groups [995, 1000] umask 0077 capabilities 0000000000000000
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 41 — 2026-12-29T17:16:08Z

`case 41           N/A      bun has no command by which a person gives a result by hand`

### case 42 — 2026-12-29T17:16:13Z

`case 42           FAIL     How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.`

What I did: How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.

The engine's last run:

```
failed    tests/t002.test.ts: ; it ran, because {"dir":"data"} was 2289171ebc22…, and is not readable
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 0 (pass)


### case 42 — 2026-12-29T17:24:59Z

`case 42           FAIL     How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.`

What I did: How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.

The engine's last run:

```
failed    tests/t002.test.ts: ; it ran, because {"dir":"data"} was 2289171ebc22…, and is not readable
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 1 (fail) (with out/t007.txt at 0444 and data at 0311)


### case 43 — 2026-12-29T17:25:09Z

`case 43           NO-CTRL  holds, but also with the planted fault hide:nodir: the test cannot fail | A path was missing because its directory was missing; now a file stands there (ENOENT, then ENOTDIR).`

What I did: A path was missing because its directory was missing; now a file stands there (ENOENT, then ENOTDIR).

The engine's last run:

```
ran       tests/c43.test.ts: {"dir":"."} was 9ffed41edb2f…, and is c355082f3258…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is c355082f3258…
```

A run from nothing: `bun test ./tests/c43.test.ts` exits 0 (pass)

The control, with the planted fault `hide:nodir`; its last run:

```
ran       tests/c43.test.ts: {"dir":"."} was 9ffed41edb2f…, and is c355082f3258…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is c355082f3258…
```


### case 42a — 2026-12-29T17:25:15Z

`case 42a          FAIL     chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.`

What I did: chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.

The engine's last run:

```
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t017.test.ts: nothing that it used changed; the engine saw its run

-- then chmod 0644 out/t007.txt --
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t017.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 1 (fail) (with out/t007.txt at 0444)


### case 43 — 2026-12-29T17:25:55Z

`case 43           PASS     control hide:data fails it | A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.`

What I did: A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.

The engine's last run:

```
ran       tests/c43.test.ts: {"file":"data/nodir/x.txt"} was nothing, and is no directory
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c43.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c43.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 44 — 2026-12-29T17:26:02Z

`case 44           FAIL     A test reads by a whole path that it found in a file; a second checkout with the same store runs it.`

What I did: A test reads by a whole path that it found in a file; a second checkout with the same store runs it.

The engine's last run:

```
kept      tests/c44.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c44.test.ts` exits 1 (fail)


### case 45 — 2026-12-29T17:26:48Z

`case 45           PASS     control vouch fails it | A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.`

What I did: A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.

The engine's last run:

```
ran       tests/c45.test.ts: its record is not used: its record may miss something: moved: <scratch dir>/pathbin/mytool: its content changed while the work ran, or can not be read
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c45.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c45.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 46 — 2026-12-29T17:27:03Z

`case 46           PASS     control vouch fails it | A test reads a file beside the project (../shared46.txt); another checkout has another file there.`

What I did: A test reads a file beside the project (../shared46.txt); another checkout has another file there.

The engine's last run:

```
failed    tests/c46.test.ts: ; it ran, because {"file":"../shared46.txt"} was 06f961b802bc…, and is c0cde77fa8fe…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c46.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c46.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


Note on case 44, by hand (2026-12-29T17:27:53Z): reproduced once more outside the suite, with `show`. The record of
`tests/c44.test.ts` made in the first checkout holds `{"file": "data/where.txt"}` and `{"file": "data/target.txt"}`,
although the test read the second one by its whole path `<first checkout>/proj/data/target.txt`; it holds no
`{"place": ""}` question (62 questions in all). In the second checkout, with the same store, after the
first checkout's `data/target.txt` became `B`: `kept      tests/c44.test.ts: nothing that it used changed; the engine
saw its run`; `bun test ./tests/c44.test.ts` there exits 1 (it reads `B`, expects `A`). The engine named a whole path
into the root from the root, so the second checkout's file of that name answered for it.

### case 47 — 2026-12-29T17:28:04Z

`case 47           PASS     control hide:data fails it | A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.`

What I did: A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.

The engine's last run:

```
ran       tests/c47.test.ts: {"file":"data/words.txt"} was 4fdbc441ea7b…, and is 031c6dbc83de…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c47.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c47.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 48 — 2026-12-29T17:28:19Z

`case 48           NO-CTRL  holds, but also with the planted fault hide:data: the test cannot fail | A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; a change of the source runs it.`

What I did: A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; a change of the source runs it.

The engine's last run:

```
ran       tests/c48.test.ts: {"file":"out48/b.txt"} was 2c8b08da5ce6…, and is 27dd8ed44a83…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c48.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
ran       tests/c48.test.ts: {"file":"out48/b.txt"} was 2c8b08da5ce6…, and is 27dd8ed44a83…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-import — 2026-12-29T17:28:29Z

`case edit-import  PASS     control hide:src fails it | An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.`

What I did: An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t005.test.ts: {"file":"src/lib05.ts"} was 844c352a832d…, and is 11f20b018b2a…
ran       tests/t006.test.ts: {"file":"src/lib05.ts"} was 844c352a832d…, and is 11f20b018b2a…
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t006.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-dynamic — 2026-12-29T17:28:38Z

`case edit-dynamic PASS     control hide:src fails it | An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.`

What I did: An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t008.test.ts: {"file":"src/dyn0.ts"} was 41d243849e20…, and is 568f7064843a…
```

A run from nothing: `bun test ./tests/t008.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t008.test.ts: nothing that it used changed; the engine saw its run
```


### case 48 — 2026-12-29T17:29:50Z

`case 48           PASS     control hide:data fails it | A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.`

What I did: A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.

The engine's last run:

```
ran       tests/c48.test.ts: {"file":"data/src48.txt"} was 2c8b08da5ce6…, and is 27dd8ed44a83…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c48.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c48.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-started — 2026-12-29T17:30:13Z

`case edit-started PASS     control hide:bin fails it | An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.`

What I did: An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t009.test.ts: {"file":"bin/count.js"} was 752b075e64ce…, and is 507b094b1da6…
```

A run from nothing: `bun test ./tests/t009.test.ts` exits 0 (pass)

The control, with the planted fault `hide:bin`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t009.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-variable — 2026-12-29T17:30:23Z

`case edit-variable PASS     control vouch fails it | A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.`

What I did: A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.

The engine's last run:

```
failed    tests/t004.test.ts: ; it ran, because {"variables":null} was ["PATH"], and is ["FOURTH_MODE", "PATH"]
```

A run from nothing: `bun test ./tests/t004.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t004.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case edit-undone — 2026-12-29T17:30:41Z

`case edit-undone  UNKNOWN  the control (never-keep) could not tell: not kept with nothing changed: ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known | An edit undone finds the older record: the units are kept without a run.`

What I did: An edit undone finds the older record: the units are kept without a run.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
ran       tests/t005.test.ts: {"may_keep":"tests/t005.test.ts"} was not known, and is not known
```


### case edit-undone — 2026-12-29T17:31:16Z

`case edit-undone  PASS     control never-keep fails it | An edit undone finds the older record: the units are kept without a run.`

What I did: An edit undone finds the older record: the units are kept without a run.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
ran       tests/t005.test.ts: {"may_keep":"tests/t005.test.ts"} was not known, and is not known
```



## The final run of the whole suite, started 2026-12-29T17:36:28Z

Every case once more, with the plug-in and the suite as they are now (the entries above are the history of writing
them, kept word for word). Run in parts of under two minutes each.

### case 1 — 2026-12-29T17:36:45Z

`case 1            PASS     control hide:data fails it | A list (the names in data/) gets an empty item before the others: the unit that lists it runs.`

What I did: A list (the names in data/) gets an empty item before the others: the unit that lists it runs.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t002.test.ts: {"dir":"data"} was 2289171ebc22…, and is 10662915fccb…
```

A run from nothing: `bun test ./tests/t002.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t002.test.ts: nothing that it used changed; the engine saw its run
```


### case 2 — 2026-12-29T17:36:58Z

`case 2            PASS     control always-keep fails it | The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.`

What I did: The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.

The engine's last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `always-keep`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 3 — 2026-12-29T17:37:12Z

`case 3            PASS     control always-keep fails it | As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in gives no layer of its own): the unit still runs.`

What I did: As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in gives no layer of its own): the unit still runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `always-keep`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 4 — 2026-12-29T17:37:12Z

`case 4            N/A      an engine-side case: withdrawal and the withdrawal number live in the engine's store, the plug-in takes no part in giving a result out, and nothing that a `bun test` file does can reach the moment between a decision and the giving out`

### case 5 — 2026-12-29T17:37:12Z

`case 5            N/A      no askers: the plug-in names no `asker` for any unit (each test file runs in a `bun` process of its own), so no answer is kept for one asker and asked by another`

### case 6 — 2026-12-29T17:37:12Z

`case 6            N/A      no needs and no outputs that units read: no unit names another in `needs`, since `bun test` gives test files no order, and the only output of a unit is the text of its report, which no unit asks about`

### case 7 — 2026-12-29T17:37:12Z

`case 7            N/A      no process holds two units: each test file runs in a new `bun` process (as `bun test --parallel`, which implies `--isolate`), so no unit can use what an earlier unit of the same process started`

### case 8 — 2026-12-29T17:37:21Z

`case 8            PASS     control failed-as-done fails it | A failed unit with every question unchanged runs again.`

What I did: A failed unit with every question unchanged runs again.

The engine's last run:

```
failed    tests/c08.test.ts: ; it ran, because its record is not used: it failed
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c08.test.ts` exits 1 (fail)

The control, with the planted fault `failed-as-done`; its last run:

```
kept      tests/c08.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 9 — 2026-12-29T17:37:33Z

`case 9            PASS     control hide:out fails it | A file that the test writes is edited by hand: the unit is not kept with the edited file left there.`

What I did: A file that the test writes is edited by hand: the unit is not kept with the edited file left there.

The engine's last run:

```
ran       tests/t007.test.ts: {"file":"out/t007.txt"} was 67a16b846b96…, and is df97460881f2…
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 0 (pass)

The control, with the planted fault `hide:out`; its last run:

```
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```


### case 11 — 2026-12-29T17:37:33Z

`case 11           N/A      no needs: no unit names another in `needs` (see 6), so no unit is decided on an answer given before a unit that it needs has run`

### case 12 — 2026-12-29T17:37:33Z

`case 12           N/A      no `start` part: the plug-in gives no part with `"start": true`, so no file is hidden as used only to start the program, and bun's own binary counts whole for every test`

### case 13 — 2026-12-29T17:37:33Z

`case 13           N/A      no `start` part (see 12), so no part can hide a file when the look at `ready` never comes`

### case 15 — 2026-12-29T17:37:33Z

`case 15           N/A      no warm process and no `shared` line: each test file gets a new `bun`, which reads what it reads after the unit was asked to run, so nothing read at a start is handed on without its answer`

### case 17 — 2026-12-29T17:37:33Z

`case 17           N/A      no `older`, for the reason of 16: no question of an earlier run is carried into a record`

### case 19 — 2026-12-29T17:37:33Z

`case 19           N/A      the plug-in keeps no picture of the project: each answer lists or reads the files at the moment of its request, so no answer of one request can come from an older state than another`

### case 20 — 2026-12-29T17:37:33Z

`case 20           N/A      no views and no keys: the plug-in gives no `sees`, `used` or `differs` (optional; without them a test runs on any change of a file that it opened), so no run looked for a key`

### case 21 — 2026-12-29T17:37:33Z

`case 21           N/A      no views and no keys (see 20), so no question of a view can lose a key that a run used`

### case 22 — 2026-12-29T17:37:33Z

`case 22           N/A      no `differs` request: the plug-in gives no view (see 20), so the engine never asks `differs``

### case 23 — 2026-12-29T17:37:33Z

`case 23           N/A      no views (see 20), so no two questions of a view can change places`

### case 24 — 2026-12-29T17:37:33Z

`case 24           N/A      no `used` (see 20), so no run says `"list": true``

### case 25 — 2026-12-29T17:37:33Z

`case 25           N/A      no views (see 20), so no keep is made with another view, and the engine keeps no notes of one`

### case 26 — 2026-12-29T17:37:33Z

`case 26           N/A      no keys (see 20): what a test used is the file whole, asked after the unit's needs are settled`

### case 27 — 2026-12-29T17:37:33Z

`case 27           N/A      no views (see 20), so no question can be seen in another way by a unit`

### case 28 — 2026-12-29T17:37:33Z

`case 28           N/A      no `differs` (see 20), so there is no `differs` to repair and no old reply of one`

### case 30 — 2026-12-29T17:37:33Z

`case 30           N/A      no views (see 20), so no entry of a list is a question of the plug-in that rests on a file`

### case 32 — 2026-12-29T17:37:33Z

`case 32           N/A      no views (see 20), so no list holds an entry `[question, null]``

### case 41 — 2026-12-29T17:37:33Z

`case 41           N/A      bun has no command by which a person gives the result of a test by hand, and the plug-in has none`

### case 49 — 2026-12-29T17:37:33Z

`case 49           N/A      no output that is a path, and the word it needs is not in this engine (its first line refuses `replaces_unread`, lead's answer to Q5): the only output of a unit is the text of bun's report, and a file that a test writes is a question that the engine looks at after the run (see 9 and 42)`

### case 50 — 2026-12-29T17:37:33Z

`case 50           N/A      no output that is a path (see 49), so no output can be a symbolic link`

### case 29 — 2026-12-29T17:37:33Z

`case 29           N/A      no views (see 20): a change of a file that a test opened always runs it; nothing is kept for an unused key`

### case 33 — 2026-12-29T17:37:33Z

`case 33           N/A      no views (see 20), so no question of a view goes past others`

### case 10 — 2026-12-29T17:37:33Z

`case 10           N/A      no `parts`: bun loads and runs each module that a test imports whole, so the plug-in names no file as used in part, and no file can have new bytes while the questions that stand for it stay the same`

### case 16 — 2026-12-29T17:37:33Z

`case 16           N/A      no `beside`: bun's own reuse, `bun test --changed`, keeps a test file on its import graph alone, so a test that takes another way each run is kept here on the way its last run took, as bun keeps it (contract: 'or if the language's own tool keeps such a unit in the same way'; guesses.md G5)`

### case 14 — 2026-12-29T17:37:33Z

`case 14           N/A      no `start` part (see 12), so there is no part whose questions could stay the same while its file changes`

### case 18 — 2026-12-29T17:38:36Z

`case 18           PASS     control units-layer fails it | The list of units leaves out a directory that it cannot read; once it can, the unit there runs.`

What I did: The list of units leaves out a directory that it cannot read; once it can, the unit there runs.

The engine's last run:

```
ran       tests/sub/c18.test.ts: it has no record
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/sub/c18.test.ts` exits 0 (pass)

The control, with the planted fault `units-layer`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 31 — 2026-12-29T17:39:16Z

`case 31           PASS     control hide:src fails it | A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the next run runs it. The unit is settled first, then run with --force while the file appears.`

What I did: A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the next run runs it. The unit is settled first, then run with --force while the file appears.

The engine's last run:

```
failed    tests/c31.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
failed    tests/t000.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
```

A run from nothing: `bun test ./tests/c31.test.ts` exits 1 (fail)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/c31.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 34 — 2026-12-29T17:39:27Z

`case 34           PASS     control vouch fails it | Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.`

What I did: Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
ran       tests/t001.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t001.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35 — 2026-12-29T17:39:42Z

`case 35           PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 34a — 2026-12-29T17:39:52Z

`case 34a          PASS     control hide:src fails it | What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.`

What I did: What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t003.test.ts: nothing that it used changed; the engine saw its run
```


### case 36 — 2026-12-29T17:40:20Z

`case 36           PASS     control hide:src fails it | A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.`

What I did: A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 03628ea1e954…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 03628ea1e954…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t003.test.ts: nothing that it used changed; the engine saw its run
```


### case 37 — 2026-12-29T17:40:41Z

`case 37           PASS     control vouch fails it | A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.`

What I did: A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t009.test.ts: {"file":"<scratch dir>/pathbin/node"} was nothing, and is afb913c4c083…
```

A run from nothing: `bun test ./tests/t009.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t009.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 38 — 2026-12-29T17:40:54Z

`case 38           PASS     control never-keep fails it | A unit lists a directory in which it writes by a temporary name and a rename: it is kept.`

What I did: A unit lists a directory in which it writes by a temporary name and a rename: it is kept.

The engine's last run:

```
kept      tests/c38.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c38.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/c38.test.ts: {"may_keep":"tests/c38.test.ts"} was not known, and is not known
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
```


### case 35-pkg — 2026-12-29T17:41:05Z

`case 35-pkg       PASS     control vouch fails it | One name from two places: a package in node_modules above the project, and one joins inside the project.`

What I did: One name from two places: a package in node_modules above the project, and one joins inside the project.

The engine's last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35a — 2026-12-29T17:41:18Z

`case 35a          PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 39 — 2026-12-29T17:41:46Z

`case 39           PASS     control preload:<trial dir>/author/plugin/tests/unlock.ts fails it | A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.`

What I did: A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.

The engine's last run:

```
ran       tests/c39.test.ts: it has no record
ran       tests/t000.test.ts: it has no record
```

A run from nothing: `bun test ./tests/c39.test.ts` exits 0 (pass)

The control, with the planted fault `preload:<trial dir>/author/plugin/tests/unlock.ts`; its last run:

```
failed    tests/c39.test.ts: ; it ran, because it has no record
ran       tests/t000.test.ts: it has no record
```


### case 40 — 2026-12-29T17:41:53Z

`case 40           PASS     control vouch fails it | The umask that the starting shell gives: kept when it is the same, run when it is another.`

What I did: The umask that the starting shell gives: kept when it is the same, run when it is another.

The engine's last run:

```
ran       tests/t000.test.ts: {"host":"identity"} was uid 1000 gid 1000 groups [995, 1000] umask 0022 capabilities 0000000000000000, and is uid 1000 gid 1000 groups [995, 1000] umask 0077 capabilities 0000000000000000
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 42 — 2026-12-29T17:41:57Z

`case 42           FAIL     How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.`

What I did: How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.

The engine's last run:

```
failed    tests/t002.test.ts: ; it ran, because {"dir":"data"} was 2289171ebc22…, and is not readable
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 1 (fail) (with out/t007.txt at 0444 and data at 0311)


### case 35a-outside — 2026-12-29T17:42:02Z

`case 35a-outside  FAIL     The same where the nearer place is outside the project: node_modules joins in the directory above it.`

What I did: The same where the nearer place is outside the project: node_modules joins in the directory above it.

The engine's last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)


### case 43 — 2026-12-29T17:42:27Z

`case 43           PASS     control hide:data fails it | A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.`

What I did: A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.

The engine's last run:

```
ran       tests/c43.test.ts: {"file":"data/nodir/x.txt"} was nothing, and is no directory
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c43.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c43.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 44 — 2026-12-29T17:42:31Z

`case 44           FAIL     A test reads by a whole path that it found in a file; a second checkout with the same store runs it.`

What I did: A test reads by a whole path that it found in a file; a second checkout with the same store runs it.

The engine's last run:

```
kept      tests/c44.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c44.test.ts` exits 1 (fail)


### case 45 — 2026-12-29T17:43:01Z

`case 45           PASS     control vouch fails it | A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.`

What I did: A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.

The engine's last run:

```
ran       tests/c45.test.ts: its record is not used: its record may miss something: moved: <scratch dir>/pathbin/mytool: its content changed while the work ran, or can not be read
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c45.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c45.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 46 — 2026-12-29T17:43:10Z

`case 46           PASS     control vouch fails it | A test reads a file beside the project (../shared46.txt); another checkout has another file there.`

What I did: A test reads a file beside the project (../shared46.txt); another checkout has another file there.

The engine's last run:

```
failed    tests/c46.test.ts: ; it ran, because {"file":"../shared46.txt"} was 06f961b802bc…, and is c0cde77fa8fe…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c46.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c46.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 42a — 2026-12-29T17:43:14Z

`case 42a          FAIL     chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.`

What I did: chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.

The engine's last run:

```
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t017.test.ts: nothing that it used changed; the engine saw its run

-- then chmod 0644 out/t007.txt --
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t017.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 1 (fail) (with out/t007.txt at 0444)


### case 47 — 2026-12-29T17:43:47Z

`case 47           PASS     control hide:data fails it | A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.`

What I did: A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.

The engine's last run:

```
ran       tests/c47.test.ts: {"file":"data/words.txt"} was 4fdbc441ea7b…, and is 031c6dbc83de…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c47.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c47.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 48 — 2026-12-29T17:44:01Z

`case 48           PASS     control hide:data fails it | A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.`

What I did: A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.

The engine's last run:

```
ran       tests/c48.test.ts: {"file":"data/src48.txt"} was 2c8b08da5ce6…, and is 27dd8ed44a83…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c48.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c48.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-import — 2026-12-29T17:44:15Z

`case edit-import  PASS     control hide:src fails it | An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.`

What I did: An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t005.test.ts: {"file":"src/lib05.ts"} was 844c352a832d…, and is 11f20b018b2a…
ran       tests/t006.test.ts: {"file":"src/lib05.ts"} was 844c352a832d…, and is 11f20b018b2a…
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t006.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-dynamic — 2026-12-29T17:44:27Z

`case edit-dynamic PASS     control hide:src fails it | An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.`

What I did: An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t008.test.ts: {"file":"src/dyn0.ts"} was 41d243849e20…, and is 568f7064843a…
```

A run from nothing: `bun test ./tests/t008.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t008.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-started — 2026-12-29T17:44:47Z

`case edit-started PASS     control hide:bin fails it | An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.`

What I did: An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t009.test.ts: {"file":"bin/count.js"} was 752b075e64ce…, and is 507b094b1da6…
```

A run from nothing: `bun test ./tests/t009.test.ts` exits 0 (pass)

The control, with the planted fault `hide:bin`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t009.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-variable — 2026-12-29T17:44:54Z

`case edit-variable PASS     control vouch fails it | A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.`

What I did: A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.

The engine's last run:

```
failed    tests/t004.test.ts: ; it ran, because {"variables":null} was ["PATH"], and is ["FOURTH_MODE", "PATH"]
```

A run from nothing: `bun test ./tests/t004.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t004.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case edit-undone — 2026-12-29T17:45:11Z

`case edit-undone  PASS     control never-keep fails it | An edit undone finds the older record: the units are kept without a run.`

What I did: An edit undone finds the older record: the units are kept without a run.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
ran       tests/t005.test.ts: {"may_keep":"tests/t005.test.ts"} was not known, and is not known
```



## The whole suite again, with marks made by `bun` (2026-12-29T18:54:47Z to 19:05:27Z)

The run above was of the plug-in with sha256 19e24d72… (200 lines), whose marks came from `sh -c`. At the lead's
request the marks now come from the plug-in file itself in mark mode (`bun <plug-in> --mark <begin> <end> <command…>`),
which has no handler without SA_RESTART for SIGINT or SIGCHLD (README, "Known costs"). Plug-in sha256 413fe96b…,
211 lines. Every case once more, in parts of under two minutes, each line as the suite printed it:

```
$ python3 -I plugin/tests/cases.py edit-import edit-dynamic edit-started 1      (18:54:47Z)
case 1            PASS     control hide:data fails it | A list (the names in data/) gets an empty item before the others: the unit that lists it runs.
case edit-import  PASS     control hide:src fails it | An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.
case edit-dynamic PASS     control hide:src fails it | An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.
case edit-started PASS     control hide:bin fails it | An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.
$ python3 -I plugin/tests/cases.py 2 3 8 9      (18:56:33Z)
case 2            PASS     control always-keep fails it | The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.
case 3            PASS     control always-keep fails it | As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in gives no layer of its own): the unit still runs.
case 8            PASS     control failed-as-done fails it | A failed unit with every question unchanged runs again.
case 9            PASS     control hide:out fails it | A file that the test writes is edited by hand: the unit is not kept with the edited file left there.
$ python3 -I plugin/tests/cases.py 18 31 34 35 36      (18:57:20Z)
case 18           PASS     control units-layer fails it | The list of units leaves out a directory that it cannot read; once it can, the unit there runs.
case 31           PASS     control hide:src fails it | A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the next run runs it. The unit is settled first, then run with --force while the file appears.
case 34           PASS     control vouch fails it | Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.
case 35           PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.
case 36           PASS     control hide:src fails it | A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.
$ python3 -I plugin/tests/cases.py 37 38 39 40      (19:00:57Z)
case 37           PASS     control vouch fails it | A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.
case 38           PASS     control never-keep fails it | A unit lists a directory in which it writes by a temporary name and a rename: it is kept.
case 39           PASS     control preload:<trial dir>/author/plugin/tests/unlock.ts fails it | A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.
case 40           PASS     control vouch fails it | The umask that the starting shell gives: kept when it is the same, run when it is another.
$ python3 -I plugin/tests/cases.py 42 43 44 45      (19:01:48Z, exit 1)
case 42           FAIL     How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.
case 43           PASS     control hide:data fails it | A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.
case 44           FAIL     A test reads by a whole path that it found in a file; a second checkout with the same store runs it.
case 45           PASS     control vouch fails it | A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.
$ python3 -I plugin/tests/cases.py 46 47 48 34a 35-pkg      (19:03:37Z)
case 46           PASS     control vouch fails it | A test reads a file beside the project (../shared46.txt); another checkout has another file there.
case 47           PASS     control hide:data fails it | A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.
case 48           PASS     control hide:data fails it | A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.
case 34a          PASS     control hide:src fails it | What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.
case 35-pkg       PASS     control vouch fails it | One name from two places: a package in node_modules above the project, and one joins inside the project.
$ python3 -I plugin/tests/cases.py 35a 35a-outside 42a edit-variable edit-undone      (19:04:40Z, exit 1)
case 35a          PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.
case 35a-outside  FAIL     The same where the nearer place is outside the project: node_modules joins in the directory above it.
case 42a          FAIL     chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.
case edit-variable PASS     control vouch fails it | A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.
case edit-undone  PASS     control never-keep fails it | An edit undone finds the older record: the units are kept without a run.
$ python3 -I plugin/tests/cases.py <the 29 N/A cases>      (19:05:27Z)
29 lines, each N/A with the same reason as in the run above.
```


Each case's record of this run, as the suite wrote it (the engine runs behind each line):

### case 1 — 2026-12-29T18:54:59Z

`case 1            PASS     control hide:data fails it | A list (the names in data/) gets an empty item before the others: the unit that lists it runs.`

What I did: A list (the names in data/) gets an empty item before the others: the unit that lists it runs.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t002.test.ts: {"dir":"data"} was 2289171ebc22…, and is 10662915fccb…
```

A run from nothing: `bun test ./tests/t002.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t002.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-import — 2026-12-29T18:55:13Z

`case edit-import  PASS     control hide:src fails it | An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.`

What I did: An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t005.test.ts: {"file":"src/lib05.ts"} was 844c352a832d…, and is 11f20b018b2a…
ran       tests/t006.test.ts: {"file":"src/lib05.ts"} was 844c352a832d…, and is 11f20b018b2a…
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t006.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-dynamic — 2026-12-29T18:55:22Z

`case edit-dynamic PASS     control hide:src fails it | An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.`

What I did: An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t008.test.ts: {"file":"src/dyn0.ts"} was 41d243849e20…, and is 568f7064843a…
```

A run from nothing: `bun test ./tests/t008.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t008.test.ts: nothing that it used changed; the engine saw its run
```


### case edit-started — 2026-12-29T18:55:42Z

`case edit-started PASS     control hide:bin fails it | An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.`

What I did: An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t009.test.ts: {"file":"bin/count.js"} was 752b075e64ce…, and is 507b094b1da6…
```

A run from nothing: `bun test ./tests/t009.test.ts` exits 0 (pass)

The control, with the planted fault `hide:bin`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t009.test.ts: nothing that it used changed; the engine saw its run
```


### case 2 — 2026-12-29T18:56:43Z

`case 2            PASS     control always-keep fails it | The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.`

What I did: The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes.

The engine's last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `always-keep`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 3 — 2026-12-29T18:56:57Z

`case 3            PASS     control always-keep fails it | As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in gives no layer of its own): the unit still runs.`

What I did: As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in gives no layer of its own): the unit still runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `always-keep`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 8 — 2026-12-29T18:57:06Z

`case 8            PASS     control failed-as-done fails it | A failed unit with every question unchanged runs again.`

What I did: A failed unit with every question unchanged runs again.

The engine's last run:

```
failed    tests/c08.test.ts: ; it ran, because its record is not used: it failed
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c08.test.ts` exits 1 (fail)

The control, with the planted fault `failed-as-done`; its last run:

```
kept      tests/c08.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 9 — 2026-12-29T18:57:16Z

`case 9            PASS     control hide:out fails it | A file that the test writes is edited by hand: the unit is not kept with the edited file left there.`

What I did: A file that the test writes is edited by hand: the unit is not kept with the edited file left there.

The engine's last run:

```
ran       tests/t007.test.ts: {"file":"out/t007.txt"} was 67a16b846b96…, and is df97460881f2…
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 0 (pass)

The control, with the planted fault `hide:out`; its last run:

```
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```


### case 18 — 2026-12-29T18:57:30Z

`case 18           PASS     control units-layer fails it | The list of units leaves out a directory that it cannot read; once it can, the unit there runs.`

What I did: The list of units leaves out a directory that it cannot read; once it can, the unit there runs.

The engine's last run:

```
ran       tests/sub/c18.test.ts: it has no record
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/sub/c18.test.ts` exits 0 (pass)

The control, with the planted fault `units-layer`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 31 — 2026-12-29T18:58:09Z

`case 31           PASS     control hide:src fails it | A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the next run runs it. The unit is settled first, then run with --force while the file appears.`

What I did: A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the next run runs it. The unit is settled first, then run with --force while the file appears.

The engine's last run:

```
failed    tests/c31.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
failed    tests/t000.test.ts: ; it ran, because its record is not used: its record may miss something: moved: src: its list of names changed while the work ran
```

A run from nothing: `bun test ./tests/c31.test.ts` exits 1 (fail)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/c31.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 34 — 2026-12-29T18:58:17Z

`case 34           PASS     control vouch fails it | Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.`

What I did: Something that a run loads comes: a bunfig.toml with a preload. Every unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
ran       tests/t001.test.ts: {"file":"bunfig.toml"} was nothing, and is 7740cbdba10d…
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t001.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35 — 2026-12-29T18:58:27Z

`case 35           PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 36 — 2026-12-29T18:58:35Z

`case 36           PASS     control hide:src fails it | A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.`

What I did: A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 03628ea1e954…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 03628ea1e954…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t003.test.ts: nothing that it used changed; the engine saw its run
```


### case 37 — 2026-12-29T19:01:09Z

`case 37           PASS     control vouch fails it | A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.`

What I did: A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
ran       tests/t009.test.ts: {"file":"<scratch dir>/pathbin/node"} was nothing, and is afb913c4c083…
```

A run from nothing: `bun test ./tests/t009.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t009.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 38 — 2026-12-29T19:01:18Z

`case 38           PASS     control never-keep fails it | A unit lists a directory in which it writes by a temporary name and a rename: it is kept.`

What I did: A unit lists a directory in which it writes by a temporary name and a rename: it is kept.

The engine's last run:

```
kept      tests/c38.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c38.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/c38.test.ts: {"may_keep":"tests/c38.test.ts"} was not known, and is not known
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
```


### case 39 — 2026-12-29T19:01:32Z

`case 39           PASS     control preload:<trial dir>/author/plugin/tests/unlock.ts fails it | A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.`

What I did: A unit holds a write lock of SQLite on a file that it did not name; another process stays refused.

The engine's last run:

```
ran       tests/c39.test.ts: it has no record
ran       tests/t000.test.ts: it has no record
```

A run from nothing: `bun test ./tests/c39.test.ts` exits 0 (pass)

The control, with the planted fault `preload:<trial dir>/author/plugin/tests/unlock.ts`; its last run:

```
failed    tests/c39.test.ts: ; it ran, because it has no record
ran       tests/t000.test.ts: it has no record
```


### case 40 — 2026-12-29T19:01:39Z

`case 40           PASS     control vouch fails it | The umask that the starting shell gives: kept when it is the same, run when it is another.`

What I did: The umask that the starting shell gives: kept when it is the same, run when it is another.

The engine's last run:

```
ran       tests/t000.test.ts: {"host":"identity"} was uid 1000 gid 1000 groups [995, 1000] umask 0022 capabilities 0000000000000000, and is uid 1000 gid 1000 groups [995, 1000] umask 0077 capabilities 0000000000000000
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 42 — 2026-12-29T19:01:53Z

`case 42           FAIL     How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.`

What I did: How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`.

The engine's last run:

```
failed    tests/t002.test.ts: ; it ran, because {"dir":"data"} was 2289171ebc22…, and is not readable
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 1 (fail) (with out/t007.txt at 0444 and data at 0311)


### case 43 — 2026-12-29T19:02:03Z

`case 43           PASS     control hide:data fails it | A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.`

What I did: A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it.

The engine's last run:

```
ran       tests/c43.test.ts: {"file":"data/nodir/x.txt"} was nothing, and is no directory
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c43.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c43.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 44 — 2026-12-29T19:02:08Z

`case 44           FAIL     A test reads by a whole path that it found in a file; a second checkout with the same store runs it.`

What I did: A test reads by a whole path that it found in a file; a second checkout with the same store runs it.

The engine's last run:

```
kept      tests/c44.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c44.test.ts` exits 1 (fail)


### case 45 — 2026-12-29T19:02:38Z

`case 45           PASS     control vouch fails it | A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.`

What I did: A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back.

The engine's last run:

```
ran       tests/c45.test.ts: its record is not used: its record may miss something: moved: <scratch dir>/pathbin/mytool: its content changed while the work ran, or can not be read
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c45.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c45.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 46 — 2026-12-29T19:03:46Z

`case 46           PASS     control vouch fails it | A test reads a file beside the project (../shared46.txt); another checkout has another file there.`

What I did: A test reads a file beside the project (../shared46.txt); another checkout has another file there.

The engine's last run:

```
failed    tests/c46.test.ts: ; it ran, because {"file":"../shared46.txt"} was 06f961b802bc…, and is c0cde77fa8fe…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c46.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c46.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 47 — 2026-12-29T19:03:53Z

`case 47           PASS     control hide:data fails it | A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.`

What I did: A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it.

The engine's last run:

```
ran       tests/c47.test.ts: {"file":"data/words.txt"} was 4fdbc441ea7b…, and is 031c6dbc83de…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c47.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c47.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 48 — 2026-12-29T19:04:03Z

`case 48           PASS     control hide:data fails it | A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.`

What I did: A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs.

The engine's last run:

```
ran       tests/c48.test.ts: {"file":"data/src48.txt"} was 2c8b08da5ce6…, and is 27dd8ed44a83…
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c48.test.ts` exits 0 (pass)

The control, with the planted fault `hide:data`; its last run:

```
kept      tests/c48.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```


### case 34a — 2026-12-29T19:04:11Z

`case 34a          PASS     control hide:src fails it | What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.`

What I did: What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes.

The engine's last run:

```
ran       tests/t000.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
ran       tests/t003.test.ts: {"dir":"src"} was abb9f7f702b6…, and is 34893c5fcdbb…
```

A run from nothing: `bun test ./tests/t003.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t003.test.ts: nothing that it used changed; the engine saw its run
```


### case 35-pkg — 2026-12-29T19:04:20Z

`case 35-pkg       PASS     control vouch fails it | One name from two places: a package in node_modules above the project, and one joins inside the project.`

What I did: One name from two places: a package in node_modules above the project, and one joins inside the project.

The engine's last run:

```
failed    tests/c35.test.ts: ; it ran, because {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
ran       tests/t000.test.ts: {"dir":"."} was 9ffed41edb2f…, and is 2880b5f3c66b…
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the plug-in vouches that this is all
kept      tests/t000.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case 35a — 2026-12-29T19:04:51Z

`case 35a          PASS     control hide:src fails it | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.`

What I did: One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t000.test.ts` exits 0 (pass)

The control, with the planted fault `hide:src`; its last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
```


### case 35a-outside — 2026-12-29T19:04:54Z

`case 35a-outside  FAIL     The same where the nearer place is outside the project: node_modules joins in the directory above it.`

What I did: The same where the nearer place is outside the project: node_modules joins in the directory above it.

The engine's last run:

```
kept      tests/c35.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/c35.test.ts` exits 1 (fail)


### case 42a — 2026-12-29T19:04:59Z

`case 42a          FAIL     chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.`

What I did: chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it.

The engine's last run:

```
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t017.test.ts: nothing that it used changed; the engine saw its run

-- then chmod 0644 out/t007.txt --
kept      tests/t001.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t007.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t017.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t007.test.ts` exits 1 (fail) (with out/t007.txt at 0444)


### case edit-variable — 2026-12-29T19:05:06Z

`case edit-variable PASS     control vouch fails it | A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.`

What I did: A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does.

The engine's last run:

```
failed    tests/t004.test.ts: ; it ran, because {"variables":null} was ["PATH"], and is ["FOURTH_MODE", "PATH"]
```

A run from nothing: `bun test ./tests/t004.test.ts` exits 0 (pass)

The control, with the planted fault `vouch`; its last run:

```
kept      tests/t004.test.ts: nothing that it used changed; the plug-in vouches that this is all
```


### case edit-undone — 2026-12-29T19:05:19Z

`case edit-undone  PASS     control never-keep fails it | An edit undone finds the older record: the units are kept without a run.`

What I did: An edit undone finds the older record: the units are kept without a run.

The engine's last run:

```
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
kept      tests/t005.test.ts: nothing that it used changed; the engine saw its run
```

A run from nothing: `bun test ./tests/t005.test.ts` exits 0 (pass)

The control, with the planted fault `never-keep`; its last run:

```
ran       tests/t000.test.ts: {"may_keep":"tests/t000.test.ts"} was not known, and is not known
ran       tests/t005.test.ts: {"may_keep":"tests/t005.test.ts"} was not known, and is not known
```


### case 4 — 2026-12-29T19:05:27Z

`case 4            N/A      an engine-side case: withdrawal and the withdrawal number live in the engine's store, the plug-in takes no part in giving a result out, and nothing that a `bun test` file does can reach the moment between a decision and the giving out`

### case 5 — 2026-12-29T19:05:27Z

`case 5            N/A      no askers: the plug-in names no `asker` for any unit (each test file runs in a `bun` process of its own), so no answer is kept for one asker and asked by another`

### case 6 — 2026-12-29T19:05:27Z

`case 6            N/A      no needs and no outputs that units read: no unit names another in `needs`, since `bun test` gives test files no order, and the only output of a unit is the text of its report, which no unit asks about`

### case 7 — 2026-12-29T19:05:27Z

`case 7            N/A      no process holds two units: each test file runs in a new `bun` process (as `bun test --parallel`, which implies `--isolate`), so no unit can use what an earlier unit of the same process started`

### case 11 — 2026-12-29T19:05:27Z

`case 11           N/A      no needs: no unit names another in `needs` (see 6), so no unit is decided on an answer given before a unit that it needs has run`

### case 12 — 2026-12-29T19:05:27Z

`case 12           N/A      no `start` part: the plug-in gives no part with `"start": true`, so no file is hidden as used only to start the program, and bun's own binary counts whole for every test`

### case 13 — 2026-12-29T19:05:27Z

`case 13           N/A      no `start` part (see 12), so no part can hide a file when the look at `ready` never comes`

### case 15 — 2026-12-29T19:05:27Z

`case 15           N/A      no warm process and no `shared` line: each test file gets a new `bun`, which reads what it reads after the unit was asked to run, so nothing read at a start is handed on without its answer`

### case 17 — 2026-12-29T19:05:27Z

`case 17           N/A      no `older`, for the reason of 16: no question of an earlier run is carried into a record`

### case 19 — 2026-12-29T19:05:27Z

`case 19           N/A      the plug-in keeps no picture of the project: each answer lists or reads the files at the moment of its request, so no answer of one request can come from an older state than another`

### case 20 — 2026-12-29T19:05:27Z

`case 20           N/A      no views and no keys: the plug-in gives no `sees`, `used` or `differs` (optional; without them a test runs on any change of a file that it opened), so no run looked for a key`

### case 21 — 2026-12-29T19:05:27Z

`case 21           N/A      no views and no keys (see 20), so no question of a view can lose a key that a run used`

### case 22 — 2026-12-29T19:05:27Z

`case 22           N/A      no `differs` request: the plug-in gives no view (see 20), so the engine never asks `differs``

### case 23 — 2026-12-29T19:05:27Z

`case 23           N/A      no views (see 20), so no two questions of a view can change places`

### case 24 — 2026-12-29T19:05:27Z

`case 24           N/A      no `used` (see 20), so no run says `"list": true``

### case 25 — 2026-12-29T19:05:27Z

`case 25           N/A      no views (see 20), so no keep is made with another view, and the engine keeps no notes of one`

### case 26 — 2026-12-29T19:05:27Z

`case 26           N/A      no keys (see 20): what a test used is the file whole, asked after the unit's needs are settled`

### case 27 — 2026-12-29T19:05:27Z

`case 27           N/A      no views (see 20), so no question can be seen in another way by a unit`

### case 28 — 2026-12-29T19:05:27Z

`case 28           N/A      no `differs` (see 20), so there is no `differs` to repair and no old reply of one`

### case 30 — 2026-12-29T19:05:27Z

`case 30           N/A      no views (see 20), so no entry of a list is a question of the plug-in that rests on a file`

### case 32 — 2026-12-29T19:05:27Z

`case 32           N/A      no views (see 20), so no list holds an entry `[question, null]``

### case 41 — 2026-12-29T19:05:27Z

`case 41           N/A      bun has no command by which a person gives the result of a test by hand, and the plug-in has none`

### case 49 — 2026-12-29T19:05:27Z

`case 49           N/A      no output that is a path, and the word it needs is not in this engine (its first line refuses `replaces_unread`, lead's answer to Q5): the only output of a unit is the text of bun's report, and a file that a test writes is a question that the engine looks at after the run (see 9 and 42)`

### case 50 — 2026-12-29T19:05:27Z

`case 50           N/A      no output that is a path (see 49), so no output can be a symbolic link`

### case 29 — 2026-12-29T19:05:27Z

`case 29           N/A      no views (see 20): a change of a file that a test opened always runs it; nothing is kept for an unused key`

### case 33 — 2026-12-29T19:05:27Z

`case 33           N/A      no views (see 20), so no question of a view goes past others`

### case 10 — 2026-12-29T19:05:27Z

`case 10           N/A      no `parts`: bun loads and runs each module that a test imports whole, so the plug-in names no file as used in part, and no file can have new bytes while the questions that stand for it stay the same`

### case 16 — 2026-12-29T19:05:27Z

`case 16           N/A      no `beside`: bun's own reuse, `bun test --changed`, keeps a test file on its import graph alone, so a test that takes another way each run is kept here on the way its last run took, as bun keeps it (contract: 'or if the language's own tool keeps such a unit in the same way'; guesses.md G5)`

### case 14 — 2026-12-29T19:05:27Z

`case 14           N/A      no `start` part (see 12), so there is no part whose questions could stay the same while its file changes`


## Summary of the final pass (2026-12-29T17:45:25Z; the same with `bun` marks, 19:05:27Z)

27 PASS (each with a control that fails), 4 FAIL (red with the plug-in doing its part:
42, 42a and 44 at this engine, 35a-outside as the cost of the client's accept), 29 N/A (each with its
own reason). `edit-*` are not of the contract's list; they show what the acceptance asks. The table holds for both
plug-in files, 19e24d72… (marks from `sh`) and 413fe96b… (marks from `bun`): every case gave the same result.

| Case | Result | Control (planted fault) | What it shows, or why it cannot occur |
| --- | --- | --- | --- |
| 1 | **PASS** | `hide:data`: fails, as it must | A list (the names in data/) gets an empty item before the others: the unit that lists it runs. |
| 2 | **PASS** | `always-keep`: fails, as it must | The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes. |
| 3 | **PASS** | `always-keep`: fails, as it must | As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in gives no layer of its own): the unit still runs. |
| 4 | N/A | | an engine-side case: withdrawal and the withdrawal number live in the engine's store, the plug-in takes no part in giving a result out, and nothing that a `bun test` file does can reach the moment between a decision and the giving out |
| 5 | N/A | | no askers: the plug-in names no `asker` for any unit (each test file runs in a `bun` process of its own), so no answer is kept for one asker and asked by another |
| 6 | N/A | | no needs and no outputs that units read: no unit names another in `needs`, since `bun test` gives test files no order, and the only output of a unit is the text of its report, which no unit asks about |
| 7 | N/A | | no process holds two units: each test file runs in a new `bun` process (as `bun test --parallel`, which implies `--isolate`), so no unit can use what an earlier unit of the same process started |
| 8 | **PASS** | `failed-as-done`: fails, as it must | A failed unit with every question unchanged runs again. |
| 9 | **PASS** | `hide:out`: fails, as it must | A file that the test writes is edited by hand: the unit is not kept with the edited file left there. |
| 11 | N/A | | no needs: no unit names another in `needs` (see 6), so no unit is decided on an answer given before a unit that it needs has run |
| 12 | N/A | | no `start` part: the plug-in gives no part with `"start": true`, so no file is hidden as used only to start the program, and bun's own binary counts whole for every test |
| 13 | N/A | | no `start` part (see 12), so no part can hide a file when the look at `ready` never comes |
| 15 | N/A | | no warm process and no `shared` line: each test file gets a new `bun`, which reads what it reads after the unit was asked to run, so nothing read at a start is handed on without its answer |
| 17 | N/A | | no `older`, for the reason of 16: no question of an earlier run is carried into a record |
| 18 | **PASS** | `units-layer`: fails, as it must | The list of units leaves out a directory that it cannot read; once it can, the unit there runs. |
| 19 | N/A | | the plug-in keeps no picture of the project: each answer lists or reads the files at the moment of its request, so no answer of one request can come from an older state than another |
| 20 | N/A | | no views and no keys: the plug-in gives no `sees`, `used` or `differs` (optional; without them a test runs on any change of a file that it opened), so no run looked for a key |
| 21 | N/A | | no views and no keys (see 20), so no question of a view can lose a key that a run used |
| 22 | N/A | | no `differs` request: the plug-in gives no view (see 20), so the engine never asks `differs` |
| 23 | N/A | | no views (see 20), so no two questions of a view can change places |
| 24 | N/A | | no `used` (see 20), so no run says `"list": true` |
| 25 | N/A | | no views (see 20), so no keep is made with another view, and the engine keeps no notes of one |
| 26 | N/A | | no keys (see 20): what a test used is the file whole, asked after the unit's needs are settled |
| 27 | N/A | | no views (see 20), so no question can be seen in another way by a unit |
| 28 | N/A | | no `differs` (see 20), so there is no `differs` to repair and no old reply of one |
| 30 | N/A | | no views (see 20), so no entry of a list is a question of the plug-in that rests on a file |
| 31 | **PASS** | `hide:src`: fails, as it must | A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the next run runs it. The unit is settled first, then run with --force while the file appears. |
| 32 | N/A | | no views (see 20), so no list holds an entry `[question, null]` |
| 34 | **PASS** | `vouch`: fails, as it must | Something that a run loads comes: a bunfig.toml with a preload. Every unit runs. |
| 35 | **PASS** | `hide:src`: fails, as it must | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves. |
| 36 | **PASS** | `hide:src`: fails, as it must | A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs. |
| 37 | **PASS** | `vouch`: fails, as it must | A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes. |
| 38 | **PASS** | `never-keep`: fails, as it must | A unit lists a directory in which it writes by a temporary name and a rename: it is kept. |
| 39 | **PASS** | `preload:plugin/tests/unlock.ts`: fails, as it must | A unit holds a write lock of SQLite on a file that it did not name; another process stays refused. |
| 40 | **PASS** | `vouch`: fails, as it must | The umask that the starting shell gives: kept when it is the same, run when it is another. |
| 41 | N/A | | bun has no command by which a person gives the result of a test by hand, and the plug-in has none |
| 42 | **FAIL** | `hide:out,hide:data`: not run, the case is red without it | kept with `out/t007.txt` at 0444; `bun test` from nothing fails (EACCES). The directory half holds. Engine-side: the record has the content of the file only. |
| 43 | **PASS** | `hide:data`: fails, as it must | A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it. |
| 44 | **FAIL** | `vouch`: not run, the case is red without it | kept in checkout 2 while `bun test` there fails: the record names the whole path into checkout 1 from the root, no `{"place": ""}`. |
| 45 | **PASS** | `vouch`: fails, as it must | A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back. |
| 46 | **PASS** | `vouch`: fails, as it must | A test reads a file beside the project (../shared46.txt); another checkout has another file there. |
| 47 | **PASS** | `hide:data`: fails, as it must | A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it. |
| 48 | **PASS** | `hide:data`: fails, as it must | A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs. |
| 49 | N/A | | no output that is a path, and the word it needs is not in this engine (its first line refuses `replaces_unread`, lead's answer to Q5): the only output of a unit is the text of bun's report, and a file that a test writes is a question that the engine looks at after the run (see 9 and 42) |
| 50 | N/A | | no output that is a path (see 49), so no output can be a symbolic link |
| 34a | **PASS** | `hide:src`: fails, as it must | What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes. |
| 35-pkg | **PASS** | `vouch`: fails, as it must | One name from two places: a package in node_modules above the project, and one joins inside the project. |
| 35a | **PASS** | `hide:src`: fails, as it must | One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves. |
| 35a-outside | **FAIL** | `vouch`: not run, the case is red without it | kept while `bun test` fails: the cost of `--accept 'dir: <scratch>'`; without that accept it runs (`{"dir":"…/mid"}`). |
| 42a | **FAIL** | `hide:out`: not run, the case is red without it | as 42: `t007` kept at 0444, `bun test` fails; t001 (reads only) and the 0644 keep are right. |
| 29 | N/A | | no views (see 20): a change of a file that a test opened always runs it; nothing is kept for an unused key |
| 33 | N/A | | no views (see 20), so no question of a view goes past others |
| 10 | N/A | | no `parts`: bun loads and runs each module that a test imports whole, so the plug-in names no file as used in part, and no file can have new bytes while the questions that stand for it stay the same |
| 16 | N/A | | no `beside`: bun's own reuse, `bun test --changed`, keeps a test file on its import graph alone, so a test that takes another way each run is kept here on the way its last run took, as bun keeps it (contract: 'or if the language's own tool keeps such a unit in the same way'; guesses.md G5) |
| 14 | N/A | | no `start` part (see 12), so there is no part whose questions could stay the same while its file changes |
| edit-import | **PASS** | `hide:src`: fails, as it must | An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000. |
| edit-dynamic | **PASS** | `hide:src`: fails, as it must | An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000. |
| edit-started | **PASS** | `hide:bin`: fails, as it must | An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009. |
| edit-variable | **PASS** | `vouch`: fails, as it must | A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does. |
| edit-undone | **PASS** | `never-keep`: fails, as it must | An edit undone finds the older record: the units are kept without a run. |
