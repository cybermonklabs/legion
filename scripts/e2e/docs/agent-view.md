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

  For Codex and Claude Code, each case needs `LEGION_TEST_CODEX_ACP` or `LEGION_TEST_CLAUDE_ACP`, the directory of an install of `@agentclientprotocol/codex-acp` or `@agentclientprotocol/claude-agent-acp` that `packages/daemon/docker/change-acp-adapter.sh` changed;
  `LEGION_TEST_MODEL_URL`, a model gateway that speaks the APIs of OpenAI and Anthropic under `/v1`;
  and `LEGION_TEST_MODEL_TOKEN_FILE`, the file of its bearer token.
  `LEGION_TEST_MODEL_ROUTE` is what the gateway puts before the name of a model of OpenAI, `openai` when it is empty.
  `LEGION_TEST_CODEX` or `LEGION_TEST_CLAUDE` is the program, the one of that install when it is empty; `message-ids` and `background-jobs` cannot do without it.
  `LEGION_TEST_CLAUDE_MODEL` is the model of `background-jobs`, as the gateway names it, `anthropic/claude-haiku-5-5` when it is empty.
  Our image has the Codex of `.codex-pin`, which can differ from the one of the install, so run `own-turns` with both; `packages/daemon/docker/install-codex.sh` installs the version of the pin.
  A skip or a test that did not run is a failure.

- `agent-view.sh --program claude --case background-jobs`

  runs `TestBackgroundJobsOnClaudeCode`: a command and a subagent that the model sends to the background count as jobs that run in the launcher's turn admission (`jobsRunning`) once the turn that started them is over, until they end, and at no row of its record between such an end and Claude Code's next idle, when it has taken the end up, does the gate say that the agent has nothing to do.
  It then kills Claude Code while a command runs in the background, and fails unless the command ran just before the death and was gone after the kill, before the new start, at a time when it could not yet have ended by itself: the test is the child subreaper of what it starts and ends all that a dead program left, as the launcher does before the next start.
  Its record has each message of Claude Code about its tasks and turns, with what the gate said just before it, and each change of what the gate says as it reads it every 20 milliseconds, so a moment shorter than that between two messages can go unseen; for that record the adapter also passes on `task_started` and `task_updated`.
  Run it before a version of the adapter or of `.claude-code-pin` moves: the count rests on Claude Code's `background_tasks_changed`, `task_notification` and `session_state_changed`.
  It needs the variables that the item above names.

- `agent-view.sh --program omp --case own-turns`

  runs `TestOwnTurnsOnOhMyPi`: a background command and a background subagent each end while Oh My Pi is idle, while the model writes, in a later turn and after a stop.
  Oh My Pi starts the turn with the result itself, and the agent gets each result once.
  A result that comes while the model writes goes into that turn.
  After a stop, the end of a job starts no turn, and the agent gets the result with its next message.
  After a death of the program, the agent hears once which jobs still ran.
  It needs `LEGION_TEST_OMP_ACP`, the command that starts it as an ACP agent, with spaces between its words, such as `/usr/local/bin/omp acp`, `LEGION_TEST_PG_DSN`, a PostgreSQL database for its conversations, and `LEGION_TEST_MODEL_URL` and `LEGION_TEST_MODEL_TOKEN_FILE` as above.
