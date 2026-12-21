# answer-loop.sh

- `answer-loop.sh`

  stopped Oh My Pi agents answer on their own sessions under file and PostgreSQL stores.

This proof runs the daemon, Envoy, Dispatch, a secrets broker and real Oh My Pi panes under tmux.
The proof builds Dispatch and the broker from the same checkout and starts each with its own PostgreSQL database.
The test issuer supplies signed project daemon and worker identities.
The rig registers Legion's actual session IDs through the broker's pod-registration endpoint.
The broker delegates Dispatch writes to the stopped session, with the project's daemon recorded as the delegate.
Only the tmux panes and the test driver use the scratch Dispatch bearer.
The daemon answers for stopped agents on their own sessions, under file and PostgreSQL stores.
The PostgreSQL pass includes a session written by a pane that the base daemon launched.
The rig asks the questions in [`answer-loop/questions.json`](../answer-loop/questions.json).

Run the deployment repository's answer-loop proof workflow for the full proof.
Use a branch head in `cybermonklabs/legion` and the `files postgres` store selection.
The workflow supplies both Legion App key commands, a second repository owner and the gateway credential.
The gateway URL must be the LiteLLM root, not its Anthropic pass-through.

| Model sent to the gateway | Route |
| --- | --- |
| `claude-sonnet-5-5` | `POST /v1/messages` for ordinary panes, signed thinking, compaction and the daemon's web search |
| `gpt-6.1-sol` (gateway group `openai/gpt-6.1-sol`) | `POST /v1/responses` for reasoning, cache and the GPT web-search leg |
| `kimi-k3.1-pro` | `POST /v1/chat/completions` |
| `gemini-4-neon` | `POST /v1/chat/completions` |

The workflow runs `bash scripts/e2e/answer-loop.sh` and keeps the `answer-loop-evidence` artifact.
Read `summary.txt` for each store's verdicts, and `model-calls.jsonl` for provider requests and responses.
The files `model-calls.jsonl.<label>.started` list the ordinals the proxy assigned before it recorded the exchanges.
The proxy redacts credential headers.
Treat the conversation and request evidence as run data.
Every workflow row must pass.
A22 reads the author of each reply back from Dispatch and requires the exact stopped session and the proven `act.session` `legion-daemon:<rig-project>`.
The daemon log alone does not satisfy that check.
A22 also reads the actor and tool mark of the posted comment.
The delegated write does not carry a mention.
The test fixture replays the stored text with a stopped-session mention on a separate issue, then checks that the daemon recognizes the mark and does not reply.
A6 reads the inbox of a separate controller stand-in for each store, so a daemon outbox row number can repeat across stores without losing a notice.
A8 waits through the listener's default retry window plus one acknowledgement timeout before checking that the daemon sent the reply just once and did not treat it as another question.
A10 reports each of its five legs in one row.
A route refusal fails that leg.
The rig asks the pre-change reviewer to reason through the release gates before it replies.
The rig checks up to three sessions for an assistant thinking block with a non-empty signature.
Before each retry, it suspends the claim and clears its recorded session.
The rig then resumes the same claim and sends the task to the new session.
A10 uses the first session with signed thinking.
If none of the three sessions has signed thinking, bring-up fails with all three session IDs.
Each reviewer the rig spawns, the pre-change reviewer and A19's, reviews a pull request that the rig opens on the smoke repository and closes at the end.
The daemon launches a reviewer only on commits its record holds, so before the reviewer launches, the rig records the reviewer's issue, out of the workflow, and that pull request.
On the GPT-6.1 leg, the rig checks that the requests carry each stored or earlier-returned reasoning item's encrypted content byte for byte.
The requests must include the stored id only for reasoning linked to a later `computer_call` with an id in the same response.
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
The base-control row checks that Dispatch recorded the question and applies the same reply read used by A22.
A narrowed run or a key-file route serving only Anthropic does not prove the full matrix.
Set `LEGION_E2E_ANSWER_LOOP_EVIDENCE_DIR` to retain the transcript, logs, session snapshots and table.
