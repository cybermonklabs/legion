# verification-results.sh

The proof runs Dispatch, a JetStream server, two local service fixtures and the real `dispatch` command.
It checks where a result stands when live pull-request events change its comparison or attribution.

Tools: `go`, `bun`, `curl`, `psql`, `openssl`, `python3`.
Cases: `k-compared-commit-the-bases-each-check-names`, `k-attribution-what-decides-a-pull-request-issue`, `k-explicit-trailer-ownership`, `k-quoted-evidence-moves-nothing`.

Run it with the [build Job's script step](./daemon-go-job.md#script-steps), `--step 'script:scripts/e2e/verification-results.sh'`, or as the Bazel suite:

```sh
bazel test //scripts:verification_results_test
```

The suite runs three independent tests, each with its own PostgreSQL database and declaration of every binary it runs.
The action's deadline includes service shutdown and the shell verdict.
The four child services start identity-checked shutdown together.
The shell waits for them before deleting scratch or printing its verdict, so the driver's case summary is not the final result.

| Case | What it checks |
| --- | --- |
| `k-compared-commit-the-bases-each-check-names` | The API and command name the same open and merged heads, the landing on the default branch and an explicit `--at` commit. After a pushed head changes, they report the event's own update time. |
| `k-attribution-what-decides-a-pull-request-issue` | Live intake and delivery reconciliation store the deciding issue. One eligible title key beats a body trailer. A child's head is not the parent's basis. |
| `k-explicit-trailer-ownership` | Prose mentioning a different issue does not move a fixed head owned by a body trailer. Envelope intake, delivery reconciliation and delivery-row reads agree on the owner and the standing result. |
| `k-quoted-evidence-moves-nothing` | Quoted pull-request evidence cannot move either linked issue's work, displace the closed issue's standing result or change another repository's canonical pull request. |

The attribution fixture updates the fake GitHub head and timestamp before publishing its synchronize event.
If merged-envelope delivery fails, the proof prints that first error and snapshots its stored effects, pull-request state, the fake GitHub's recorded requests and the intake consumer before ending the case.
Dependent delivery-row checks run only after that prerequisite succeeds.

Dispatch's delivery reconcile runs every 250 ms here, so no check may count on a quiet stretch between two passes.
The driver holds the reconcile's lease where it reads what an envelope alone wrote, since a pass would repair a wrong owner before the read.
It takes the same lease to rewrite a delivery row, since a pass already under way stamps the row as judged without judging the rewrite.

Once the cases are over and Dispatch still runs, the clean-up ends it with KILL.
A TERM would wait 5 s for a reader of its GitHub rate messages, and this proof runs none.

For a direct run, install the repository's Bun dependencies and use a fresh loopback PostgreSQL database with pgvector.
The script resets this database, so do not point it at a database with data you need.

```sh
DATABASE_URL='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/verification-results.sh
```

For a direct run, set `VERIFICATION_RESULTS_E2E_CASES` to a comma-separated list to run only named cases.
The build Job requires every case in `Cases:` above.
Passing a filter through `--env` that skips any of them ends the Job with no verdict and exit 3, naming the cases it did not run ([Script steps](./daemon-go-job.md#script-steps)).
`DISPATCH_BIN` and `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` can select a prebuilt server or another checkout's command for a control.
A server that gives a body trailer precedence over an eligible title key must fail the first attribution case.
The script prints the retained log directory on failure.
