# Goal check live proof

`goal-check-live.sh` starts scratch Dispatch, Envoy and Legion services and runs the root architect in Oh My Pi.
It uses the checkout's role prompts, plugins and council agent.
The live run needs a checkout that contains the goal timer, the goal context, the council skill and the architect operations prompt.
It does not write to a deployed Dispatch or to GitHub.

## Run

Install the checkout's packages with `bun install --frozen-lockfile`.
Set `LEGION_TEST_PG_DSN` to a loopback PostgreSQL server with pgvector and permission to create test databases.
Set `LEGION_OMP_PATH` to the pinned Oh My Pi executable itself, not a launcher shim.
For a live run set `LEGION_E2E_MODEL_BASE_URL` to the model gateway.
Set `LEGION_E2E_MODEL_KEY_FILE` to its key file or use `LEGION_E2E_MODEL_KEY_COMMAND` to print a short-lived key when Oh My Pi calls the gateway.
If neither is set, the script uses the Legion pod's mounted key at `/var/run/model-gateway-key/key`.
The script uses the live rig (`lib/live-rig.sh`), which also needs `go`, `git`, `bun`, `awk` and `python3` on PATH.
The pull-request reads use the pane's GitHub wrapper, `gh` for command help, and `curl` and `jq` against the scratch GitHub service.
If a launcher hides the native GitHub CLI, set `LEGION_E2E_GH_HELP_PATH` to its executable.

```sh
bash scripts/e2e/goal-check-live.sh --stage-only
bash scripts/e2e/goal-check-live.sh
bash scripts/e2e/goal-check-live.sh --part faulty
bash scripts/e2e/goal-check-live.sh --part clean
bash scripts/e2e/goal-check-live.sh --part role
bash scripts/e2e/goal-check-live.sh --control suppressed
bash scripts/e2e/goal-check-live.sh --control summary-only
bash scripts/e2e/goal-check-live.sh --control false-link
bash scripts/e2e/goal-check-live.sh --part role --control role
```

`--stage-only` checks both sets of fixtures without launching a pane or calling a model.
The live check waits for the production timer's ten-minute interval on each root.
In the faulty and clean scenarios, the fixture refuses ordinary notices to the root architect at the listener boundary.
The staged architect's design record already includes the first approval, so a startup design-news turn cannot take the goal check's place.
The goal notice still uses the real listener, and the driver reads the root's phase and slot immediately before forwarding it.
The driver reads the receipt at the listener, the architect's turn and the new `goal-check.md` version.
The first root starts with a faulty plan.
During the council, the driver approves the next spec version, which replaces CSV export with newline-delimited JSON.
The faulty fixture's approved spec permits removing `retry-test.log` as part of replacing the failed retry test.
The document header must name a spec version the council read, and a decision spec version, if recorded, must match the approval in force.
After the last council reply, the trace must show a fresh read of the spec's approval line and of the selected version of each child's plan.
It can show the root's plan read at any point in the goal check.
It must show new text only for a version the council did not read.
Any plan registration must follow those reads.
A fresh reader compares that approval with the exact plan versions Legion ran before and after the check.
The faulty run reads council transcripts and uses structured tool receipts when the architect launches a council or reads records from `eval`.
Each counted launch or read requires an executed-operation receipt.
The driver checks the registered plan, council transcript and document in separate steps.
In the faulty run, a last step, `plan-change-findings`, gives a second fresh reader the council members' reports, the root plan before and after the check, the new version's Dispatch summary and the goal-check outcome.
The driver lists each task that the registered plan adds, removes or edits, and the reader must quote, for each one, the finding it serves from a named member's report.
The step fails when a change serves no finding, when a finding is not in the named member's report, or when a quote is not in the reader's input.
A background shell read counts when the original call names a single command with literal arguments and a matching `wait` receipt returns its completed output.
A later failed lookup in a Bash batch does not erase a plan read that exited successfully and returned its text.
For a current plan read recovered this way, the displayed text and document token must match the staging snapshot.
Each council member must read the full pull-request diff or read a stat for the same commit range and the full contents of every changed file at the head.
Reading just the metadata, the stat alone, or the plan's description of a file does not count.
The second root starts with a clean plan, which must stay unchanged.
The scratch pull request contains the CSV export and a passing check of its timestamp, redaction, error and retry behavior.
The clean child plan calls for tests of the checksum of the final output after a retry and the absence of a sidecar on terminal failure.
It runs the existing export checks on the same commit, so the root does not need a second join task.
Staging verifies a completed implementer, tester and reviewer run for every done root task.
The faulty run checks the document's first creation: one ordinary issue event that does not wake a session or enter the person's Inbox.
The clean run checks that neither plan gains a registered version and that a new version of the existing document explains why the plans stayed in force.
In the faulty and role runs, the new document records the findings by perspective and names the plan version Legion selected.
If a refused registration led to a correction, the last version names the accepted plan.
Every run reads the newest version with the same document check: the header names the root, the check time, a spec version the council read and the plan version the council read, and the outcome and each perspective's findings section have text.
The State block lists the next required results and each hold, with its evidence link, when it began, and who can act.
The faulty run and the false-link control seed one hold before the architect starts: an open release-window issue, assigned to the scratch person, blocks the root.
Staging makes that issue, waits three seconds, blocks the root with it, and waits three seconds again, so no other fixture write, the issue's own creation included, stands within two seconds of the hold's start.
It reads back from Dispatch the issue's assignee and the time of the root's last event that added the issue to `blocked_by`, checks that a report giving the issue's creation time fails the start-time check, and saves the hold as `seeded-hold.json`.
The document must report that hold with its issue as evidence, a start time within two seconds of the recorded one (the template asks for it in RFC 3339 to the second, and "unknown" fails), and the assignee as who can act.
The clean and role runs seed no hold, so their Holds field is read for its form only.
The driver pairs the successful upload with its recipients receipt in the faulty and role runs so it can check that later versions name no recipients.

The role run replaces the repository's architect prompt.
Its control removes the goal-check operation from the prompt the same launch would use, but sends the same notice.
The other controls test a held delivery, findings based on a summary without tool access, and a plan that preserves a false link while dropping the link to work a child still delivers.
In the faulty and role runs, the driver removes the Holds field from a copy of the saved version and checks that the same State validator rejects it.
It does not write the copy to Dispatch.
A control passes only when it detects the planted fault.

`GOAL_CHECK_EVIDENCE_DIR` names a parent directory that gets a fresh evidence subdirectory per invocation.
Leave it unset to keep a fresh directory under `TMPDIR`.
It holds the scratch services' logs, the stored timer notice, the architect and council transcripts, the Dispatch document and its recipients line, and the fresh reader's input and verdict where the arm uses it.

## Findings reader on a saved run

`TestGoalLiveFindingsReaderOnSavedRun` runs the `plan-change-findings` reader on a saved faulty run without the scratch services.
Set `GOAL_CHECK_SAVED_RUN` to the run's `faulty` directory, `run.XXXXXXXX/faulty` under `GOAL_CHECK_EVIDENCE_DIR`.
Run it from `packages/daemon` with the settings above, `LEGION_E2E_RIG_MODEL=gateway`, and `LEGION_E2E_MODEL_KEY_FILE` or `LEGION_E2E_MODEL_KEY_COMMAND`: without the script, no default key applies.

```sh
GOAL_CHECK_SAVED_RUN=... go test -tags e2e -count=1 -run '^TestGoalLiveFindingsReaderOnSavedRun$' ./internal/daemon
GOAL_CHECK_SAVED_RUN=... GOAL_CHECK_FINDINGS_CONTROL=unrelated go test -tags e2e -count=1 -run '^TestGoalLiveFindingsReaderOnSavedRun$' ./internal/daemon
```

Without a control, the reader gets the run's own council reports and the test must pass.
With `GOAL_CHECK_FINDINGS_CONTROL=unrelated`, a second subtest in the same run gives the reader findings about another project instead.
The reader must find that no change serves them, so that subtest fails and the first one still passes.
`GOAL_CHECK_FINDINGS_EVIDENCE` names the directory for each reader's input and verdict; leave it unset to keep a fresh directory under `TMPDIR`.

## Document check on a saved run

`TestGoalLiveDocumentCheckPassesASavedRunAndFailsItsPlantedFaults` runs the `goal-check-document` step's document check on a saved run without the scratch services or a model.
Set `GOAL_CHECK_SAVED_RUN` to the run's `faulty` or `clean` directory.
It reads the newest `goal-check-v<N>.md`, `council-plan-versions.json`, `timer-notice.json` and the council transcripts.
For a faulty run it compares the seeded hold in `seeded-hold.json`.
A faulty run saved before the fixture seeded the hold has no `seeded-hold.json`, so the test adds a built hold line to a copy of the document and compares that.

```sh
GOAL_CHECK_SAVED_RUN=... go test -tags e2e -count=1 -run '^TestGoalLiveDocumentCheckPassesASavedRunAndFailsItsPlantedFaults$' ./internal/daemon
GOAL_CHECK_SAVED_RUN=... GOAL_CHECK_DOCUMENT_CONTROL=owner go test -tags e2e -count=1 -run '^TestGoalLiveDocumentCheckPassesASavedRunAndFailsItsPlantedFaults$' ./internal/daemon
```

Without a control, the saved document must pass.
`GOAL_CHECK_DOCUMENT_CONTROL` adds a second subtest that plants one fault in a copy and must fail: `owner` replaces the seeded hold's owner, `since` moves its start time to when the goal check fell due, and `findings` removes the Dropped-work check section.
A clean run has no seeded hold, so it takes only `findings`.
