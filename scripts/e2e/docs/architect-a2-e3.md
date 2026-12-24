# Two-task Architect A2 case

```sh
scripts/e2e/engine-cases.sh architect-a2-e3 --source CHECKOUT [--kit DIR]
```

Use the [single-node rig inputs and teardown](single-node-acceptance.md), including the operator's GitHub credential, the model route, and distinct implement and review Apps on the test repository.
Use a clean source checkout with the Architect A2 workflow, Dispatch's independent-pass check and defect routes, and finalization messages to merger sessions.
The case also needs Go with `--kit` to build the merge-window worker from the source checkout.

Use an isolated repository whose `main` requires only the `gate` job.
The job fails when `.fail-me` is on the branch.
The driver creates a scratch issue with two pull requests and an undelivered child issue.
The two pull requests merge into the smoke repository's `main`.
The driver updates the right branch through GitHub's update-branch operation after the left pull request merges.
The merge-window worker classifies the actual revisions from a local bare repository that the driver fetches from GitHub.

The driver holds the first failing check's webhook until it sees three running workers. Before releasing the webhook it checks that Dispatch has not sent the failure notice. The tester checks its file at the pinned commit and reports that independent result, not the gate verdict. A new attempt with the first implementer's agent key starts from the failing revision and removes `.fail-me`.

The evidence lives in `runs/architect-a2-e3/` under the rig's evidence directory. `judge.txt` prints one result per row; a missing observation is `UNKNOWN` and exits nonzero.

| Row | Evidence |
| --- | --- |
| 1 | Dispatch's committed delivery bindings, architect waits, per-task terminal and protected-merge events, and verified issue close. The launch prefix holds the merger's first turn until the architect declares a typed wait for its running receipt. |
| 2 | A single `legion state` snapshot of the three shared workers and their live process directories and inodes; a separate live snapshot for the keyed reviewer. |
| 3 | The implementer's unmodified shared checkout, the requested reviewer and tester target refs, the keyed reviewer's `HEAD`, and the failed request's `checkout_mismatch` fact as read by the architect. |
| 4 | The held and released check, the delivered tester notice, the failing job link in both runtime handles, the tester's content result, and the successful gate on the fixed pull request that merges. |
| 5 | Worker reports joined to Legion's attempt IDs, GitHub reviews posted by the reviewer, the corresponding Dispatch review rounds, and the approval and acceptance evidence before and after each head change. |
| 6 | The right head's independent-pass check before and after the fresh tester's report, joined to the implementer's own pass, the published failed independent pass and the tester's request. |
| 7 | A defect filed by the right merger's session, its obligation, the verified-close refusal that cites only that defect, the architect's withdrawal and the later verified close. |
| 8 | The managing parent's refused verified close of the undelivered child, followed by its reasoned cancellation and the child's status event. |

Run `bun test scripts/e2e/lib/architect-a2-e3.test.ts` without the rig. The tests run the same judge on a synthetic passing transcript and on a separate fault in each row. They do not verify live delivery, launch or GitHub behavior.

## Checks on the merged build

Run each mode with a fresh scratch issue and retain `after-judge.txt` with the rig evidence:

```sh
scripts/e2e/engine-cases.sh architect-a2-e3-after-merge fix --source CHECKOUT
scripts/e2e/engine-cases.sh architect-a2-e3-after-merge fix-no-record --source CHECKOUT
scripts/e2e/engine-cases.sh architect-a2-e3-after-merge fix-no-code --source CHECKOUT
scripts/e2e/engine-cases.sh architect-a2-e3-after-merge carry --source CHECKOUT
```

`fix` keeps the two failures separate. The left task introduces and then removes `.fail-me`; the job must pass on the changed head, not after a retry of the original run. The right branch has its own `runs/<issue>/.flaky-once` marker from before the task changes. The optional smoke workflow fails once at that head. The assigned implementer must record the outside failure in Dispatch and retry only that job, without changing the head. The fixture reads both job logs, the testers' notices, the two fix handles, the dated handoff and invocation records, and the GitHub run attempts.

The driver checks that the real failed webhook, while held, does not satisfy the delivery judge. `fix-no-record` submits a real job-only retry without writing the handoff. `fix-no-code` submits a worker report at the unchanged failing head and stops before any merge. These control cases succeed only when the evidence judge returns the expected failure.

`carry` first records independent file checks on both pull requests. It then pushes a note outside the left check's inputs and checks that Dispatch drops the earlier pass and credits a new tester's result. After left merges, it advances the right branch by only a merge of `main`. Dispatch must carry the original right result to that exact head without another tester request or check run. The driver saves the original records and runs three controls on copies: a carried left pass, a stale right pass, and a removed left result. It does not change Dispatch's recorded result.

Use `bun test scripts/e2e/lib/architect-a2-e3-after.test.ts` to test the verdicts without GitHub or the rig.
