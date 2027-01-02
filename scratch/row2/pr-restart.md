## Outcome

`agent-restart.sh` runs its two staging cases, `hung-call` and `daemon-restart`, also with agents that run on Oh My Pi.

## Why

Both cases refused every program but Claude Code, so the checks of INFRA-8609 on a tool call that never returns and on a daemon that restarts said nothing about Oh My Pi, which most agents run.

## Change

- `--program omp` is accepted beside `claude-code`. Other programs are still refused.
- The judge knows Oh My Pi's tool names, the mark of a command that was cancelled, and the messages that Oh My Pi writes by itself. Each mark counts only for the program that writes it, so what the judge says about Claude Code is as before.
- Oh My Pi answers its tool `task` at once. So its two runs with a subagent use one cell of `eval` that starts the subagent and waits for it.
- Oh My Pi has texts of its own, `agent-restart-texts/RUN-omp.md`. Its `read` refuses a named pipe, and its `bash` moves a command to the background after 60 seconds. So the call that hangs is a `bash` command with `pty` and no time limit.
- In `daemon-restart` each command of Oh My Pi takes 100 seconds, below the limit of 120 seconds for a tool call on the staging project. The fault begins 50 seconds after the first command of Oh My Pi, so that a command surely runs then. The script now waits for a command that began after the fault, in place of the second command.
- `agent-restart.runs` has the eleven runs with `omp` first, then the eleven with `claude-code` as before.

## Who it reaches

The runs of INFRA-8609, on staging or on a copy of the system, since both are reached through `AGENT_STAGING`. The runs with `omp` need `agent-staging.ts` with #22074. At an older pin of it they print UNKNOWN. The texts and the lines of Claude Code are unchanged.

## Proven by

- `bash scripts/e2e/agent-restart.sh --self-test` prints `ok self-test`. Its new parts judge conversations of Oh My Pi: a cancelled command, a cell that waited for a subagent, one that was cancelled though it only took long, and the commands around a daemon that was cut off. Each of eight new rules, broken alone, turned it red.
- The tool names, the marks of a cancelled command and of a cancelled cell, the answer of `task` and the two limits of `bash` were measured with a real Oh My Pi 18.18.6.
- `shellcheck` 0.11.0 finds nothing in the script.

## Not proven

- No run with `omp` has gone through a whole system yet.
- Three runs are expected to be red until the launcher reads Oh My Pi's tool names and time limits: `own-deadline`, `slow-subagent` and `subagent-hangs`. INFRA-8609 repairs that in the product. The other hung calls can be red for one line, because a notice then says "a tool" and not `bash`.
- `model-call-hangs` and `slow-model` find the request by a text in its body. When Oh My Pi sends a body that the adapter cannot read, they print UNKNOWN.

## Way back

Revert this pull request.
