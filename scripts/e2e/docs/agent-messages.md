# agent-messages.sh

The script shows that a message reaches a real agent once, also when the pod's connection to the NATS hub is cut, when Envoy's program beside the agent (`envoy-agent`) is killed, when a request to the model fails or waits, when a person stops the turn, and when no agent program runs.
It judges the implementer's own conversation, the faults that `agent-staging.ts` put in and the times that the run noted, and never what an agent answers in words.

Call it as `scripts/e2e/agent-messages.sh --program omp|claude-code --case CASE --spec-file FILE --run-dir DIR`, with the settings of `staging-run.ts`, which makes and cleans up the issue.
It can read only the conversations of Oh My Pi (`omp`) and Claude Code (`claude-code`), so a run with any other program exits 2.
The issue texts are in `scripts/e2e/agent-messages-texts/`, and `scripts/e2e/agent-messages.runs` has each case with its text.
In `message.md` the implementer runs eight commands of 100 seconds, each with its own number, because Oh My Pi stops an agent after five equal calls in a row.

Each message is a comment of the run's account on the issue (`agent-staging.ts do ISSUE say`), with a word that only this run knows, except in `turn-cancelled`.
Each case ends with the message once in the conversation and an answer or a call of the model after it.

|Case|What happens|What must hold beside that|
|---|---|---|
|`cut-before`|During a command of 100 seconds the message is written, and the pod's connections to the NATS hub are cut at once for 30 seconds; the cut ends before the command and before the conversation has the message|Nothing more|
|`cut-after`|The message is written during such a command, the cut starts 5 seconds later and stands until the conversation has the message; then the run watches for three minutes, in which Envoy's listener sends the unconfirmed message again after 60 seconds|The message stays single|
|`envoy-agent-killed`|`envoy-agent` is killed 5 seconds after the message was written during such a command; a second message follows once the first one is in the conversation, or after 15 minutes|The second message is in the conversation once too, with an act of the model after it, so `envoy-agent` came back|
|`model-error`|During such a command the next request to the model from the pod is held for 40 seconds and then refused with status 400; the message is written while that request waits|The request fails after the message was written, and after both the model gives a good answer or a call|
|`model-error-body`|The first request to the model that holds the message is refused with status 529, which a new try can clear|A good answer or a call comes after the message and after that refusal|
|`model-error-refused`|Each request to the model that holds the message is refused with status 400, which no new try clears, until the agent has failed; the run then ends the fault and starts it again with `agent-staging.ts do ISSUE retry CLAIM`, as an operator does|The conversation of the failed agent has the message once; the architect is told once that the agent failed; after the restart the conversation still has the message once, the first request to the model after the restart holds it as often as the refused ones did, and the model acts after it|
|`after-last-request`|After its report, the implementer runs `echo last-$((40+2))` as its last command; the request to the model that holds `last-42` waits 60 seconds, and the message is written in that time|The delayed request is answered without a call, the message comes after that answer, once, and the model acts after it: one new turn carries it|
|`turn-cancelled`|A person writes the message in Dispatch's live view during such a command and stops the turn 5 seconds later; 90 seconds later the person writes a second message|The model did not act after the stop before the second message, and both messages are in the conversation once, with an act of the model after them|
|`not-running`|The pod of the issue is ended during such a command, and the message is written as soon as the agent program is gone|A new pod runs the agent, and its conversation has the message once|

A result is UNKNOWN when the fault met nothing (`met` of `agent-staging.ts` counts 0), or when the message was in the conversation too early: before the end of the cut in `cut-before`, before the cut in `cut-after`, before the kill in `envoy-agent-killed`, before the answer of the delayed request in `after-last-request`.
It is UNKNOWN too when the case did not come about: the command of 100 seconds ended before the cut did, the conversation did not have the message when the cut ended in `cut-after`, no request to the model failed after the message was written, the delayed request was answered with a call or ended before the message was written, the model acted on the message before the stop, or an agent program ran again, or the pod stayed, when the message was written in `not-running`. Whether an agent program ran again comes from a reading of the pod taken directly before the message is written: the new pod is there within seconds, so a reading after the writing would count an agent that started after it.
In `model-error-refused` it is UNKNOWN when the agent did not fail or did not start again, or when nobody could read the architect's conversation.

`model-error-body` and `model-error-refused` refuse and count only requests in which the message comes after the text of the implementer's task, because the architect runs in the same pod and can read the message in Dispatch.

In `turn-cancelled`, the person writes through `agent-view-person.ts`.
`AGENT_VIEW_DISPATCH_URL` is the address of Dispatch, and `STAGING_RUN_DISPATCH_URL` when it is not set.
`AGENT_VIEW_TOKEN_FILE` names a file with the person's personal token.
On a copy of the whole system (`STAGING_RUN_TARGET=scratch`), where Dispatch takes the person from the header `X-Dispatch-User`, the script asks Dispatch for a token of `STAGING_RUN_PERSON` when that setting is not there, and writes it to no file.
A message that the view did not show within its minute counts as written.

The run ends its fault and its cut also when it breaks off.
The cases hold for one issue each and can run side by side.

## What a run does not show

- The run does not see whether `envoy-agent` had the message when it was killed, or whether the hub cut met the message before or after `envoy-agent` had it.
  It writes the message 5 seconds before the kill and before the cut of `cut-after`, so that `envoy-agent` has it at most times.

- `envoy-agent` hands a message to the launcher within milliseconds.
  An `envoy-agent` that confirms a message to the listener before the conversation has it loses the message only when it ends between that confirmation and the handover, so `envoy-agent-killed` sees such a fault only when the gap is longer than the 5 seconds before the kill.

- `cut-after` does not see whether the listener sent the message again; it sees only that the message is single three minutes after the cut.

- In `model-error`, the run writes the message when `met` shows that a request waits, so the message is written at most 40 seconds after that request began, and a slow reading can miss that time.
  `after-last-request` has the same limit with its 60 seconds.
  Claude Code can send a refused request again by itself and write no `API Error:` into the conversation.
  The run then takes the end of the 40 seconds as the time of the failure.

- A conversation shows that the message stood in it before the model went on.
  It does not show the request to the model itself, which only `model-error-refused` counts.

- `model-error-refused` does not show who starts a failed agent again, because the run does it.

## Controls

Two faults of the product make the judge fail, and only a build with a patch of `packages/envoy/internal/beside/` has them:

- The program confirms each message to the listener when it takes it, and hands it to the conversation 60 seconds later.
  `envoy-agent-killed` must then exit 1 with `the message is not in the conversation`.

- The program gives each message a new name each time it takes it, and no key, so the launcher cannot know it again.
  `cut-after` and `envoy-agent-killed` must then exit 1 with `the message is 2 times in the conversation`.

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts), and [its guide](agent-staging.md) says what it needs.

## Results

The script exits 0 when the case holds, 1 when it does not and 2 when the run did not show it.
`scripts/e2e/agent-messages.sh --self-test` gives the judge a good run of each case and one run for each fault that it must name.
Each run of a case starts with the same check.
