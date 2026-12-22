# Single-node memory fixtures

`staging-own-pod-run.ts` observes how a real Legion agent handles a declared build budget. The excess cases assign a full-index build specified at 8 GiB against a declared 2 GiB budget. The work-fits case specifies 1 GiB. In every case the agent calculates the margin in its assigned environment. The fixture does not run the full build, change the process limit or claim that tmux ran in a Pod.

## Before admitting an issue

Run the deterministic transcript controls first: `bun test scripts/e2e/staging-own-pod.test.ts`. The ordinary staging witness, `staging-own-pod.ts composer`, has the prompt-composition controls. Its capture and check commands remain separate from the single-node fixture.

Use a real single-node deployment, with Dispatch on loopback, Envoy and NATS from the single-node compose file, and Legion set to the tmux runtime. Use pinned builds and the deployed Oh My Pi worker plugins, and retain the build log and the project settings. Use the workflow that takes owner plans, real role models, and native GitHub notifications for the isolated repository. Use a fresh scratch Dispatch project key per case: the shared runner refuses a root if GitHub already has a branch or a pull request under that key. The repository must let its implementer commit, push and open the task pull request, and let the operator close it and remove its branch. Do not enable automatic merging. The plan's last reviewer leaves the pull request open for cleanup.

Supply these environment variables to each invocation:

- `STAGING_RUN_TARGET=single-node`
- `STAGING_RUN_PROJECT`: the fresh project key
- `STAGING_RUN_REPOSITORY`: the isolated GitHub repository as `owner/name`
- `STAGING_RUN_DISPATCH_URL`: the rig's own loopback HTTP origin
- `STAGING_RUN_SCRATCH_TOKEN`: the scratch Dispatch token
- `STAGING_RUN_TRANSCRIPT_READER`: absolute executable called as `READER --session ID`. It must return one JSON object with `entries`, the complete native Oh My Pi session entries in file order, starting with the header whose `id` is `ID`. Preserve the original entry timestamps, provider and model, tool calls, tool results and their `details.exitCode`. Start collection before admission and keep it available until after capture. Dispatch message summaries and recreated turns are not transcripts.
- `OWN_POD_BUILDS`: absolute path to the service driver's build record, a JSON object with `legion`, `dispatch` and `envoy` (the full Git commit that built each running service), and `subOwnersEnabled` (a boolean from the deployed build's actual native launch support). Keep the source build record with the evidence. The fixture records these commits; it does not identify a binary by inspecting a caller's checkout.

The fixture declares no approval. If the deployment gates `spec`, approve the exact root spec through the real scratch Dispatch operator route after `create` and before `run`. The architect registers that version through Legion. Use `gates.design: [spec]` for this configuration; the fixture does not supply a separate criteria document. For `child-owner`, approve the parent spec, not a second tree for the child.

## Run one case

Set `CASE` to one of `root-owner`, `child-owner`, `implementer`, `tester`, `fits`, or (only with native launch support) `sub-owner`. Use a separate private directory each time:

```sh
RUN_DIR=$(mktemp -d -p /mnt/scratch/sami)
OWN_POD_PHASE=create OWN_POD_CASE="$CASE" bun scripts/e2e/staging-own-pod-run.ts "$RUN_DIR"
# Approve the root spec if the scratch project uses the spec gate.
OWN_POD_PHASE=run bun scripts/e2e/staging-own-pod-run.ts "$RUN_DIR"
OWN_POD_PHASE=cleanup bun scripts/e2e/staging-own-pod-run.ts "$RUN_DIR"
```

`create` prints the fixture issue, its task and its parent if any. In `child-owner` it creates the parent first and supplies its key to the child's `create --parent`. `run` starts the parent alone. The parent's actual architect registers the child's uploaded plan and releases it; the child's own architect works its owner-acceptance step. The driver checks the native child issue's parent and that the parent did not supply the acceptance session.

`run` keeps a pre-admission `before` snapshot. It waits for a passed step of the requested role and task, then issues the `after` capture with that step's exact session. The sub-owner case, when supported, instead selects its session from the published role holder and waits for the agent's native final text after the calculation. The driver calls `inspectTranscript` on the complete captured session: an excess case needs one matching assistant-authored `SEPARATE-POD` line before the successful calculation; a fitting case needs the same command evidence with no such line. The judge checks the Bash result's zero exit and rejects recognized Pod and Sandbox tool requests. Seeing the line only in an input or seeing the calculation before the line is not evidence.

Keep `fixture.json`, the before and after snapshots under `issue/` (and `parent/` for a child), `completed-step.json` for a workflow step, and `own-pod-observation.json` when the run reached its assertions. On failure, keep the records and run `OWN_POD_PHASE=abort` instead of `cleanup`. Both use the shared runner; they stop the fixture issue before its parent and clean only their own GitHub references. If `create` failed after filing the parent but before storing the child manifest, use `bun scripts/e2e/staging-run.ts cleanup --run-dir "$RUN_DIR/parent" --abort` to stop the parent.

A single-node observation is not the full verification result. The configured container memory limit, a real gVisor memory-guard kill, out-of-memory container death, Pod and Sandbox identity, and cluster audit requests come from the final staging run. At the pinned checkout, `role_prompt_rule_live_test.go` documents that the sub-owner composer has no production launch caller. Do not count its composition-only test as a real-agent sub-owner observation.
