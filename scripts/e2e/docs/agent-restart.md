# agent-restart.sh

The script shows, on a machine with tmux, that an agent works on when the daemon dies and starts again.
It judges the processes, the file that the agent's command writes, the agent's conversation and the issue's workflow, and never what an agent answers.

Call it as `scripts/e2e/agent-restart.sh --runtime tmux --config LEGION_YAML --program NAME --case daemon-restart --spec-file FILE --run-dir DIR` on the machine where the daemon of `LEGION_YAML` and its panes run, as the daemon's user.
`FILE` asks the implementer to run one command for 8 minutes as one tool call whose time limit is at least that long, and then to report; the head of the script gives the command.
The command writes the time to `{{TURN}}` each second, and the script puts a file of its own in place of `{{TURN}}`.

While the command runs, the script notes each process from the one that writes the file up to the tmux server of its pane: the agent's tool call, the agent program, the launcher and the pane.
It then kills the daemon with SIGKILL, and the person's own `dispatch` login, pointed at the deployment's Dispatch, sends the implementer a message with `dispatch send-to-agent`; the send runs beside the looks and may take 30 seconds.
Until a minute after the kill it looks each second whether a `legiond` with `--config LEGION_YAML` runs and whether the daemon's port answers `/healthz`, and it reads the implementer's conversation until that holds the message.
A look counts only when its one scan of `/proc` is whole: it saw the script's own shell, stopped on no error but a process that ended or that it may not read, and left no running process named `legiond` whose config it cannot read; a config path that the script cannot follow to its end, for example through a directory it may not enter, counts as unread, and only a path that names no file counts as another config.
It then starts the daemon again with the `legion` beside its `legiond`, with the same arguments, directory and environment; where a whole scan then finds a `legiond` of `LEGION_YAML` that another process started, it starts none beside it, and the run is UNKNOWN.
The start and the proof are apart: the daemon counts as back only when exactly one `legiond` of `LEGION_YAML` runs that is not the killed one, holds the socket that listens on the daemon's port, and answers `/healthz` there; the judge also wants it to have begun after the script started it.
Until then the daemon counts as down, and when the script ends early, on its own or by Ctrl-C, SIGTERM or SIGHUP, it first ends the send of the message, so no message reaches the agent after the script ends.
It then starts the daemon again where a whole scan finds no `legiond` of `LEGION_YAML`, with the signals a daemon gets by default, and waits 2 minutes for that proof; where none of ten scans, one second apart, is whole, it starts nothing and says so.

The run fails when a noted process does not run on with the same start time a minute after the daemon answers again, when the file gets no line for more than 10 seconds from 10 seconds before the kill to a minute after the daemon answers, when the implementer's conversation does not hold the message before the daemon starts again, when it does not hold it within 10 minutes after that, or when the implementer does not report within an hour.
It says UNKNOWN when it cannot see the case: no process that writes the file runs in a tmux pane, not one daemon runs with `--config LEGION_YAML` or it holds no socket on its port, the daemon took its socket from another process, a look found a daemon of `LEGION_YAML` or an answer on its port before the script started it, no whole look came for more than 5 seconds, a read of the conversation failed or took more than 2 seconds while the daemon was down, the message was not sent while the daemon was down, or no new daemon proved itself within 2 minutes after its start.
Here `AGENT_RESTART_FAULT` only reads the workflow and the implementer's conversation; its `read` is called each second while the daemon is down, so it reads the conversation on disk without the daemon and ends within 2 seconds.

As a control, run a build whose launcher ends its agent when its connection to the daemon ends: the agent program and its command end with the daemon, and the run fails.

`scripts/e2e/agent-restart.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run starts with the same check.
The script exits 0 when the case holds, 1 when it does not, and 2 when the run did not show the case.
