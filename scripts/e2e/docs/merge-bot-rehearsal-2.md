# Merge bot rehearsal 2: a staged group against TRAIN's full suite

[`merge-bot-rehearsals/rehearsal2.py`](../merge-bot-rehearsals/rehearsal2.py) runs rehearsals 2a and 2b of INFRA-7964 on cybermonklabs/legion in `stage` mode, and calls the judge.

- 2a: one group at the largest allowed size gets the same verdict as TRAIN's full suite at the same staging commit.

- 2b: one group with a planted break is refused, and the refusal names the planted member and test.

The judge is `merge-bot-check build-shadow` (Verification v166, `c-build-shadow`).
It reads every source itself: Dispatch's stagings, groups and comments, the bot's Jobs and objects, the cluster's audit log, GitHub, and the runs that this runner starts.
The runner gives it what it cannot make itself, and keeps its exit (0 PASS, 1 FAIL, 3 UNKNOWN, 2 bad arguments) and output.

## What the runner makes

- TRAIN's full suite at the 2a staging commit.
The merge train tests no group since 2026-12-29, and no `legion/full-suite` status exists on staging or `main` commits.
So the runner runs every test of `bazel query //...` at that commit: each RULE row whose class ends in `_test` and whose tags lack `manual`.
The tests go in `legion-remote-test --bazel` parts of at most 130 labels, each label in exactly one part, with the tool's own Bazel flags and no size filter.
A test that only Arm can run goes in an `--arch arm64` part.
Each part's run record (`gs://theorem-build-io/out/legion/<run>/run-record.json`) is one `--train-run` of the judge.

- The `--query-dir` files of each staging commit: `<commit>.jsonl` from `bazel query --output=streamed_jsonproto //...`, and `<commit>.json` with that query's commit, exit and count of RULE rows.

- For 2b, the planted break's record: one comment on INFRA-7964 that names `#<number>` and the test's full label, posted before the planted group's first staging starts.
The judge finds the comment and compares its time with the staging's start.

The runner writes each step's files under `--work` and is safe to run again.
A part that already has a Job is not started again; `status` reads its end from the bucket.

The test split by platform uses the repository's platforms `//bazel/remote:linux_x86_64` and `//bazel/remote:linux_arm64`.
The merge bot's build plan defaults to `@rules_go//go/platform:linux_amd64`, which Bazel refused as a platform at `99ad2770` ("does not provide PlatformInfo", run `20261231T202838Z-99ad2770b6b1-689d`).

## The real run: the first stagings after the release that holds `t-second-run-build`

BOT chose that release for both rehearsals, because the judge requires the second run of a failed first run, and 2b always fails its first run.
`W` is the work directory, `R` is `scripts/e2e/merge-bot-rehearsals/rehearsal2.py --work $W`.

Before the groups start:

1. Read the serving Dispatch release, and check that it holds `t-second-run-build`'s merge commit and serves the build tester: a new staging of Legion answers `"tester": "build"`.
Write down that time from `date -u` as `T0`.

2. For 2b, the planted pull request's owner opens it with one test that fails at its head and passes on `main`, and keeps it out of any group until step 3 is done.
The runner does not open it.

3. Record the planted break before its group can start:
`python3 -I $R plant --pr <number> --head <40-hex head> --test //<package>:<target> --post`.
It refuses when a staging of today or yesterday already holds that pull request at that head, and it posts the comment with the time from the clock.
Then the pull request may become ready.

While the groups run:

Give each rehearsal group's base exactly one accepted run of `main` that ends before the bot decides on the group's first run (BOT, 2027-01-01).
The bot reads `main`'s runs at the base only at that decision, and takes exactly one accepted run or none, so a run that ends later does not count; with no such run the judge reads the train comparison as UNKNOWN.
Nobody holds merges to `main` for a rehearsal: the bot stages at whatever head `main` has, so the base is known only when the staging appears.
So start the run at the staging's `base_sha` the moment the staging appears, or keep one started at each new head of `main` while the rehearsal waits for its groups.

The run starts only through `t-main-full-run`'s recovery start, the operator route `POST /api/v2/merge-bot/main-run-recovery` with the repository and the commit, which the plan puts in the release that holds `t-build-cache`, the same release as `t-second-run-build`.
BOT makes that call with the staging's `base_sha`, through the `dispatch` command that `t-main-full-run` adds for the route, and Dispatch writes an audit row with the caller and the commit.
The route's caller kind is `CallerServiceAlone`, per BOT on 2027-01-01, route not yet built: a verified service-account token, or the broker token of an account entry that names no person and no project, which BOT's lane takes from the secrets broker (`skill://agent-secrets`).
An agent session cannot make the call with today's commands: `dispatch api` takes only `/api/v1` paths, and `dispatch proxy` forwards only reads and issue comments.
On 2027-01-01 no branch held the route yet (checked: `origin/main` `7c025339` and the heads of #15158, #17621, #19260, #19423 and #19911), so before the rehearsal, read its `CallerRule` in the release under test and check that it names `CallerServiceAlone`.

The train's full workflow is no fallback (BOT, 2027-01-01): `.github/workflows/ci-full.yaml` at `origin/main` `7c025339` starts only on `pull_request`, with no `workflow_dispatch`, and the judge counts only a `main` run of the build service with a result in Dispatch's staging answer, not a GitHub run.

If the judge reads UNKNOWN for the base, the rehearsal takes the next group of the same kind.

After both groups ended:

4. Keep the stagings of each day since `T0`: `python3 -I $R stagings --day <YYYY-MM-DD>`.

5. Choose the 2a staging: `python3 -I $R pick --day <day> --size <largest size> --tester build`.
The largest size is the group's own `size` in Dispatch; on 2026-12-31 agent-infra's `dispatch/Pulumi.prod.yaml` gave `mergeBotGroupSizes` 8 for Legion.
Check that the picked staging started after `T0`, or pass `--staging <id>`.

6. Find the 2b staging: `python3 -I $R wait`.
It reads Dispatch until a staging that holds the planted head has ended, and fails when one started before the record.

7. List `//...` at both staging commits: `python3 -I $R query --commit <staging sha> --base <its base_sha> --query-dir $W/qd`, once for each.

8. Run TRAIN's full suite at the 2a staging commit:
`python3 -I $R parts --commit <2a sha>`, then `python3 -I $R launch --commit <2a sha> --max-jobs <n>`.
If the bot deletes its staging branch before the parts end, first push the commit to a branch of your own, so that each Job can fetch it.
Before `launch`, compare agent-infra's `dispatch/build-tester/native-job.json` of the serving release with the parts' environment for the tests tagged `requires-docker` or `requires-userns`.
On 2026-12-31 both ran in legion-remote-test's pod runner with no sandbox runtime, no Docker daemon and host user namespaces, so the parts take no `--grade-docker`; the dry run's `parts.json` keeps that comparison under `tagged_tests`.
If the bot's template has changed, run those tests in parts of their own with the matching `--class` or `--grade-docker`.

9. `python3 -I $R status --commit <2a sha>` must exit 0: every test of the query in exactly one stored run record.
It writes `train-runs.json` and prints the `--train-run` arguments.

10. Build the judge at lane Checkers5's pushed commit, `python3 -I $R judge-build --ref <commit>`, since the pod runs no `go build`.

11. Judge:
`python3 -I $R judge --name real --judge-bin <binary> --group <2a sha> --planted <2b sha> --train-runs $W/train/<2a sha 12>/train-runs.json --objects gs://theorem-build-io/out/legion/ --query-dir $W/qd --cluster theorem-multikueue --project theorem-agent-infra --namespace builds --principal 'serviceAccount:theorem-agent-infra.svc.id.goog[dispatch/dispatch]'`.
That principal follows the form the audit log gives other Workload Identity accounts; before the run, read the identity of the first bot Job create with `gcloud logging read 'protoPayload.methodName="io.k8s.batch.v1.jobs.create" AND protoPayload.resourceName:"namespaces/builds/jobs/mbb-"' --project theorem-agent-infra --format='value(protoPayload.authenticationInfo.principalEmail)'`, and use what it prints if it differs.
`judge-real.json` keeps the exit, the output and the judge's `--record`, which `merge-bot-check build-shadow --from-file` replays.
The judge reads Dispatch with `DISPATCH_URL` and `DISPATCH_TOKEN`; without a token, `judge` runs itself again under `dispatch proxy`, whose socket [`dispatch-tcp.py`](../merge-bot-rehearsals/dispatch-tcp.py) serves on a loopback port.

## The dry run of 2026-12-31

No build-tester staging existed yet, so the dry run takes a recorded GitHub-tester staging of the largest size, `01a2ccbb-8fa2-7685-a4b5-db04f1e7dc1b` (commit `99ad2770`, base `bf4433ed`, 8 members, verdict `splits`).
The judge fails such a staging with "tested by github, not the build service", and its Job, object and audit lines read UNKNOWN or FAIL; the dry run proves the runner's half: the query files, the full suite's parts and their coverage.

On 2027-01-01 the full suite at `99ad2770` ran in 38 parts, and `status` read 38 run records that cover the 4,896 tests of `//...` once each.
The preview judge at lane Checkers5's `83f747c0` exited 1 with "tested by github" for both stagings, and its `--from-file` replay gave the same exit and the same output.
Its controls: leaving one part out gave "no read part tested ... a --train-run may be missing" (UNKNOWN), and a `--planted` staging that passed gave "the bot passed the planted group" (FAIL).
