# lib/upgrade-row-case.sh and lib/upgrade-row-case.ts

Per-case helpers of [`upgrade-row.sh`](../upgrade-row.md).

`pane_claude_of PROCESSES ISSUE` prints the start record, from the monitor's `processes.jsonl`, of ISSUE's pane's Claude Code, or `null`.
That is the newest Claude Code of ISSUE whose argv names its session, whose parent is a `legion claude-bridge` of the record, and whose pid is still the process the record started ([`lib/process-tree.sh`](./process-tree.md)'s `proc_start`).
A daemon's pane runs that bridge, and the bridge runs the pane's Claude Code.
Claude Code starts children of its own that name the same session, some of which exit at once and some of which still run, so the last such record can be a child, gone or alive, and so can the newest live one.
The monitor records that bridge once it reads as what it runs, or as it then reads once the monitor has held it 5 s without a break (`lib/upgrade-row-case.ts`'s `firstSight`).
`firstSight` holds a process unrecorded while `notYetExeced` finds it not yet what it runs: its environment or its argv reads empty, as mid-exec, or it reads as its parent, binary and argv, as between its fork and its exec.
It asks whether the hold has run its bound only of such a process, so the 5 s count from the hold, not from the monitor's first sight of it.
It looks for the run's mark in the environment only after that hold, and passes over, for good, a process whose environment names no run.

`mark_settled CEV` appends the time to the case's `settled.txt` each time the case reaches a quiet (`quiet`), and `mark_abort CEV` writes `aborted.json` when the case stops short, from the step's name on the first line of its stdin and the failure's words after it.
`fail` writes it with its own words; where a command ended the run under `set -e`, the rig's EXIT trap writes it with the exit status and that command.
A failure's words go on stdin, never as an argument, since they can hold whatever a step read, and every start of an e2e script keeps its secrets out of its arguments.
`lib/upgrade-row-case.ts` reads both for `upgrade-row.ts read`.
In a case that stopped short, each Send that no quiet came between its post and the stop reads `UNSTAGED`, whatever its own verdict would be, as its time to reach the model, and what the case's later steps would have done with it, never came; a Send a quiet settled keeps its own verdict.
The case itself reads `UNSTAGED` and holds no result that counts, and the run exits non-zero, so the case runs again, unless the stop is a defect of the upgrade itself, as B3's is where this checkout's bridge does not come back after `--resume` ([`upgrade-row-r2.md`](../upgrade-row-r2.md)).
