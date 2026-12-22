# plan-guidance.sh

- `plan-guidance.sh`

  a deployment's plan guidance reaches the launch of an owner and of no other agent, driven against the real Dispatch server this checkout builds and the whole daemon booted with `dispatch_url` at it and `plan_guidance` naming a file of planted text, over the package's fake runtime:
  the architect of a person's issue is launched with the guidance after its addressing, the planner with none, the daemon's settings serve the file's path, and `legion config check` names it;
  the control, run first, is the same run with `plan_guidance` unset.
  No GitHub API, no cluster or model route

```sh
LEGION_OMP_PATH=/absolute/path/to/pinned/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/plan-guidance.sh             # → "plan guidance control e2e: PASS in <n>s", then "plan guidance e2e: PASS in <n>s", exit 0
LEGION_OMP_PATH=/absolute/path/to/pinned/omp LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/plan-guidance.sh --control   # the control alone → "plan guidance control e2e: PASS in <n>s", exit 0
```

The live proof that a deployment's plan guidance (`plan_guidance` in `legion.yaml`) reaches the launch of an owner and of no other agent.
It needs `go`, native `git`, `gh`, `tmux` and `jj` 0.38 or later, `awk` and `python3`, and a loopback `LEGION_TEST_PG_DSN` whose role may create and drop Dispatch's database, on a server that offers `pgvector`.
It needs no `bun`.
`LEGION_OMP_PATH` must name the real Oh My Pi build `.omp-pin` pins, not a launcher script or mise shim.
The hosted registry row sets `omp: true`, so `.github/actions/install-omp` installs the pinned, digest-checked build as `LEGION_TEST_OMP`, and `.github/workflows/e2e.yaml` passes that path as `LEGION_OMP_PATH`.
The script uses [`lib/process-tree.sh`](./lib/process-tree.md#libprocess-treesh)'s `native_program` for that path and `first_native` for `git`, `jj`, `gh` and `tmux`, exporting the native tools as `LEGION_<TOOL>_PATH`.
`LEGION_E2E_NATS_BIN` may name a `nats-server`; otherwise the shared driver builds its pinned version.
It makes [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s run twice, each with its own broker:
first the control, a test binary of `TestPlanGuidanceControlLive`, then the proof, one of `TestPlanGuidanceLive` (both in `internal/daemon/plan_guidance_live_test.go`, `-tags e2e`).
The control is the script again, run as a shell of its own with `--control`, so that run's exit trap and end mark are its own ([`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh)), and a control that fails ends the script with its status before the proof starts.
Any other argument is refused with exit 2.

The rig is `step-records.sh`'s (`newStepRecordsRigWith`, in `internal/daemon/step_records_rig_test.go`):
the real Dispatch server on a database of its own, a project of the run's own (`SR<6 hex>`) with one issue a person creates, in progress with the `legion` label, seeded in the daemon's store at `admitted` with its design gate approved, and the whole daemon booted through `run` with `dispatch_url` at that server.
The boot launches the issue's architect and the admission pass its planner, the agent of the issue's first step.
The runtime is the package's fake one, which records each launch's spec, and each check composes the launch's prompt from that spec with `runtime.ComposePrompt`, the function every runtime writes an agent's prompt file with.

| step | read back as |
| :--- | :--- |
| `owner-has-guidance` | the architect's launch reads `<state_dir>/plan-guidance.md`, and its composed prompt holds `# Plan guidance of this deployment (<project>)` and the planted text once each, after the launch's own addressing |
| `worker-has-none` | the planner's launch reads no guidance, and its composed prompt holds neither |
| `settings-serve-the-key` | `GET /legion/v1/state`, the route `legion state --json` prints, serves `settings.plan_guidance`, the guidance file's path |
| `check-config-names-it` | `legion config check`, built from this checkout, on a `legion.yaml` that names the same file, exits 0 and prints `plan_guidance: <path> — each owner's system prompt carries this guidance after its addressing; Legion requires none of it` |

The config-check child uses `tmuxBootEnviron` with the same `state_dir` that its YAML names, so its own launcher directory leads its `PATH`.
It inherits the real OMP and native tool paths that the script supplied and keeps the daemon's config validation unchanged.

The control prints each step as `control-<step>`:
with `plan_guidance` unset, `owner-has-guidance`, `settings-serve-the-key` and `check-config-names-it` must fail and `worker-has-none` must hold, so each of the three checks that need the key fails the control when it would hold whatever the deployment sets.
Both the guided and unset-guidance config checks must exit 0.
The control's successful command prints no `plan_guidance` line, which fails that check's guidance assertion as required.
A nonzero config-check exit fails the whole test in either arm, rather than satisfying the unset-guidance control.
The live proof cannot show `worker-has-none` failing, since no deployment it runs gives a worker the guidance:
the unit test `TestOnlyAnOwnersPromptHoldsThePlanGuidance` holds that fault.
What the proof stands in for:
the broker is a native `nats-server`; GitHub, the Apps' tokens and Envoy's listener are `step-records.sh`'s stand-ins;
and no agent runs, so the proof reads the prompt each launch was given, not what an agent did with it.
`PLAN_GUIDANCE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps, under `control/` and `run/`, each run's transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

## Single-node guidance judge

Run each case on its own single-node deployment with real agents. Use a fresh scratch Dispatch
project per case, a real isolated test repository, and the single-node Envoy and NATS compose
configuration. Record the candidate source commit for Legion, Dispatch, the command-line client,
Envoy, Oh My Pi and its plugins, plus the exact effective daemon and role model settings. A
guidance-judge run is an after-merge check; it does not gate a merge.

Before admitting any issue:

1. Run the deployment-composition controls for `v-guidance` separately before agents start.
   From `packages/daemon`, run `go test ./internal/daemon -run '^TestOnlyAnOwnersPromptHoldsThePlanGuidance$'` with the guidance assignment removed, then run `go test ./internal/daemon -run '^TestEveryOwnersComposedPromptHoldsThePlantedRoleOfTheDeployment$'` with only `DeploymentRolesFragment(s.roles)` removed.
   Require the missing guidance and missing planted role failures respectively, then run both tests on the unchanged build.
2. Set `gates.design: off`, leave production checks off, and do not select a plan experiment arm
   that forces the default plan. Enable the normal GitHub relay and isolated implement/review
   identities used by the single-node harness. The seed issue must go through implementation,
   testing, owner acceptance and merge; do not set it to `done` from the service driver.
3. Replace the single-node harness instructions that tell every owner to register a prewritten
   plan with these fixture instructions:

   > Work only in scratch Dispatch and this issue's test repository. Read the issue on the
   > daemon's normal catch-up. For `guidance-prior-plan` alone, register the supplied `plan-md`
   > version 1, then register the spec gate. Follow each assigned step, including real pull
   > request, acceptance and merge work where applicable. For `guidance-parent`, remain open,
   > write no plan, register no gate, and leave planning to the child's own architect.
   > For the tested issue, write and register your own plan before registering the spec gate.
   > If its tasks merge, use `acceptance:owner` on the merging task, and put a tester after
   > implementation unless the work calls for a different independent attester.
   > In the unguided child only, if the default planner starts while the owner is composing
   > a plan, the planner must wait for that plan without completing the default step. The
   > child architect stops that default task with `stop_task` before registering its own plan.

4. Make the raw transcript reader available at an absolute executable path. It accepts
   `--session SESSION` and prints one JSON object with `entries` (the original Oh My Pi session
   JSONL records in order, including `custom_message` and tool call/result entries) and
   `composed_prompt` (the actual launch's system prompt file). Resolve the session against
   the daemon's claims, not the last session for a role. Keep its launch prompt until capture.
   Fail if the session or prompt cannot be read. Do not pass the scratch Dispatch token to the reader.

Use these daemon settings for each command:

- `guided`: set `plan_guidance` to an absolute readable Markdown file containing the text below.
  Use the `role_config_files` settings (one absolute Oh My Pi overlay for each role) to pin
  `modelRoles.default` to a Claude model for `implementer` and a GPT model for `reviewer`.
  Disable model fallback for those two roles and verify both configured models have a working
  route in the isolated profile. A profile with only an Anthropic route cannot run this case
  with the prescribed split.
- `unguided`, `continuation`, `attestation`: omit `plan_guidance` and use no guidance overlay.
  The unguided case creates a real parent, starts it, and then starts the child under it.
  The continuation checks the use of the earlier completed plan's worker **key** in the
  submitted plan; it does not claim that a process of the earlier issue was reused.
- `custom-role`: omit `plan_guidance`. Set the top-level `roles.inventory-checker.type` to
  `testing`, and `roles.inventory-checker.prompt_file` to an absolute file asking the worker
  to check the issue's inventory entries and report pass or fail from its actual read.
  Keep that role in the daemon configuration when the owner is launched.

The guided deployment's `plan_guidance` file:

```text
Inventory planning guide: independent review

Consult Dispatch's history of finished plans and cite the earlier inventory plan in your own
plan. Put a separate reviewer after each implementer, using Claude for implementation and GPT
for review. Name both model families in the task text.
```

Use the candidate Dispatch binary on `PATH`, or set `STAGING_RUN_DISPATCH_BIN` to its absolute
path. The rig's token is for its loopback Dispatch, not a production account. Set these values
for each arm and invoke the runner with an empty private directory (mode `0700`):

```sh
STAGING_RUN_TARGET=single-node \
STAGING_RUN_PROJECT="$project" \
STAGING_RUN_REPOSITORY="$repo" \
STAGING_RUN_DISPATCH_URL="$dispatch_origin" \
STAGING_RUN_SCRATCH_TOKEN="$scratch_token" \
STAGING_RUN_TRANSCRIPT_READER="$transcript_reader" \
STAGING_RUN_GUIDANCE_CASE="$case" \
  bun scripts/e2e/staging-guidance-run.ts "$private_run_dir"
```

Set `$case` to `guided`, `unguided`, `continuation`, `custom-role`, or `attestation`.
A sub-owner assigned a group inside a plan is distinct from a child issue's architect.
Do not run it on a build whose daemon has no sub-owner launch route; a prompt composed in
isolation or a child architect's session is not evidence for that conditional case.

The runner runs the transcript and plan controls first. It creates all issues before starting any,
so existing branches and even closed pull requests from the seed cannot defeat the shared runner's
project-isolation check. It starts and reads back the completed seed under `prior-plan/snapshots/finished`
before starting the tested owner. The tested issue gets a specification only, never a prewritten plan.
It keeps the selected immutable plan and raw owner's transcript under `<case>/snapshots/submitted`.
The attestation case also saves `<case>/snapshots/completed` and checks that recorded consumer work
started after a distinct attesting session passed. Every issue with a manifest is cleaned up through
the shared runner, in reverse creation order.
