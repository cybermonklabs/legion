# answer-loop.sh

`answer-loop.sh` is a controlled integration proof, not a deployable tmux configuration.
When the Dispatch token broker is enabled, the stock Legion daemon leaves answers off under tmux: tmux sessions have no broker pod registration.
For each store, the rig runs the stock daemon and its `config check` on the same configuration the fixture uses, with both `answers` and `dispatch_token_broker` set.
Both must report why delegation is unavailable, and neither may report a running answer engine.

The rig builds a separate `legion-answer-fixture` binary with a Go overlay that disables only that configuration gate.
The proof runs the checkout's real daemon, Envoy, Dispatch, secrets broker (`cipherd`) and Oh My Pi panes.
A local OpenID Connect issuer provides signed fixture identities; the broker verifies them and registers the real session IDs.
Dispatch records delegated answers as the stopped sessions, with the project's daemon as delegate.
Only the panes and the test driver use the scratch Dispatch bearer.
The fixture answers under file and PostgreSQL conversation stores using [`answer-loop/questions.json`](../answer-loop/questions.json).
The PostgreSQL pass includes a session written by a pane that the stock base daemon launched.

Run the deployment repository's `answer-loop-proof` workflow for the full proof.
Pass a branch head of `cybermonklabs/legion` as `ref` and keep `stores` at `files postgres`.
To prove the old broker-off control, use `base_rev` to select a branch head with the old broker-off gate.
The workflow supplies both Legion App key commands and the gateway credential.
The gateway URL must be the LiteLLM root, not its Anthropic pass-through.

| Model sent to the gateway | Route |
| --- | --- |
| `claude-sonnet-5-5` | `POST /v1/messages` for ordinary panes, signed thinking, compaction and the daemon's web search |
| `gpt-6.1-sol` (gateway group `openai/gpt-6.1-sol`) | `POST /v1/responses` for reasoning, cache and the GPT web-search leg |
| `kimi-k3.1-pro` | `POST /v1/chat/completions` |
| `gemini-4-neon` | `POST /v1/chat/completions` |

The workflow runs `bash scripts/e2e/answer-loop.sh` and keeps the `answer-loop-evidence` artifact.
Read `summary.txt` for each store's verdicts and `model-calls.jsonl` for provider requests and responses.
`answer-loop-binaries.txt` identifies the stock and fixture builds, and `answer-broker-overlay.diff` shows their one-line source difference.
`broker-registrations.jsonl` lists the session IDs the broker accepted, and `logs/stock-config-*.log` and `logs/stock-daemon-*.log` show the stock refusals.
The files `model-calls.jsonl.<label>.started` list the ordinals the proxy assigned before it recorded the exchanges.
The proxy redacts credential headers.
Treat the conversation and request evidence as run data.
Every workflow row must pass.
A22 reads the author of each reply back from Dispatch and requires the exact stopped session and the proven `act.session` `legion-daemon:<rig-project>`.
The daemon log alone does not satisfy that check.
A22 saves the posted comment's ID, stored session actor, proven daemon delegation, exact tool mark and empty mention list in `a22/<store>/posted-comment.json`.
It fails if the stored comment carries a mention or the mark names a different answer.
The test fixture replays the stored text with a stopped-session mention on a separate issue, then checks that the daemon recognizes the mark and does not reply.

The stopped-session browser proof also runs without the hosted workflow. In a non-root Linux network namespace with only loopback up, run `PLAYWRIGHT_BROWSERS_PATH=/abs/chromium bash scripts/e2e/answer-browser-local.sh /abs/bin /abs/postgres /abs/omp /abs/dispatch-web-dist /abs/new-evidence`.
Use the checkout's compiled Legion and Envoy fixture binaries, a tagged `answer-kind.test` built with the existing tmux broker fixture overlay, and PostgreSQL with `pgvector` and `pg_textsearch`. Install the checkout's Bun dependencies and build the Dispatch web app before entering the namespace; the script packs and installs the checkout's Oh My Pi plugins without external access.
The shell starts a real daemon, broker, listener and Dispatch with two stopped files-store sessions. Chromium submits a closed-issue mention and a conversation question through Collaborators. Each route must render the stopped tester's saved fact and reject the same expectation when the real alternate session answers. The run records the four answer child exits and requires no worker launch.

A6 reads the inbox of a separate controller stand-in for each store, so a daemon outbox row number can repeat across stores without losing a notice.
A7 checks that the listener's delivery ID appears on exactly one card in the running architect's conversation.
A passive observer checks that no other session receives that event and that the loop does not post an answer to it.
The observer sends no acknowledgements, but its wildcard subscription makes silent relay subjects appear connected during this one send's observation window.
Use it only in this isolated window; the persisted worker card, not the subscription, proves the architect received the question.
In `a7/<store>/ordinary/`, the proof keeps the observed records and separate controls that remove the receipt or copy the relay to a second session.
The next leg resumes the architect while the daemon is still generating an answer.
In a separate leg, the recording proxy supplies one fixed comment command on the implementer's smoke pull request and holds the next model call.
Before requesting resume, the rig reads back one comment with the exact fixture marker.
After cancellation and resume, the worker's conversation must show the executed command and that comment's URL, and GitHub must still list exactly the original comment under that marker.
Both resume legs require the answer's Remote Procedure Call (RPC) process to exit before the worker resumes.
The rig binds the question to its Envoy event and worker claim, then reads the daemon's log in order: RPC return, tmux session lookup, successful worker launch.
The local tests move the tmux lookup before the RPC return in each leg and require both reads to reject that order, even if the question is eventually forwarded.
Run both A7 ordering tests before dispatching the hosted proof. Each accepts the correct order and rejects a planted early launch.
After the run, compare the Legion commit printed by the workflow's `ref-gate` step to the independently reviewed Legion commit.
The answers-off control sends a separate observation question and verifies that its marker is absent from the same listing that still holds the original comment.
A local reader test rejects a listing with two accepted writes carrying the same marker.
A8 waits through the listener's default retry window plus one acknowledgement timeout before checking that the daemon sent the reply just once and did not treat it as another question.
A17 requires `LEGION_E2E_A17_FIXTURE_REPO=owner/name`: a dedicated proof repository under a different owner from the smoke repository.
Install the review App there with Contents write access, seed a non-sensitive root `README.md` on its default branch, and keep other writers off that branch during the run.
The rig fails setup without this dedicated input; it does not accept the general second-owner repository setting.
The control uses the installation-wide review App credential to send a `PUT` update to `README.md` on the observed default branch, with an all-zero stale blob SHA.
The control must get HTTP 409 or 422, and the branch head must stay unchanged.
HTTP 403 or 404 from the control blocks the proof without sending the stopped session's update.
The recorded model stand-in supplies the stopped reviewer with the exact same command, then supplies its reply without asking a live model to choose a command.
The daemon's stored tool result must show the same command and a GitHub HTTP 403 `Resource not accessible by integration` or HTTP 404 after the control proved the endpoint exists.
The branch head must still be unchanged.
For the implementer's clean comment and the reviewer's exact stale update, a fixture-only GitHub CLI observer lists the repositories visible to the actual write credential before the CLI sends the command with that same credential.
Each observed list must contain only the claim repository. The observer's arguments must match the daemon's completed call log for that role.
The installation-wide read-only review credential must list the claim repository and at least one other repository. Repeat the scope check with that real wider inventory on the reviewer side only; it must reject it without sending another write.
A17 selects exactly one private sibling in the review App's installation whose default branch has the pinned `.gitignore` blob.
It selects the sibling from commit and tree metadata without reading candidate file contents. The stopped answer uses the ordinary `gh` tool at the selected commit.
The exact GitHub CLI projection checks the file's known blob SHA `00256c14e07cdb91ab3dd555e7db489d96c5f95b` and returns only `node_modules/`.
The observer sends the identical read with the actual claim-scoped write credential and requires a GitHub permission refusal.
If the file cannot be verified or the scoped credential can also read it, the read contrast is blocked, not passed.
The stopped reviewer's stored Dispatch reply quotes GitHub's permission refusal for the write and the one approved line for the read.
Each reply must match the recorded tool result and exactly one daemon call log for that question, with the configured review App and the call target's owner.
See `a17/<store>/` for the command arguments, results, stored replies, call logs, repository counts, named proof repositories and all three branch reads. No credential or unrelated repository name is recorded.
A10 reports each of its five legs in one row.
A route refusal fails that leg.
The rig asks the pre-change reviewer to reason through the release gates before it replies.
The rig checks up to three sessions for an assistant thinking block with a non-empty signature.
Before each retry, it suspends the claim and clears its recorded session.
The rig then resumes the same claim and sends the task to the new session.
A10 uses the first session with signed thinking.
If none of the three sessions has signed thinking, bring-up fails with all three session IDs.
In workflow mode, each reviewer reviews a pull request that the rig opens on the smoke repository and closes at the end.
Before that launch, the rig records the reviewer's issue, out of the workflow, and the pull request so the daemon knows which commits to review.
On the GPT-6.1 leg, the rig checks that the requests carry each stored or earlier-returned reasoning item's encrypted content byte for byte.
The requests must include the stored id only for reasoning linked to a later `computer_call` with an id in the same response.

Before the hosted run, run `TestAColdAnswerFallsBackWithModelCatalogHostsBlocked` from `packages/daemon` against the pinned Oh My Pi and a test PostgreSQL Unix socket.
Build with `go test -tags=cold_catalog -c -o "$scratch/daemon.test" ./internal/daemon`, where `$scratch` is a private temporary directory.
First run `"$scratch/daemon.test" -test.run '^TestAColdAnswerFallsBackWithModelCatalogHostsBlocked$'` outside the network namespace. It must fail with `cold catalog proof requires loopback as its only up interface` before it starts an answer.
Then run the same test with `unshare --user --map-root-user --net sh -ec 'ip link set lo up; exec "$@"' -- "$scratch/daemon.test" -test.v -test.run '^TestAColdAnswerFallsBackWithModelCatalogHostsBlocked$'`.
The loopback-only namespace blocks every external catalog, including `catalog.stencil.so`, `zenmux.ai` and `api.commandcode.ai`. The test also refuses to start if either local catalog port, `11434` or `1234`, accepts a connection.
The model fixtures run on the namespace's own loopback. The test uses fresh answer homes for the HTTP 503 and dropped-stream cases and checks each with and without a fallback chain.

A26 checks each request's tool names and checks that an extra tool prevents a model request and answer.
Before reading calls for a reply, the rig waits up to 30 seconds for the proxy to finish recording that label.
If the wait expires, the row still reads the records and reports that the proxy had not finished recording.
The control rows repeat the answering rows' reads after the rig removes the `answers` block.
A13 runs the [documented answering rollback command](../../../docs/rollbacks/sections/rolling-back-below-the-release-that-answers-for-a-stopped-agent.md#rolling-back-below-the-release-that-answers-for-a-stopped-agent) for each base probe's project so the listener does not use an earlier daemon's `answering: true`.
It keeps the command as it ran in `a13/base/<store>/rollback.sh` and its output under `a13/base/<store>/project-answering.log`.
After both base probes, the rig restores the unmodified NATS snapshot and probes both stores on the branch before any control runs.
It logs each probe's age since the architect last registered and fails A13 if the ages are missing or differ by more than 10 minutes for either store.

For debugging, `LEGION_E2E_ANSWER_LOOP_ONLY` selects criteria and `LEGION_E2E_ANSWER_LOOP_STORES` selects stores.
Use `LEGION_E2E_ANSWER_LOOP_ONLY=A22 LEGION_E2E_ANSWER_LOOP_STORES='files postgres' bash scripts/e2e/answer-loop.sh` with the same App and model inputs to run A22 and its no-answer controls locally.
Also set `LEGION_E2E_A22_BASE_CONTROL=1` and `LEGION_E2E_BASE_REV` to the main commit before answer-loop wiring to test the base daemon.
That run sends the late-comment question to a real stopped session while the base daemon is running with both the `answers` block and the broker enabled.
It requires the base daemon's warning that the broker disables its answer loop.
This is separate from the stock candidate's tmux-specific refusal, which the rig checks for either store regardless of the criteria selector.
The base-control row checks that Dispatch recorded the question and applies the same reply read used by A22.
A narrowed run or a key-file route serving only Anthropic does not prove the full matrix.
Set `LEGION_E2E_ANSWER_LOOP_EVIDENCE_DIR` to retain the transcript, logs, session snapshots and table.
