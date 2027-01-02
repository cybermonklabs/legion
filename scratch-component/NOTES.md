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
