# The question

A tester passed the check `c-values-kept` at commit c6726dfa. The pull request's head is now ed48b3d2, a merge of c6726dfa with `main`. The tester proposes to carry the pass to ed48b3d2 and run nothing again.

**Can any difference between the two commits change a result that the tester measured?** Name each such difference, quote its line, and say which measured result it can change and how. Try to find one: assume that the carry is wrong until the files show otherwise.

## The check's words

"An ordinary test starts an older build on a database, runs the new migrations, and starts the head beside it. For each write that the change moves, stops or deletes, each build reads what the other wrote. A read-only token still cannot write, and no check run is posted twice. Then the older build starts alone and finds every write."
Negative control: "Without the copy or the trigger of the change, one build misses a write of the other."
A requirement of the parent issue also allows no write to wait over 3 s.

## The carry list (one entry)

`c-values-kept`: carry from c6726dfa. Reason: the change's migration files are the same four blobs, all 31 statements on the two tables are the same bytes, and no declaration that reserves, posts, reads or prunes a check run differs.

## What the tester knows that `main` changed near the measured code

1. `advisorystore.diff`: a wait for an advisory lock now also sets `client_connection_check_interval` to 1 s for the wait and sets it back after it. The reservation of a check run waits for one such lock (`lockPostBudget`), before it writes to the journal. The lock of the journal itself is taken in a database trigger, not by this code.
2. `duty.diff`: the take of a duty hold also answers the time. The merge window's pass runs under such a hold.
3. `land_writes.diff`, `githubapp.diff`: a merge call that the secrets proxy refused is told apart from one that reached GitHub. `PostCheck` still uses `notSent`.
4. `mergebot`: errors of a landing keep their cause apart from the posted text.
5. The evaluator's functions moved into more files of the same package (`conflict_answers.go`, `post_plan.go`, `post_verdicts.go` and others).
6. 44 new migration files of `main`, none between the change's two (20270101063132 and 20270101063133).
7. `main` raised the oldest release that may run beside this build from v91.0.0 to v102.0.0. The pass was measured beside v91.0.0 and v102.7.1. The architect of the issue decided that a pass beside v91.0.0 stays good for a carry.
8. `declarations-delivery.txt`: the intake routes some GitHub events to the window in another way (`windowSourceOf`, `readinessOfACheck`). The tester's drivers start the window's passes themselves, not through the intake. `delivery/window_queue.go`, the only file of that package with a statement on the two tables, is the same at both commits.

## The files

- `pass-at-c6726dfa-observed.txt`, `-surface.txt`, `-control.txt`: the recorded pass
- `declarations-*.txt`: every top-level Go declaration that is gone, new or different, with its lines (the long lines are cut at 200 characters or so); "the same text" counts the others
- `statements-c6726dfa.txt`, `statements-ed48b3d2.txt`: every SQL statement on the two tables
- `mains-new-migrations.sql`: the up and down files of `main`, whole
- `20270101063132…up.sql`, `20270101063133…up.sql`: the change's migrations, the same at both commits
- `reservation-at-ed48b3d2.go.txt`: the code that reserves a check run
