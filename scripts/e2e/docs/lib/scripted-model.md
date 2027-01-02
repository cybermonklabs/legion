# lib/scripted-model.ts

A model for a test of the whole system: it gives each agent the next step of a list, in place of the real model.
The agent program is the real one, and it runs each command of the list as if its model had asked for it.
So a run has exact steps, costs nothing and needs no credential.

```sh
bun scripts/e2e/lib/scripted-model.ts --listen 127.0.0.1:18777 --steps steps.json --log requests.jsonl
bun scripts/e2e/lib/scripted-model.ts --check steps.json
```

The program speaks Anthropic's messages API at `/v1/messages` and OpenAI's responses API at `/v1/responses`, so point the base URL of the agent program at it: Codex at its `/v1`.
For Codex, a `bash` step becomes the shell tool that the request offers (`exec_command`, `shell` or the local shell), and a `tool` step can name a tool of a server, such as `envoy_whoami`.
Codex in code mode offers no shell tool, only `exec`, which runs JavaScript: a step then becomes an `exec` script that calls the tool, and a `bash` step reads the output of `exec_command` until the command ends.
The `timeout` of the step is how long the script runs before `exec` yields; when it yields, the model calls `wait` on that cell until the script ends, and `save` reads the output that the wait brings.
The tools can come in the request's `tools` or in an `additional_tools` item of its input.
`/v1/responses/compact` answers with the summary and the place in the list.
`--check` says whether the file of steps is well formed, and starts nothing.

## The file of steps

```json
{
  "implementer": [
    {"bash": "git rev-parse HEAD", "save": {"HEAD": "^[0-9a-f]{40}$"}},
    {"bash": "report ${ISSUE} ${HEAD}", "when": "the task", "else": {"bash": "recover ${ISSUE}"}},
    {"say": "done"}
  ],
  "anyone": [{"say": "the subagent is done"}]
}
```

A key is the slot of an agent, such as `tester-2`, or its role, such as `tester`.
The slot counts before the role.
`anyone` is for each agent that has neither, such as a subagent.
The program reads the file again at each request, so a run can change it while the system works.

Each step does exactly one of these:

| Field | What the agent gets |
| --- | --- |
| `bash` | a command for its shell tool, with `timeout` in seconds and `pty` where the step has them |
| `tool` | a call of the tool with that name, with `input` |
| `say` | an answer without a call, which ends the turn |
| `fail` | this HTTP status, at each try, until the file changes |

A step can also have these fields:

| Field | What it does |
| --- | --- |
| `pause` | the seconds before the answer |
| `times` | how many times in a row the step is given |
| `until` | a pattern on the words that came last, which ends the `times` of the step |
| `when` | a pattern on the words that came last: the result of a command or a new message. Without a match the step is skipped, or `else` takes its place. |
| `take` | names with a pattern each, filled from the words that came before the step |
| `save` | names with a pattern each, filled from the result of the step |

A pattern of `take` and `save` gives its first group, or the whole match where it has no group.
`${NAME}` stands for such a value in a later step, and `${ISSUE}` for the key of the agent's issue.
Any other `${NAME}` stays as it is, for the shell.

## What it knows, and where from

The program keeps no state.
It finds the place in the list in the conversation that each request carries: in the IDs of the calls that it gave, and in the mark `[step N]` at the end of what it said.
Where the step came from an `else`, the mark has the number of that branch too, such as `[step 3-1]`.
So a run can end the program, the agent or the pod at any moment, and the agent goes on at the right step.
A conversation that lost its last answer gets that step again, as from a real model.
A call that was cancelled counts as given, so the next step follows it.

The role and the issue come from the title and the role topic in the system prompt that Legion writes, which Codex sends as its instructions or as developer messages of its input.
A side question of an agent program, such as one for a title or for a summary of the conversation, gets a fixed answer and takes no step.
A summary also carries the place in the list and the values, so the agent goes on from there.
That needs the messages themselves in the request: a program that sends them as one text gets a summary without the place, and the list begins again.
A request that offers no tools counts as a side question.

## The log

Each request adds one line to the log:

- `at` is the time, and `from` is the address that asked.

- `slot`, `role` and `issue` say which agent asked, and `conversation` stands for its conversation.

- `messages` is the number of messages in the request, and `heard` has the words that came last.

- `list` and `step` name the step that it gave, and `aside` is true for a side question.

- `wrong` says why no step could be given, for example because the file has no list for this agent, or because the program offers no such tool.
  The agent gets the same words as its answer.
