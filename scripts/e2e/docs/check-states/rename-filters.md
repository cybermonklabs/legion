# Rename filters

Run `CHECK_STATES_E2E_CASES=rename-filters bash scripts/e2e/check-states.sh`.

The listener's webhook route takes the checks that Dispatch's and Legion's own processes post as their own, and drops another App's run of Dispatch's check whether it comes before or after Dispatch's own run; Dispatch's CI reconcile takes Dispatch's own run as Dispatch's, finished or in progress, and keeps the window's run ordinary; and no such check proves a Verification check, whether a document's first version or a write over a stored document names it (case group `rename-filters`).
Spec R40 names the window's check `Legion merge order`; the `filter` row reads runs of that name and of the old name, `merge-window`, and compares the two verdicts.
The group's issues are filed in `acme/widgets`, and the daemon runs over the fake runtime; no agent runs.
Each row drives issues of its own; each issue of `filter`, `other-first`, `reconcile-mark`, `reconcile-running` and `status-name` has one pull request, and the issues of `cyclic` and `cyclic-edit` have none.
Every webhook goes to the real listener, signed as GitHub signs one.

The group's stack part, `rename-filters`, gives Dispatch four settings: `ENVOY_VERIFICATION_APP_ID=5341307`, the App that posts Dispatch's own check run, `Dispatch verification`, and that the listener is also given; `DISPATCH_APP_ID=5341305`, Dispatch's GitHub App, which posts the window's runs, so Dispatch's CI reconcile knows the window's App; `DISPATCH_TEST_CI_RECONCILE_INTERVAL=2s`; and `DISPATCH_TEST_CI_RECONCILE_AT_START=1`.
The listener's verification App is 5341307 in every run, and its merge window App is 5341305 (`ENVOY_MERGE_WINDOW_APP_ID`).
App 5341308 is an App no setting names.
The stand-in of GitHub answers each run with the App that posted it.
It lists a suite for each workflow run of GitHub Actions (15368) and one suite for each other App with runs at a head, as GitHub does; only a run of GitHub Actions has a workflow run.
The stand-in attributes a request that carries Dispatch's CI reconcile's User-Agent, `envoy-dispatch-ci-reconcile`, to that reconcile (`ci-reconcile`), and answers it as an installation's read.

The rows read the listener's CI record of the head in the bucket `envoy_ci_state`, the settlements the listener publishes on `notifications.github.acme.widgets.pr.<n>.checks` (each one's snapshot, failed and running groups, failing checks and check runs), and Dispatch's `check_states` and `ci_commit_statuses`.
A new settlement of a head the listener has already settled is what wakes a merger that waits on the head: Legion's roles wait on that subject.
The daemon is not read for a CI verdict: it applies no settlement to its record of a pull request, so the window's verdict is the settlement a merger reads.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `filter` | #n opened at H, `k3` with `ci_check` `acme-unit`; `acme-unit`'s success with its workflow run and suite; a `Dispatch verification` failure of App 5341307; a newer `Dispatch verification` run of App 5341307 in progress; a `Dispatch verification` failure of App 5341308; `Legion merge order` of App 5341305 in progress, then its failure, then a new `Legion merge order` run of App 5341305 posted already passed, as Dispatch posts its window runs; then a second issue's #m opened at H2, `acme-unit`'s success there, and `merge-window` of App 5341305 in progress, then its failure, then a new `merge-window` run posted already passed | H settles (`head-settles`) and `k3` is yes (`k3-from-acme-unit`); the failure of App 5341307 publishes a new settlement (`verification-rearms`) that names nothing failed (`verification-reddens-nothing`) with the snapshot unchanged (`verification-out-of-hash`), and the record marks the run as Dispatch's own (`verification-marked`); the run in progress publishes a new settlement rather than holding H, and no group names it (`verification-holds-no-settlement`); App 5341308's run is in no place of the record, which the row reads at least once, and in no settlement (`untrusted-dropped`); for each name at its head, no settlement follows while the window's run is in progress (`window-holds`); its failure publishes a new settlement (`window-wakes`) that names the run failed and failing and does not name Dispatch's run (`window-in-failed-group`) with the snapshot unchanged (`window-out-of-hash`), and the record marks the run as the window's own (`window-marked`); the passed run publishes a new settlement (`window-pass-wakes`); `k3` is still yes at H (`no-ci-proof`); with each name read as `<window>`, the failed groups and failing checks of the two failure settlements are the same (`window-same-verdict`) |
| `other-first` | #n opened at H, `k3` with `ci_check` `acme-unit`; `acme-unit`'s success with its workflow run and suite; a `Dispatch verification` failure of App 5341308, which reaches H before any `Dispatch verification` run of App 5341307; then a `Dispatch verification` failure of App 5341307 | H settles (`head-settles`); App 5341308's run is in no place of the record, which the row reads at least once, and in no settlement (`other-first-dropped`); the failure of App 5341307 publishes a new settlement (`own-after-other-rearms`) that names nothing failed and names App 5341308's run in no check run (`own-after-other-reddens-nothing`), and the record marks the run as Dispatch's own and holds App 5341308's run in no place (`own-after-other-marked`) |
| `reconcile-mark` | GitHub holds, at #n's H, `acme-unit`'s success, a `Dispatch verification` failure of App 5341307, one of App 5341308 and a `merge-window` success of App 5341305, and no `check_run` delivery of them reaches the listener; #n opened; H's last event dated an hour back in Dispatch's `pull_request_heads`, past the reconcile's ten-minute grace; legacy CI serving selected for the row, which starts Dispatch's CI reconcile | the listener holds no record of H before the reconcile runs, else the row reads UNKNOWN (`no-listener-record`); the reconcile reads H's check runs (`reconcile-read`) and writes the record (`reconcile-recorded`); App 5341307's run is marked as Dispatch's own (`reconcile-marks-own`); App 5341308's run is in no place of the record (`reconcile-drops-other`); the `merge-window` run of the window's App, which Dispatch knows, is ordinary, since only the listener first-marks the window's runs (`reconcile-window-ordinary`); the settlement of that record names Dispatch's run in no failed group and names App 5341308's run in no check run (`reconcile-reddens-nothing`) |
| `reconcile-running` | GitHub holds, at #n's H, `acme-unit`'s success and a `Dispatch verification` run of App 5341307 in progress, and no `check_run` delivery of them reaches the listener; #n opened; H's last event dated an hour back in Dispatch's `pull_request_heads`; legacy CI serving selected for the row | the listener holds no record of H before the reconcile runs, else the row reads UNKNOWN (`no-listener-record`); the reconcile records the run in progress (`reconcile-records-running`) and marks it as Dispatch's own (`reconcile-marks-running`); the settlement of that record names the run with no conclusion, and no running, failed or failing group names it (`reconcile-running-holds-nothing`) |
| `cyclic` | a new issue; a Verification document whose one check's `ci_check` names `Dispatch verification`, `Legion verification`, `legion-verdict`, `Legion merge order`, `merge-window` or `merge-bot`, each written alone; then the same document with `ci_check` `acme-unit` | each of the six is refused with 400 `INVALID_CI_CHECK` (`cyclic-refused`); the `acme-unit` one is taken with 201 (`cyclic-control`) |
| `cyclic-edit` | a new issue; a Verification document whose one check, `k9`, has `ci_check` `acme-unit`; then two next versions of it, one whose `k9` names `Dispatch verification` and one whose `k9` names `acme-lint`; then two edits through `POST /api/v1/artifacts/{id}/edits`, one that inserts a check `k10` whose `ci_check` names `Dispatch verification` and one that inserts it with `acme-lint` | the document is taken with 201 (`edit-stored`); the version and the insert that name `Dispatch verification` are each refused with 400 `INVALID_CI_CHECK` (`edit-refused`); the `acme-lint` version is taken with 201 and the `acme-lint` insert with 200 (`edit-control`) |
| `status-name` | #n opened at H, `k3` with `ci_check` `tester`; `acme-unit`'s success at H, which gives the listener a record of H (`record-held`), since a status delivery creates no record; then success statuses of the contexts `Dispatch verification`, `Legion verification`, `legion-verdict`, `tester` and `architect` at H, as the merge window App's webhook sends them | Dispatch's record holds each status (`statuses-reach`); the listener's record comes to hold each status and holds no check run of those names (`no-check-run`); `k3` is never yes at H (`status-proves-no-check`) |

Each wait for a settlement takes only a settlement that names the run the row just posted, with that run's conclusion.
In every row the stand-in's log holds no request attributable to state settlement (`settler-requests`).
`reconcile-mark` and `reconcile-running` each select event serving again when they end.

## Controls

Each planted fault is run alone and changes no test file.

1. Removing the listener's mark of Dispatch verification runs: `filter` finds the failed run of App 5341307 in the settlement's failed group, and fails at `verification-reddens-nothing`.

2. Dropping `Legion merge order` runs of the window's App from the listener's record: the listener publishes no new settlement when the window's run completes, and `filter` fails at `window-wakes`.

3. Accepting a `ci_check` that names `Dispatch verification`: `cyclic` fails at `cyclic-refused`.

4. Letting a commit status of a check run's name stand in for it: `status-name` finds a check run or a yes of `k3` from the status, and fails.

5. Passing no verification Apps to the writer of Dispatch's CI reconcile: `reconcile-mark` finds Dispatch's run unmarked, and fails at `reconcile-marks-own`.

6. Letting the reconcile's writer keep a Dispatch verification run of another App: the record's `Dispatch verification` entry is then not Dispatch's marked run, and `reconcile-mark` fails at `reconcile-marks-own`, before it reads `reconcile-drops-other`.

7. Letting a window run re-arm the head only when the record already holds that run, so a run posted finished re-arms nothing: `filter` fails at `window-pass-wakes`.

8. Letting Dispatch's CI reconcile first-mark the window's runs: `reconcile-mark` fails at `reconcile-window-ordinary`.

9. Letting the listener drop another App's `Dispatch verification` run only when the record already holds a run of that name: App 5341308's run, which comes first, stays in the record, and `other-first` fails at `other-first-dropped`.

10. Letting Dispatch's CI reconcile record only finished runs: the record never holds Dispatch's run in progress, and `reconcile-running` fails at `reconcile-records-running`.

11. Letting a write over a stored document skip the `ci_check` rules: the next version whose `k9` names `Dispatch verification` is taken, and `cyclic-edit` fails at `edit-refused`; `cyclic`, whose documents are first versions, still passes.
