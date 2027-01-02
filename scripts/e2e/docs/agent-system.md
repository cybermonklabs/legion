# agent-system.ts

The program runs a copy of the whole system on one machine, for one command, and ends it with that command.
A case that judges agents, such as those of [`agent-tasks.sh`](agent-tasks.md), runs on a copy of its own instead of on staging, so all cases can run at once.

```bash
bash scripts/e2e/agent-system-build.sh DIR
MODEL_GATEWAY_URL=http://HOST:PORT MODEL_TOKEN_COMMAND='print-the-key' \
  bun scripts/e2e/agent-system.ts --binaries DIR --program omp -- COMMAND...
```

It runs in the worker image, as the user of that image, without root and without Docker.
One machine holds one copy, since the daemon and the stand-in for GitHub have fixed ports.

The first line of output is the directory of the run.
The exit code is that of COMMAND, or 2 when the copy did not start.

## What is real

|Part|What stands there|
|---|---|
|PostgreSQL, NATS, the listener, Dispatch, the secrets broker|the real programs, each a process with a log in `logs/`|
|Kubernetes|the real API server, controller manager and scheduler, with etcd|
|The node|`lib/agent-system/node.ts`, in place of a kubelet|
|The Agent Sandbox controller|the real one, as a pod|
|The daemon|the real one, as a Deployment in the namespace `legion`|
|The agents|the real programs of the worker image, in the pods that the daemon makes|
|GitHub|[`lib/github-standin.ts`](lib/github-standin.md)|
|The model|the one that `--model` or `MODEL_GATEWAY_URL` names|

A pod is a tree of processes that sees the worker image's files, its own volumes and its own processes.
The programs that `agent-system-build.sh` made lie over those of the image.

- With `--without-plugins`, no pod has the Envoy and Legion plugins of the image, so an agent can use the commands `dispatch` and `envoy` only.
  The pod with which the daemon tests the image keeps them, as the build made them.

- What a container writes outside its volumes is in memory.

- All pods have the network of the machine, so two of them cannot listen on one port, and no NetworkPolicy acts.

- Limits of CPU and memory have no effect.

- Each pod has an address of its own, by which the pass-through and a relay tell the pods apart.

- A node that fails, an eviction and the pull of an image cannot happen here.

## The ways of Envoy's messages

`--mail` says how Envoy's messages reach an agent.

- `open`, the default, has one NATS server that lets every client in, and no `envoy-agent` runs beside an agent.

- `listener` has three NATS servers that ask the broker who each client is, and the daemon runs `envoy-agent` beside an agent of a program that it does this for.
  The listener brings the messages and serves the roles.

- `mailbox` has the same servers.
  The daemon names them in `native_nats_urls`, a new session gets its messages from its own mailbox, and the role service serves the roles.

- `moves` names the servers as `mailbox` does, and a new session still gets its messages from the listener, until `envoy-admin session move` moves it.

Each way but `open` also runs fan-out, catch-up and the role service.
`hub` in the addresses has the servers, the seed of a user who may do everything, and what a move needs.
[`agent-mail.ts`](agent-mail.md) plays its cases on these ways.

`services.url` in the addresses takes `POST /NAME/stop` and `POST /NAME/start` for the services that `services.names` lists, so a case can take one away.

## The pass-through

`agent-staging.ts serve` runs as a pod of its own before Dispatch, the listener, the model and the daemon, as it does on staging.
So [`agent-staging.ts`](agent-staging.md) puts the same faults into the copy and reads the same things from it.
A model behind `https` or behind a path has no door there, and the pods reach it directly.

## What COMMAND gets

- `AGENT_SYSTEM`: a JSON file with the address, the log and the token file of each part.

- `kubectl` for the copy, first on its `PATH`.
  It takes the same options as the real one, and `exec` enters the processes of the pod.

- The settings of `agent-staging.ts` and of [`staging-run.ts`](staging-run.md), with `STAGING_RUN_TARGET=scratch`.

- `AGENT_ROLES_ENVOY_URL` and `AGENT_ROLES_ENVOY_TOKEN_FILE`, for a caller that speaks with the listener itself.

`--settings FILE` lays a piece of `legion.yaml` over that of the copy, for a case that needs another limit or another list of roles.
`--program claude-code` or `--program codex` lets Claude Code or Codex run the roles that `acp_roles` names, and the architect stays with Oh My Pi.
Codex itself comes from the worker image, its adapter from the build, and it starts only where the pods have `NATS_AUTH: broker`.
`MODEL_TOKEN_COMMAND` runs again every ten minutes, and the agents read the new key from a file.

`--runtime tmux` makes the daemon's pod one machine, where the daemon runs every agent in a pane of tmux and where COMMAND runs too.
`/etc/legion-config/legion.yaml` is the daemon's file there, and COMMAND can end the daemon and start it again.
[`agent-machine.ts`](../agent-machine.ts) does that, and `tmux` in front of a line of `agent-machine.runs` says that the line needs such a machine.

`--services-only` starts PostgreSQL, NATS, the listener and Dispatch alone, for a case without agents.

## One case with a scripted model

`system-case.sh` runs one case of a file `agent-*.runs` on a copy of its own, with [`lib/scripted-model.ts`](lib/scripted-model.md) in place of a real model.

```bash
scripts/e2e/system-case.sh --binaries DIR --program omp --case agent-restart/hung-call --run tool-call-hangs --evidence EVIDENCE
```

`--case up` makes one issue and waits until its implementer has read its task and holds a command, so it shows that the copy works.
The steps of the scripted model come from the directory `agent-NAME-steps` beside the script of the case.
EVIDENCE gets the logs of the services and the pods, the calls to the model and the files of the case.
The last line of output is `CASE PROGRAM PASS|FAIL|UNKNOWN scripted-model REASON`, and the exit code is 0, 1 or 2.
