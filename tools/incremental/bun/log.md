# Log of commands and their output (short)

Times from `date -u`. `T` is my scratch directory `<scratch dir>`.

## 2026-12-29T16:39:45Z — acceptance run 1 on the given project, empty store

```
$ env -i PATH=/usr/local/bin:/usr/bin:/bin bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 26.1 s, {'ran': 100}
ran       tests/t000.test.ts: it has no record
ran       tests/t001.test.ts: it has no record
ran       tests/t002.test.ts: it has no record
…
```

## 2026-12-29T16:39:49Z — acceptance run 2 on the given project, nothing changed

```
$ env -i PATH=/usr/local/bin:/usr/bin:/bin bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 2.2 s, {'kept': 98, 'ran': 2}
ran       tests/t028.test.ts: its record is not used: its record may miss something: signal: one ended a call before the recorder took it, in a process whose handler has no SA_RESTART
ran       tests/t029.test.ts: its record is not used: its record may miss something: signal: one ended a call before the recorder took it, in a process whose handler has no SA_RESTART
```

## 2026-12-29T16:55:42Z — how often the signal gap comes

```
$ for i in 1..10: env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun $PWD/plugin/bun-test-plugin.ts   (and the same with --force, and with new stores $T/accfresh0..2)
10 runs with nothing changed after the record existed (store $T/acc): every one exit 0, 0.6–0.9 s, kept 100.
6 × (run --force, then run): the forced runs ran 100 each (23.2–31.7 s); each following run kept 100. 0 signal gaps in 600 unit runs.
3 × (empty store, then run): second runs kept 98 (ran t093, t094: signal), kept 100, kept 94 (ran t034 t035 t036 t055 t056 t057: signal).
With the first acceptance pair (kept 98, ran t028 t029: signal): 10 signal gaps in 400 unit runs that started from an empty store, 0 in 600 over a store that had records; the units of one gap are 2 or 3 neighbours that ran at the same moment (--jobs 4).
```

## 2026-12-29T17:34:36Z — unwatched, and without the accepts of the records

```
$ env -i PATH=/usr/local/bin:/usr/bin:/bin bin/incremental-engine run --store $T/acc --root project -- bun $PWD/plugin/bun-test-plugin.ts
exit 0, 18.2 s, ran 100
ran       tests/t000.test.ts: {"accepted":"plug-in: its arguments"} was accepted, and is nothing
…
```

## 2026-12-29T17:34:46Z — unwatched, with the same accepts: keeps on the watched records; the unwatched run before made no record that displaced them

```
$ env -i PATH=/usr/local/bin:/usr/bin:/bin bin/incremental-engine run --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun $PWD/plugin/bun-test-plugin.ts   (twice)
exit 0, 1.1 s, kept 100
exit 0, 1.1 s, kept 100
kept      tests/t000.test.ts: nothing that it used changed; the engine saw its run
…
```

## 2026-12-29T17:35:10Z — acceptance: an edit of a module that 10 tests import

```
$ printf '// an edit\n' >> project/src/lib05.ts && env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 3.0 s, {'kept': 90, 'ran': 10}
ran       tests/t005.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t006.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t025.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t026.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t045.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t046.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t065.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t066.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t085.test.ts: its record is not used: its record may miss something: nobody said that it is complete
ran       tests/t086.test.ts: its record is not used: its record may miss something: nobody said that it is complete
```

## 2026-12-29T17:35:21Z — acceptance: the edit undone

```
$ (project/src/lib05.ts put back as it was) && env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 1.3 s, {'kept': 100}
```

## 2026-12-29T17:35:44Z — acceptance again: the same edit; the run before it, unwatched and without the accepts, had made the newest records of these 10, so the run above named those as the reason

```
$ printf '// an edit\n' >> project/src/lib05.ts && env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 1.3 s, {'kept': 100}
```

## 2026-12-29T17:35:47Z — the edit undone again

```
$ (project/src/lib05.ts put back as it was) && env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 1.2 s, {'kept': 100}
```

## 2026-12-29T17:36:09Z — acceptance: another edit of src/lib05.ts (the first edit was found again from its own record above: kept 100)

```
$ printf '// a second, other edit\n' >> project/src/lib05.ts && env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 3.8 s, {'kept': 90, 'ran': 10}
ran       tests/t005.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t006.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t025.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t026.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t045.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t046.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t065.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t066.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t085.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
ran       tests/t086.test.ts: {"file":"src/lib05.ts"} was 11f20b018b2a…, and is 4e248fb2460e…
```

## 2026-12-29T17:36:18Z — the edit undone

```
$ (project/src/lib05.ts put back as it was) && env -i PATH=… bin/incremental-engine run --watch --accept plug-in --accept 'dir: <scratch>' --accept 'moved: /proc/meminfo' --store $T/acc --root project -- bun plugin/bun-test-plugin.ts
exit 0, 1.1 s, {'kept': 100}
```

## 2026-12-29T17:42:31Z — the case suite

```
$ python3 -I plugin/tests/cases.py <cases …>   (in parts of under two minutes, 16:47Z–17:50Z)
Each line of output and each engine run behind it is in plugin/cases.md, word for word.
First passes that were red because the test itself was wrong, and what I changed in the test:
- 31: the engine says `failed` of a unit that ran and failed; the suite counted only `ran`. Then the unit ran for
  another reason (it wrote out/c31.started anew); now it is settled first and run with --force while the file comes.
- 34a, 35, 35a, 35-pkg, 36: a new name in src/ or in the root runs every test that bun lists that directory for, so
  "and t000 is kept" was a wrong expectation; dropped.
- 34, 35-pkg, 43: the planted fault `hide:<path>` did not hide a listing of the directory above, so the control
  could not fail (NO-CTRL); 34 and 35-pkg now use `vouch`, 43 probes data/nodir/x.txt and hides `data`.
- 42: the run from nothing ran after the rights were given back; it now runs while they are taken.
- 48: writing data/src48.txt in place changed the hard link too; the source is now replaced by a rename.
- edit-undone: under `never-keep` nothing is kept, so the settling before the edit counts as the control's failure.
Red with the plug-in doing its part: 42, 42a (write right), 44 (whole path into the first checkout), and
35a-outside (the cost of --accept 'dir: <scratch>'); sent to the lead at 17:12Z, ~17:33Z, ~17:38Z.
```

## 2026-12-29T18:24:45Z — the signal gap before and after SA_RESTART in the process that starts the engine

```
$ python3 -I plugin/tests/cold.py 2                 (18:24:45Z)
store 1: first exit 0, 21.8 s, 100 units; second exit 0, 3.3 s, kept 92, signal 8: tests/t000.test.ts tests/t009.test.ts tests/t012.test.ts tests/t013.test.ts tests/t018.test.ts tests/t019.test.ts tests/t037.test.ts tests/t040.test.ts
store 2: first exit 0, 25.1 s, 100 units; second exit 0, 1.7 s, kept 98, signal 2: tests/t085.test.ts tests/t086.test.ts
without SA_RESTART in this process: 10 signal gaps in 200 unit runs from an empty store
$ python3 -I plugin/tests/cold.py --restart 2       (18:25:52Z)
store 1: first exit 0, 24.7 s, 100 units; second exit 0, 2.1 s, kept 99, signal 1: tests/t018.test.ts
store 2: first exit 0, 20.5 s, 100 units; second exit 0, 2.4 s, kept 97, signal 3: tests/t012.test.ts tests/t013.test.ts tests/t099.test.ts
with SA_RESTART in this process: 4 signal gaps in 200 unit runs from an empty store
$ python3 -I plugin/tests/cold.py --restart 2       (18:27:02Z)
store 1: first exit 0, 21.2 s, 100 units; second exit 0, 1.4 s, kept 100, signal 0
store 2: first exit 0, 22.9 s, 100 units; second exit 0, 2.9 s, kept 92, signal 8: tests/t041.test.ts tests/t045.test.ts tests/t046.test.ts tests/t047.test.ts tests/t049.test.ts tests/t050.test.ts tests/t051.test.ts tests/t052.test.ts
with SA_RESTART in this process: 8 signal gaps in 200 unit runs from an empty store
$ python3 -I plugin/tests/cold.py 2                 (18:28:04Z)
store 1: first exit 0, 19.4 s, 100 units; second exit 0, 3.1 s, kept 93, signal 7: tests/t020.test.ts tests/t021.test.ts tests/t022.test.ts tests/t040.test.ts tests/t041.test.ts tests/t067.test.ts tests/t070.test.ts
store 2: first exit 0, 25.0 s, 100 units; second exit 0, 3.0 s, kept 93, signal 7: tests/t015.test.ts tests/t016.test.ts tests/t025.test.ts tests/t028.test.ts tests/t066.test.ts tests/t067.test.ts tests/t068.test.ts
without SA_RESTART in this process: 14 signal gaps in 200 unit runs from an empty store
In all: without 24 in 400 (8, 2, 7, 7), with 12 in 400 (1, 3, 0, 8). No other reason in any second run.

Control (in a mktemp -d, between the date -u readings 18:28:04Z and 18:36:33Z): sigaction(SIGINT) read through ctypes in python3 -I:
default handler, SA_RESTART: False
after siginterrupt(SIGINT, False), SA_RESTART: True

Which processes inside the marks catch signals (/proc/<pid>/status SigCgt, a process started with env PATH only):
bun                catches signals [4, 5, 6, 7, 8, 11, 30, 31, 33]
sh                 catches signals [2, 17]
node               catches signals [2, 10, 11, 15, 33]
python3 (default)  catches signals [2]
```

## 2026-12-29T18:42:50Z — marks from `bun` in place of `sh` (the lead's request of 18:41Z)

```
The plug-in before the change (sha256 19e24d72…, 200 lines) was copied to a mktemp -d as the `sh` arm; then the
plug-in got a mark mode (`bun <plug-in> --mark <begin> <end> <command…>`), and runUnit puts each unit's command into
it in place of `sh -c`. New sha256 413fe96b…, 211 lines.

$ python3 -I <mktemp>/trace.py <author> sh ; python3 -I <mktemp>/trace.py <author> bun
  (one unit, tests/t000.test.ts, under strace -f -e trace=execve,rt_sigaction,access,faccessat,faccessat2,newfstatat,statx,stat,lstat)
wrapper sh: exit 0; handlers set with SA_RESTART: 9; without: [('bun', 'SIGBUS'), ('bun', 'SIGSEGV'), ('sh', 'SIGCHLD'), ('sh', 'SIGINT')]
   look: newfstatat(AT_FDCWD, "…/mark/begin/tests%2Ft000.test.ts", …
   look: newfstatat(AT_FDCWD, "…/mark/end/tests%2Ft000.test.ts", …
wrapper bun: exit 0; handlers set with SA_RESTART: 18; without: [('bun', 'SIGBUS'), ('bun', 'SIGSEGV')]
   look: access("…/mark/begin/tests%2Ft000.test.ts", F_OK) = -1 ENOENT (No such fil
   look: access("…/mark/end/tests%2Ft000.test.ts", F_OK) = -1 ENOENT (No such file

$ python3 -I plugin/tests/cold.py --restart 2                         (18:46:20Z, bun marks)
store 1: first exit 0, 44.1 s, 100 units; second exit 0, 3.1 s, kept 99, signal 1: tests/t025.test.ts
store 2: first exit 0, 48.3 s, 100 units; second exit 0, 4.4 s, kept 99, signal 1: tests/t099.test.ts
with SA_RESTART in this process: 2 signal gaps in 200 unit runs from an empty store
$ python3 -I plugin/tests/cold.py --restart --plugin <mktemp>/bun-test-plugin-sh.ts 2      (18:48:40Z, sh marks)
store 1: first exit 0, 30.5 s, 100 units; second exit 0, 1.8 s, kept 97, signal 3: tests/t040.test.ts tests/t041.test.ts tests/t042.test.ts
store 2: first exit 0, 28.5 s, 100 units; second exit 0, 3.0 s, kept 97, signal 3: tests/t059.test.ts tests/t063.test.ts tests/t064.test.ts
with SA_RESTART in this process: 6 signal gaps in 200 unit runs from an empty store
$ python3 -I plugin/tests/cold.py --restart 2                         (18:49:57Z, bun marks)
store 1: first exit 0, 38.5 s, 100 units; second exit 0, 2.9 s, kept 98, signal 2: tests/t015.test.ts tests/t039.test.ts
store 2: first exit 0, 35.3 s, 100 units; second exit 0, 1.4 s, kept 100, signal 0
with SA_RESTART in this process: 2 signal gaps in 200 unit runs from an empty store
$ python3 -I plugin/tests/cold.py --restart --plugin <mktemp>/bun-test-plugin-sh.ts 2      (18:51:18Z, sh marks)
store 1: first exit 0, 24.0 s, 100 units; second exit 0, 1.6 s, kept 98, signal 2: tests/t056.test.ts tests/t057.test.ts
store 2: first exit 0, 20.5 s, 100 units; second exit 0, 3.6 s, kept 95, signal 5: tests/t019.test.ts tests/t023.test.ts tests/t024.test.ts tests/t069.test.ts tests/t079.test.ts
with SA_RESTART in this process: 7 signal gaps in 200 unit runs from an empty store
In all: bun marks 4 in 400 (1, 1, 2, 0), each on a test that starts sh (t015, t025: bin/emit.sh) or node (t039, t099);
sh marks 13 in 400 (3, 3, 2, 5), 4 of them on such tests (t019, t059, t069, t079: node), 9 on tests that start none.

$ python3 -I plugin/tests/cases.py …   (all 31 cases that run, in six parts, 18:54:47Z to 19:04:40Z; the 29 N/A at 19:05:27Z)
Every case gives what it gave with the sh marks: 27 PASS, each with a control that fails; FAIL 42, 42a, 44,
35a-outside; 29 N/A. Each line is in plugin/cases.md, "The whole suite again, with marks made by `bun`".
```
