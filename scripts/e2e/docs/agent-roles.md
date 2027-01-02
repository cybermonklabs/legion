# agent-roles.sh

The script shows on staging, with a real model, that any agent program can run any role of a project, and that Legion controls each one in the same way.
It judges what the daemon, Dispatch, the model gateway and the agent's own conversation recorded.

Call it as `scripts/e2e/agent-roles.sh --program NAME [--case CASE] [--run-dir DIR]`.
`NAME` is `claude`, `codex`, `omp` or the name of another ACP program.
`scripts/e2e/agent-roles.sh --help` lists the cases and the settings.
Without `--case`, `claude`, `codex` and `omp` run each case but `missing-capability` and `fourth-program`, because they take no configuration file.
Another program runs those two cases.
`--case role-mail` also takes `--run RUN`, and each run has its line in `scripts/e2e/agent-roles.runs`.
There, a line that begins with `go` needs Go and no copy of the system.

## What it reads

[`agent-roles-client.ts`](../agent-roles-client.ts) runs in the agent's pod, on the socket that the launcher opens for more ACP clients.
It reads the conversation, writes messages as a person, and reads the name that the program gives itself.
An agent in a turn refuses a message of a person, so the client sends the message again when that turn is over.
That name must be exactly the one of the program.
For another program than `claude`, `codex` and `omp`, `AGENT_ROLES_AGENT_NAME` gives it.
So the script needs no code for the files of one program.
A role that the launcher does not run has no such socket, and the script says so.

The client also tells which commands an agent ran.
It reads the text of each shell call that ended without an error, and counts the commands in it.
A command in a text, in a comment or in a tool of a plugin does not count.
A command in an `if`, a loop, a `case` or a function, beside `||`, after `!`, after an `exit` or in the background does not count either, because the text does not show that it ran or that it succeeded.
A command after `&&` counts only when its list is the last one of the call, because the call's success shows then that it ran.
In a longer script it counts only behind `cd`, `export`, `set`, `true` or `:`, which the script takes to succeed.
In a list with `;` or a pipe the text does not show whether an earlier command failed, so the script also judges the effect of each operation where the daemon, Dispatch or another agent recorded it.

[`staging-run.ts`](staging-run.md) makes, starts and cleans up the issue of each case.
The issue texts are in `scripts/e2e/agent-roles-texts/`: `whole-issue.md` for the case of that name, `waits.md` for `envoy`, `role-mail`, `same-conversation` and `model-errors`, and `talk.md` for every other case with an issue.
With `waits.md` the implementer keeps its task open, because an agent whose task is done gets no new conversation, and does not start again when its operator stops and retries it.

The script finds the daemon by its namespace and its Deployment.
It finds the pod of the issue by the label `legion.dev/issue`, and the pod of the controller by `legion.dev/role=controller` and `legion.dev/project`.
It needs exactly one running pod for each.
The agents of the issue run in the container `roles`, the controller in the container `controller`, and both containers have Bun.
An agent that starts while the pod runs takes a free place of it, and its directory has the name of that place.
The script finds the place of a role in the daemon's claims, and stays with that agent when a second one of the role starts.
It takes an implementer that has run for 90 seconds, because Legion stops one that started just before the architect registered the plan.

The script finds out what the system can do, and keeps no list of it:

- It gives the daemon's own `legion config check` a configuration with the role on the program, and reads the refusal.
  The check starts nothing.
  The script first checks the configuration as it stands, because a refusal of that one would show nothing.

- It looks in the image for the program, for the Legion and Envoy plugins, and in the help of `dispatch`, `envoy` and `legion` for the command of each operation.

- It looks in `legion config reference` for the setting of a program's configuration file, and in the daemon's database for the table of the ends of turns.
  It reads that database with `psql` in the daemon's own pod, as the daemon's account and read-only.

- It reads the `type` of the project's own role from `.legion/roles/NAME.md` in the repository on GitHub.
  The daemon gives such a role the program of Legion's role of that type: the planner's for `planning`, the implementer's for `implementation`, the tester's for `testing` and the reviewer's for `review`.
  For another type, `whole-issue` ends as `UNKNOWN`.

The names of the commands are in the script's function `needs`, one line for each operation.
When a command gets another name, change it there.

## The cases

|Case|What the script does|What it judges|
|---|---|---|
|`whole-issue`|It asks the daemon about each role, and works one issue to its merge. By message, it asks the architect to accept, to change the plan and to stop one task, and the controller to pause, resume, compact and restart|Each role ran on the program. The agent whose session sent the report of a task has the task's whole text in its conversation, and ran `dispatch report` after that text and before the text of any other task. The pull request is merged, each operation has its effect, and the agent used the command for it|
|`envoy`|It asks the implementer to find the architect, to write to it, to claim its role, to read its inbox and to follow a topic. Its role is the one that Legion gave it, because Envoy refuses it any other. The architect writes to the role and to the topic|The architect's conversation has the message, as one of the implementer and not as a notice of Dispatch. The implementer has those to its role and its topic, and each command of the architect that sent one has that role or topic as its destination, which is the first word after the command's own name. If one went another way, the operation is `UNKNOWN`|
|`questions`|It has the agent start a subagent, compacts it, and tries to turn the plan mode on|No model request before the compaction, after it or of the subagent has the question tool, the implementer itself asked in Dispatch, and the launcher refuses the plan mode with the answer that is for that alone|
|`same-conversation`|It tells the agent a word, stops it and starts it again, and has the controller compact it|The conversation is the same, and the agent gives the word each time without a tool|
|`model-errors`|The model answers 529 until the last try, three times: plainly, with the daemon down for one try, and with a new pod between two tries. Then it answers 429, and then 401|The gateway has an answer 529 to the same agent for each try, each try names that status as its reason, the number of tries is the same in the three runs, the architect is told once each time with the error (a second message that names neither the error nor the agent is not seen), and both refusals have their reason in the daemon's record: 429 from the provider, and the failed authentication from the adapter|
|`model-and-cost`|It has the implementer end a few turns|The daemon has each completed turn of the implementer's conversation, with the model of the configuration and a cost, and the gateway has a request with that model in the time of the turn|
|`missing-capability`|It takes one entry after another out of the program's configuration file|The program does not start, and the error names the entry. Without `session/load`, the architect does not start|
|`role-mail`|`moved`: it gives the implementer a new conversation, while another session claims its role each second without force. `dead`: it ends the implementer's pod from outside, so that nobody stops its session at Envoy, has Legion give it a new conversation, and writes to its role as soon as that conversation is there. `moved` and `dead` share one issue when both run. The other runs are those of the test `TestRoleMail`|`moved`: the implementer's newest session has the role at the end. The other session never got it, and at least one of its claims came after the old `envoy-agent` ended and before the new session had the role. `dead`: the daemon saw the pod end from outside, the old session was still registered at Envoy when the message was sent, and the message is in the new conversation at most 120 seconds after it was sent. For up to 300 seconds Envoy takes the dead session for a live one, and a message that comes only after that does not count. Each test ran to its end and passed|
|`fourth-program`|It asks the daemon about the program with its one new file and without it, and a person watches the agent, writes to it and stops a turn. It stops waiting for the implementer when the daemon ends the implementer's claim because the launcher refused its start|The daemon takes the program with the file and refuses it without, its configuration names a file with the same content, no file of ours names the program, the report counts, and the live view shows, writes and stops. A start that the launcher refused fails the case with the launcher's own words; an implementer that is only late stays unknown|

A turn that fails its authentication is refused by the ACP adapter and not by the provider, so the status 401 stands for a refusal of the adapter.
The judge reads the code and the words of the error to see that it was so.

The runs of `role-mail` other than `moved` have the real `envoy-agent`, listener and NATS server, and a stand-in for the launcher (`packages/envoy/internal/beside/rolemail_test.go`).
They need no staging, no program and no settings, only Go:

|Run|What happens|What must hold|
|---|---|---|
|`replaced`|Session B replaces A, and its claim of the role is held back until session C has replaced B and has the role. Another session claims the role each second|The late claim is refused, and C has the role at the end|
|`deferred`|Three messages of the role are open, and the launcher refuses the first for now|The agent sees the first before the third|
|`refused`|The launcher refuses a message for good, and `envoy-agent` is killed before Envoy has the refusal|After the restart, the sender hears of the refusal|
|`window`|16 messages are open, the launcher takes the first and refuses the others for now, and a 17th comes|The agent sees the second before the 17th|
|`later`|The launcher has three messages, the turn fails after it saved the first, and then it refuses the second for now|The agent sees the second before the third|

`TestRoleMailSeesItsFaults` plants two faults, and the same judgement must name each: the old session ends before the new one has its answer, and no message waits for an earlier one.

`whole-issue` stops after its first look when the daemon refuses a role, when the image lacks a command, or when the project does not run each role on the program.
The project must then be configured before the case can show more.

## On a copy of the system

With `STAGING_RUN_TARGET=scratch`, the script works on a copy of the whole system that [`agent-system.ts`](agent-system.md) runs on the same machine.
It reads the namespace and the Deployment of the daemon from the file that `AGENT_SYSTEM` names.
Each address must be one of this machine or of the copy: a Dispatch with an `https` address is refused.

[`model-route.ts`](../lib/model-route.ts) is the program for `AGENT_ROLES_MODEL`.
It stands between the agents and the model, answers the requests of one agent with a status on order, and lists the requests that it saw.
Start it before the copy, and give its address to the copy as the model and to the script as `MODEL_ROUTE_URL`:

```bash
bun scripts/e2e/lib/model-route.ts serve 18999 "$MODEL_GATEWAY_URL" &
export MODEL_ROUTE_URL=http://127.0.0.1:18999 AGENT_ROLES_MODEL=$PWD/scripts/e2e/lib/model-route.ts
bun scripts/e2e/agent-system.ts --binaries DIR --program omp --model "$MODEL_ROUTE_URL" -- \
  scripts/e2e/agent-roles.sh --program omp --case model-errors
```

It knows an agent by the session in its request: `metadata.user_id` of Oh My Pi and Claude Code, the header or the cache key of Codex.
`scripts/e2e/lib/model-route.ts --self-test` checks it without a model.

`missing-capability` and `fourth-program` need a program that a configuration file describes, for example goose.
[`goose-acp.sh`](../agent-roles-programs/goose-acp.sh) puts its pinned binary into a directory,
and [`goose-acp.yaml`](../agent-roles-programs/goose-acp.yaml) is its configuration file.
`--over` lays both into each pod of the copy, the daemon's too.
A piece of the settings names the file and runs the implementer on the program,
and `--mail listener` gives the pods `NATS_AUTH: broker`, which such a program needs:

```bash
goose=$(scripts/e2e/agent-roles-programs/goose-acp.sh "$(mktemp -d)")
printf 'agent_programs:\n  goose_acp: /etc/legion-programs/goose-acp.yaml\nworker_backends:\n  implementer: goose_acp\n' >goose_acp.settings.yaml
bun scripts/e2e/agent-system.ts --binaries DIR --program omp --mail listener --settings goose_acp.settings.yaml \
  --over /usr/local/bin/goose-acp="$goose" \
  --over /etc/legion-programs/goose-acp.yaml=scripts/e2e/agent-roles-programs/goose-acp.yaml -- \
  env AGENT_ROLES_FILE=/etc/legion-programs/goose-acp.yaml AGENT_ROLES_AGENT_NAME=goose \
  scripts/e2e/agent-roles.sh --program goose_acp
```

The program has the name `goose_acp`, because the word `goose` alone stands by chance in programs of ours in `/opt/legion`,
for example in `git instaweb`, which can start the web server mongoose.
A name of `agent_programs` has only small letters, digits and `_`.

## What it changes on staging

Before it changes anything, the script compares the configuration of the daemon with the `STAGING_RUN_*` settings.
When the daemon reaches that Dispatch at another address, for example inside the cluster, `AGENT_ROLES_DISPATCH_URL` names it.
The script goes on only if the daemon works for that Dispatch and for that project alone, the Dispatch has an address of staging, and the repository is staging's test repository.
Else it ends as `UNKNOWN`, so a wrong `AGENT_ROLES_DAEMON` pauses or stops no other daemon.

`whole-issue` pauses the project for a moment, and resumes it at the end if the controller did not.
When the case breaks off after the order to pause, it resumes the project at once if it is paused.
Then it waits up to 15 minutes for the controller to end that turn, because the pause can come later than the break, and looks again.
End the script with `Ctrl-C`, which no further case follows.
`kill` on its process ID lets the running case go on to its own end.
`Ctrl-C` and the limit of `timeout` reach the running case too.
Then the end takes at most about 3 minutes: each wait is at most 1 minute, each call 30 seconds, and the last reading of the issue is left out.
Give `timeout` a `--kill-after` of 240 seconds or more, or the project can stay paused.
`model-errors` scales the daemon's Deployment to zero for the time of one try, and deletes the pod of its own issue.
It puts both the daemon and the model route back, also when it breaks off.
So these two cases need a time in which nobody else uses the project.

Each case stops and cleans up its own issue.
A line with `AFTER THE RUN` names what could not be put back, and the case is then `UNKNOWN`.

## Results

Each case keeps what it read in `DIR/CASE/evidence.json`, and the judge reads that file alone.

The script exits 0 when each case holds, and 1 when one does not.
It exits 2 when something could not be read or cannot run yet, and each line with `UNKNOWN` names it.
A refusal of the daemon is a fault only when the image has the program and the commands that the role needs; else it is `UNKNOWN`, with what is missing.
A case that looked at nothing is `UNKNOWN`.

`scripts/e2e/agent-roles.sh --self-test` gives the judge of each case good records, records with one fault and records with one gap, and needs no cluster.
It also checks the script's own steps: which commands count, whose report counts, which daemon is the one of staging, and that the end of a run puts everything back.
Each run starts with the same check.

Two of these records are the controls:

- The lists that bind roles to programs are back, so the daemon refuses the architect on Claude Code and on Codex.
  The case `whole-issue` fails.

- A new conversation stands in the place of the old one after the restart, so the agent does not know the word.
  The case `same-conversation` fails.

## A new case

A case is three functions with its name, with `_` for `-`: `drive_NAME` records what it reads with `keep`, `judge_NAME` names each fault and each gap, and `records_NAME` gives the self-test its records.
`--case NAME` runs it as soon as they exist.
The self-test refuses a case that has no record for one of the three ends.
