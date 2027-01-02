# agent-system-harness-enrolment.sh

`agent-system-harness-enrolment.sh` checks the harness's broker identity against the copy's real broker, not against a stand-in.
It runs as COMMAND of [`agent-system.ts --harness`](agent-system.md#legion-harness):

```sh
bun scripts/e2e/agent-system.ts --binaries DIR --harness -- bash scripts/e2e/agent-system-harness-enrolment.sh
```

It has two groups of checks, which it reports apart.

## Legacy pod enrolment

The `legacy` group asks the broker three times for a pod enrolment as the service `legion-harness` with `agent-secrets enroll --pod`, which logs in at `POST /v1/launcher-credentials/token` and enrols at `POST /v1/enrollments`.
Each token is one that the copy's API server binds to a Pod object that never runs.
This group says nothing about `POST /v1/harness-enrollments` or about `legion-harness roles`.

| Check | Token | The broker must |
| --- | --- | --- |
| `valid-enrolment` | `legion/central-harness`, audience `agent-secrets` | take it: `agent-secrets enroll` exits 0, writes an enrolment, and the broker logs no refusal |
| `wrong-namespace` | `services/central-harness`, audience `agent-secrets` | refuse it with status 403 and code `ACCOUNT_NOT_LISTED`, and issue no enrolment |
| `wrong-audience` | `legion/central-harness`, audience `cipher` | refuse it with status 401 and code `TOKEN_INVALID`, and issue no enrolment |

A refusal passes only when the broker's log, written while the client ran, has a line on one of those routes with that status and code.
The script reads the route, the status and the code from a JSON line's fields or from a text line's words, and keeps nothing else of the line.
A refusal with another status or code fails.
A client that ends otherwise with nothing of the kind in the broker's log, for example with exit 7 on a reset connection, is `INCONCLUSIVE`.

## The harness's own enrolment

The `harness` group runs in the `roles` form alone (`--settings` puts a role on `legion`), where the copy's start has waited for `harness/ready.json`.
It checks `POST /v1/harness-enrollments` through `legion-harness roles` itself:

| Check | What passes |
| --- | --- |
| `roles-enrolment` | `roles` still runs, and its ready file names the enrolment that its enrolment file holds, with a lease end |
| `roles-wrong-namespace` | a `roles` of the script's own, with the copy's command line (`harness/roles.argv.json`) and a pod token of `services/central-harness`, writes no ready file, exits 1 with `legion-harness roles: enrol the harness pod at the broker:`, and the broker logs 403 `ACCOUNT_NOT_LISTED` on that route |
| `roles-wrong-audience` | the same with a pod token of audience `cipher`, and 401 `TOKEN_INVALID` |
| `lease-keep` (`--lease keep`) | `roles` rewrites its ready file with the same enrolment and a later lease end, and runs on |
| `lease-lose` (`--lease lose`) | after the script deletes the harness's Pod object, `roles` removes its ready file, then exits 1 with `legion-harness roles: the broker lease is lost:`, and the broker logs a refusal on that route |

Each lease check waits `LEASE_WAIT_SECONDS` (960), longer than the broker's default lease of 900 seconds, whose renewal comes at a third of it.
A build of `legion-harness` whose `roles` lacks a part that it needs ends the copy's start, so COMMAND does not run and the copy exits 2.

## Evidence

`ENROLMENT_CASE_OUT` (the directory of `AGENT_SYSTEM`, then `enrolment-case`) gets `summary.json`: for each check, its group and route, its verdict, why, the client's exit, the enrolment it got, and the broker's records as `{route, status, code}`.
The client's output, the broker's log lines and the tokens stay in a directory of the script's own, which it removes at exit, and neither the console nor the summary prints them; a last line of `roles` that it keeps has any token-shaped text masked.
The exit code is 0 when each check passes, 1 when one fails, and 2 when none failed and one is `INCONCLUSIVE` or could not run.
