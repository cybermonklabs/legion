# harness-acp-clients.sh

- `harness-acp-clients.sh`

  drives stock ACP terminal clients against ACP agents, each pair in a tmux server of its own, with `legion-harness tap` between client and agent, and scores each pair from the tap's log and the pane

```sh
bash scripts/e2e/harness-acp-clients.sh --client nori,acp-tui --agent legion,legion-split --out <dir>     # → <dir>/matrix.json, matrix.md, ranking.json; exit 0
bash scripts/e2e/harness-acp-clients.sh --client nori --agent legion,legion-split --expect scripts/e2e/lib/acp-clients/expected/nori.json --out <dir>     # → exit 0, or exit 1 with each difference
bash scripts/e2e/harness-acp-clients.sh --rescore --out <dir> [--expect FILE]     # → scores <dir> again with this scorer
```

The clients are `nori` (Nori CLI 0.34.0), `acp-tui` (0.12.0) and `acpx` (0.27.1, a headless control).
Each has one adapter file in `scripts/e2e/lib/acp-clients/`, which installs the pinned release into `~/.cache/legion-acp-clients` on first use.
`ACP_KIT_OFFLINE=1` refuses an install and uses only what the cache holds.
Nori downloads from its GitHub release and checks a pinned SHA-256; acp-tui needs `bun` and `npm`.

The agents are `legion` (`legion-harness run --stdio`), `legion-split` (`legion-harness gateway --stdio` with a driver and an executor beside it), `sdk-example`, `omp`, `claude` and `broken`.
The two legion agents share one private PostgreSQL cluster and one mock model for the run.
PostgreSQL must be version 18 or later; `ACP_KIT_PG_BIN` names its `bin` directory, else the kit takes the newest `/usr/lib/postgresql/*/bin`.
`ACP_KIT_HARNESS_LEGION` names a built `legion-harness` with `legion-toolwrap` beside it, as in a release archive.
`ACP_KIT_MOCKMODEL` names a built `mockmodel` (`packages/daemon/internal/agentsession/e2e/mockmodel`).
When either is unset, the kit builds it into `<dir>/bin` with `go`.
The mock model answers from `scripts/e2e/lib/acp-clients/mock-scenario.json`, or from `ACP_KIT_MOCK_SCENARIO`.
`ACP_KIT_ACTOR` sets the stdio actor; the default is `person:terminal-kit@example.com`.

`--definitions DIR` names the agent definitions the legion agents run.
The default is the test fixtures in `packages/daemon/internal/agentsession/agentdef/testdata/agents`.
For the dev-box run, give `~/.dotfiles/omp/agents`.
`--default-agent NAME` names the definition that a session with no agent runs, `DIR/NAME.md`; the default is `sol`.
The kit refuses a directory or a name it cannot find, with exit 2.
The model table sends each model and role that the definitions name to the mock model.
A model that does not parse gets no entry, so the harness refuses it itself.

Each pair runs these steps.
S1 opens a session and S2 asks for one word.
S3 sends a second message during a running shell tool, and S4 cancels a running tool.
S6 quits the client, restarts the harness, and reopens the S2 session through the client's own path.
In `legion` the harness is the client's agent process, as main ships it: quitting the client ends it, and the reopen starts a new one.
S6 records the old and new process ids, and that the old ones exited.
In `legion-split` the kit also stops the driver and the executor and starts new ones, and records their old and new process ids in `restart.json`.
A failed restart ends the pair.
S6 then asks for `again-<nonce>` in that session.
S7 reopens a 200 MiB history that `ACP_KIT_HISTORYFIXTURE` writes, only through a client's resume flag, and only when that variable is set.
S8 kills the client during a running tool, reopens the session and continues it.
S9 asks for a tool call whose input the mock model streams in two parts, then for one whose stream breaks off inside the input.
S5 runs two more sessions with frames from `scripts/e2e/lib/acp-clients/inject/` sent to the client after the first answer.

`scripts/e2e/lib/acp-clients/score.jq`, with `score-defs.jq` and `score-legion.jq`, writes one row per item.
An item with nothing to read is `UNKNOWN` and says what it could not read.
An item is `NA` only where its step does not apply to that agent by design.

| Item | Passes when |
| --- | --- |
| C1 | The client sends `initialize` and `session/new`, `session/new` has a result, and the agent wrote no malformed line. |
| C2 | `session/new` names the kit's work directory. |
| C3 | One submit makes one `session/prompt`. |
| C4 | The reply holds the prompt's `ok-<nonce>`, and the pane shows it. |
| C5 | A message during a turn steers it or joins it. |
| C6 | Cancel reaches the agent and ends the turn as `cancelled`. |
| C7 | The client still sends prompts after injected Legion frames. |
| C8 | The reopened client loads the S2 session after the restart, with no `session/list` during the reopen. |
| C9 | The reopened session shows the S2 reply with its `ok-<nonce>`. |
| C10 | The client answers no agent notification with an error whose id is null. |
| C11 | Each quit ends the client, and the agent exits within 5 s with an `exit` record. |
| C12 | S7 loads the large history from a checkpoint; `observed` holds the seconds from the `session/load` request in the tap to the idle pattern. |
| C13 | After C8's reopen, the same session answers `again-<nonce>` and the pane shows it. |
| C14 | `session/list` lists the session as open, and the catalog probe too. |
| C15 | The killed tool call ends as `ok` in `legion-split`, or `may_have_run` in `legion`. |
| C16 | The shell tool shows as running. |
| C17 | After the crash the interrupted turn is settled and the session continues. |
| C18 | `_dev.theorem.legion/state` of the S2 session names the default agent, `DIR/NAME.md` as its origin and that file's digest. |
| C19 | Each drafted tool call is one entry that updates in place, the committed call comes as a `tool_call_update`, the draft that breaks off shows as failed, and the client reports no error. |

A C18 result other than `PASS` fails the pair, so the kit exits 1 even without `--expect`.
`--expect FILE` compares the matrix with a subset of rows, and each difference makes the kit exit 1.
The files in `scripts/e2e/lib/acp-clients/expected/` hold the rows of `nori` and `acp-tui` against both legion agents.
They leave out C12, since CI does not build the history fixture.
C14 needs `session/list` from E3; until main has it, C14 fails and the kit exits 1 with `--expect`.
C19 is `NA` while the gateway sends no draft tool input, and both expected files say `NA` for now.
The pull request that adds draft tool input (#23238) runs this kit, scores C19 `PASS` against the expected `NA` and fails, so that pull request, or the kit if it merges second, changes C19 to `PASS` in both files.
A C19 failure prints the client, its version and the lines the pane showed.

These controls show that the kit can fail.
Change one `"PASS"` in `expected/nori.json` to `"FAIL"`: the kit exits 1.
Give `sol.md` in the fixture definitions the model `openai-codex/`: the definition no longer parses, C18 fails and the kit exits 1.
Set `ACP_KIT_CLIENT_DEFINITIONS` to a copy of the fixture directory: only the harness that the client starts reads it, C18 fails on the origin and the kit exits 1.
Set `ACP_KIT_NO_DEFAULT_AGENT=1`: the client's harness starts with no default agent, the gateway refuses the client's `session/new`, C1 records the refusal and fails, and the kit exits 1.

The workflow `.github/workflows/harness-acp-clients.yaml` runs the kit for `nori` and `acp-tui` against `legion` and `legion-split` with each client's expect file.
Its `paths` decide which pull requests start it, and `gh workflow run harness-acp-clients.yaml --ref <branch>` starts it by hand.
It uploads the matrix, the pane captures and the tap logs as the artifact `acp-client-kit-<client>`, also when the kit fails.
It is not a required check.
