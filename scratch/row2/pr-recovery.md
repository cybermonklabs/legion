## Outcome

`agent-recovery.sh` shows what an agent of Legion v2 does after its pod lost its disk, and after its launcher started again with the disk still there.

## Why

INFRA-8609 promises that an agent goes on with its task after such a loss, and that it is told when work that it had not pushed is gone. No script showed either with a real agent.

## Change

- `lost-disk`: the agent makes a commit, does not push it and runs a command. Then its pod and its disk go away. The first message to the model in the new pod must say that the workspace is new and that the commits are gone. The agent must go on with the same task in the same conversation.
- `kept-disk`: the launcher is killed and starts again in the same pod. The first message to the model must not speak of a new workspace.
- `suspended-pod`: the script says that the project's runtime suspends no pod, and exits 3. That answer is settled for the runtimes of today.
- `agent-staging.ts read ISSUE commit SHA` says whether a repository on the disk of the issue's pod has a commit.
- After a run that held, the script plants the fault of the case into the readings of that run, and the judge must name it.

## Who it reaches

The runs of INFRA-8609 alone. No product code changes. The new reading adds a word to `agent-staging.ts`, and the other readings stay as they are.

## Proven by

- `bash scripts/e2e/agent-recovery.sh --self-test` and `bun scripts/e2e/agent-staging.ts --self-test` print `ok self-test`. The first judges a good run and one run for each fault of each case.
- `shellcheck` 0.11.0 finds nothing in the script.

## Not proven

- No run has gone through a whole system yet. The first ones need the copy of the system with real pods.
- The run with `omp` needs the reader of its conversations from #22074.
- The planted fault changes the readings and not Legion. A build of Legion that leaves the note out is a run of its own.

## Way back

Revert this pull request.
