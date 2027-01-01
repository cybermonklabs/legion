# agent-staging.ts

The program puts faults into the network of a staging deployment of Legion, for one issue at a time, and reads what its agents, the daemon and Dispatch say.
The scripts that judge agents on staging, such as [`agent-report.sh`](agent-report.md), use it and hold no second copy.
A script finds it in `AGENT_STAGING`.

Each call names an issue, and the program refuses one that `staging-run.ts` did not make on staging in this run (`STAGING_RUN_MANIFEST`).
It prints JSON or nothing and exits 0, or it exits 2 with the reason.
Each call first asks the pass-through, and ends when it does not run or does not stand before the Dispatch of staging.

## The faults

`on ISSUE DOOR ACTION` starts a fault, and `off ISSUE` ends every fault of the issue.
An issue can have several faults, and the strongest one that a request meets acts on it.
A fault that nobody ended goes away after three hours.

|Door|What goes through it|What a fault of the issue meets there|
|---|---|---|
|`dispatch`|What the pods and the daemon ask Dispatch|Requests from the issue's pod, and others whose path, query or body names the issue|
|`envoy`|What the daemon sends to Envoy's listener|Messages that name the issue|
|`model`|What the pods ask the model gateway|Requests from the issue's pod|
|`daemon`|The connections of the pods to the daemon, as bytes|Connections from the issue's pod|

|Action|What happens|
|---|---|
|`count`|Nothing, the request is only counted|
|`delay:SECONDS`|The request goes on after that time|
|`lose-answer`|The request goes on, and the connection closes in place of the answer|
|`status:CODE`|The client gets this status, and nobody else sees the request|
|`hold`|The request waits until `off`, and goes on then if the client still waits|
|`refuse`|The connection closes without an answer|

The door `daemon` takes `count` and `refuse` alone.
A `refuse` there also cuts the connections that are open.

`--from pod` and `--from daemon` take only one of the two sides; `daemon` is every sender but the issue's pod.
`--match REGEX` is compared with the method, a space and the decoded path with its query, and `--body REGEX` with the body.
`--times N` ends the effect after N requests.
`--instead NOBODY-1` puts the fault on that issue, which does not exist, for a control that must meet nothing.

`met ISSUE` prints for each fault, in the order of their start, `requests`, `same` and `most`.
`same` is how often one idempotency key came, and `most` is how often `--body` was found in one request.
A fault with 0 `requests` shows nothing about the agents, so the result of such a run is unknown and not passed.

## The orders

- `do ISSUE kill agent|envoy-agent|launcher [ROLE]` kills a process of the issue's pod, and prints its ID.
  `agent` is the agent program of the role, `implementer` when none is named, without the processes that it started.
  The launcher is the first process of its container and gets no SIGKILL from inside, so it gets SIGABRT, which ends it without an orderly end.

- `do ISSUE end-pod` deletes the pod of the issue, and `do ISSUE lose-pod` does it without a grace period.

- `do ISSUE say TEXT [ROLE]` writes a comment on the issue that names the session of the role's agent, so Dispatch sends the text to it through Envoy, without the daemon.
  The author of the comment is the account of the run.

- `do ISSUE daemon stop|start|restart` acts on the daemon of the whole project, and returns when the daemon is gone or a new one serves.
  A run that uses it must be the only one in the project.

## The readings

Each `read ISSUE WHAT [ROLE]` prints what is there now.
Times are in Unix seconds.

- `work`: Dispatch's workflow of the issue.

- `pod`: `name`, `uid`, `node`, `phase`, and `ready` and `restarts` of the launcher's container, or null without a pod.

- `agents`: for each agent that runs, `role`, `agent`, `program`, `pids`, `generation` of its claim, `conversation` and the number of its `processes`.
  `conversation` is its session in Envoy as Dispatch has it, or null.
  The reading fails when the owner of one process is hidden from it.

- `conversation`: the saved conversation of the role, as `at`, `id`, `kind`, `name` and `text`.
  `kind` is `message`, `call`, `result` or `answer`.
  A call and its result have one `id`, and the text of a call is its input as JSON.
  Only Claude Code's conversations can be read.

- `saved`: the `reports` and `waits` that are saved on the disk of the pod, each with Dispatch's answer or null.

- `published`: each message about the issue that the daemon sent since the pass-through started, as `at`, `to`, `key`, `text`, `payload` and the `status` of Envoy's answer.
  `to` is a topic or a session.
  A `status` of null means that the daemon got no answer.

- `log`: the lines of the daemon's log that name the issue or its pod, from the daemon that runs now.

- `setting`: the daemon's configuration, without each setting whose name is that of an address, a key or another secret.

## The pass-through

`agent-staging.ts serve` runs in one pod with the label `app=agent-staging`, in the namespace of the daemon.
Its image has `bun` and `kubectl`, and its account may list pods there.
`AGENT_STAGING_DOORS` has one `DOOR=PORT=http://HOST:PORT` for each service behind it, with spaces between them.
The daemon has one entry for its API and one for its worker stream.
The settings of the daemon name the pass-through in place of these services.
Dispatch must accept requests that the daemon signed for that address (`DISPATCH_PROOF_ORIGINS`).

While a fault stands at a door, the pass-through reads which pod has which address.
When it cannot, it refuses what comes through that door, and the senders try again.
It reads that again each second, so for about a second it can take a new pod for the ended one that had the same address.
It does not see Envoy's NATS connections, so messages between the pods and Envoy are not cut.
It does not hand on an upgrade of an HTTP connection.

The other calls need `AGENT_STAGING_NAMESPACE`, `AGENT_STAGING_DAEMON` (the name of the daemon's Deployment), `AGENT_STAGING_DISPATCH_HOST` (the host that the pass-through must stand before), `STAGING_RUN_DISPATCH_BIN`, `STAGING_RUN_DISPATCH_URL` (past the pass-through) and `STAGING_RUN_BROKER_URL`.
Outside the cluster they also need `AGENT_STAGING_CONTEXT`.
Their account needs, in that namespace only: get, list and delete pods, `pods/exec` and `pods/log`, and get and patch the daemon's Deployment.

`agent-staging.ts --self-test` runs the pass-through between servers of its own, with each fault, and needs no cluster.
