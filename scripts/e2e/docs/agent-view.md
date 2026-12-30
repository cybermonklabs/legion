# agent-view.sh

- `agent-view.sh --program <claude|codex|omp> --case <case>`

  what an agent sees and does when a real agent program runs behind its real ACP adapter with a real model, through the launcher's runner (`packages/daemon/internal/agentrun`), without a daemon and without Dispatch (INFRA-8609).
  With no `--case`, or a case it does not know, it exits 2 and names the cases; a case with no test for the program exits 2 too.
  `--case own-turns --program codex` runs `TestOwnTurnsOnCodex`: a background command, a background subagent, a command that ends in a later turn and a command that ends after a person's stop each end after the turn that started them, and the agent gets a turn with the result, which it shows by writing the command's output into a file.
  It needs `LEGION_TEST_CODEX_ACP`, the directory of an install of `@agentclientprotocol/codex-acp`, `LEGION_TEST_MODEL_URL`, a model gateway that speaks OpenAI's responses API under `/v1`, and `LEGION_TEST_MODEL_TOKEN_FILE`, the file of its bearer token; `LEGION_TEST_MODEL` chooses the model.
  A skip or a test that did not run is a failure.
