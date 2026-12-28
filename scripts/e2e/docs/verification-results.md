# verification-results.sh

The proof runs Dispatch, a JetStream server, two local service fixtures and the real `dispatch` command.
It checks where a result stands when live pull-request events change its comparison or attribution.

```sh
bazel test //scripts:verification_results_test
```

The target suite runs four independent tests, each with its own PostgreSQL database and declaration of every binary it runs.

| Case | What it checks |
| --- | --- |
| `k-compared-commit-the-bases-each-check-names` | The API and command name the same open and merged heads, the landing on the default branch and an explicit `--at` commit. After a pushed head changes, they report the event's own update time. |
| `k-attribution-what-decides-a-pull-request-issue` | Live events and refreshes store the deciding issue. One eligible title key beats a body trailer. A child's head is not the parent's basis. |
| `k-explicit-trailer-ownership` | Prose mentioning a different issue does not move a fixed head owned by a body trailer. Envelope intake, refresh and delivery-row reads agree on the owner and the standing result. |
| `k-quoted-evidence-moves-nothing` | Quoted pull-request evidence cannot move either linked issue's work, displace the closed issue's standing result or change another repository's canonical pull request. |

The attribution fixture updates the fake GitHub head and timestamp before publishing its synchronize event.
If merged-envelope delivery fails, the proof prints that first error and snapshots its stored effects, pull-request state, the fake GitHub's recorded requests and the intake consumer before ending the case.
Dependent delivery-row checks run only after that prerequisite succeeds.

`k-quoted-evidence-moves-nothing` runs two shapes of quoted evidence, which `testdata/quoted-metadata-neutral.json` names `first` and `second`.
Each shape takes six paths: the live envelope, the complete refresh, the merged envelope, the partial completion, the single input backfill and the bulk stored inputs.
While the second shape's paths run, the case also checks that the first shape's pull request still has no owner.
`//scripts:verification_results_quoted_evidence_first_test` runs the first shape's six paths.
`//scripts:verification_results_quoted_evidence_second_test` stores the first shape through its live and merged envelopes, then runs the second shape's six paths with that check.

For a direct run, install the repository's Bun dependencies and use a fresh loopback PostgreSQL database with pgvector.
The script resets this database, so do not point it at a database with data you need.
Tools: `go`, `bun`, `curl`, `psql`, `openssl`, `python3`.
Cases: `k-compared-commit-the-bases-each-check-names`, `k-attribution-what-decides-a-pull-request-issue`, `k-explicit-trailer-ownership`, `k-quoted-evidence-moves-nothing`.

```sh
DATABASE_URL='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/verification-results.sh
```

Set `VERIFICATION_RESULTS_E2E_CASES` to a comma-separated list to run only named cases.
It is for a direct run.
A build Job holds a run to the `Cases:` field above, and the client takes that name through `--env`, since no step owns it: such a Job renders, runs, and then ends with no verdict and exit 3, naming each case the run left out ([Script steps](daemon-go-job.md#script-steps)).
`k-quoted-evidence-moves-nothing/first` and `k-quoted-evidence-moves-nothing/second` select one shape of that case, and the case's own name selects both.
A run fails when the list names a case or a shape that the driver does not declare.
`DISPATCH_BIN` and `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` can select a prebuilt server or another checkout's command for a control.
A server that gives a body trailer precedence over an eligible title key must fail the first attribution case.
The script prints the retained log directory on failure.
