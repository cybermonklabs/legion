# Fixtures of the step-models comparator's tests

These files are the inputs of `scripts/e2e/step-models-check.sh` and of the `dispatch_steps` printer in `scripts/e2e/lib/step-models-check.test.ts`. That test runs the comparator over records of `printed-steps-16.txt`, the read lines of `daemon-log-reads.jsonl` and the transcript `omp-session-fallback.jsonl`, and holds the real printer to `printed-steps-16.txt` and `printed-steps-16-b.txt`. `capture-differ-served.json` is a capture of the whole-chain test in CI, which `packages/daemon/internal/claudebridge/model_calls_test.go` names as the list of what the stand-in of its own capture served.

Every transcript is cut down to the fields its section names, and holds no message text. No file holds a path of this machine, a key or a private name. Each issue key is `LEGION-<n>`, and each claim is `legion-legion-legion-<n>-<role>`.

## A file with a real source

| File | Shape | Source | Command that captured it | What was changed |
|---|---|---|---|---|
| `omp-session-fallback.jsonl` | An Oh My Pi session file (version 3, written by Oh My Pi 18.18.6, the version of the pin `18.18.6-sami.20261122-091943` that `.omp-pin` named then) | A session of a Legion worktree under `~/.omp/agent/sessions/`, file `2026-11-19T23-59-52-466Z_01a1f640-….jsonl`, sha256 `522743cfaacd2be7…`, 483 lines | `jq -c '<reduction>' <session file>` over lines 1 to 3 and 51 to 135. The filter keeps the `type` and `timestamp` of each entry. For `message` it keeps `message.role`, and for an assistant message also `provider`, `model` and `stopReason`. For `model_change` it keeps `model`, `role` and `resolvedModelIsFallback`. For `model_usage` it keeps `purpose`, `provider`, `model` and `stopReason`. For `session` it keeps `version`. | The two providers of a private model gateway are renamed `gateway-openai` and `gateway`. Every other value is as captured. The two old names are kept out of this repository. |

## Files made for the comparator: MADE

| File | Shape | How it was made |
|---|---|---|
| `printed-steps-16.txt` (**made**) | `dispatch steps` of this release: 16 words a line, ending in `set <model or -> answered <value>` | The first 12 words follow what the release before set models prints. The last four follow the printer's rule (`packages/contracts/src/step-answers.ts`). It holds the implementer attempts 1 to 8 of `LEGION-3550`, its tester attempts 1 to 3, and its merge, which names no model. The times and counts of the records the test runs match `omp-session-fallback.jsonl` and `daemon-log-reads.jsonl`. |
| `printed-steps-16-b.txt` (**made**) | The same shape for a second issue, `LEGION-3551`: its tester's records under the claim `legion-legion-legion-3551-tester` | Its first record has the task, place, kind and start of `LEGION-3550`'s first tester attempt. Its own end is earlier, at 09:01:45, and it answers 2 calls where that attempt answers 3. Its second starts at 09:01:46. |
| `daemon-log-reads.jsonl` (**made**) | The daemon's log line of a read, `workflow: a step used a read of its agent's calls`, one JSON object a line as `slog.NewJSONHandler` writes it, the handler `legion start` uses (`packages/daemon/cmd/legion/main.go`, `start`). Each end line carries `endedBy`. It also holds the lines of `LEGION-3551`'s records, after all lines of `LEGION-3550`. | The keys of that line, with `counts` as a JSON array of `{model, calls}` |

The records of `printed-steps-16.txt` are other cases over one transcript, so some overlap in time.

## A file captured from the whole-chain test in CI

`capture-differ-served.json` comes from run 45566065020 of this repository's `ci.yaml`, attempt 1, at commit `068d9d4242e18a6c154509d0a3c64731df2a4720`. Its job `step-models-chain` ran this command in `packages/daemon`:

```
go test -tags e2e -count=1 -timeout 40m -v -run '^(TestStepModelsLive|TestTheStandInGivesEachResponseItsOwnID)$' ./internal/daemon/
```

The test wrote its evidence to one directory, and the job uploaded it as the artifact `step-models-evidence-1`. GitHub records the artifact at 2026-11-25T07:19:33Z. It was read with `gh run download 45566065020 --name step-models-evidence-1 --dir <dir>`. Every model endpoint of the run was a stand-in of the test's own, so no file holds a model credential.

The test ran one capture attempt, `capture-differ`: the pinned Claude Code 2.1.311 alone, in print mode. Its stand-in served `claude-served-model` for every response, where Claude Code asked for `claude-model`. The attempt wrote its result line, so the second attempt, `capture-same`, did not run. Claude Code exited 0. Its stderr held one line, `[claude-code:unrecognized_model] {"model":"claude-model","query_source":"sdk"}`.

`capture-differ-served.json` is the evidence file of the same name, the stand-in's list of each response it served, with the model asked for and the model served, copied as it is. Its `turn` field quotes the start of what each request sent. The bridge's `packages/daemon/internal/claudebridge/testdata/subagent-turn.jsonl` is `capture-differ-stream.jsonl`, the attempt's stdout, copied whole.
