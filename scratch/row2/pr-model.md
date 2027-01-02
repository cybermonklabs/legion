## Outcome

A test of the whole system can give each agent exact steps: `scripts/e2e/lib/scripted-model.ts` stands in for the model, and the real agent program does the rest.

## Why

INFRA-8609 runs about 140 cases, each on a copy of the whole system. Many need an exact act at an exact time, such as a turn that ends without a report. A real model does that only sometimes, costs money and needs a credential.

## Change

- The program speaks Anthropic's messages API and gives each agent the next step of a list in a JSON file. A step is a command, a call of a tool, a last word, or a request that fails.
- A step can wait, repeat, depend on what came last, and use a value from an earlier answer.
- It keeps no state. The place in the list is in the conversation itself, so a run can end the model, the agent or the pod at any moment.
- Each request adds one line to a log, with the agent, its issue, what it heard and the step that it got.

## Who it reaches

Nobody yet. The two copies of the system that INFRA-8609 builds use it. No product code changes.

## Proven by

- `bun test scripts/e2e/lib/scripted-model.test.ts` plays agents of three programs against it: 14 tests pass.
- A real Oh My Pi 18.18.6 walked a list over ACP: a pause, both branches, a skipped step, a subagent with a list of its own, and the next step after a turn that was cancelled.

## Not proven

- Codex needs OpenAI's responses API, which this program does not speak yet.
- Claude Code has not run against it yet.

## Way back

Revert this pull request.
