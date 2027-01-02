# LoginComponent, part 13 B
- base f4b718303a0e; wip branches legion/INFRA-9351.wip-component-<n>
- red1 571969006ac2 (tests on an empty core); component-1 3bb8b7211797 (core, defaults 1/2Gi); then defaults 700m/1Gi from INFRA-9600
- envoy-infra has no changelog package: .github/changelog-packages lists packages/envoy only
- BROKER_NATS_WAKE_READERS added to the plan's list
- settings: map[string]pulumi.StringInput so that the preview knows the names
- component-2, -3, -red3 are wrong: component-2 has no core (the list of files came too late). Right ones: component-4 (core, 700m/1Gi), component-5 (gcp), red5 (gcp tests on an empty component)
- the runner takes `--test-arg '-test.run=...'` as two arguments
- guides in tree/: infra README, nats-hub.md, infra ARCHITECTURE.md, deploy README, one fragment. They name what parts 6, 7, 8, 9 and A bring: check each name there once those branches are on main. Open: the page operate.md (A's text on ENVOY_LOGIN_WITHOUT_CIPHER first), `envoy-login: build` in .dispatch/architecture/envoy-infra.md (part 6's note first), a link to cmd/envoy-login/README.md
- text for operate.md once A is on main, behind its section "The NATS login's tables without the broker": "On GKE the component `gcp:EnvoyLogin` runs this command before each copy of the program starts, and sets `ENVOY_LOGIN_WITHOUT_CIPHER`, where its input `signInService` is set. [Deploy the login](infra README) has the order of a first deploy. Give the component the id that the command prints, as `databaseId`, with the next deploy."
- the steps left: runs of component-5 and red5, the three stored faults in full, the guides' commit (msg-docs.txt, files-docs.txt), the tests with envoylogin.Load
- run: bash run.sh NAME SHA TITLE --bazel LABEL ... ; commit: see the head of this file's folder, commit1.sh
- component-8: the pull request as one commit on f4b718303a0e (files-pr.txt, msg-pr.txt, body.md). Later changes: commit1.sh component-<n> f4b718303a0e... component/tree msg-pr.txt $(cat files-pr.txt)
- Main, 06:10Z: names, ports, Secret entries and sizes are frozen (INFRA-9600 uses them). settingnames stays whole, part 6's test reads it in one direction
- red states: red1 (core), red5 (gcp, provider), red7 (the core forgets a row: TestALoginSetupCanGiveEverySettingOfTheProgram), red8 (no sentence for the records file)

## State on 2 January, 07:15Z

- **The pull request's branch:** `legion/INFRA-9351.login-component`. First commit `cfd05561da6cb7e99feeb9e4bb261fcce16eae9e` (`wip-component-9`), head `f44bd364cdf519a04d0124d1a8a50122e6608692` (`wip-component-11`), base f4b718303a0e. Later commits on it only add: AWS's builder stands on it.
- **The guides:** `wip-component-10` = `4e5312f36b26df302576c68930faaa88b25289be` on that head. They wait for parts 8 and 9. `main` has changed `infra/README.md` and `infra/docs/nats-hub.md` since (#22169), so they need a look at a rebase.
- **Body texts:** `body-first.md`, `body-second.md`.
- **Runs at the head:** `run-11` (all labels), `run-11m` (the stored faults), `run-9` (all labels at the first commit).
- **Red runs:** `run-red11` (no AWS form), `run-red12` (`settings` refuses both platforms).
- **A run with a test name on `gcp_test` always ends as FAILED:** the wrapper's check of the components' inputs refuses a filter. Read the tests' own lines.

## State on 2 January, 07:40Z

- **Green at f44bd364cdf5:** all labels, 41 of 41 (run `20270102T071312Z-f44bd364cdf5-be79`), and the three stored faults (run `20270102T071312Z-f44bd364cdf5-4ffd`).
- **Conflict with main** in `infra/core/BUILD.bazel`, in the `deps` of the core test: keep only the line of `settingnames`. `wip-component-12` is the merge of 59277aff5742 into the branch, made with `merge.sh` from `tree-merge/`. Run `run-12` holds all labels at it.
- **Waits for the program's `answer` mode (part 7):** a test that puts the setups of `loginSetups()` through `envoylogin.Load`. Part 6's `Load` (64ecbe0df51) refuses `ENVOY_LOGIN_MODE=answer`.
- **Not checked by the component:** part 6's `Load` takes `ENVOY_LOGIN_DATABASE_ID` only as a UUID in its usual form. The component takes each text that is not empty, so a wrong id shows only at the start of a copy.
- **LoginJudge** (part 6) carries the two files of `settingnames` too. They have to stay byte for byte the same on both branches.

## State on 2 January, 07:52Z

- **The pull request's branch** stands at the merge `fbb67e4d6a80` (`wip-component-12`). Main opens the pull request on it.
- **Two commits wait for their run,** then they go to that branch as a fast-forward: `2a718df3997b` (2 processors and 2Gi for each copy) and `8c7c1c9c04a5` (`programRecords`, `wip-component-14`). Runs `run-14` and `run-red14` (the red state `44ba5d75b48f`).
- **The guides** are `wip-component-15` = `d75e6ad0eb57`, on `8c7c1c9c04a5`. They also wait for #22819, which brings the command `envoy-broker program-records first` and the file.
- **The memory** is asked at INFRA-9600's architect. Without an answer 2Gi stays.
- **LoginJudge** has to take `settingnames.go` once more when `8c7c1c9c04a5` is on the pull request's branch: it has 68 names there.

## State on 2 January, 08:58Z

- **The repair of the review** is `9f4e7c145e7b` (`wip-component-16`), on `8c7c1c9c04a5`. Its red state is `27665591452e` (`wip-component-red16`). Runs: `run-16`, `run-mut16`, `run-red16`.
- **When `run-16` and `run-mut16` are green:** push `9f4e7c145e7b` to the pull request's branch as a fast-forward, put the runs into `body-first.md`, give Main both, and tell LoginJudge that `settingnames.go` has 68 names.
- **Not in it:** a wait before the stop, since part 8 gives the program that wait (plan line 1054). Main has the question.
- **The guides** with the repair's rules are `wip-component-17`, on `9f4e7c145e7b`. `docs.py` and `docs2.py` make them.
