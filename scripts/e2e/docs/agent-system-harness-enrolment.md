# agent-system-harness-enrolment.sh

`agent-system-harness-enrolment.sh` checks the harness's broker identity against the copy's real broker, not against a stand-in.
It runs as COMMAND of [`agent-system.ts --harness`](agent-system.md#legion-harness):

```sh
bun scripts/e2e/agent-system.ts --binaries DIR --harness -- bash scripts/e2e/agent-system-harness-enrolment.sh
```

It asks the broker three times for a pod enrolment as the service `legion-harness`, each with a token that the copy's API server binds to a Pod object that never runs:

| Check | Token | The broker must |
| --- | --- | --- |
| `valid-enrolment` | `legion/central-harness`, audience `agent-secrets` | take it: `agent-secrets enroll` exits 0 and writes an enrolment |
| `wrong-namespace` | `services/central-harness`, audience `agent-secrets` | refuse it, and issue no enrolment |
| `wrong-audience` | `legion/central-harness`, audience `cipher` | refuse it, and issue no enrolment |

For each, it prints what `agent-secrets` said and the lines that the broker logged meanwhile.

With `--lease lose`, in the `roles` form (`--settings` puts a role on `legion`), it then deletes the harness's Pod object, so that the broker refuses the next renewal, whose token no longer names a live pod.
The check passes when `roles` removes `harness/ready.json` before it exits 1 with `the broker lease is lost`.
`--lease keep` is its control: nothing is deleted, and `roles` must keep its ready file and run on.
Each waits `LEASE_WAIT_SECONDS` (960), longer than the broker's default lease of 900 seconds, whose renewal comes at a third of it.

`ENROLMENT_CASE_OUT` (the directory of `AGENT_SYSTEM`, then `enrolment-case`) gets a directory for each check and `summary.json`.
No token or key stays in it.
The exit code is 0 when each check passes, 1 when one fails, and 2 when a check could not run.
