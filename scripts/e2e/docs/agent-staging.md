# agent-staging.ts

The program puts faults into the network of a staging deployment of Legion, or of a copy of the whole system, for one issue at a time, and reads what its agents, the daemon and Dispatch say.
The scripts that judge agents on staging, such as [`agent-report.sh`](agent-report.md), use it and hold no second copy.
A script finds it in `AGENT_STAGING`.

Each call but `project roles` names an issue, and the program refuses one that `staging-run.ts` did not make in this run (`STAGING_RUN_MANIFEST`), or made on another target than `STAGING_RUN_TARGET` names.
It prints JSON or nothing and exits 0, or it exits 2 with the reason.
`restart` exits 3 when it ended nothing.
Each call first asks the pass-through, and ends when it does not run or does not stand before the Dispatch that `AGENT_STAGING_DISPATCH_HOST` names.

## The faults

`on ISSUE DOOR ACTION` starts a fault, and `off ISSUE` ends every fault of the issue, or with a `DOOR` those at that door alone.
An issue can have several faults, and the strongest one that a request meets acts on it.
A fault that nobody ended goes away after three hours.

|Door|What goes through it|What a fault of the issue meets there|
|---|---|---|
|`dispatch`|What the pods and the daemon ask Dispatch|Requests from the issue's pod, and others whose path, query or body names the issue|
|`envoy`|What the daemon sends to Envoy's listener|Messages that name the issue|
|`model`|What the pods ask the model gateway|Requests from the issue's pod|
|`daemon`|The connections of the pods to the daemon, as bytes|Connections from the issue's pod|
|`store`|The connections of the pods to the database of the agents' sessions, as bytes|Connections from the issue's pod|

|Action|What happens|
|---|---|
|`count`|Nothing, the request is only counted|
|`delay:SECONDS`|The request goes on after that time|
|`lose-answer`|The request goes on, and the connection closes in place of the answer|
|`status:CODE`|The client gets this status, and nobody else sees the request|
|`hold`|The request waits until `off`, and goes on then if the client still waits|
|`late`|The client gets the status 200 at once, and the request goes on only at `off`|
|`refuse`|The connection closes without an answer|

The door `envoy` alone takes `late`, which stands for a message that Envoy took and delivers late.
A `hold` there cannot do that, because the daemon waits 10 seconds for the answer and then sends the message again.
What a `late` fault holds goes on at each end of the fault: at `off`, also when a script breaks off, and after three hours.
It is lost when the pass-through itself ends.

The doors `daemon` and `store` take `count`, `lose-answer` and `refuse` alone.
A `refuse` there also cuts the connections that are open.
A `lose-answer` there counts each connection, the open ones too, and lets through what the pod sends, but nothing of what the daemon answers.
Those connections close at `off`, so that the launcher connects again.

`--from pod` and `--from daemon` take only one of the two sides; `daemon` is every sender but the issue's pod.
`--match REGEX` is compared with the method, a space and the decoded path with its query, and `--body REGEX` with the body.
`--times N` ends the effect after N requests.
`--seconds N` ends the effect N seconds after the first request that the fault met.
`--instead NOBODY-1` puts the fault on that issue, which does not exist, for a control that must meet nothing.

`met ISSUE` prints for each fault, in the order of their start, `requests`, `first`, `last`, `same` and `most`.
`first` and `last` are the times of the first and the last of these requests, in seconds since 1970.
`same` is how often one idempotency key came, and `most` is how often `--body` was found in one request.
A fault with 0 `requests` shows nothing about the agents, so the result of such a run is unknown and not passed.

## An agent in a place

The pod of an issue has a directory for some agents from its start, such as the one with the name `implementer`.
Another agent that starts while the pod runs takes a free place of it, `place-N`, and its directory has that name.
So a plan puts its implementer into a place only under another name, such as `agent="one"`.
The session says which agent of the plan is in a place.

- `kill` and `read ISSUE agents` ask the daemon for that session.
  A place keeps its own name there while it has no session, or one that Dispatch does not have yet.
  While the daemon is down, they take the session from the journal that the launcher of each place has on the disk, and they fail when a place stays without the name of an agent.

- `kill-after` and `read ISSUE turns` always take it from the journals, so they find the directory of an agent that does not run.

## The orders

- `do ISSUE kill agent|envoy-agent|launcher [ROLE]` kills a process of the issue's pod, and prints its ID.
  `agent` is the agent program of the role, `implementer` when none is named, without the processes that it started.
  The launcher is the first process of its container and gets no SIGKILL from inside, so it gets SIGABRT, which ends it without an orderly end.

- `do ISSUE kill-after WRITE agent|envoy-agent|launcher|daemon [ROLE]` waits in the pod until the role's agent has a new write on its disk, then looks who runs, and kills that process at once.
  The daemon runs in another pod, so its kill comes about a second later.
  `WRITE` is `turn` (a turn is open), `message` (a message is in the conversation), `start` (a task is started), `wait`, `report` or `end` (the end of a turn, and not of one that was cut because its program ended).
  A write that was there before counts for nothing, so the order must run before the write happens.
  It first looks for the journal of an agent of the role, for up to 10 minutes, and fails when there is none.
  It prints the time `at` of the write, the `write` and the `pids` that it killed, and fails when nothing is written within 30 minutes.
  Where no such process runs at the write, it kills the first one that comes within two minutes, and prints `late`.
  The watch ends with the command that asked for it, and then kills nobody.

- `do ISSUE end-pod` deletes the pod of the issue, and `do ISSUE lose-pod` does it without a grace period.

- `do ISSUE pause-pod` stops each process of the launcher's container with SIGSTOP, the first one too, and prints how many it stopped.
  It looks again until no process runs, and fails when one still runs after 5 seconds.
  The first process of a container can be stopped from inside in gVisor alone, so the order fails in a pod on the node's own kernel.
  Nothing lets the processes go on.

- `do ISSUE lose-saved` deletes from the disk of the issue's pod each saved report that has no answer, and prints their files.
  It fails when there is none.

- `do ISSUE copy-saved agent|daemon` sends a copy of the oldest saved report through the door `dispatch`, for a control that needs a wrong sender.
  The copy has the key, the attempt and the launch of the report, and no report.
  `daemon` sends it from the pod of the daemon, and `agent` from the pod of the issue with the name of the key that the running agent of the implementer has.
  It has no valid login, so it cannot count.
  The order prints the status of the answer, or null without one.

- `do ISSUE say TEXT [ROLE]` writes a comment on the issue that names the session of the role's agent, so Dispatch sends the text to it through Envoy, without the daemon.
  The author of the comment is the account of the run.
  A role without a launch in Dispatch, such as the architect, gets it in the session that the daemon has for it.

- `do ISSUE daemon stop|start|restart` acts on the daemon of the whole project, and returns when the daemon is gone or a new one serves.
  A run that uses it must be the only one in the project.

- `do ISSUE daemon kill` ends the daemon at once, without the time to end its work, and returns when a new one serves.
  A run that uses it must be the only one in the project.

- `do ISSUE daemon pause|resume` pauses the whole project as its operator, and ends the pause.
  The daemon refuses a second pause with the status 409, and that order then changes nothing.
  `resume` ends the pause that stands, whoever made it, so only a run that paused the project may use it.
  A run that uses it must be the only one in the project.

- `do ISSUE restart CLAIM N` ends the program of start N of an agent between two turns, so that the daemon starts it again when it has work.
  `CLAIM` is the name of the agent's claim, as `read ISSUE starts` prints it.
  While the agent is in a turn, the order waits up to a minute for the end of the turn.
  Then it stops the program with SIGSTOP, and reads once more whether a turn began: if none did, it ends the program, and else it lets it go on.
  A program that was stopped goes on by itself after 30 seconds, in case the order is cut off or one of its processes was gone already.
  It exits 3 when the turn went on or the agent has another start by now.

## The setting of the project

`project roles` prints `acp_roles` from the ConfigMap that the daemon mounts at `/etc/legion-config`.

`project roles set [ROLE...]` writes the list, starts the daemon again and returns when the new one serves.
A run that uses it must be the only one in the project.
It changes the one line `acp_roles: [...]` of `legion.yaml` and leaves every other byte.
Where the file has no such line, it adds one with the mark `# agent-staging` at the end, and an empty list takes that line out again.
So the list that was there gives the setting that was there.
It gives the same bytes only where the line had the form `acp_roles: [implementer, tester]`, which the deployment writes.
A comment, quotes or other spaces on that line are lost, and a list on more than one line is refused.
It writes with the field manager that applied the file before, because the next deployment would otherwise meet a conflict with this program.
It fails when the file changed between its reading and its writing.
The daemon does not start with a role in `acp_roles` whose program is neither Oh My Pi, the default, nor Claude Code, so the program refuses such a role before it writes.

`project roles set [ROLE...] --lose ISSUE` also makes the daemon lose the open tasks of that issue.
It stops the daemon, calls the function `public.agent_report_lose_task` in the daemon's database, which ends the open launches of the issue there, and starts the daemon.
A daemon that runs would see the ended launch at once, and give the task again on the old way.
The order fails when the issue has no open launch, and the daemon starts again in that case too.

`project roles immovable ROLE...` prints those of the roles that run neither Oh My Pi nor Claude Code, and writes nothing.

## The readings

Each `read ISSUE WHAT [ROLE]` prints what is there now.
Times are in Unix seconds.

- `work`: Dispatch's workflow of the issue.

- `pod`: `name`, `uid`, `node`, `phase`, and `ready` and `restarts` of the launcher's container, or null without a pod.

- `pods`: each pod of the issue, also one that is ending, with what `pod` prints and `probe`, `unready` and `ending`.
  `probe` has the `period` and the `failures` of the readiness probe of the launcher's container, or is null without one.
  `unready` is the time since which a container of the pod is not ready, and `ending` is the time of the order to delete the pod, or each is null.

- `claims`: the daemon's record of each agent of the issue, as `agent`, `role`, `state`, `generation`, the UID of its `pod`, and the last reasons why it `died` and why its start `failed`.

- `agents`: for each agent that runs, `role`, `agent`, `program` (`claude-code`, `omp`, or the names of its processes), `pids`, `generation` of its claim, `conversation` and the number of its `processes`.
  `conversation` is its session in Envoy as Dispatch has it, or null.
  The reading fails when the owner of one process is hidden from it, and, while the daemon is down, when nobody can say which agent is in a place.
  A command of a killed agent can run on with the settings of the agent, and then `program` has the name of that command.

- `conversation`: the saved conversation of the role, as `at`, `id`, `kind`, `name` and `text`.
  `kind` is `message`, `call`, `result` or `answer`.
  A call and its result have one `id`, and the text of a call is its input as JSON.
  In place of the role it takes the name of one agent, and gives the lines of that agent alone; a name that is also a role means the role.
  Claude Code's conversation is a file on the disk of the pod.
  A message of Envoy that came in the middle of a turn is there too, and one that the plugin still holds is not.
  Oh My Pi's is in the database of the project's sessions, which the program reads from inside the pod.
  The workflow names the sessions, and for an agent that has no task, such as the architect, the daemon does.
  Where an agent had several sessions of Oh My Pi, their lines stand in the order of their times.
  Oh My Pi can write a row again as a copy of an earlier one, and each row counts once, also when only its copy is there.
  The `name` of a message is empty when it came from outside, and for Oh My Pi it says what else the message is: `agent`, `developer` or the type of an extension's message.
  An answer of Oh My Pi's model that failed is an `answer` with the text `API Error:` and the reason, in the form that Claude Code writes by itself.
  An answer that was cut off gives no line.
  Oh My Pi runs no call of an answer that failed or was cut off, so those calls and their results are left out.
  The conversations of other programs cannot be read.

- `saved`: the `reports` and `waits` that are saved on the disk of the pod, each with the time of its save (`saved_at`) and Dispatch's answer or null.

- `sent`: each request with a report or a declared wait of the issue that came to the door `dispatch` since the pass-through started, also one that a fault met.
  It has `at`, `kind` (`report` or `wait`), `key`, `attempt`, `launch`, `run`, `from`, `own` and the `status` of the answer.
  `run` is the start of the public key in the request's proof of its login.
  Each start of an agent makes such a key, so two values are two starts.
  `from` is the name of the pod that sent it, also of one that is gone by now, or null for an address that no pod had.
  `own` says whether that is the pod of the issue.

- `published`: each message about the issue that the daemon sent since the pass-through started, as `at`, `to`, `key`, `text`, `payload` and the `status` of Envoy's answer.
  `to` is a topic or a session.
  A `status` of null means that the daemon got no answer, or that a `late` fault still holds the message.

- `log`: the lines of the daemon's log that name the issue or its pod, from the daemon that runs now.

- `setting`: the daemon's configuration, without each setting whose name is that of an address, a key or another secret.

- `daemon`: `start`, a name of this start of the daemon, and the `roles` of `acp_roles` that it read at that start.
  `roles` comes from the daemon's log and is null when the log does not have the lines of the start.

- `daemon-pods`: the UID of each pod of the daemon that is not ending, so an empty list while the daemon is down.

- `comments`: each message of Dispatch to the session of ROLE, as `text` and `state`.
  `state` is what Dispatch says of its last delivery; it is `failed` when the session was not live for some seconds, and nobody sends that message again.

- `starts`: each agent program that lives in the pod of the issue and in the pod of the project's controller, as `agent`, `role`, `generation`, `way`, `turn` and `conversation`.
  `agent` is the name of its claim, `generation` is the number of this start, and `turn` says whether the daemon has it in a turn.
  `way` is `v2` for a program that the launcher runs, which is a child of Claude Code's ACP adapter, and `v1` for one below `legion worker-shim`.
  `conversation` has the `id`, the `first` entry and the number of `entries` of the stored conversation, or is null.
  Claude Code's conversation is a file on the disk of the pod, and Oh My Pi's is in the database of the project's sessions, which the program reads from inside the pod.
  Where the door `store` stands before that database, this reading is a connection of the pod there: a fault counts it, and a `refuse` makes the reading fail.
  A script with a fault at `store` thus reads `met` before `starts`.
  The reading fails while the daemon and the pod disagree: a claim runs and has no program, or a program lives that the daemon does not have.

- `reports`: each report that is saved on the disk of the pod, as `attempt`, `launch` and `answer`, or null without a pod.
  `answer` is null while the report waits for Dispatch.
  A report of the older way is a row in the plugin's own store, which has no text of the answer, so its answer is `settled` or `refused`.

- `turns [ROLE]`: for each agent of the role, `agent`, the turn that is `open` now, or null, and the `ends` that its launcher saved.
  It reads the journals of the launchers on the disk of the pod, so it needs no daemon and no agent that still runs.
  It fails when none of them is of the role, and when nobody can say which agent a journal in a place is of.
  An agent that is just starting has a journal without a session for some seconds, so it reads again for up to a minute before it fails.
  An end has `turn`, its `number` in the conversation, `at`, `reason`, and `confirmed`, which says whether the launcher has the daemon's answer.
  `silent` says that the agent left its task open without a report or a wait, and `last_try` that the turn used up the new tries after a model error.

- `commit SHA`: whether a repository on the disk of the issue's pod has that commit, as `pod` and `held`.
  It looks in `/legion/repos` and `/legion/workspaces`, and fails when it finds no repository there.

- `records CLAIM`: what an agent saved about the messages that it got.
  `older` has its conversations and the record file of the older Envoy plugin, and `launcher` has the journal of its launcher.
  The reading fails when one of the three is not there.

## The pass-through

`agent-staging.ts serve` runs in one pod with the label `app=agent-staging`, in the namespace of the daemon.
Its image has `bun` and `kubectl`, and its account may list pods there.
`AGENT_STAGING_DOORS` has one `DOOR=PORT=http://HOST:PORT` for each service behind it, with spaces between them.
The daemon has one entry for its API and one for its worker stream.
The settings of the daemon name the pass-through in place of these services.
Dispatch must accept requests that the daemon signed for that address (`DISPATCH_PROOF_ORIGINS`).

While a fault stands at a door, the pass-through reads which pod has which address.
When it cannot, it refuses what comes through that door, and the senders try again.
Where only a `count` stands, or a fault that has used up its `--times`, it hands everything on and counts by its last reading.
It reads that again each second, so for about a second it can take a new pod for the ended one that had the same address.
It does not see Envoy's NATS connections, so messages between the pods and Envoy are not cut.
It does not hand on an upgrade of an HTTP connection.

The other calls need `AGENT_STAGING_NAMESPACE`, `AGENT_STAGING_DAEMON` (the name of the daemon's Deployment), `AGENT_STAGING_DISPATCH_HOST` (the host that the pass-through must stand before), `STAGING_RUN_DISPATCH_BIN`, `STAGING_RUN_DISPATCH_URL` (past the pass-through) and `STAGING_RUN_BROKER_URL`.
Outside the cluster they also need `AGENT_STAGING_CONTEXT`.
Their account needs, in that namespace only: get, list and delete pods, `pods/exec` and `pods/log`, and get and patch the daemon's Deployment.
`project roles` also needs get and patch of the daemon's ConfigMap.
`--lose` needs `AGENT_STAGING_DATABASE`, a file with the URL of a login that may call that one function.
Without the file it writes nothing.

## On a copy of the whole system

With `STAGING_RUN_TARGET=scratch` the program works on a copy that one script made for itself.
It then asks Dispatch with the token `STAGING_RUN_SCRATCH_TOKEN`, as `staging-run.ts` does there, and needs no `STAGING_RUN_BROKER_URL`.
It takes only a context whose name starts with `kind-`, and only the Dispatch that the run's manifest names.
It knows no target but `staging`, the default, and `scratch`.

[`kind-case/agent-staging.yaml`](../kind-case/agent-staging.yaml) has the pass-through for a copy in a kind cluster, with its Service and its account.
It expects the daemon behind the Service `legion-daemon`, and Dispatch, Envoy's listener, the model and the database on the machine that runs the cluster.
`PODS_REACH` is the address of that machine for a pod, which is also the `AGENT_STAGING_DISPATCH_HOST` of the other calls, and `LEGION_E2E_IMAGE` is the worker image:

```sh
kubectl -n legion create configmap agent-staging --from-file=scripts/e2e/agent-staging.ts
envsubst '$PODS_REACH $LEGION_E2E_IMAGE' <scripts/e2e/kind-case/agent-staging.yaml | kubectl apply -f -
```

## The self-test

`agent-staging.ts --self-test` runs the pass-through between servers of its own, with each fault, and needs no cluster.
