# On a GitHub-hosted runner

[`.github/workflows/e2e.yaml`](../../../.github/workflows/e2e.yaml) runs either a package's named Go tests or a proof script on `ubuntu-24.04`.

## Named Go tests

Use a pushed branch or tag in `cybermonklabs/legion` and its full 40-character commit hash.
The job refuses the request if that hash differs from the event's commit or the checked-out `HEAD`.

```sh
request_id=$(uuidgen)
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch-or-tag> \
  -f expected_sha=<commit-sha> \
  -f "request_id=$request_id" \
  -f go_test='packages/daemon:./internal/backoff:TestSleepEndsWithItsContext'
```

Give one module directory relative to the checkout, one package relative to that module (`.` or `./path`), and a comma-separated list of exact top-level Go test names.
The job uses the toolchain version in that module's `go.mod` and does not activate the checkout's `go.work`.
Do not set `script` in the same dispatch.
The job accepts no patches, regular expressions, subtest names, arbitrary Go flags or environment variables.
Use `-f race=true` for the Go race detector or `-f services=true` for PostgreSQL 18 with the same extensions and settings as CI, plus NATS with JetStream enabled.
Each flag defaults to `false`.
If GitHub rejects the new inputs, update the branch from `main` so that it contains the named Go workflow, push it, and use the new full commit hash.

Use the run URL printed by `gh workflow run`; the number after `/actions/runs/` is the run ID.
If the command does not print a run URL or ID, find the exact title containing the unique `request_id` you sent:

```sh
gh run list --repo cybermonklabs/legion --workflow e2e.yaml --event workflow_dispatch \
  --limit 100 --json databaseId,displayTitle,url \
  --jq ".[] | select(.displayTitle == \"E2E proofs · $request_id\") | [.databaseId, .url] | @tsv"
```

Use the ID only when one title matches.
When that run completes, download its evidence:

```sh
gh run download <run-id> --repo cybermonklabs/legion --name named-go-test-<run-id>-<attempt>
```

The artifact contains the checkout hashes, selection, tool and optional service versions, raw Go JSON events, standard error, and non-hidden files under `LEGION_GO_JOB_ARTIFACTS`.
`results.json` records the Go exit code and the overall verdict; `verdict.tsv` gives one result per requested name.
The results come from Go's terminal test events.
For the `packages/envoy` Go module, the shared skip checker also judges skipped tests and subtests.
It does not apply to the separate `packages/envoy/infra` module.
The hosted route and the off-box Job both check that each reported skip has a decision and matches a Go event.
An unexpected subtest skip makes the requested test `SKIP` even if Go reports the parent passed.
If the test also needs a missing image helper, its result is `NOT_RUN` instead.
An allowed skip does not change a passing verdict.
A test or subtest that needs an unavailable NATS or event-store image helper marks itself as not run.
The named Go runner records a requested test with that mark as `NOT_RUN` only if its parent test finished without a failure.
It returns exit 4 and prints `VERDICT skip` if there was no failure.
A configured helper that fails still causes a test failure.
The artifact includes `envoy-skip-check.json` and the checker log for Envoy.
`MISSING` means that Go completed the package successfully without a terminal event for that test.
`ERROR` means the job could not establish a verdict, for example because setup failed, the package did not compile, or the Go event stream was unreadable.
An overall `ERROR` can retain individual `PASS` results if the package process failed after those tests passed.
Only an overall `PASS` makes the GitHub job successful.
For a refusal before Go runs, read the job's failed step and the checkout or selection evidence it produced.

Send no private source, patches, credentials or test data to this public workflow, including in its inputs or published evidence.
Use [the daemon Go build Job](daemon-go-job.md) for private inputs, unpushed commits, or tests that need the worker image.

## Proof scripts

The workflow runs one hosted proof per job, against a PostgreSQL service.
Every script the `hosted` list of `.github/e2e-scripts.json` names runs there, and the `test-x86_64` job of `ci.yaml` also runs `stage1-skeleton.sh`, as the Bazel test `//scripts:stage1_skeleton_test`.
A proof whose row sets `omp` gets the Oh My Pi `.omp-pin` names, installed by `.github/actions/install-omp` and named to the script as `LEGION_OMP_PATH`:
`role-prompt-rule.sh`, `late-completion.sh`, `claim-compaction.sh`, `provider-error-retry.sh`, `live-rig-smoke.sh`, `message-refused-rig.sh` and each `first-message-*.sh` proof but `first-message-pod-kind.sh` run their panes on it, each pane answered by a model stand-in of its driver's own, so they need no model route.
`shared-review-kind.sh` also uses that pinned build for its reviewer sessions; its real-Oh-My-Pi subtests send Bash and GetState requests directly and make no model requests.
`plan-guidance.sh` needs that installed build for the startup tool probe that `legion config check` runs.
None of them needs a secret, and none there may:
No API key goes into this repository, and a smoke test which calls a model runs in the deployment repository on workload identity federation.
The workflow refuses every other script by name with that row's `needs` text.
A proof that needs the kernel's own `ptrace` and seccomp user notification, which a Legion issue pod's gVisor kernel lacks, runs here too: `prepush-strace-experiment.sh` and `prepush-strace-control.sh`, each `dispatch_only` and started at the branch with `gh workflow run e2e.yaml --ref <branch> -f script=<name>`.
`.github/e2e-scripts.json` holds both lists, and a script in neither fails the run.

A person or a role starts one proof with a dispatch, and takes no devbox for it:

```sh
request_id=$(uuidgen)
gh workflow run e2e.yaml --ref <branch> -f script=child-adoption -f "request_id=$request_id"
```

To build a live proof's daemon test driver with the Go race detector, dispatch it with `-f race=true`.
The default is `false`, and scheduled runs are unchanged.
Scripts that do not use the live driver do not read this option.

For a manually dispatched proof, use the returned run ID, or [find the exact request title](#named-go-tests) if no ID was returned.

A nightly run makes the whole hosted set on `main`, but each `dispatch_only` row:
GitHub starts a scheduled run from the default branch alone, so it proves main's scripts, never a pull request's.

For a nightly proof, list scheduled runs and select the ID of the run you want:

```sh
gh run list --repo cybermonklabs/legion --workflow e2e.yaml --event schedule --branch main \
  --json databaseId,createdAt,headSha,url
```

With either ID, read the result and download the evidence:

```sh
gh run view <run id>        # one job per proof, each named for its script, and which one failed
gh run view --log --job <job id>
gh run download <run id>    # every evidence directory the run uploaded
```

Each job writes its evidence to one directory and uploads it as `e2e-<script>-<run id>-<run attempt>`, on a pass and on a failure.
The job sets the evidence variable of the script it runs, as `.github/e2e-scripts.json` names each, so that script writes its transcript and its logs there:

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

- `FIRST_MESSAGE_COMPLETION_EVIDENCE_DIR`

- `FIRST_MESSAGE_FAILED_KEEP_EVIDENCE_DIR`

- `FIRST_MESSAGE_LIFECYCLE_EVIDENCE_DIR`

- `FIRST_MESSAGE_PHASE_EVIDENCE_DIR`

- `FIRST_MESSAGE_POD_EVIDENCE_DIR`

- `FIRST_MESSAGE_RECEIPT_EVIDENCE_DIR`

- `FIRST_MESSAGE_REMOVED_EVIDENCE_DIR`

- `FIRST_MESSAGE_REVALIDATE_EVIDENCE_DIR`

- `FIRST_MESSAGE_REVIEWER_WAIT_EVIDENCE_DIR`

- `FIRST_MESSAGE_SCOPE_EVIDENCE_DIR`

- `FIRST_MESSAGE_STOPPED_EVIDENCE_DIR`

- `FIRST_MESSAGE_SUSPENSION_EVIDENCE_DIR`

- `FIRST_MESSAGE_UNKEPT_EVIDENCE_DIR`

- `FORWARD_COUNT_CONTROL_EVIDENCE_DIR`

- `GATEWAY_CLASS_EVIDENCE_DIR`

- `HANDOFF_RECORDS_EVIDENCE_DIR`

- `HELD_MERGE_CLOSE_EVIDENCE_DIR`

- `ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR`

- `ISSUE_CREATE_CLIENTS_EVIDENCE_DIR`

- `ISSUE_CREATE_EVIDENCE_DIR`

- `ISSUE_POD_START_EVIDENCE_DIR`

- `ISSUE_POD_START_SMALL_EVIDENCE_DIR`

- `LATE_COMPLETION_EVIDENCE_DIR`

- `LEFT_SESSION_CLAIMS_EVIDENCE_DIR`

- `LIVE_RIG_SMOKE_EVIDENCE_DIR`

- `LOOK_NAMES_ITS_CHECK_EVIDENCE_DIR`

- `MERGE_WAIT_READABLE_EVIDENCE_DIR`

- `MESSAGE_REFUSED_RIG_EVIDENCE_DIR`

- `MISSED_TURN_END_EVIDENCE_DIR`

- `NATS_CALLOUT_SESSIONS_EVIDENCE_DIR`

- `OWNER_STEPS_CLIENT_EVIDENCE_DIR`

- `OWNER_STEPS_EVIDENCE_DIR`

- `PANE_ENVIRONMENT_TMUX_EVIDENCE_DIR`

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

- `RESULTS_MANY_HEADS_EVIDENCE_DIR`

- `RETRO_AFTER_CLOSE_EVIDENCE_DIR`

- `REVIEW_HEAD_RELAUNCH_EVIDENCE_DIR`

- `REVIEW_RANGE_EVIDENCE_DIR`

- `ROLE_PROFILE_KIND_EVIDENCE_DIR`

- `ROLE_PROMPT_RULE_EVIDENCE_DIR`

- `ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR`

- `SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR`

- `SHARED_CLONE_EVIDENCE_DIR`

- `SHARED_REVIEW_EVIDENCE_DIR`

- `STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR`

- `STEP_RECORDS_EVIDENCE_DIR`

- `SUB_ARCHITECT_EVIDENCE_DIR`

- `TAR_PIN_EVIDENCE_DIR`

- `TASKS_EVIDENCE_DIR`

- `TASK_COPIES_EVIDENCE_DIR`

- `TYPED_BLOCK_PARITY_EVIDENCE_DIR`

It also keeps the run's own output as `output.log` in the same directory, which is what `stage1-skeleton.sh`, `dispatch-claimant-delivery.sh`, `answers-cursor.sh`, `dispatch-broker.sh`, `verification-results.sh`, `check-states-publish.sh` and `architecture-kinds.sh` leave a reader:
they take no evidence variable, and that output names the path of what each keeps: a work directory of its own, or each test's tables and go test's output under `TMPDIR` for `dispatch-broker.sh`.
`consumer-lag-judge-fixtures.sh` and `trees-in-flight-judge-fixtures.sh` take no evidence variable and keep nothing else: `output.log` is their whole result.
