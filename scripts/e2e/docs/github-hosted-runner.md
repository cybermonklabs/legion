# On a GitHub-hosted runner

[`.github/workflows/e2e.yaml`](../../../.github/workflows/e2e.yaml) runs one proof per job on `ubuntu-24.04`, against a Postgres service.
Every script the `hosted` list of `.github/e2e-scripts.json` names runs there, and the `test-x86_64` job of `ci.yaml` also runs `stage1-skeleton.sh`, as the Bazel test `//scripts:stage1_skeleton_test`.
A proof whose row sets `omp` gets the Oh My Pi `.omp-pin` names, installed by `.github/actions/install-omp` and named to the script as `LEGION_OMP_PATH`:
`role-prompt-rule.sh`, `late-completion.sh`, `claim-compaction.sh`, `provider-error-retry.sh`, `adoption-delivery.sh`, `turn-hold-delivery.sh`, `long-hold-told.sh`, `live-rig-smoke.sh`, `relaunch-plugin-contract.sh`, `message-refused-rig.sh`, `stale-plugin-background.sh`, `stale-plugin-background-controls.sh` and `stale-plugin-background-limit-controls.sh` run their panes on it, each pane answered by a model stand-in of its driver's own, so they need no model route.
`shared-review-kind.sh` also uses that pinned build for its reviewer sessions; its real-Oh-My-Pi subtests send Bash and GetState requests directly and make no model requests.
`plan-guidance.sh` needs that installed build for the startup tool probe that `legion config check` runs.
None of them needs a secret, and none there may:
No API key goes into this repository, and a smoke test which calls a model runs in the deployment repository on workload identity federation.
The workflow refuses every other script by name with that row's `needs` text.
A proof that needs the kernel's own `ptrace` and seccomp user notification, which a Legion issue pod's gVisor kernel lacks, runs here too: `prepush-strace-experiment.sh` and `prepush-strace-control.sh`, each `dispatch_only` and started at the branch with `gh workflow run e2e.yaml --ref <branch> -f script=<name>`.
`.github/e2e-scripts.json` holds both lists, and a script in neither fails the run.

A person or a role starts one proof with a dispatch, and takes no devbox for it:

```sh
gh workflow run e2e.yaml --ref <branch> -f script=child-adoption   # one proof, at that branch's head, with or without the .sh
```

To build a live proof's daemon test driver with the Go race detector, dispatch it with `-f race=true`.
The default is `false`, and scheduled runs are unchanged.
Scripts that do not use the live driver do not read this option.

A nightly run makes the whole hosted set on `main`, but each `dispatch_only` row:
GitHub starts a scheduled run from the default branch alone, so it proves main's scripts, never a pull request's.

Read the result, and take the evidence:

```sh
gh run list --workflow e2e.yaml --limit 5
gh run view <run id>        # one job per proof, each named for its script, and which one failed
gh run view --log --job <job id>
gh run download <run id>    # every evidence directory the run uploaded
```

Each job writes its evidence to one directory and uploads it as `e2e-<script>-<run id>-<run attempt>`, on a pass and on a failure.
The job sets the evidence variable of the script it runs, as `.github/e2e-scripts.json` names each, so that script writes its transcript and its logs there:

- `ADOPTION_DELIVERY_EVIDENCE_DIR`

- `AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR`

- `BEHIND_ENTRY_FENCE_EVIDENCE_DIR`

- `BROKER_BOOT_RECOVERY_EVIDENCE_DIR`

- `CACHE_REMAKE_EVIDENCE_DIR`

- `CHILD_ADOPTION_EVIDENCE_DIR`

- `CLAIM_COMPACTION_EVIDENCE_DIR`

- `CLAUDE_PLUGIN_LAYOUT_KIND_EVIDENCE_DIR`

- `COMPOSED_WORKFLOWS_EVIDENCE_DIR`

- `CONFLICT_ACCEPTING_EVIDENCE_DIR`

- `CONFLICT_MERGER_EVIDENCE_DIR`

- `CONFLICT_NO_TAKEOVER_EVIDENCE_DIR`

- `CONFLICT_RETRO_EVIDENCE_DIR`

- `DELIVERY_RANK_EVIDENCE_DIR`

- `EXPERIMENT_EVIDENCE_DIR`

- `FORWARD_COUNT_CONTROL_EVIDENCE_DIR`

- `GATEWAY_CLASS_EVIDENCE_DIR`

- `HANDOFF_RECORDS_EVIDENCE_DIR`

- `ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR`

- `ISSUE_CREATE_EVIDENCE_DIR`

- `ISSUE_POD_START_EVIDENCE_DIR`

- `ISSUE_POD_START_SMALL_EVIDENCE_DIR`

- `LATE_COMPLETION_EVIDENCE_DIR`

- `LEFT_SESSION_CLAIMS_EVIDENCE_DIR`

- `LIVE_RIG_SMOKE_EVIDENCE_DIR`

- `LONG_HOLD_TOLD_EVIDENCE_DIR`

- `LOOK_NAMES_ITS_CHECK_EVIDENCE_DIR`

- `MERGE_WAIT_READABLE_EVIDENCE_DIR`

- `NATS_CALLOUT_SESSIONS_EVIDENCE_DIR`

- `OWNER_STEPS_CLIENT_EVIDENCE_DIR`

- `OWNER_STEPS_EVIDENCE_DIR`

- `PARENT_WAITS_EVIDENCE_DIR`

- `PHASE_ENTRY_CONVERGE_EVIDENCE_DIR`

- `PLAN_GUIDANCE_EVIDENCE_DIR`

- `PLAN_RATINGS_EVIDENCE_DIR`

- `PLAN_ROLES_EVIDENCE_DIR`

- `POD_AIRLOCK_EVIDENCE`

- `PREPUSH_STRACE_EVIDENCE_DIR`

- `PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR`

- `PROVIDER_ERROR_RETRY_EVIDENCE_DIR`

- `REGISTER_GATE_BASIS_EVIDENCE_DIR`

- `RELAUNCH_PLUGIN_CONTRACT_EVIDENCE_DIR`

- `RESULTS_MANY_HEADS_EVIDENCE_DIR`

- `RETRO_AFTER_CLOSE_EVIDENCE_DIR`

- `REVIEW_HEAD_RELAUNCH_EVIDENCE_DIR`

- `REVIEW_RANGE_EVIDENCE_DIR`

- `ROLES_EVIDENCE_DIR`

- `ROLE_PROFILE_KIND_EVIDENCE_DIR`

- `ROLE_PROMPT_RULE_EVIDENCE_DIR`

- `SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR`

- `SHARED_CLONE_EVIDENCE_DIR`

- `SHARED_REVIEW_EVIDENCE_DIR`

- `SILENT_WORKER_STOPPED_EVIDENCE_DIR`

- `STALE_PLUGIN_BACKGROUND_CONTROLS_EVIDENCE_DIR`

- `STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR`

- `STALE_PLUGIN_BACKGROUND_LIMIT_CONTROLS_EVIDENCE_DIR`

- `STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR`

- `STEP_RECORDS_EVIDENCE_DIR`

- `SUB_ARCHITECT_EVIDENCE_DIR`

- `TAR_PIN_EVIDENCE_DIR`

- `TASKS_EVIDENCE_DIR`

- `TASK_COPIES_EVIDENCE_DIR`

- `TURN_HOLD_DELIVERY_EVIDENCE_DIR`

- `TYPED_BLOCK_PARITY_EVIDENCE_DIR`

It also keeps the run's own output as `output.log` in the same directory, which is what `stage1-skeleton.sh`, `dispatch-claimant-delivery.sh`, `dispatch-broker.sh`, `verification-results.sh` and `check-states-publish.sh` leave a reader:
they take no evidence variable, and that output names the path of what each keeps: a work directory of its own, or each test's tables and go test's output under `TMPDIR` for `dispatch-broker.sh`.
