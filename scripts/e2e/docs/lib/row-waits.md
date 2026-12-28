# lib/row-waits.ts

The waits a test row of this directory makes on what the kernel does: a process to run a program, to exec, to end.
No fake clock drives the kernel, and a loaded host took more than 10 s to deliver a zombie (2026-11-20, 8 busy loops on two CPUs), so each wait ends on its event, never on a count of polls, and its one bound is the row's own.
Bun ends a row at its bound and names no wait, so each wait gives up `rowWaitMarginMs` (20 s) before that bound, naming what it waited for and what it saw instead.
`rowWaits(rowBoundMs)` makes `rowBoundMs` the bound of every row of the calling file (`setDefaultTimeout`), whatever the runner's command line, and marks each row's start (`beforeEach`), where it also tells the shared waits of `@legion/test-fixtures` the same bound (`useRowGuard`): its `end()` is that start plus the bound less the margin, and its `secondsLeft()` the whole seconds from now to that end, which each shell a row starts sets [`until_true_deadline`](./rig.md#librigsh) from, so each wait that takes its end from these two, the shell's own polls included, shares one end.
A shared wait ends a twentieth of the bound, at least 1 s, before the bound; without the preload `@legion/test-fixtures/row-deadline`, it counts the bound from its own start.
`libRowBoundMs` is 200 s: about twice the slowest row of the directory measured with 8 busy loops on its two CPUs (98.5 s).
`untilTrue(what, end, look)` in `lib/until-true.ts` polls `look` every 50 ms until it answers true, looks once more at `end` itself, as `until_true` does, and then fails naming `what` and `look`'s last answer; `untilGone(pid, what, end)` waits so for `pid` to end, a zombie counting as ended, and refuses at once a pid that names no process at all, which would read as gone.
