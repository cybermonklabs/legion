# lib/launcher-cases.sh

The cases of [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh) whose implementers run under the launcher (`acp_roles: [implementer]`), sourced by the rig, never run: `--case stop` and `--case restart`, each with its `--control`, and the kit that `--kit DIR` names.
The rig runs a case in place of its own two implementer steps: it starts the daemon, runs the case, and ends with `claude backend e2e: PASS (case CASE)` or `(case CASE, its control)`.

Each item below names a function, then what it does.

- `take_kit DIR` copies the seven programs of a kit that [`lib/claude-backend-kit.sh`](./claude-backend-kit.md#libclaude-backend-kitsh) built, and fails where the kit is not of this checkout's Go source (that page says when).
- `launcher_case_config` adds to the rig's `legion.yaml` the `model_key_command` that reads the rig's key file, and `acp_roles: [implementer]`, except in the control of `stop`.
- `launcher_programs` installs the Claude Code adapter that `packages/daemon/docker/claude-code-acp` pins with `npm ci`, stages the implementer's skills with `scripts/install-role-files.sh`, and gives the daemon both, as `LEGION_CLAUDE_AGENT_ACP_PATH` and `LEGION_ACTIVATE_ROLE_PATH`.
- `launcher_agent SHIM` prints the one Claude Code below the pane's `legion launcher`, which the rig's watcher then reads.
- `launcher_case_instructions` writes the project's instructions: the architect registers the case's plan and does nothing else, and every role does only what its task says.
- `person_programs` makes the rig's `case-bin`: a `dispatch` that runs [`lib/person-dispatch.sh`](./person-dispatch.md#libperson-dispatchsh) as the rig's person, and a `restart-fault` that runs [`lib/restart-fault.sh`](./restart-fault.md#librestart-faultsh).
- `case_runner COMMAND` runs [`staging-run.ts`](../staging-run.md) on the rig's Dispatch, project and repository.

## The case `stop`

The issue's plan has two implementer tasks.
One writes the time to a file each second in its turn, in a command that does not end; the other starts a job in a session of its own that writes to a second file, and then sleeps in its turns.
Once both files have 5 lines (within 30 minutes), the case runs [`agent-stop.sh`](../agent-stop.md#agent-stopsh) with `case-bin` first on `PATH`, so the person who moves the issue to Backlog is the rig's person, and a quiet time of 600 seconds.
It captures the issue's end, cleans up what the issue owns on the repository, and passes where `agent-stop.sh` exits 0.

The control gives the daemon no `acp_roles`, so both agents run under the worker shim, which does not end a job in a session of its own.
It must end with exit 1, and `agent-stop.sh`'s `FAIL:` line must say that the job wrote after the stop.

## The case `restart`

The issue's plan has one implementer task that writes the time to a file each second for 8 minutes in one tool call, and then reports.
The case runs [`agent-restart.sh`](../agent-restart.md#agent-restartsh) `--runtime tmux --case daemon-restart` on the rig's `legion.yaml`, with `--plan-file`, with `case-bin` and the rig's real programs first on `PATH`, and with a `--start` program of its own.
That program asks the rig for the start and waits up to 4 minutes for it, since only the rig holds the daemon's port and the way it starts the daemon; the rig starts the daemon each time it is asked, also for a start that the script's exit asks for.
It passes where `agent-restart.sh` exits 0.

The control's `--start` program first kills each process of the agent that `agent-restart.sh` noted, all but the tmux server.
It must end with exit 1, and `agent-restart.sh` must say that a process of the agent does not run on after the restart.

## The verdict

`case_verdict STATUS WORDS PATTERN LOG` passes a case that exited 0.
A control passes only where it exited 1 and `LOG` holds a line that `PATTERN` matches, so a control that fails for another reason, or before it reaches its check, fails the run.
