# engine-cases.sh

Run `scripts/e2e/engine-cases.sh --list` to list the daemon cases available in this checkout.
Each daemon case is a shell file directly under `scripts/e2e/engine-cases/`.
Additional arguments go to the selected case.
Live cases use the [single-node rig](single-node-acceptance.md) and its operator session, services and test repository.

Run `scripts/e2e/engine-cases.sh dispatch/tap-control` or `scripts/e2e/engine-cases.sh --tier dispatch tap-control` for the same Dispatch-only proof.
The launcher passes through the proof's verdict and exit status; the [Dispatch proof guide](engine-contract.md) gives its prerequisites and evidence files.
Only the combined launcher is in the proof inventory, under `elsewhere`.

`engine-cases.sh a2-mode-probe --source <legion binary> --issue <rig issue>` reads the issue's mode through `legion engine view`.
Run it in the rig directory so the binary reads that rig's `legion.yaml`.
A matching A2 fact prints `PASS`, an observed different mode prints `FAIL`, and an unreadable or missing fact prints `UNKNOWN` and exits 3.
An old Legion build that lacks `legion engine view` therefore cannot give a passing result.

`legion engine events --project <KEY> --after <sequence>` reads one page of Dispatch's typed events. `--config` selects the file with the Dispatch URL and project settings. The caller's `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, and identity-specific token variables supply the machine identity; Dispatch accepts the broker proof for that project's daemon session, not a bearer token.
Use the last printed event's `event_seq` to read the next page.
The command prints one event per line and exits non-zero without printing the page if an event cannot be decoded.

Use `scripts/e2e/engine-cases.sh engine-events --source <checkout>` with Go and the [single-node rig inputs](single-node-acceptance.md). The command uses the rig daemon's broker identity, not the driver's. The evidence directory retains the command's JSON Lines and the NATS control: the daemon's NATS user and the monitor receive the same event ID, while the equivalent daemon user without the engine subscription grant gets a permission error.

Run `scripts/e2e/engine-cases.sh v-engine-wait-order` with `LEGION_TEST_PG_DSN` to check that review readiness, evidence standing, and session facts wake the matching waits before their deadlines.
A session fact wait names the `request_id` and `state` from Dispatch, for example `{"type":"session.fact_recorded","request_id":"00000000-0000-4000-8000-000000000031","state":"running"}`. A matching fact in the same run can satisfy the wait even if it arrived before registration.

Run `scripts/e2e/engine-cases.sh dispatch/evidence-wait-order-test-first` for the control. Expect the review and evidence waits to fail and the session wait to pass. Then run `scripts/e2e/engine-cases.sh dispatch/evidence-wait-order` and expect all three to pass.
The live cases start a scratch Dispatch and NATS, not the single-node rig. Dispatch publishes a review round becoming ready, an acceptance becoming unread, and a merger taking its work. The proof applies those messages through the daemon's feed reader.

## Protected merge train

`engine-cases.sh merger-submits --source CHECKOUT` runs a real architect, implementer, tester and merger against a protected pull request.
Dispatch runs its existing merge bot in land mode, and the rig starts the matching merge-window worker.
The proof requires a draft that the merger makes ready, an architect's delivery binding, a queue event that wakes the merger before its deadline, and a merge by the train's GitHub App.
The proof matches the finalization that Dispatch published to the current merger's own session to a receipt in that session, before the report for its attempt.
If the session has no receipt, an earlier Dispatch publication timestamp proves the message reached its inbox before the report.
A late all-destinations timestamp alone cannot say which destination was late; that case is `UNKNOWN`.
An issue-topic card with the same event ID, or a card whose private recipient cannot be read, is also `UNKNOWN`.
The report must match the delivered pull request, head and merge commit.
The driver reads the delivery record; the merger does not need access to the issue's work record.
The merger's tool calls expose direct merge or native enqueue attempts; they are not evidence of a delivery.
It does not infer a merge from a green check, and an empty observation is not a pass.

Use a dedicated test repository reserved for this run.
Its default branch must allow squash merges and have an active ruleset requiring `merge-bot` from GitHub App `5341240`, with no native merge queue or bypass for the worker App.
The repository must have no open pull requests when the run starts.
Its `.github/workflows/ci.yaml` must run on `automation/merge-bot/**` pushes and report `ci-ok` at the staging commit (or have a single job named `ci`).
Any other required rules or head checks must also pass.
The rig reads these settings; it does not install an App, grant broker access, or change protection.
Do not use the shared smoke repository.

In addition to the [single-node inputs](single-node-acceptance.md), set:

- `SINGLE_NODE_REPOSITORY` to the test repository's `owner/name`, with no default.
- `SINGLE_NODE_IMPLEMENT_APP_ID` and `SINGLE_NODE_IMPLEMENT_APP_SECRET` to a different worker App and its broker GitHub App secret.
  That App needs permission to push the issue branch and create and mark its pull request ready, but no ruleset bypass.
- `SINGLE_NODE_TRAIN_APP_CLIENT_ID`, `SINGLE_NODE_TRAIN_APP_KEY_FILE`, and `SINGLE_NODE_TRAIN_INSTALLATION_ID` to the train App's client ID, a private file containing its PEM key, and its installation ID on this repository.
  The installation needs metadata, repository and pull request reads, Actions reads for staging, contents write for staging and merging, checks write, and workflow write access for the workflow-specific profiles.
- `SINGLE_NODE_TRAIN_BROKER_URL`, `SINGLE_NODE_TRAIN_BROKER_PROXY_URL`, and `SINGLE_NODE_TRAIN_BROKER_CA_FILE` to the broker, its airlock proxy, and the proxy authority's certificate file.
  The host's Google identity must be allowed to mint an identity token for Dispatch's existing `dispatch-writer` purpose account.
- `SINGLE_NODE_TRAIN_PROFILES` to the granted Dispatch land-mode profiles, separated by spaces: `GITHUB_MERGE_BOT_STAGE`, `GITHUB_MERGE_BOT_STAGE_WORKFLOWS`, `GITHUB_MERGE_BOT_LAND`, `GITHUB_MERGE_BOT_LAND_WORKFLOWS`, and `GITHUB_DISPATCH_CHECKS`.
  Dispatch requests those names at startup and refuses land mode if the broker does not serve one on the repository.
  `GITHUB_MERGE_WINDOW_LABEL` is optional and is not a substitute for a required profile.

Run `bash scripts/e2e/engine-cases.sh merger-submits --source CHECKOUT --expect held` first.
This run leaves the bot off, requires a ready, bound pull request, attempts an exact-head direct merge as the distinct worker App, and requires GitHub to refuse it for the missing `merge-bot` check.
The same judge must fail that observation for missing train evidence.
Repeat without `--expect held` to exercise the actual train.
To check an older set of merger prompts, run the same land-mode command with that source checkout; a native enqueue or direct merge attempt fails the case before it waits for a report.
The evidence lives under `runs/merger-submits/`.
`bash scripts/e2e/engine-cases.sh merger-submits --judge OBSERVATIONS.json` replays the judge without contacting any service.

## Engine delivery and close

Run `bash scripts/e2e/engine-cases.sh engine-delivery --source CHECKOUT` with the protected merge train inputs above.
Use the composed source checkout that includes the two-task `architect-a2-e3` fixture, the independent-pass and close readers, and the A2 worker tools.
Run one case at a time under the shared single-node rig lock.
Set `SINGLE_NODE_EVIDENCE_DIR` to a new directory for the four control runs and the unchanged run.
Each control builds Dispatch with one Go source overlay and must show its targeted failure before the unchanged case runs.
Use `--control unbound|self|legacy|open --source CHECKOUT` to run just one control.
The standalone judge exits 1 for the targeted failure; the driver proceeds only if it saw that verdict and the control's teardown succeeded.

For an unbound pull request, the issue work record and event say the independent pass is unknown, and the required check in the checks and results reads reports missing evidence.
The unbound control makes that check hold; it does not need to make the train take the pull request, because acceptance also needs a binding.
For the bound pull request, the train holds the exact head when the only attester has the implementer's agent key and takes it after a fresh agent passes.
An ordinary pull request uses its existing assignee acceptance and must not acquire an independent-pass check.

The judge joins the train's exact-head checks and merge journal to Dispatch's bindings, reports, issue events, close basis and close decisions.
It requires the finalization’s private Dispatch publication to the current architect and a wake on the matching declared wait.
It also requires separate task merges before the parent closes, and a child dependency that does not hold the unrelated task.
It checks open and intermediate delivery refusals, a protected carrier that contains the child’s file, a close from a session without custody, a defect held until withdrawal, and the parent's verified and cancelled close decisions.
An empty observer exits 3 as `UNKNOWN`.
Replay a run with `bash scripts/e2e/engine-cases.sh engine-delivery --judge PATH/engine-delivery/observations.json`.
