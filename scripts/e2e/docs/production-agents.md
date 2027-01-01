# production-agents.py

`production-agents.py` answers two questions about a deployment with six projects, each with its own daemon: which agents were stopped, and which way each role runs.
It reads the daemons' logs in Google Cloud Logging, their settings with `kubectl`, and the steps of issues with `dispatch`, and it changes nothing.
The Google Cloud project that holds the logs, the cluster, the namespace and the names of the six projects are arguments.

## Which agents were stopped

`production-agents.py stops --logs <google project> --cluster <cluster> --namespace <namespace> --save <new directory> <name> …` reads the seven days before now.
`--until` chooses seven other days, and `--days` fewer, which are only for `--watch`.
Where the agents of a project run in another cluster than its daemon, its name is `<name>=<cluster>`.
It fails when an agent was stopped because of a count of messages, or when the controller, the daemon or a failure ended a turn.
A turn can end because a person or Dispatch stopped the agent, or because its pod ended.
Where the program itself was lost in a turn, the daemon writes only that the process died, so the result is UNKNOWN until somebody finds the cause.
Each stop is in the file `<name>-stopped.txt`, with its cause and what the agent did in the ten minutes before.
The report repeats those that break a rule, those that the log does not explain, and those after which the agent stayed stopped.
For these it also reads the tool calls in the log of the agent's pod, and it prints UNKNOWN when neither log says what the agent did.
For an agent that failed it also prints UNKNOWN when the logs do not show that its last turn had ended.
For the others it gives only the turns that the daemon wrote, also where there are none, because who stopped them is known.

## Which way each role runs

`production-agents.py projects --context <kubectl context> …`, with the same arguments, prints the version and the `acp_roles` of each daemon.
For each role it prints the newest agent that had a turn, its program as the setting names it, its first and last turn in these days, and a report that Dispatch accepted.
It fails when a role is not in `acp_roles`, when the newest agent of a role ran the older way, or when a role had work and no accepted report.
It lists the roles without work by name.
The report can be of each agent of the role that had a turn in these days, also of one whose start the logs no longer hold.
A report whose whole text is one ID is taken for the older form, and it does not count for a role on the new way.
Where the agents of a project run in another cluster than its daemon, its name is `<name>=<context>`.

It also prints how many pods of the agents run from which release of Legion.
A project's own worker image has labels that say from which image of Legion it was built, and the script reads the release from that image.
A pod cannot run an agent the new way if its launcher does not send the agents' reports to Dispatch itself, or if its image has no `dispatch task start`, by which such an agent gets its task.
The agents in such a pod keep the older way until the pod is replaced, while the same role moves in the project's other pods.
So before a role moves, give `--sends-reports` the first release whose launcher has `dispatchTaskStart` in its first message to the daemon; each such launcher also sends the reports itself.
The script then prints for each project how many pods are older.
That release is the first `legion-v…` tag for which this command prints a count:

```sh
git grep -c dispatchTaskStart <tag> -- packages/daemon/internal/shimwire
```

## The result of both

Both print PASS only for six projects and at least seven days, and, for `stops`, when agents of each project worked each day, every role was in `acp_roles` at each start of the daemon and no agent ran the older way in these days.
The script does not know which six projects a deployment has.
So its last line names those that it read, and a PASS is the result only after somebody compared these names with the deployment's six.
With `--watch` they look at one project, some roles or a shorter time, and a good result is then WATCHED, with exit 0.
WATCHED says that nothing bad was seen so far, and it is not the result for the six projects.

Both print UNKNOWN, with exit 2, when they could not see everything, and they print each reason.
Some reasons are: a page of the log did not come, one of the looks at the log in each six hours found no line, an agent started again and no line tells how it ended before, or the log does not say who ended a turn.
An order of a person or the controller explains an end only when the agent did not start between the two.
A person who stops a turn in the agent's own window leaves no name in the log, so such a stop is also UNKNOWN.

Both save their report in the new directory, because the logs are deleted after some weeks.
Beside it, `stops` saves each log line that it judged, and `projects` the agent, the turns and the report that it chose for each role.

## Controls

`production-agents.py saved --want <claim>@<time> … <file> …` shows that the query finds a stop because of a count of messages, for a project in which `stops` finds none.
It reads log lines that somebody saved, as JSON lines or in a code block of a Markdown file, and must find each stop that `--want` names.
If it misses one it prints UNKNOWN.

`production-agents.py --self-test` needs no login.
It judges good cases and one case for each fault, and it checks that the daemon's source still writes the log texts that the script looks for.
It cannot check the texts of older releases, which are no longer in the source.
