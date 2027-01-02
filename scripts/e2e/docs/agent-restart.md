# agent-restart.sh

The script shows on staging that Legion notices by itself when an agent is stuck.
It judges what the store refused, what happened to the pod or to the call and which notices the daemon wrote, and never what an agent answers.

Call it as `scripts/e2e/agent-restart.sh --program NAME --case save-failure|frozen-pod|hung-call|daemon-restart --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
For `save-failure`, `FILE` asks for work that keeps the implementer busy for at least 15 minutes, and for `frozen-pod` at least 45 minutes with one command of 10 minutes at its start.
For `hung-call` and `daemon-restart`, the default issue text in `scripts/e2e/agent-restart-texts/` is `RUN.md` for Claude Code, `RUN-omp.md` for Oh My Pi, or `RUN-legion-harness.md` for the Go harness.

In the case `save-failure`, the store that keeps the agent's conversation outside its pod refuses each write while the agent works.
It does so for 30 seconds, and nobody may be told of that.
It then does so for 3 minutes.
Within 2 minutes after the first refusal, the architect of the issue must get one notice that names the agent and gives the word of the store.
No second notice may come, and nobody else may be told.

The case `frozen-pod` has one run for each way in which a pod stops answering, and one for each way in which it only seems to.
Each run has an issue of its own, and `--run RUN` does that run alone; the head of the script lists them.
In the runs `paused` and `sandbox` the daemon must end the pod within 30 seconds after Kubernetes marks its launcher as not ready.
No agent may start in a new pod before the old one is gone.
In `paused` the agent then goes on with the same task in the same conversation, and nobody is told.
In `sandbox` the old pod cannot go, and the project's controller must get one notice that names the node.
The daemon starts nothing of that issue afterwards.
In the other runs the pod must stay, and nobody may be told.

The case `hung-call` has one run for each call that never ends and one for each call that only takes long.
Each run has an issue of its own, and `--run RUN` does that run alone; the head of the script lists them.
Claude Code and Oh My Pi need a deployment with `tool_call_limit_seconds: 120`, `model_call_limit_seconds: 240` and `wait_call_limit_seconds: 480`, and say UNKNOWN with other limits.
A call that never ends must be cancelled within a minute after its limit.
One new turn in the same conversation must name it, and the agent must answer or call a tool in it and go on with the same task.
The architect of the issue must get one notice about the call of a worker, and none about its own.
Only a notice that Envoy took counts, and one that the daemon sent again with the same key counts once.
A call that only takes long must get its answer, and nobody may be told.

The text of each run makes the agent begin the call.
A tool call that never returns is for Claude Code a `Read` of a named pipe whose writer stays silent: `Bash` of Claude Code moves a command to the background at its own time limit, so it never hangs.
For Oh My Pi it is a `bash` command with `pty` and no time limit: its `read` refuses a named pipe, and without `pty` it moves a command to the background after 60 seconds.
Oh My Pi answers its tool `task` at once, so its text starts the subagent in a cell of the tool `eval` that waits for it: that one call lasts as long as the subagent.
Claude Code and Oh My Pi write a result for a cancelled call, each with a mark of its own, and the judge excludes those results from successful answers.
A call of the model that never returns, or that takes 3 minutes, is a fault that the staging side plants.
It stands before the agent starts, and the script says UNKNOWN when no call of the model met it.
In the run `daemon-down` the daemon stops right after the call began and starts again after the cancel, and the architect must get the notice then.
`architect-hangs` needs a project where the architect is in `acp_roles`; where it is not, the script exits 3.

The Go harness judge reads durable tool starts, result statuses and model failures.
The hung Bash command has a 120-second tool deadline, and the long Bash command runs for 305 seconds with its own 360-second deadline.
The model cases exercise the central harness with a stalled call at its 10-minute default deadline or an answer delayed by 3 minutes.
The `task` tool returns the child's session ID immediately, so the subagent cases judge the completion message for that child and the parent's subsequent activity.
The child either times out its Bash command at 480 seconds or finishes a 305-second command.

The case `daemon-restart` has four runs, each with an issue of its own, in which a part of Legion ends while a command of the agent runs.
Each command of Claude Code takes 4 minutes and has a time limit of its own, which the launcher reads.
Each command of Oh My Pi takes 100 seconds, which is below the limit for a tool call.
Each Go harness command takes 4 minutes with a 300-second Bash deadline.
The fault begins while the first command runs.
In `daemon-stops` the daemon is down, in `daemon-rollout` a new daemon takes its place, and in `daemon-cut` the pod reaches no daemon, each time for at least two minutes or until the new daemon is ready.
The same agent process must work on in the same pod with the same launch, its command must go on without a pause of more than 10 seconds, and a message that was sent during the fault must reach it.
In `daemon-stops` and `daemon-cut` the message must reach it before the fault ends.
In `pod-ends` the pod is deleted.
The agent must go on with the same task in the same conversation on a new pod, and the first request to its model must say that a turn was interrupted and name the command that had no result.
For the Go harness, the judge requires a durable interruption result for the command and subsequent activity on the same session in a new pod.
The case does not show the other groups of the check `c-daemon-restart`: a daemon that is down for an hour, a lost acknowledgement, a lost disk, a process that is killed after each write, and a suspended pod.

`hung-call` and `daemon-restart` accept `--program omp`, `--program claude-code` or `--program legion-harness`.
A Go harness run also needs the central harness settings listed by `agent-staging.ts`.
`AGENT_STAGING` is the absolute path of their staging side, `scripts/e2e/agent-staging.ts`, or of a stand-in.
The runs `daemon-down`, `daemon-stops` and `daemon-rollout` end the daemon of the whole project, so run them alone.
[`agent-restart.runs`](../agent-restart.runs) has the arguments of each run of these two cases but `architect-hangs`, one run a line, and `alone` in front of those three.
When the script ends early, also by Ctrl-C, SIGTERM or SIGHUP, it starts the daemon again, ends the fault and moves an issue that is not done to `backlog`.

For the other two cases, `AGENT_RESTART_FAULT` is an absolute executable of the staging environment.
It starts and ends the fault for one issue, and it reads what happened and who was told; the head of the script has its calls.

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case, for example because the agent wrote nothing while the store refused writes.
It exits 3 when the project cannot show the run, or any run of the case, and says why.
At the end of a run of `hung-call` or `daemon-restart` on staging, it prints the readings that the judge had, or the last ones of a run that ended before the judge.
For `hung-call` it also prints the last messages that the daemon sent, each with the answer of Envoy: a notice that Envoy refused is not in the judge's readings.
`scripts/e2e/agent-restart.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run starts with the same check.

## `daemon-restart`, on a machine with tmux

Call it as `scripts/e2e/agent-restart.sh --runtime tmux --config LEGION_YAML --program NAME --case daemon-restart --spec-file FILE --run-dir DIR` on the machine where the daemon of `LEGION_YAML` and its panes run, as the daemon's user.
`FILE` asks the implementer to run one command for 8 minutes as one tool call whose time limit is at least that long, and then to report; the head of the script gives the command.
The command writes the time to `{{TURN}}` each second, and the script puts a file of its own in place of `{{TURN}}`.

While the command runs, the script notes each process from the one that writes the file up to the tmux server of its pane: the agent's tool call, the agent program, the launcher and the pane.
It then kills the daemon with SIGKILL, and the person's own `dispatch` login, pointed at the deployment's Dispatch, sends the implementer a message with `dispatch send-to-agent`; the send runs beside the looks and may take 30 seconds.
Until a minute after the kill it looks each second whether a `legiond` with `--config LEGION_YAML` runs and whether the daemon's port answers `/healthz`, and it reads the implementer's conversation until that holds the message.
A look counts only when its one scan of `/proc` is whole: it saw the script's own shell, stopped on no error but a process that ended or that it may not read, and left no running process named `legiond` whose config it cannot read; a config path that the script cannot follow to its end, for example through a directory it may not enter, counts as unread, and only a path that names no file counts as another config.
It then starts the daemon again with the `legion` beside its `legiond`, with the same arguments, directory and environment; where a whole scan then finds a `legiond` of `LEGION_YAML` that another process started, it starts none beside it, and the run is UNKNOWN.
The start and the proof are apart: the daemon counts as back only when exactly one `legiond` of `LEGION_YAML` runs that is not the killed one, holds the socket that listens on the daemon's port, and answers `/healthz` there; the judge also wants it to have begun after the script started it.
Until then the daemon counts as down, and when the script ends early, on its own or by Ctrl-C or SIGTERM, it first ends the send of the message, so no message reaches the agent after the script ends.
It then starts the daemon again where a whole scan finds no `legiond` of `LEGION_YAML`, with the signals a daemon gets by default, and waits 2 minutes for that proof; where none of ten scans, one second apart, is whole, it starts nothing and says so.

The run fails when a noted process does not run on with the same start time a minute after the daemon answers again, when the file gets no line for more than 10 seconds from 10 seconds before the kill to a minute after the daemon answers, when the implementer's conversation does not hold the message before the daemon starts again, when it does not hold it within 10 minutes after that, or when the implementer does not report within an hour.
It says UNKNOWN when it cannot see the case: no process that writes the file runs in a tmux pane, not one daemon runs with `--config LEGION_YAML` or it holds no socket on its port, the daemon took its socket from another process, a look found a daemon of `LEGION_YAML` or an answer on its port before the script started it, no whole look came for more than 5 seconds, a read of the conversation failed or took more than 2 seconds while the daemon was down, the message was not sent while the daemon was down, or no new daemon proved itself within 2 minutes after its start.
Here `AGENT_RESTART_FAULT` only reads the workflow and the implementer's conversation; its `read` is called each second while the daemon is down, so it reads the conversation on disk without the daemon and ends within 2 seconds.

As a control, run a build whose launcher ends its agent when its connection to the daemon ends: the agent program and its command end with the daemon, and the run fails.
