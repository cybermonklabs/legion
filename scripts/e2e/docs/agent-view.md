# agent-view.sh

- `agent-view.sh --program <claude|codex|omp> --case <case>`

  what an agent sees and does when a real agent program runs behind its real ACP adapter, through the launcher's runner (`packages/daemon/internal/agentrun`), without a daemon and without Dispatch (INFRA-8609).
  With no `--case`, or a case it does not know, it exits 2 and names the cases; a case with no test for the program exits 2 too.
  `--case own-turns --program codex` runs `TestOwnTurnsOnCodex`: a background command and a background subagent each end while the agent is idle and in a later turn, and a command ends after a person stopped the turn that started it.
  The agent gets each result once, which it shows by writing the command's output into a file.
  A subagent that such a stop ended starts no turn, and the agent knows at its next message that it does not run.
  One case runs with a model that has the first version of Codex's subagents by itself, and shows that its subagent runs the second.
  `own-turns` needs `LEGION_TEST_CODEX_ACP`, the directory of an install of `@agentclientprotocol/codex-acp`, `LEGION_TEST_MODEL_URL`, a model gateway that speaks OpenAI's responses API under `/v1`, and `LEGION_TEST_MODEL_TOKEN_FILE`, the file of its bearer token; `LEGION_TEST_MODEL_ROUTE` is what the gateway puts before the name of a model, `openai` when it is empty.
  `LEGION_TEST_CODEX` is the program of Codex, the one of that install when it is empty.
  `--case role-text` runs `TestAChangedRoleTextReachesARunningConversation` on each of the three programs: a release changes the text of a role, and the next start of the agent goes on in the same conversation.
  The model must get the new text and no older one, at once and after a compaction.
  The model is a stand-in that keeps each request, so the case needs no gateway: `LEGION_TEST_CODEX_ACP` for Codex, and for Claude Code `LEGION_TEST_CLAUDE_ACP`, the directory of an install of `@agentclientprotocol/claude-agent-acp`.
  `LEGION_TEST_CLAUDE` is the program of Claude Code, the one of that install when it is empty.
  Oh My Pi speaks ACP itself: `LEGION_TEST_OMP` is its program, and `LEGION_TEST_PG_DSN` a PostgreSQL server where the case makes a database for its conversations, as a pod keeps them.
  Our image has the version of `.codex-pin`, which can differ from the one of the install, so run the case with both; `packages/daemon/docker/install-codex.sh` installs the version of the pin.
  A skip or a test that did not run is a failure.
