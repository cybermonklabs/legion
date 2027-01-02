# agent-stop.sh

- `agent-stop.sh`

  a person stops an issue, and its agents and their background work end (dispatch://INFRA-8609), in a pod or on a machine with tmux:
  two agents of the issue share a working copy, one writes the time to a file each second in a turn, and the other has left a job in a session of its own that writes to a second file.
  The script moves the issue to Backlog as the person.
  Neither file may get a line later than the limit, 10 seconds, no process of the issue may be left, and no agent may start on it for ten minutes.
  It takes a process for one of the issue's when its environment names the issue and a role, and one that it saw once until that process has ended.
  A process that hides its environment before the script sees it for the first time is not seen.
  It answers UNKNOWN, with exit 2, when a file does not grow before the stop, when it does not see the processes that write, or when it can no longer list them or follow the files and the pod is not gone.
  As a control with tmux, let the second agent be one of a role that `acp_roles` does not name: its job outlives the stop, and the script fails.

- `agent-stop.sh --issue KEY --turn FILE --job FILE [--pod NAME --namespace NAME --context NAME]`

  runs against a deployment that works on the issue already.
  `--turn` and `--job` name the two files.
  The person's own `dispatch` login moves the issue.

- `agent-stop.sh --program NAME --case backlog|control --spec-file FILE --run-dir DIR`

  runs on staging, as `scripts/e2e/agent-stop.runs` lists the runs, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue, and of `agent-staging.ts`, which reads it.
  `FILE` is `agent-stop-texts/work.md`: its two implementers start the two writers themselves, in the roots of their working copies.
  The plan has a third task, for a reviewer, which never starts: Dispatch refuses a plan with an implementer's task that no task checks.
  `NAME` is what `agent-staging.ts read ISSUE agents` prints as the program: `omp` or `claude-code`.
  The script waits until two implementers run that program, and finds the two files by the processes that write them.
  The text starts the writers as `/bin/sh` and `/usr/bin/setsid`, because Oh My Pi runs a plain `sh -c` inside its own process, where no list of processes shows it.
  `agent-stop-texts/work.model.json` has the same work as a list of steps for each agent, for a run with a scripted model.
  `STAGING_RUN_STOP_COMMAND` moves the issue to Backlog as the person.
  On a copy of the system, which `STAGING_RUN_TARGET=scratch` names, the script does that itself and needs no such command.
  In a pod, the end of an agent program ends everything in its namespaces, so the control of the tmux runtime cannot fail there.
  So in the case `control` the script first starts a third writer in the pod's container `roles`, outside the agents' namespaces, with the issue and a role in its environment, where the stop cannot reach it.
  The check must then fail on that writer with `job wrote N seconds after the stop`, and only then the case holds.
  When the pod ended with the stop, so that the writer could not write on, the case is UNKNOWN.
  The evidence is in `DIR/stop`.

  Not in this piece: the stop of one task, the move back, a late stop, and the four cases with a recording proxy.
