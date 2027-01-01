# agent-restart.sh

The script shows on staging that Legion notices by itself when an agent is stuck.
It judges what the store refused and which notices the daemon wrote, and never what an agent answers.

Call it as `scripts/e2e/agent-restart.sh --program NAME --case save-failure --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
`FILE` asks for work that keeps the implementer busy for at least 15 minutes.

In the case `save-failure`, the store that keeps the agent's conversation outside its pod refuses each write while the agent works.
It does so for 30 seconds, and nobody may be told of that.
It then does so for 3 minutes.
Within 2 minutes after the first refusal, the architect of the issue must get one notice that names the agent and gives the word of the store.
No second notice may come, and nobody else may be told.

`AGENT_RESTART_FAULT` is an absolute executable of the staging environment.
It starts and ends the refusals for one issue, and it reads what the store refused and who was told; the head of the script has its calls.

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case, for example because the agent wrote nothing while the store refused writes.
`scripts/e2e/agent-restart.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run starts with the same check.

## `daemon-restart`, on a machine with tmux

Call it as `scripts/e2e/agent-restart.sh --runtime tmux --config LEGION_YAML --program NAME --case daemon-restart --spec-file FILE --run-dir DIR` on the machine where the daemon of `LEGION_YAML` and its panes run, as the daemon's user.
`FILE` asks the implementer to run one command for 8 minutes as one tool call whose time limit is at least that long, and then to report; the head of the script gives the command.
The command writes the time to `{{TURN}}` each second, and the script puts a file of its own in place of `{{TURN}}`.

While the command runs, the script notes each process from the one that writes the file up to the tmux server of its pane: the agent's tool call, the agent program, the launcher and the pane.
It then kills the daemon with SIGKILL, and the person's own `dispatch` login, pointed at the deployment's Dispatch, sends the implementer a message with `dispatch send-to-agent`.
Until a minute after the kill it looks each second whether a `legiond` with `--config LEGION_YAML` runs and whether the daemon's port answers `/healthz`, and it reads the implementer's conversation until that holds the message.
It then starts the daemon again with the `legion` beside its `legiond`, with the same arguments, directory and environment.
The start and the proof are apart: the daemon counts as back only when exactly one `legiond` of `LEGION_YAML` runs that is not the killed one, holds the socket that listens on the daemon's port, and answers `/healthz` there; the judge also wants it to have begun after the script started it.
Until then the daemon counts as down, and when the script ends early it starts the daemon again where no `legiond` of `LEGION_YAML` runs, and waits 2 minutes for that proof.

The run fails when a noted process does not run on with the same start time a minute after the daemon answers again, when the file gets no line for more than 10 seconds from 10 seconds before the kill to a minute after the daemon answers, when the implementer's conversation does not hold the message before the daemon starts again, when it does not hold it within 10 minutes after that, or when the implementer does not report within an hour.
It says UNKNOWN when it cannot see the case: no process that writes the file runs in a tmux pane, not one daemon runs with `--config LEGION_YAML` or it holds no socket on its port, the daemon took its socket from another process, a look found a daemon of `LEGION_YAML` or an answer on its port before the script started it, no look came for more than 5 seconds, the message was not sent while the daemon was down, or no new daemon proved itself within 2 minutes after its start.
Here `AGENT_RESTART_FAULT` only reads the workflow and the implementer's conversation; its `read` is called while the daemon is down, so it reads the conversation without the daemon.

As a control, run a build whose launcher ends its agent when its connection to the daemon ends: the agent program and its command end with the daemon, and the run fails.
