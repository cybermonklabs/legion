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
The exit code is that of COMMAND, or 2 when the copy did not start, or 3 in place of 0 when `legion-harness` did not stop clean.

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
`--program claude-code` lets Claude Code run the roles that `acp_roles` names, and the architect stays with Oh My Pi.
`MODEL_TOKEN_COMMAND` runs again every ten minutes, and the agents read the new key from a file.

`--services-only` starts PostgreSQL, NATS, the listener and Dispatch alone, for a case without agents.

## legion-harness

`--harness` starts [`legion-harness`](../../../packages/daemon/cmd/legion-harness) after the broker and before the daemon, as a process of this machine with a database of its own (`lib/agent-system/harness.ts`).
`AGENT_SYSTEM` names its addresses under `harness`, and `harness/stop.json` in the run's directory says how it ended.

COMMAND gets, in both forms:

- `LEGION_HARNESS_BIN`: the `legion-harness` program.

- `LEGION_HARNESS_DSN_FILE`: the file with the URL of the harness's database.

- `LEGION_HARNESS_MODELS_FILE`: the model table, `<run>/harness/models.yaml`.

- `LEGION_HARNESS_AGENTS_DIR`: the agent definitions, `<run>/harness/agents`.

- `LEGION_HARNESS_DATABASE` and `LEGION_HARNESS_LOG_DIR`: the name of that database, and the directory of the harness's logs.

With no role on the worker backend `legion`, it is `legion-harness run`, and COMMAND speaks ACP with it:
`"$LEGION_HARNESS_BIN" client --connect "$LEGION_HARNESS_CONNECT" --token-file "$LEGION_HARNESS_TOKEN_FILE" --legion REQUEST...`.

When `--settings` puts roles on `legion` (`worker_backends: {implementer: legion}`), it is `legion-harness roles`, which serves those roles' claims, and the other roles stay on their own backend.
This form needs a commit whose `legion-harness` has the `roles` command, whose daemon takes the worker backend `legion` and the `harness:` block, and whose broker has the route `/v1/harness-enrollments`.
A commit whose `legion-harness` has no `roles` command, or lacks one of its flags, does not start the copy, and the error says `UNKNOWN`.

- The harness is the ServiceAccount `legion/central-harness`, as on staging, with a token bound to a Pod object of that namespace that never runs.
  `legion-harness roles` enrols with the broker as the service `legion-harness` and renews its lease in its own process: it gets three tokens bound to that Pod, which the copy keeps fresh, each for the audience that the broker takes for its use (`--pod-token-file` for `agent-secrets`, `--exchange-token-file` for `legion-broker-exchange`, `--pod-registration-token-file` for `legion-broker-pod-registration`), and a directory of mode 0700 for its key and enrolment (`--enrollment-dir`).
  The copy starts no other enrolment or renewer.
  `roles` writes its ready file only once it is enrolled and serves, and removes it when it loses its lease.
  When the ready file goes, or `roles` ends, after the start, the stop is `UNKNOWN` and its notes give the last line of `roles`.
  `harness/roles.argv.json` holds the command line of the `roles` that serves, which names files alone.
  [`agent-system-harness-enrolment.sh`](agent-system-harness-enrolment.md), run as COMMAND, checks the legacy pod enrolment and, in this form, roles' own enrolment, renewal and lost lease against the copy's real broker.

- The harness and the daemon's settings take the broker's one URL, and the harness's token has the broker's one audience, `agent-secrets`, as on staging ([`lib/agent-broker.ts`](lib/agent-broker.md)).
  `agent-system.ts` takes the harness's broker login and what `roles` gets of the broker from `harnessLogins()` and `roleBroker()` in `lib/agent-system/harness.ts`, and names no account or audience of its own.
  With or without `--harness`, a case's `legion.yaml` may not change `runtime.kubernetes.agent_secrets.url`, `token_file`, `audience` or `exchange_audience`, which the broker and the daemon's Deployment are made for, nor mount anything at, above or below the issue pods' CA directory `/etc/legion-harness-ca`.

- A CA of the run signs the daemon's certificate, for `agent-staging.legion.svc`, and that of the harness's listener for the executors, `central-harness.legion.svc`, which each pod's `/etc/hosts` gives as this machine.
  The CA may sign those names alone.

- The daemon serves HTTPS on port 13370, with its files at `/etc/legion-harness` and the `harness:` block of `legion.yaml`.
  The daemon counts as ready only when a client that trusts the pods' own CA bundle gets its `/healthz` under the name `agent-staging.legion.svc`.

- Every client of the daemon trusts the CA: each pod has it in `/etc/ssl/certs/ca-certificates.crt`, which the `legion claims` commands of `agent-staging.ts` read in the daemon's pod; COMMAND gets `SSL_CERT_FILE` and `NODE_EXTRA_CA_CERTS` with it beside its own, and `LEGION_HARNESS_CA_FILE` alone; the issue pods read it at `/etc/legion-harness-ca/ca.crt`.

- Before the harness starts, the copy refuses a `legion.yaml` that changes a value it generates for the harness (`daemon_url`, `tls_cert_file`, `tls_key_file`, and the `issuer`, `service_account`, `executor_address`, `executor_ca_file` and `executor_server_name` of `harness:`), a role on `legion` that `acp_roles` does not name, or a broker URL other than the broker's.
  It adds the volume and the mount of the CA to the issue pods' lists, and refuses a volume or a mount of the case with the same name or path.
  Without `--harness`, a piece's lists replace those of the copy, as every other value does.

The copy stops the harness first, while the daemon, the pods and the broker still serve.
It sends SIGTERM to each child of the harness, and kills a child with SIGKILL only after 30 seconds.
Each child runs below a reaper of its own (`lib/agent-system/reaper.ts`, a child subreaper), so a process that the child leaves behind stays below that reaper whatever session, environment or directory it moves to; the stop names and kills each one.
Each signal to such a process goes through a pidfd that was opened and then checked against the process's start time (`lib/agent-system/tree.ts`), so a PID that another process took meanwhile gets no signal; a note says so when the kernel has no pidfd and the stop signalled by PID after that check.
An attempt that found its port taken is ended, with everything below its reaper, before the next attempt starts, and the start fails when a process of it cannot be ended.
Each command of the start (`psql`, `migrate`, `--help`, `openssl`, `MODEL_TOKEN_COMMAND`) runs below a reaper too: at its end, at its deadline or when the start is cancelled, whatever it started is killed, and its output is read for two seconds more at most.
The stop is clean, and the database is dropped, only when each child was still running and exited 0, no attempt of a child found its port taken, and no process that the harness started is left.
Beside the processes below the reapers, a process is the harness's when it is in the session of a child, holds the run's `LEGION_HARNESS_OWNER` in its environment, or works under the harness's `work` directory.
When a child had ended before, exited otherwise, or outlived the grace, or a process is left, or `/proc` does not say whose a process is, the stop is `UNKNOWN` and the database is kept.
A process of this machine that another agent started can be unreadable for this one, so the scan reads again up to ten times, three seconds in all, and only a process that stays unreadable, and began after the harness's first child, makes the stop `UNKNOWN`.
After an `UNKNOWN` stop the copy exits 3 where it would have exited 0.
A child that is not ready within 60 seconds, a command of the start that does not end within 120 seconds, or a call to the API server that does not answer within 30 seconds ends the start with an error.

`psql` reads the password of `--postgres` from a file of the run with mode 0600 or from its environment, not from its arguments, and the stop removes that file and the DSN file.
No error, log line, note or `stop.json` holds the password, the model's key, the caller token, the harness's login token or a token of its Pod: the copy masks each before it cuts a long text, masks each value of `stop.json` and not its keys, and at the stop masks every file at the top of `harness/` and removes the files that hold those credentials.
An error of `MODEL_TOKEN_COMMAND` says how it ended, and none of its output.
A left process is named by its ID and program alone.

## One case with a scripted model

`system-case.sh` runs one case of a file `agent-*.runs` on a copy of its own, with [`lib/scripted-model.ts`](lib/scripted-model.md) in place of a real model.

```bash
scripts/e2e/system-case.sh --binaries DIR --program omp --case agent-restart/hung-call --run tool-call-hangs --evidence EVIDENCE
```

`--case up` makes one issue and waits until its implementer has read its task and holds a command, so it shows that the copy works.
The steps of the scripted model come from the directory `agent-NAME-steps` beside the script of the case.
EVIDENCE gets the logs of the services and the pods, the calls to the model and the files of the case.
The last line of output is `CASE PROGRAM PASS|FAIL|UNKNOWN scripted-model REASON`, and the exit code is 0, 1 or 2.
