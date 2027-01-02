# stop-with-many-agents.sh

- `stop-with-many-agents.sh`

  a person moves an issue to Backlog while one daemon holds 905 live agents (dispatch://INFRA-8609).
  Two agents of that issue write the time to a file of their own: one in a turn, and the other by a job that it left in a session of its own.
  Neither file may get a line later than 10 seconds after the move, no process of the two agents may be left, and the daemon may launch nothing on the issue.
  The claims and the launcher connections of the other 903 agents must be the same after the move as before it.
  Needs PostgreSQL on loopback; no Docker, no cluster, no staging and no agent program

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/stop-with-many-agents.sh [--stand-ins <n>] [--control drop-stop|no-stand-ins]
```

`--stand-ins` is the number of agents beside the two, 903 when it is not given.
The evidence directory is `STOP_WITH_MANY_AGENTS_EVIDENCE_DIR`, or a new one that the script names at its end.

## What runs

The test is `TestAPersonsStopEndsTwoAgentsOfADaemonThatHoldsManyLive` in `packages/daemon/internal/daemon/stop_many_agents_live_test.go`.
It runs the same case twice, each time with a daemon, a database and a Dispatch of its own: first with the two agents alone, then beside the stand-ins.

Real are Dispatch, PostgreSQL, NATS, the daemon with its Sandbox runtime and its Kubernetes client, and the launchers of the two agents.
The daemon runs inside the test's process, beside the stand-ins; each of the two launchers is a process of its own.
The Kubernetes API is the daemon package's stand-in (`issueSandboxAPI`), and GitHub and the Envoy listener's HTTP routes are stand-ins too.
The daemon launches every agent itself, after `POST /legion/v1/operator/claims`.

Each stand-in speaks the launcher protocol and starts no process.
It has a connection of its own, and so has each other container of its pod, so the daemon holds about 7,400 connections with 903 stand-ins.
With 903 of them, and the two agents, the daemon holds 640 idle agents, 258 in a turn, 5 that launch and 2 whose launcher runs a program that has not registered.
They are on 338 issues, one pod for each.
A stand-in in a turn ends it each 60 seconds and begins the next one, and the others send nothing.
That rate is an assumption, not a measurement of a deployment.

The agent program of the two launchers is `agentruntest`, which answers as Claude Code does.
The launchers reach the daemon through a small proxy of the test.
It replaces the paths of a pod in the start order with the test's own directories and programs, and it notes when the daemon's stop order comes.
The writers write five lines a second, 18,000 lines at most, so a writer that an interrupted run leaves behind ends after about an hour.

## What it says

The 10 seconds count from just before the person's request is sent.
Just before the move, the test reads the daemon's claims and, for each, whether its launcher's connection is open.
When either count or the number of claims in a state is not the one asked for, when a file does not grow, or when the test does not find the process of each writer, it says `UNKNOWN` and fails.

After the move, the test waits up to 45 seconds for the end of the two agents' processes, and it looks for a launch on the issue until at least 30 seconds after the move.

The line `RESULT` gives the count by state and, from the move, the time of each stop order, of the last line of each file and of the end of the processes.
The lines after it are what the daemon logged about the issue from the move on.

## Controls

- `--control drop-stop`

  the proxy does not hand on the stop order of the agent with the job, and the test does not end that launcher when its pod goes.
  The case must fail with `job-writes grew after the move`, and the script passes only then.

- `--control no-stand-ins`

  only the two agents run, where the case asks for 905.
  The case must fail with `UNKNOWN`, and the script passes only then.

## What it does not show

- The issue has no plan and no tasks: its agents are there because the operator asked for them.

- The roles are those that read their task by a command, without the architect.

- Nothing of a real node is in it: the kubelet's part is the test's, which ends a launcher with SIGTERM when its pod goes, and with SIGKILL 20 seconds later.

- The two launchers end their agents as in a tmux pane, not by the namespaces that a role has in a pod.

- The PostgreSQL server serves this one daemon, and the daemon of a deployment shares one.
