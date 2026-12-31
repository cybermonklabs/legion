# agent-view.sh

- `agent-view.sh --program <claude|codex|omp> --case <case>`

  what an agent sees and does when a real agent program runs behind its real ACP adapter with a real model, through the launcher's runner (`packages/daemon/internal/agentrun`), without a daemon and without Dispatch (INFRA-8609).
  With no `--case`, or a case it does not know, it exits 2 and names the cases; a case with no test for the program exits 2 too.
  `--case own-turns --program codex` runs `TestOwnTurnsOnCodex`: a background command and a background subagent each end while the agent is idle and in a later turn, and a command ends after a person stopped the turn that started it.
  A stop that finds no turn changes nothing.
  The agent gets each result once, which it shows by writing the command's output into a file.
  A subagent that such a stop ended starts no turn, and the agent knows at its next message that it does not run.
  One case runs with a model that has the first version of Codex's subagents by itself, and shows that its subagent runs the second.
  `--case own-turns --program claude` runs `TestOwnTurnsOnClaudeCode`: the same for Claude Code, which starts the turn with the result itself.
  A stop ends neither its background commands nor its background subagents.
  The daemon sees each such turn.
  `--case message-ids` runs `TestMessageIDsOnCodex` or `TestMessageIDsOnClaudeCode`: the program's saved conversation has each message in one row, under the ID that the launcher gave it.
  Messages come as prompts, with the same words, with a large picture, while a tool runs, while the model writes, and just before a death.
  The IDs are still there after a compaction and after a death, and a message that comes again starts no turn.
  A message that the model did not read before the death gets its turn, also when a person orders a compaction first.
  Run it for both programs before a version of an adapter, of `.claude-code-pin` or of `.codex-pin` moves, and after a change of `change-acp-adapter.sh`: no program promises to keep the ID.
  It fails when the program, or the adapter of Claude Code, has another version than the image.

  Each case needs `LEGION_TEST_CODEX_ACP` or `LEGION_TEST_CLAUDE_ACP`, the directory of an install of `@agentclientprotocol/codex-acp` or `@agentclientprotocol/claude-agent-acp` that `packages/daemon/docker/change-acp-adapter.sh` changed;
  `LEGION_TEST_MODEL_URL`, a model gateway that speaks the APIs of OpenAI and Anthropic under `/v1`;
  and `LEGION_TEST_MODEL_TOKEN_FILE`, the file of its bearer token.
  `LEGION_TEST_MODEL_ROUTE` is what the gateway puts before the name of a model of OpenAI, `openai` when it is empty.
  `LEGION_TEST_CODEX` or `LEGION_TEST_CLAUDE` is the program, the one of that install when it is empty; `message-ids` cannot do without it.
  Our image has the Codex of `.codex-pin`, which can differ from the one of the install, so run `own-turns` with both; `packages/daemon/docker/install-codex.sh` installs the version of the pin.
  A skip or a test that did not run is a failure.
