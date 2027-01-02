## 1. The cut passes over a deleted file that stood alone on `main` (`covered.go`, `alwaysBesideAnother`)

`alwaysBesideAnother` looks only at the commits that added the file. It does not see that the other file of that number left later. Two histories of `main` give no lost migration, and a server can have run the file in both:

1. One commit adds `0005_mine.up.sql` and `0005_keeper.up.sql`. The next one deletes `0005_keeper.up.sql`, so `0005_mine.up.sql` stands alone. The next one deletes `0005_mine.up.sql` and adds `0005_keeper.up.sql` again.
2. The same, with one commit more that holds both before the end.

The command of #21983 stops there. The package comment says that the cut passes over a file "that main only ever held beside another file of its number", which is not so here. The case is rare, but this rule is new, and its failure is a silent loss.

Command: `TestZZStoodAlone` in `zz_extra_test.go` (run 20270102T111233Z-7b9197f78171-ed6d).

## 2. A clock rounded to the minute passes in silence (requirement 2, form 1)

`insert into late values (1, date_trunc('minute', clock_timestamp()))` cuts with exit 0, and the cut prints no line about `late.at`. The two zones of the replays (`<west>+12` and `<east>-14:30`) give the same minute, so the value varies only if the two replays write it in different minutes. In the real cut they wrote 5 s apart. The spec's list of what the cut cannot find has rounding in a fixed zone and rounding to a week, a month, a quarter or a year, and not this form. A zone with seconds is no fix: PostgreSQL 18 refuses `<east>-14:30:30` ("appears to use leap seconds").

The new baseline then holds `INSERT INTO public.late (id, at) VALUES (1, '2027-01-02 11:32:00+00');`, so each later database gets the minute of the cut. `date_trunc('minute', now())` gives the same. `date_trunc('hour', now())` stops, because the zone of the first replay and that of the second differ by half an hour.

Commands: `TestZZRounded` in `zz_round_test.go` (run 20270102T112739Z-7b9197f78171-b38c) and `TestZZClocks/the_minute_of_a_clock` (run 20270102T111127Z-7b9197f78171-eb88).

## 3. Tests that do not see the break that they are for

a. In `varying.go`, put `end` in place of `coalesce((select min(later.applied_at) ...), end)`, so that the next file no longer ends the run of a file. Every test of the package passes. In `TestAClockTimeLiesInTheRunOfAFileThatWroteIt`, the row "an offset that ends in the run of a file between its own and the last" puts the value 30 minutes into the future, so the end of the replay refuses it, and not the next file. Give that row the `end` `clock_timestamp() + interval '2 hours'` in place of `atTheCheck`. Then the head passes it and the break fails it (both run in the pod, on PostgreSQL 18.7). Do not move the times of the row into the past instead: the row's change is one transaction, so `xmin` then makes file 3 a writer of the cell, and the head accepts the value too (run 20270102T112319Z-7b9197f78171-4071).
b. Let the cut give `atTheCheck` in place of `endOfFirst`. Every test passes. The whole-cut row "a clock with an offset in the last file" uses 30 s, which the command of #21983 refuses too, so the row does not show the repair. No test of a whole cut has an offset in a file that is not the last.
c. In `left.go`, do not compare the types of a function (`ofAnyTypes || true`). Every test passes, because no function of the test has a second one with its name. The break gives a line that is not true.

Runs: 20270102T110845Z-7b9197f78171-a132, 20270102T112319Z-7b9197f78171-4071, 20270102T112428Z-7b9197f78171-55b4. `job/mutate.py` and `job/next.py` hold each break.
d. In `left.go`, leave out sequences (`'f', 'S'` to `'f'`). Every test passes, because no declared `REVOKE` of the tests names a sequence.
e. `c-no-silent-loss` asks that `baseline_test` takes "a clock value with an offset, the same one in the last file" through a whole cut. `cut_test.go` line 243 has only the one in the last file. A set that shows the repair of 3a is in `zz_next_test.go` (`TestZZNextFile`): an offset of 1.5 s, and a next file that runs for 4 s. It does not show 3b, because there the next file ends the run. For 3b, the offset in the last file must end after the replay and before the later check, so 1.5 s is too long: the command of #21983 stops there too. With 200 ms, the head stops and the command of #21983 proves the set in silence. With 400 and 800 ms, that command stops too. So 200 ms shows 3b, but the time depends on the machine: a fixed end of the replay, as in `varying_test.go` line 212, does not. The head stops (run 20270102T112536Z-7b9197f78171-6b30). The command of #21983 proves it in silence (run 20270102T112536Z-77da914969b8-8c71).

## 4. A REVOKE on two types or two schemas, of which one is left, prints no line (requirement 2)

The set is the one of the check, with types or schemas in place of functions, and the `REVOKE` in `dumpedBlocks`. The cut ends with exit 0, and no line names the one that is left. Two functions in the same set give the line. Requirement 2 says that the command prints each object that the `REVOKE` names and that still exists. The spec's exceptions are only an object with another name or another schema. The package comment adds a type, a schema, a function with an argument whose type has another name, and a `REVOKE` on all objects of a schema, and no approved text holds these.

Command: `TestZZTypesAndSchemas` in `zz_next_test.go` (run 20270102T112536Z-7b9197f78171-6b30).

## 5. Two more kinds of set that lost nothing now stop (requirement 1)

`now()` in a `timestamp` column without a zone, and `timestamptz '2026-01-01 00:00+00'` in such a column, stop the cut with exit 2. The command of #21983 proves both, and the baseline carries the rows. Requirement 1 lists four kinds and not these. No migration of `main` outside the newest baseline has such a column.

Runs: 20270102T111127Z-7b9197f78171-eb88 (head), 20270102T111127Z-77da914969b8-5968 (the command of #21983).

## 6. A flaky test, from Full CI of the head (not of this change)

`TestAnAgentFailureOfABusyIssueIsToldToTryAgain` failed at `issue_role_failures_test.go:191`. Its wait limit of 200 ms also holds for the write after `hold.Release()`, so a busy runner answers 429. This pull request does not change that file.

## 7. Two more faults, read in the source after the verdict (not run)

a. In `next_test.go`, `TestASetWithoutTheFormsThatACutStopsForGivesAProvenBaseline` ends with `requireNoWords(..., "are left: ")`. Its `REVOKE` is in neither list, and the cut looks only at a declared one, so this assertion cannot fail. `c-no-silent-loss` asks for the set without the form "and no such line". Declare the `REVOKE` there, with both functions dropped or with a later file that repeats it.
b. In `prove.go`, `dropScratch` now writes `baseline: a database of this run is still on the server`, where the command of #21983 wrote `prove: `. During a cut the log of the proof is `verdicts{c.stdout}` (`next.go` line 299), which drops each entry that does not start with `prove: `. So a cut no longer names a database of the proof that stays on the server.

## 8. What the fresh reader named, run at the head (`TestZZReader` and `TestZZReaderRights` in `zz_reader_test.go`)

Runs: 20270102T114201Z-7b9197f78171-064f (head) and 20270102T114201Z-77da914969b8-22be (the command of #21983).

a. **One more set that lost nothing stops (requirement 1).** A file gives a table a `clock_timestamp()` default and a trigger that stamps `at` when `v` changes. Later files insert the row, change `v`, and then change another column. The stamp lies in the run of the file that changed `v`, and the check knows only the files that insert or that changed the row last. The command of #21983 proves the set. R1's fourth kind does not hold it, because a file has `INSERT INTO` with the name of the table. The comment on `clockTime` knows the case.
b. **The day in a sequence can pass in silence (requirement 2, form 2).** `select setval('s', to_char(now(), 'YYYYMMDD')::bigint)` stops on a UTC server before 12:00 UTC, and is proven on a server whose day is the day of UTC-12. So on a UTC server it should also pass after 12:00 UTC; I did not run that. The cut does not compare the sequences of its two replays. R2's table says "a seeded row", and a sequence is none, so the architect decides if it counts.
c. **Two stops do not name the column (requirement 2).** For `current_date` in a table without a primary key, the message is "dated has no primary key, and its rows differ between the first (1 rows) and the second (1 rows)". For a day in the primary key, it is "late: row [...] is in the first and not in the second". R2 asks for the file and the statement, or the table with the column.
d. **A declared `REVOKE` in a block prints no line (requirement 2).** With `do $$ begin revoke execute on function f(), g() from ...; end $$` in `dumpedBlocks` and `f` gone, no line names `g`. I did not show a lost right: that needs default rights for the role.
e. **A declared `REVOKE` from `PUBLIC` alone prints no line.** `pg_dump` writes this right, so nothing is lost. Only the words of R2 ("prints each object") differ.
f. Minor: a migration that takes away a comment of PostgreSQL itself, such as `comment on function pg_catalog.now() is null`, passes in silence. #21983 does the same.

These stop as R1 says: a fixed time with its zone in a `jsonb`, a `text` and a `date`.

## 9. A new test fails wherever only one test runs at a time

`TestATestTakesItsProcessSlotBeforeItMakesATemplate` in `cmd/dispatch/process_slots_test.go`, which this change adds, starts two parallel subtests. `maker` waits for `holder` while it holds the only place of `-parallel`, so `holder` never starts. Run in the pod at the head:

- `-parallel 1`: fails after one minute, "gave up waiting for the other test asks for its slots".
- `-parallel 2`: fails the same way, because `testdb` lowered it to 1 on a server with few connections.
- `-parallel 4`, which `testdb` lowered to 2: passes in 0.3 s.

On a full runner, other parallel tests can also take the place that `holder` needs. I did not see that. A goroutine in place of the second parallel subtest needs no such place.

Command, in `packages/envoy` with `DISPATCH_TEST_DATABASE_URL` set: `go test -count=1 -parallel 1 ./cmd/dispatch -run '^TestATestTakesItsProcessSlotBeforeItMakesATemplate$'`

## 10. `store_test` part 25: a flaky test, from my run beside the new baseline (not of this change)

`TestAStepAtItsLimitGetsOneCancelHoweverLongItCleansUp` (`search_index_compaction_test.go:873`) races with its fake clock.

- The test moves the clock from 0 to 15 min in one call. `moveLocked` (`packages/envoy/clock/clocktest/clocktest.go:217`) first stops at 2 s, fires the timer of the look, and gives the lock back before it goes on.
- If `lookAfterSearchIndexStep` reads the clock in that gap, it sees 2 s and sends no cancel. Its next look is due 2 s after the target, and the test never moves the clock again. So the test waits one minute and gives up.
- **To see it:** put `time.Sleep(20 * time.Millisecond)` between that `c.mu.Unlock()` and `continue`, and run the test alone. Red 3 of 3 times, with the message of the big job. Without the sleep: green 3 of 3 times.
- The log of the PostgreSQL server agrees: one cancel in each green run, none in a red one, and none in the red run of the big job (`20270102T112629Z-530bf23b35ef-3e53`).
- A possible repair, in the test: move the clock on by the time between two looks until the step is at the gate.

## 11. Two ways to write an argument type lose the line on a declared `REVOKE` in silence (requirement 2)

Functions `f()` and `g(a integer[])`, or `g(a integer)`; a `REVOKE` on both, from `PUBLIC` and a role, in `dumpedBlocks`; a later file drops `f`. The cut must print `are left: public.g`. With `g(_int4)` and with `g(late.id%type)` in the `REVOKE`, it prints no line, exits 0, and the baseline is proven. `isLeft` in `left.go` compares the written type with the name in `pg_type`: it knows an array only as `int4[]`, and it does not resolve `%type`.

No migration of `main` has such a statement, and the spec's exceptions do not hold it. Nine other ways print the line: `varchar(10)`, `timestamp with time zone`, an enum with its schema, `VARIADIC`, aliases such as `int8`, `decimal(5,2)` and `varbit`, `IN` and `INOUT` with names, `OUT`, a row type and its array, `integer[][]`, `pg_catalog."char"`, no argument list, and `ON ROUTINE`.

Command: `TestZZArgumentForms` in `zz_forms2_test.go`, in the pod at `2d2b74b946` on PostgreSQL 18.7.

## 12. Comments that the baseline loses in silence (from the architect's review, run with my sets)

The cut exits 0, the proof passes, and a database made from the baseline lacks the comment. `pg_dump` does not write it, so the dumps that the proof compares are equal.

| The comment stands on | Written by |
| --- | --- |
| A check of a partition that comes from the partitioned table | A plain statement |
| A check of a child table that comes from its parent (`INHERITS`) | A plain statement |
| A foreign key of a partition that comes from the partitioned table | A plain statement |
| A row trigger of a partition that comes from the partitioned table | A plain statement |
| The row type of a table | A `DO` block only |
| The multirange that PostgreSQL makes for a range type | A `DO` block only |
| The rule `_RETURN` of a view | A `DO` block only |

Nine other kinds are carried, such as a column of a partition and a not-null constraint. No form of the Problem's table is a comment.

On a server with a `statement_timeout` of 20 s, the cut stops in the minute that it waits between its replays.

Commands: `TestZZCommentGaps` and `TestZZTimeout` in `zz_gaps_test.go`, in the pod at `2d2b74b946` on PostgreSQL 18.7.

## 13. A comment on a function whose argument name needs quotes stops a cut that loses nothing (new in `6efdefba4ec7`, no set of `main` holds it)

To find the comments that the baseline would lose, the cut takes each of its own comments back. It writes that statement with `pgquery.Deparse`, which drops the quotes of an argument's name. PostgreSQL then refuses the statement, and the cut stops with exit 2 and no printed step:

`read the comments that no dump holds: COMMENT ON FUNCTION public.named(from int) IS NULL: ERROR: syntax error at or near "from" (SQLSTATE 42601)`

It happened for 7 of 9 argument names that need quotes: `"from"`, `"order"`, `"user"`, `"timestamp"`, `"end"` (of a procedure), `"a b"` and `"a""b"`. `"Upper"` and `"in"` passed. Odd names of schemas, tables, columns, types, constraints and indexes pass too, and so do odd texts of a comment and comments on 14 rare kinds of object.

`main` at `d4540a5d924a` has four comments, on a column, two tables and a view, and none on a function. So this stops no cut today. The argument names are not needed to name the function, so the statement can leave them out (not tried).

Command: `TestZZOddArguments` in `zz_odd_test.go`, in the pod at `c919774930c7`.

## 14. No test notices when a later run of a started cut goes on without the rows (new in `c919774930c7`)

Where `main` moved a migration, a later run on the same branch must ask for `--recorded`. Break: in `goOn` (`next.go`), change `if needsRows != "" {` before `return c.needsOnly(c.sameRun(), needsRows)` to `if needsRows != "" && false {`. The run then goes on with no rows, so nothing judges whether a database recorded the moved file. In my set "no twin, not recorded, moved", the later run without the rows then ends with exit 0, where it ended with exit 2.

`TestTheLaterRunsOfACutTakeTheRowsAsPrintedWhereMainMovedAMigration` still passes with this break. Its case "with no rows" looks for `--recorded <name>=<file>`, and the steps of the run that goes on hold that text too. The case can also ask that the output does not hold `mergeMain`, the first line of the run that goes on.

Runs: break N7 in `mut5b` (at `c919774930c7`) and the same break in the pod.
