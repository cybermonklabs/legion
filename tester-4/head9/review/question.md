# The question

A tester is about to record a PASS of the check `c-values-kept` at commit 4c1ec4f8, the head of pull request cybermonklabs/legion#20257. **Assume that the pass is wrong until the files show otherwise. Find what does not hold.**

1. Which part of the check's words, or of the requirement, does the tester pass with no run that drove it?
2. Which sentence or number of `observed.txt`, `control.txt` or `run.txt` is not what the logs say? Quote both.
3. Which of the tester's plays cannot fail, or passes for another reason than the one that is claimed?
4. Does any of the four failed items of the large run hide a fault of the head?
5. What is your strongest argument for recording a fail?

## The check's words

"An ordinary test starts an older build on a database, runs the new migrations, and starts the head beside it. For each write that the change moves, stops or deletes, each build reads what the other wrote. A read-only token still cannot write, and no check run is posted twice. Then the older build starts alone and finds every write." — "No stored value and no write is lost, and each build that may run still works."

Its negative control: "Without the copy or the trigger of the change, one build misses a write of the other."

R2 of the same spec: no write waits over 3 seconds.

Rule of the issue's architect for a refusal or a long wait: it counts against the change only if the older build alone, without the change's triggers, does not have it at the same place.

## What is known and decided, so no finding

- The App id can stay 0 in two cases at this head. Its repair comes in another pull request.
- If the pass after an ended recovery cannot read GitHub, it posts the hold again. The older build does the same after a lost answer whose first read fails.

- Production moved to v102.6.0 during the runs. v106.0.0 and later hold migrations that this head lacks, so they cannot stand beside it.

## What is new since the last reader

The last reader found seven groups of sentences that said more than the logs. They are rewritten, and `lease-source.txt` now lists every statement that writes one of the four tables in the head, v102.3.0 and v102.0.0, the session that it runs on, and the merge bot's callers up to `WindowLease`. A run beside v102.6.0 and v105.0.0 is added (`production-short.log`).

## The files

- `observed.txt`, `control.txt`, `surface.txt`, `run.txt`: the result that the tester wants to record
- `set-all-short.log`: the large run without its INFO lines. `app-short.log`, `servers-short.log`, `lock-short.log`, `token-floor-short.log`, `gaps-short.log`: the five other runs
- `whole-servers_test.go.txt`: the play of the whole servers
- `numbers.txt`: figures taken from the large run
- `held_test.go`, `frozen_test.go`, `gaps_test.go`: the plays that are new or changed since the last pass; `more_attacks-lock.go.txt`: the rewritten deadlock test
- `lease-source.txt`: where the head and both older builds take the lease under which they write an attempt
- `20270101063132…`, `20270101063133…`: the change's migrations at 4c1ec4f8
- `change-since-c6726dfa.diff`: what changed in the journal since the last pass
- `production-short.log`: the run beside v105.0.0 ("newest") and v102.6.0 ("floor"), without its INFO lines
