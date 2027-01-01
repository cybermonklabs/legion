# agent-restart.sh

The script shows on staging that Legion notices by itself when an agent is stuck.
It judges what the store refused, what happened to the pod or to the call and which notices the daemon wrote, and never what an agent answers.

Call it as `scripts/e2e/agent-restart.sh --program NAME --case save-failure|frozen-pod|hung-call --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
`FILE` asks for work that keeps the implementer busy for at least 15 minutes, and for `frozen-pod` at least 45 minutes with one command of 10 minutes at its start.

In the case `save-failure`, the store that keeps the agent's conversation outside its pod refuses each write while the agent works.
It does so for 30 seconds, and nobody may be told of that.
It then does so for 3 minutes.
Within 2 minutes after the first refusal, the architect of the issue must get one notice that names the agent and gives the word of the store.
No second notice may come, and nobody else may be told.

The case `frozen-pod` has one run for each way in which a pod stops answering, and one for each way in which it only seems to.
Each run has an issue of its own, and `--run RUN` does that run alone; the head of the script lists them.
In the runs `paused` and `sandbox` the daemon must end the pod within 30 seconds after Kubernetes marks its launcher as not ready.
No agent may start in a new pod before the old one is gone.
In `paused` the agent then goes on with the same task in the same conversation, and nobody is told.
In `sandbox` the old pod cannot go, and the project's controller must get one notice that names the node.
The daemon starts nothing of that issue afterwards.
In the other runs the pod must stay, and nobody may be told.

The case `hung-call` has one run for each call that never ends and one for each call that only takes long.
Each run has an issue of its own, and `--run RUN` does that run alone; the head of the script lists them.
It needs a deployment with `tool_call_limit_seconds: 120`, `model_call_limit_seconds: 240` and `wait_call_limit_seconds: 480`, and says UNKNOWN with other limits.
A call that never ends must be cancelled within a minute after its limit.
One new turn in the same conversation must name it, and the agent goes on with the same task.
The architect of the issue must get one notice about the call of a worker, and none about its own.
A call that only takes long must get its answer, and nobody may be told.

`AGENT_RESTART_FAULT` is an absolute executable of the staging environment.
It starts and ends the fault for one issue, and it reads what happened and who was told; the head of the script has its calls.

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case, for example because the agent wrote nothing while the store refused writes.
`scripts/e2e/agent-restart.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run starts with the same check.
