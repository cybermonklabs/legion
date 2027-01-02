# prod-run.sh

The rehearsal uses the whole daemon, scratch Dispatch, Envoy, real Oh My Pi and a real model.
The repository is a local bare Git repository behind the existing GitHub test fixture.
This rehearsal does not test GitHub merge protections.
It gives the approved scratch issue a three-task plan through the real Dispatch command, then reads the architect's actual `register_plan` tool response with [`lib/plan-answer.ts`](lib/plan-answer.md), which binds the legion tool's result to the `register_plan` call by its id, as [`single-node-acceptance.sh`](single-node-acceptance.md) reads it.
On a build with public joined steps disabled, the plan must be refused because it requests `tester+reviewer`; any other answer fails the rehearsal at once.
No other role may start on that issue, read after the refusal, after the capture and after the cleanup; the cleanup's removal of the owned branch is read only once the branch was seen to exist.
A successful rehearsal reports that refusal; it does not report a passed acceptance run or a merge.

## Inputs

Use a build job to build the kit, not the local proof machine.
Choose a main commit that still refuses joined steps, one before the joins lift, and use it for `--build-ref`.
Use a clean checkout of that commit for `legion` (`packages/daemon`, `./cmd/legion`) and `dispatch` (`packages/envoy`, `./cmd/dispatchd`).
In a commit older than the move to `cmd/dispatchd`, build `dispatch` from the server's directory before the move.
Build those and `dev-oidc-issuer` with the Go version declared in the checkout and with Go build information enabled.
Add only `packages/daemon/internal/daemon/prod_run_live_test.go` from the rig to that checkout and build `driver` with `go -C packages/daemon test -c -buildvcs=true -tags e2e -o "$KIT/driver" ./internal/daemon`.
The driver build, unlike the two service builds, then has `vcs.modified=true`; the daemon code compiled into the driver comes from the specified main commit.
That commit is older than the nats-server stamp rule and holds no `packages/envoy/scripts/nats-server-stamp.sh`, so the driver takes no stamp flags.
Build `envoy-listener` and render `grants.json` at the checkout's two pins with the commands in [the shared rig](lib/live-rig.md).
Do not replace the pinned listener with the build of Dispatch.

Run from the checkout holding this script and its installed Bun dependencies.
Use its corresponding Oh My Pi executable and a loopback PostgreSQL server reserved for this run.
Supply an authenticated Anthropic-shaped model route with `LEGION_E2E_MODEL_BASE_URL`, `LEGION_E2E_MODEL` and either `LEGION_E2E_MODEL_KEY_COMMAND` or `LEGION_E2E_MODEL_KEY_FILE`.
Model credentials go through the rig's file or command, never in arguments or evidence.
Use an installed `nats-server` through `LEGION_E2E_NATS_BIN` to avoid an on-box build.

```sh
export LIVE_RIG_PREBUILT="$KIT"
export LEGION_OMP_PATH="$OMP_BIN" LEGION_E2E_NATS_BIN="$NATS_BIN"
export LEGION_TEST_PG_DSN="$SCRATCH_PG_DSN"
export LEGION_E2E_MODEL_BASE_URL="$MODEL_BASE_URL" LEGION_E2E_MODEL="$MODEL"
export LEGION_E2E_MODEL_KEY_COMMAND="$MODEL_KEY_COMMAND"
bash scripts/e2e/prod-run.sh --scenario rehearsal --build-ref "$MAIN_COMMIT" --evidence-dir "$OUT/rehearsal"
```

The output directory must not exist, and its parent must exist.
The run keeps build information, the saved plan, Dispatch CLI output, the actual refusal and the shared rig's logs in that directory.
On Linux, the launcher uses the repository's process subreaper so an unrelated process with an unreadable environment does not fail the run's cleanup check.
Share only sanitized excerpts; raw logs are private run material.

## Reading acceptance records

`bun scripts/e2e/prod-run-judge.ts run-1 < evidence.json` judges a run of the joined task's one merge, and `run-2` a run of two merges; [`prod-run-judge.md`](prod-run-judge.md) lists each rule.
`evidence.json` contains the independently transcribed plan's task IDs and role words in `plan`, the issue's key and the items of its `GET /api/v2/issues/{key}/step-tasks` in `steps.issue` and `steps.tasks`, and task-keyed copy and pull request inventories in `copies` and `prHeads`.
Use the actual default branch in `defaultBranch`.
In `merges` retain each task, pull request number, base, merge commit SHA, merge time and landed paths.
For `early`, retain the time the daemon applied that merge in `appliedAt`, not the GitHub merge time.
In `checks` retain the distinct merge SHA and the recorded times when its post-merge check opened and passed; retain the automatic close time in `closed`.
Read `crossNeed` (a task block reference and satisfaction time) from the other scratch issue, not from a predicted schedule.
The judge does not establish where the records originated, validate Git ancestry, or prove how GitHub enforced the repository rules; retain those independent readings.

A missing record returns `UNKNOWN` rather than a pass or a `FAIL`.
For an acceptance claim run the corresponding negative control against the same judge with the run's actual evidence before reading its unmodified result.
