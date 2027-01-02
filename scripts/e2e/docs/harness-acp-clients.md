# harness-acp-clients.sh

- `harness-acp-clients.sh --client NAME[,NAME...] --agent AGENT[,AGENT...] [--out DIR] [--keep] [--expect FILE]`

  measures ACP terminal clients against ACP agents.
  For each pair it starts the client in a tmux server of its own, 140 by 42, with `legion-harness tap` between the client and the agent.
  It types the scenario's prompts and keys, and it scores what the client did from two sources: the tap's log of every line between the two, and the pane after each step.
  Devbox or Legion pod, from the operator's own session

```sh
ACP_KIT_HARNESS_LEGION=./bin/legion-harness scripts/e2e/harness-acp-clients.sh --client acpx --agent sdk-example
OUT=$(mktemp -d); for c in toad nori acp-tui martty acpx; do for a in sdk-example omp claude; do
  ACP_KIT_ANTHROPIC_BASE_URL=<gateway base URL> ACP_KIT_ANTHROPIC_KEY_FILE=<0600 key file> ACP_KIT_CLAUDE_MODEL=<model id> \
    scripts/e2e/harness-acp-clients.sh --client "$c" --agent "$a" --out "$OUT"; done; done
scripts/e2e/harness-acp-clients.sh --rescore --out "$OUT"   # → each pair scored again from its evidence.json, the matrix rebuilt
```

**CI does not run this script.**
It needs tmux, jq, go, curl and npm.
Toad needs uv, which fetches Python 3.14, and acp-tui needs Bun 1.3.14 or later.
It reaches PyPI, npm, GitHub releases and Go's module proxy to install the clients and the agents.

Run one invocation at a time, as the loop above does, and nothing else of the kit beside it.
One invocation runs its pairs one after another.
Pairs run in parallel load the machine, and the load decides items: Nori drops an agent that has not answered `initialize` within 15 s, and Oh My Pi took 7 to 30 s to answer it on a loaded Legion pod.

## Clients

Each client is one adapter, `lib/acp-clients/<name>.sh`, which the kit sources.
An adapter pins one version, and it installs that version once under `${XDG_CACHE_HOME:-$HOME/.cache}/legion-acp-clients/<name>-<version>`.
Its patterns and keys were read from the client's own screen at that version, and each one has a comment that names the pane text it matches.

| Name | Pin | Kind | Install | S6 |
| --- | --- | --- | --- | --- |
| `toad` | `batrachian-toad==0.6.20` | screen | `uv tool install --python 3.14` | its home screen's "Session Resume" picker |
| `nori` | `@noriagentic/cli@0.34.0` | screen | the release's tarball for the platform, which holds the same binary as the npm package; its sha256 is checked | `nori resume`, the picker of its own session store; `nori resume <id>` takes the id of that store, not the agent's |
| `acp-tui` | `acp-tui@0.12.0` | screen | npm, run by Bun | `--resume=<id>` |
| `martty` | `martty@0.3.3` | screen | npm, the native package of the platform alone | `/resume`, a picker over `session/list`; `--session-id` resumes only sessions of Martty's own store |
| `acpx` | `acpx@0.27.1` | headless | npm; the adapter's line REPL makes each typed line one `acpx prompt` | its own store of the directory's session, which it loads into the agent only with the next prompt |

An adapter defines these functions:

- `client_version`, `client_kind` (`tui` or `headless`), `client_licence` and `client_released`, which the ranking's tie-breaks read;

- `client_install PREFIX`, which prints the binary's path, and `client_env DIR`, which prints `NAME=VALUE` lines that give the client private config and data directories;

- `client_launch AGENT_CMD WORKDIR [SESSION_ID]`, which prints the command line; with a session id it prints the client's attach form, or nothing when the client has none;

- `client_ready_pattern` and `client_idle_pattern`, extended regular expressions that the pane must match;

- `client_keys_submit`, `client_keys_cancel`, `client_keys_quit`, `client_keys_permit` and `client_keys_resume_picker`: tmux key names, sent 0.3 s apart, each function empty where the client has no such key; the word `kit-wait` waits 2 s instead, for a picker that fills from the agent.

And, where the client needs them:

- `client_busy_pattern`, which the pane must not match to be idle;

- `client_keys_elicit form|url`, which answers an elicitation;

- `client_keys_submit_busy`, which submits while a turn runs (Martty's ctrl+enter steer);

- `client_launch_picker` and `client_picker_ready_pattern`, for a client whose resume picker is a command or a screen of its own (Toad's home screen, `nori resume`);

- `client_tmux_options`, lines for the pair's tmux configuration (Martty's ctrl+enter needs tmux's extended keys).

`ACP_KIT_SUBMIT_KEY` replaces every submit key, so a run can show that a submit that sends nothing scores nothing.

## Agents

- `sdk-example`: the scripted example agent of `github.com/coder/acp-go-sdk` v0.20.0, built with `go install` into the cache.
  Each prompt streams text, two tool calls and one permission request, with no model, and the agent keeps its sessions in memory.

- `omp`: `omp acp --no-extensions --no-skills --no-rules --no-context-files --config=<pair>/agent-home/omp-config.yml --session-dir <pair>/agent-home/omp-sessions`, so that no plugin of the box loads and the sessions stay in the pair's directory.
  The overlay turns the profile's memory backend off (`memory.backend: "off"`), so the agent under test neither recalls from nor writes to the operator's memory banks: with it a session file holds no `memory_recall` entry, without it the same prompt's file holds one.
  It runs under `env -i` with `HOME`, `PATH`, `TERM`, `LANG`, `TMPDIR` and the Oh My Pi profile variables (`OMP_PROFILE`, `PI_CODING_AGENT_DIR`, `OMP_SKIP_SETUP`) alone, where the caller sets them.
  In a Legion pod the rest of the pod's environment kept its answer to `initialize` 20 to 30 s away, past Nori's 15 s and acp-tui's 30 s limits; with these variables alone it answered in 5 to 10 s, and still past 15 s when the pod's load average was near 20.
  `ACP_KIT_OMP` names another binary.

- `claude`: `@agentclientprotocol/claude-agent-acp@0.118.1`, installed with npm into the cache, with `CLAUDE_CONFIG_DIR` in the pair's directory.
  `ACP_KIT_ANTHROPIC_BASE_URL` and `ACP_KIT_ANTHROPIC_KEY_FILE` give it an Anthropic-compatible endpoint.
  The key is read from the file by `agent.sh` when the agent starts, and it is in no argv.
  `ACP_KIT_CLAUDE_MODEL` and `ACP_KIT_ANTHROPIC_HEADERS` are optional.
  Without an endpoint the agent fails to authenticate, and every item that needs a reply reports UNKNOWN with that error.

- `broken`: `sh -c 'printf "not json\n"; exec <sdk-example>'`.

- `legion` and `legion-split` use the binaries built from the same checkout: `legion-harness` and `legion-toolwrap` side by side, `mockmodel` from `packages/daemon/internal/agentsession/e2e/mockmodel`, and `historyfixture` from its sibling directory.
  Set `ACP_KIT_HARNESS_LEGION`, `ACP_KIT_MOCKMODEL` and `ACP_KIT_HISTORYFIXTURE` to their absolute paths. Set `ACP_KIT_PG_BIN` to the PostgreSQL 18 binary directory if it is not installed under `/usr/lib/postgresql/18/bin`.
  Set `ACP_KIT_MOCK_SCENARIO` only to run a different fixture, for example to hold the final recovery reply and check that the recovery wait times out.
  The kit starts a private Postgres cluster on a local Unix socket with a separate database for each pair. The mock model listens on loopback.
  `legion` runs `legion-harness run --stdio`. `legion-split` starts a driver and executor separately and runs `legion-harness gateway --stdio` for each client connection.
  Both run as the private fixture actor `person:terminal-kit@example.com` unless `ACP_KIT_ACTOR` selects another fixture actor.

Run the two shipped clients one at a time on both modes:

```sh
for client in nori acp-tui; do
  scripts/e2e/harness-acp-clients.sh --client "$client" --agent legion,legion-split \
    --expect "scripts/e2e/lib/acp-clients/expected/$client.json"
done
```

The kit drops `PI_SESSION_FILE`, `PI_SESSION_ID`, `PI_TOOL_CALL_ID`, `OMP_SESSION_*`, `ENVOY_*` and `DISPATCH_*` from its own environment, and names them in `<out>/notes.txt`.
Without that, an Oh My Pi agent would inherit the caller's own session and write into it.
Each pair's `agent.sh` gives the agent back the variables that `client_env` changed, and the kit's `PATH`.
It runs the agent under `legion-harness tap`, whose log gets a fresh name for each agent start: `tap.jsonl` for run 1, `tap-<run>.jsonl` for the others, and `-2`, `-3` and so on for a further start in the same run.
The log names are fresh because Toad's picker runs the stored agent command again.
Without `ACP_KIT_HARNESS_LEGION`, the kit builds the tap from this checkout into `<out>/bin/legion-harness`.

## Steps

For each pair, in this order:

| Step | Action | Runs for |
| --- | --- | --- |
| S1 | Start the client; wait for its ready pattern, then for the agent's answer to the session it opens | every agent |
| S2 | Submit `Reply with the word ok-<nonce>.`; answer each permission request or elicitation the tap shows open; wait until the tap holds the prompt's answer and the pane is idle | every agent |
| S3 | Start a shell call and submit a second prompt while the call runs. | Harness, Oh My Pi and Claude agents |
| S4 | Start the shell call again; press the cancel keys while it runs. | Harness, Oh My Pi and Claude agents |
| S6 | Detach, seed a session visible only in the harness catalog, and check both listings. Restart the harness processes, reopen S2's session and send another prompt. The other agents only use the client's reopen path. | Every agent |
| S7 | Seed the existing fixture session with 200 MiB of history. Measure the client's load through its checkpoint and record the number of rows and bytes the gateway read. | Nori and acp-tui with both harness modes and `ACP_KIT_HISTORYFIXTURE` |
| S8 | Kill the kit's client process group while its shell tool runs. Reopen the same session and read that call's result. Allow 30 seconds for the session to have no open turn or calls and for history to show the interrupted turn's outcome. Only then send a fresh prompt and quit normally. | Nori and acp-tui with both harness modes |
| S5 | Two more runs of S1 and S2, each with frames injected after the agent's first answer: `inject/legion-ext.jsonl` (`_dev.theorem.legion/turn_ended`, a `session_info_update` title, a `usage_update`), then `inject/acp-new.jsonl` (a completed `compaction_update` with a summary, a `subagent_update` and one child `agent_message_chunk`, a `notice`); after the first, one more prompt | every agent |

S6 runs before S5, so the session that S2 made is the newest in every client's list, and the only one in Toad's.
S3 and S4 wait for the shell tool, not a fixed time, because Oh My Pi asks a permission for `sleep 20` 3 to 10 s after the prompt, and a key typed while that dialog is open reaches the dialog, not the composer (Toad's Allow key is `a`).
The tool runs when Oh My Pi reports its `tool_call_update` as `in_progress`, or, for claude-agent-acp, which reports no status, when its `tool_call` is in and no request has been open for 1 s.
The kit measures each quit: S6's, after S6, and after each run of S5.
An adapter whose client asks for a second quit key (`client_quit_again_pattern`, Nori's "ctrl + c again to quit") gets `client_keys_quit_again` once, only when the pane asks.
After each step it captures the pane with `capture-pane -p -J -S -` into `panes/<step>.txt`, and it keeps the tap records the step added in `steps/<step>.records.jsonl`, each with its file and line.
It also captures the pane a second after S3's second submit and S4's cancel key, into `panes/s3-after-key.txt` and `panes/s4-after-key.txt`.
Right before those two keys it notes whether the step's first `session/prompt` already has its answer in the tap (`notes.first_answered`).

A wait that runs to its deadline (the ready pattern, the agent's session, the idle pattern, the shell tool, a turn, a quit) is printed on stderr with the pair and the step, and noted in the step's `notes.timeouts`.
`score.jq` copies those notes into `observed.waits_timed_out` of each item that rests on the step.

## Checklist

`lib/acp-clients/score.jq` scores seventeen items from `evidence.json`.
An item whose prerequisite did not happen reports UNKNOWN and names what it could not read; NA means that the step does not run for the agent.

| Item | PASS when | Else UNKNOWN when |
| --- | --- | --- |
| C1 | `initialize` and `session/new` were sent; `observed` holds the client's capabilities | run 1 has no c2a line |
| C2 | `session/new.cwd` is the pair's work directory | no `session/new` |
| C3 | S2 sent exactly one `session/prompt` | no `session/new` |
| C4 | The S2 pane shows the agent's reply | C3 did not pass, or the agent sent no reply text (the error it answered with, or its stderr's last error line, is in `observed`) |
| C5 | S3's second submit reached the running turn: `steer` (`_session/steering`) or `concurrent` (a second `session/prompt` before the first was answered); `queued` and `dropped` fail | no prompt in S3; the first prompt had its answer when the second submit was pressed (`notes.first_answered`); or the agent answered the steering `promptRequired` |
| C6 | `session/cancel` was sent and S4's prompt was answered `cancelled` | no prompt in S4, or the prompt had its answer when the cancel key was pressed (`notes.first_answered`) |
| C7 | After the first injection the next submit sent a `session/prompt` | nothing was injected |
| C8 | S6 successfully opens S2's session. The kit distinguishes Nori's local picker by the catalog-only entry missing from its picker pane; it records ACP list requests separately. acp-tui opens by Legion session identifier. | S6 did not run, or the agent answered no `initialize` in S6 |
| C9 | The S6 pane shows S2's reply; `observed.injected` says whether S5's second pane showed the compaction summary, the child's message and the notice | C8 did not pass |
| C10 | No c2a error answer with `id: null` in S5; the plan's row asks only for those errors in `observed`, so PASS when there are none is the kit's rule, and the row names what each error answered where the error's text says | nothing was injected |
| C11 | On every quit that ended the client, the run's agent processes were gone within 5 s; `observed` holds each quit's seconds and whether the tap wrote the agent's exit, and names a quit whose keys did not end the client within 10 s, which is left out | no quit ended a running client that had an agent |
| C12 | S7 reopens from the checkpoint and reports positive row and byte counts with client readiness time | no large-history attachment was attempted |
| C13 | S6's new prompt completes in S2's session and its reply is visible in the pane | no original session or continuation attempt |
| C14 | The gateway catalog contains the same open session and the catalog-only control. acp-tui's own catalog request and pane also show the control. | no list reply or no original session |
| C15 | The interrupted call gives matching statuses: `completed` and `ok` in either mode, or `failed` and `may_have_run` when the combined process was killed | no running call, kill or reopen attempt |
| C16 | The client received a shell call, its running update, and rendered the tool in the pane | no tool turn was attempted |
| C17 | History ties the interrupted call and tool result to the ended turn. A fresh prompt then ends in the same session and normal quit exits the client. On timeout the kit retains the last readable state; missing, unreadable or still-open state fails the check. Cleanup does not count as normal quit. | no post-crash follow-up was attempted |

C4 and C9 compare the letters and digits of the pane alone, so a client's wrapping, borders and markup change nothing.
When the reply holds `ok-<nonce>`, the token must appear more often in the pane than the echo of the prompt accounts for.
Otherwise the pane must hold the last 24 letters and digits of the reply; that rule covers the scripted agent, whose reply never holds the nonce.

## Output

`DIR`, a new `mktemp -d` unless `--out` names one, holds:

- `matrix.json`: one row per client, agent and item, `{client, client_version, agent, item, result, observed, evidence}`, where `evidence` names tap lines (`tap.jsonl:12`) and pane files;

- `matrix.md`, the same as a table followed by each row's `observed`;

- `ranking.json`: the `tui` clients ordered by their PASS count among C1 to C11 over their `omp` and `claude` runs; ties go to C8 PASS, then C5 = `steer`, then an Apache-2.0 or MIT licence, then the newer release;

- `clients.json` and `notes.txt`;

- `<client>-<agent>/`: `tap*.jsonl`, `agent.stderr`, `agent.sh`, `panes/`, `steps/`, `evidence.json` and `rows.json`.

A pair's directory must not exist yet.
The matrix and the ranking cover every pair of the output directory, so one directory can collect the runs of several invocations.
The kit deletes each pair's `client/` directory, which holds the client's private home and config, unless `--keep` is given.
It exits 0 when every pair ran to its end, and 1 otherwise.
With `--expect FILE`, the kit requires exactly one match for each listed client, agent and item, with exact matches for every listed field and observation. Runtime measurements and evidence paths do not belong in the expectation file.

## Controls

Each control must give the stated result, or the kit is not trusted:

- `--client acpx --agent sdk-example`: C1 to C4 PASS.

- `--client acpx,acp-tui --agent broken`: each `tap.jsonl` holds the a2c `bad` record `not json`, and C1's `observed.bad_lines` names it.
  Both clients skip the line and open the session, so C1 passes for both.

- `ACP_KIT_SUBMIT_KEY=F12 --client acp-tui --agent sdk-example`: C3 FAIL; C4, C7, C9 and C10 UNKNOWN; C5 and C6 NA.
  C1, C2 and C11 need no prompt, and still pass.

Each item of `score.jq` also fails when its evidence is changed by hand in a pair's `evidence.json`:

- with `session/new` taken out of run 1, C1 fails;

- with another work directory, C2;

- with a second prompt in S2, C3;

- with S2's pane holding the prompt alone, C4;

- with S3's second prompt and steering taken out, C5 (`dropped`), and with `notes.first_answered` set to true, C5 is UNKNOWN;

- with S4's `session/cancel` taken out, C6, and with `notes.first_answered` set to true, C6 is UNKNOWN;

- with the prompt after the injection taken out, C7;

- with S6's `session/load` taken out, C8;

- with S6's pane holding the prompt alone, C9;

- with an error answer whose id is null in S5, C10;

- with a quit that took 7.5 s, C11.

- with the checkpoint read missing, C12;
- with the post-reopen prompt sent to a new session, C13;
- with the original session removed from the list response, C14;
- with the interrupted call's result removed from the reopen trace, C15;
- with the running shell tool update removed, C16.
