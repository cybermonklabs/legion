# agent-own-turns.sh

The script shows that an agent that declared a wait for its own background work gets its next turn when that work ends (dispatch://INFRA-8609), on staging or on a copy of the whole system.

Call it as `scripts/e2e/agent-own-turns.sh --program omp|claude-code --case job|subagent --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue, and of `agent-staging.ts`, which reads it.
It cannot read the conversations of Codex, so a run with Codex exits 2.
The issue texts are in `scripts/e2e/agent-own-turns-texts/`, and `scripts/e2e/agent-own-turns.runs` has each run.

The implementer of the issue starts a command of 30 seconds in the background, or a subagent that runs it, declares a wait for it with `dispatch declare-wait --own-job`, and ends its turn.
Only the output of the command holds a random word and the time of its end, so the model cannot guess them.
The script reads the conversation of the implementer and asks for all of this:

- Dispatch took the wait.

- The next message in the conversation comes after the end of the command, and the launcher asks for no report before it.

- It comes within 10 seconds of the time that the command printed.
  In the case `subagent` the limit is 40 seconds, since the model of the subagent still has to answer.

- The agent writes or calls something within 60 seconds of that message, and before another message comes.

- The result comes once, and the agent repeats the word.

The result is UNKNOWN, with exit 2, when the agent declared no wait, waited for the command in the turn that started it, or got another message before the command ended.
`agent-own-turns.sh --self-test` gives the judge each of these faults and needs no deployment; each run does it first.

[`agent-view-cases.md`](agent-view-cases.md) has the same job and subagent without a task, and what a person sees of them.
