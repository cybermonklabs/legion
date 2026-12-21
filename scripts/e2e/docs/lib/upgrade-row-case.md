# lib/upgrade-row-case.sh and lib/upgrade-row-case.ts

Per-case helpers of [`upgrade-row.sh`](../upgrade-row.md), apart from it so their rows run without a whole run.

`pane_claude_of PROCESSES ISSUE` prints the start record, from the monitor's `processes.jsonl`, of ISSUE's pane's Claude Code, or `null`.
That is the newest Claude Code of ISSUE whose argv names its session, whose parent is no Claude Code (the pane's `legion claude-bridge` starts it), and whose pid is still the process the record started ([`lib/process-tree.sh`](./process-tree.md)'s `proc_start`).
Claude Code starts children of its own that name the same session and can exit at once, so the last such record can be a child that is gone.

`mark_settled CEV` appends the time to the case's `settled.txt` each time the case reaches a quiet (`quiet`), and `mark_abort CEV` writes `aborted.json` when the case stops short (`fail`), from the step's name on the first line of its stdin and the failure's words after it.
A failure's words go on stdin, never as an argument, since they can hold whatever a step read, and every start of an e2e script keeps its secrets out of its arguments.
`lib/upgrade-row-case.ts` reads both for `upgrade-row.ts read`.
In a case that stopped short, each Send that no quiet came between its post and the stop reads `UNSTAGED`, whatever its own verdict would be, as its time to reach the model, and what the case's later steps would have done with it, never came; a Send a quiet settled keeps its own verdict.
The case itself reads `UNSTAGED` and holds no result that counts, and the run exits 1, so the case runs again.

[`lib/upgrade-row-case.test.ts`](../../lib/upgrade-row-case.test.ts) runs the pick against live and exited processes, its control showing that the last such record is a child that exited, and the stop against the helpers' own files.
