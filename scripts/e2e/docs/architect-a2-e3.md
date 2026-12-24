# Two-task Architect A2 case

```sh
scripts/e2e/engine-cases.sh architect-a2-e3 --source CHECKOUT [--kit DIR]
```

Use the [single-node rig inputs and teardown](single-node-acceptance.md), including the operator's GitHub credential, the model route, and distinct implement and review Apps on the test repository. Use a clean source checkout containing the E3 Dispatch, daemon and agent changes; an E1-only build cannot produce the checkout and receipt evidence. The case also needs Go with `--kit` to build the merge-window worker from the source checkout.

Use an isolated repository whose `main` requires only the `gate` job. The default smoke repository's job fails with `.fail-me` in the branch. The driver and real agents write only to one scratch Dispatch issue, that issue's branches and pull requests, and the two merges into the smoke repository's `main`. The driver updates the right branch through GitHub's update-branch operation after left merges. The merge-window worker reads a local bare repository that the driver fetches from GitHub, so Dispatch classifies the actual revisions without using the scratch App credential against GitHub.

The driver holds the first failing check's webhook until it sees three running workers. Before releasing the webhook it checks that Dispatch has not sent the failure notice. The tester checks its file at the pinned commit and reports that independent result, not the gate verdict. The fresh implementer starts from the failing revision and removes `.fail-me`.

The evidence lives in `runs/architect-a2-e3/` under the rig's evidence directory. `judge.txt` prints one result per row; a missing observation is `UNKNOWN` and exits nonzero.

| Row | Evidence |
| --- | --- |
| 1 | Dispatch's committed delivery bindings, architect waits, per-task terminal and protected-merge events, and verified issue close. The launch prefix holds the merger's first turn until the architect declares a typed wait for its running receipt. |
| 2 | A single `legion state` snapshot of the three shared workers and their live process directories and inodes; a separate live snapshot for the keyed reviewer. |
| 3 | The implementer's unmodified shared checkout, the requested reviewer and tester target refs, the keyed reviewer's `HEAD`, and the failed request's `checkout_mismatch` fact as read by the architect. |
| 4 | The held and released check, the delivered tester notice, the failing job link in both runtime handles, the tester's content result, and the successful gate on the fixed pull request that merges. |
| 5 | Worker reports joined to Legion's attempt IDs, GitHub reviews posted by the reviewer, the corresponding Dispatch review rounds, and the approval and acceptance evidence before and after each head change. |

Run `bun test scripts/e2e/lib/architect-a2-e3.test.ts` without the rig. The tests run the same judge on a synthetic passing transcript and on a separate fault in each row. They do not verify live delivery, launch or GitHub behavior.
