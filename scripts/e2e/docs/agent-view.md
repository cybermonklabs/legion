# agent-view.sh

- `agent-view.sh --program <claude|codex|omp> --case <case>`

  what an agent sees and does when a real agent program runs behind its real ACP adapter with a real model, through the launcher's runner (`packages/daemon/internal/agentrun`) (INFRA-8609). `own-turns` and `message-ids` run without a daemon and without Dispatch; the cases in the browser use a running Dispatch.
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

  These two cases need `LEGION_TEST_CODEX_ACP` or `LEGION_TEST_CLAUDE_ACP`, the directory of an install of `@agentclientprotocol/codex-acp` or `@agentclientprotocol/claude-agent-acp` that `packages/daemon/docker/change-acp-adapter.sh` changed;
  `LEGION_TEST_MODEL_URL`, a model gateway that speaks the APIs of OpenAI and Anthropic under `/v1`;
  and `LEGION_TEST_MODEL_TOKEN_FILE`, the file of its bearer token.
  `LEGION_TEST_MODEL_ROUTE` is what the gateway puts before the name of a model of OpenAI, `openai` when it is empty.
  `LEGION_TEST_CODEX` or `LEGION_TEST_CLAUDE` is the program, the one of that install when it is empty; `message-ids` cannot do without it.
  Our image has the Codex of `.codex-pin`, which can differ from the one of the install, so run `own-turns` with both; `packages/daemon/docker/install-codex.sh` installs the version of the pin.
  A skip or a test that did not run is a failure.

  **The cases in the browser** need a Dispatch and an idle agent of the program that Legion runs already.
  Two people open its live view in Chromium, each with an own login:
  - `two-viewers`: both see a turn from its message on, each writes once, and the second message goes into the running turn.
  - `stop`: the second person stops the turn of the first, both see it, and no turn starts by itself after it.
  - `lost-connection`: the second page is without a connection for 30 seconds of a turn, and then shows the same rows as the first.
  - `side-question`: a "BTW" gets its answer, and a later turn does not know it.
  - `shell`: a `!` command runs while the agent is idle and during a turn, starts no turn, and the agent knows both outputs later.
  - `take-back`: the second person takes back a message that the agent works on; the turn stops, and the agent does not know the message any more.
  - `who-may-write`: a token that may only read sends a message, a `!` command and a stop during a turn; each is refused, and the turn goes on.
  - `earlier`: one person loads each earlier part up to the first message; no row stands twice. It needs a conversation with more than one part, else it says UNKNOWN and fails.
  - `hang`: the program is frozen; the page says within a minute that the agent does not answer, and later that it does.

  They need `LEGION_TEST_DISPATCH_PAGE`, the address of Dispatch; `LEGION_TEST_DISPATCH_AGENT`, the agent's session; `LEGION_TEST_FIRST_LOGIN` and `LEGION_TEST_SECOND_LOGIN`, each a file with the cookies of a signed-in person as Playwright's `storageState` saves them; `LEGION_TEST_FIRST_NAME` and `LEGION_TEST_SECOND_NAME`, the names that the page shows for them; and `LEGION_TEST_EVIDENCE`, a directory for the pictures.
  `who-may-write` also needs `LEGION_TEST_READER_TOKEN_FILE`, the file of a read-only token of Dispatch.
  `hang` also needs `LEGION_TEST_FREEZE` and `LEGION_TEST_THAW`, the commands that stop and continue the agent's program.
  `LEGION_TEST_CHROMIUM` is the browser, Playwright's own when it is empty.
