**Outcome:** A daemon's database no longer holds the old design step `decisions` once this release has started on it, and the daemon's code no longer filters such rows out.

**Why:** INFRA-10507. No daemon has written this step since the contract entry `20261202213731_decisions-step-gone`, but rows of it stayed, and nine places of the daemon's code left them out. The migration that deletes them also needs a rollback check that still accepts it after the next release, while nothing about the rows has changed.

**Change:**

- **The migration `20270102031700_decisions_step_gone`** deletes the step's rows of `design_gates` and `readmitted_approvals`, takes the step out of each queued publication of an issue's design gates, and clears it where an issue names it in `ready_pending_step`. Each other gate stays as it is.
- **It holds no other daemon up for long.** It waits at most half a second at a time for a row that another daemon holds, lets every row go, and tries again. After 15 seconds it fails, and the daemon's restart runs it again.
- **The daemon's log says what went,** also where nothing did: `removed the design-gate step decisions: 0 design gates, …`. The daemon now logs each warning that a migration raises.
- **A rollback record can list the `words` that its audit looked for.** `migration-rollback-check` then accepts the migration against a later release too, while each line of the daemon's Go and SQL files that holds one of the words is the same as in the audited release. It prints how many lines it compared, or each line that differs.
- **The description of Dispatch's API no longer lists the step in two answers,** the design gates of an issue and the advice about a superseded approval. No row can hold it. The two writes still take it and drop it.

**Proven by:**

- **The migration, on PostgreSQL:** `TestTheMigrationRemovesEachRowOfTheDecisionsStepAndSaysHowMany` starts from a store with rows of both the old step and the kept ones, and reads back each table and the daemon's log: after the upgrade, after the way back, and after the roll forward. `TestTheDecisionsMigrationHoldsUpNoOtherDaemonWhileItWaitsForARow` writes beside the waiting migration.
- **A tree that had such rows still passes its gates:** `TestATreeWithRowsOfTheDecisionsStepPublishesItsOtherGatesOnceMigrated` goes from the migration to the approval of both steps, and each publication names those two alone.
- **The new tests fail on the old code** at `7b608c32ef`, each for its own reason, but for the two parts named below.
- **The static part of the rollback check** (`migration-rollback-check --static`) accepts both statements against 60.0.1 and against this branch's base. It refuses the same base without the filters, and names the 17 lines that are gone.
- **A patch of another project setting keeps the gated steps:** `TestAPatchOfAnotherProjectSettingKeepsTheGatedSteps` reads them in the answer, in the event and in the project list. It fails when the write of `proven_sessions` or of `default_repository` also clears them (two controls).
- **The suites that this change reaches:** @SUITES@

**Not proven:**

- **The migration on a real project's database.** It has run on test databases alone.
- **The replay of the rollback check,** which runs the previous release's tests on the new schema. The `Daemon rollback` workflow does that, and it does not run on a draft.
- **Two parts of the new tests pass on the old code too,** so they guard what was already so: `TestARecordAppliesToNoReleaseThatItsAuditDoesNotReach`, and the case "a publication is held" of `TestTheDecisionsMigrationHoldsUpNoOtherDaemonWhileItWaitsForARow`.
@KNOWN@

Chain: based on `legion/INFRA-10507.step-values` (#20252) at `b4296b2d794783998767776180981f49d06bbb2b`, its final head. This pull request stays a draft until #20252 is on `main`.

**Joined with the merge train:** commit `04c794870faa60fc40baa93276b425537c5aa686` on `scratch/INFRA-10507-daemon-step-train` is this head merged with #20252 and the train's group `g0102-5b`, at `eb50b83d06`. Three files conflicted, and I solved them by keeping both sides: `accepted.go` and `rollback_test.go` of `migration-rollback-check`, and `internal/platform/pg/migrate.go`. Once the group is on `main`, I merge `main` here with the same solution.

## What the check did at 60.0.1

The record first named 59.3.0 as its newest audited release, and the check refused it against 60.0.1: #22054 had changed two lines of `internal/dispatch/wire.go` that hold a word. I then read 60.0.1. Only the address and two field names of the publication to Dispatch changed, and each file that reads, filters or queues these rows is as it was. So the record now names 60.0.1. @RELEASES@

## The small findings of the review of #20252

They are from [that review](https://github.com/cybermonklabs/legion/pull/20252#pullrequestreview-6588843656). Done here:

- The reviewer's record reads the primary document of an issue only when it does not already hold the document that the text stands in.
- The name of the old step stands with the API's two writes that take it, and no longer in the Inbox's SQL.
- `DocumentRole` is a plain type, and the view of a gated step uses `legionDesignStep`.
- The comment and the title in the two tests say what is true now, and the lost case about a patch of another setting is back.
- The two answers no longer list the step.

Not done, and why:

- **A past project event that names the step.** A read of a past time would then miss the gate of the spec. Production has no such event among 338, as the review counted, and no build that can serve now writes one. A repair would add again a reader of the old form, which INFRA-10507 removes.
- **The hint and the advice in `20270101052003_artifacts_decisions_role_cleared.up.sql`.** That migration must not change once it is on `main`.

## What the check cannot see

`CONTRIBUTING.md` says it with the rule: the comparison does not see a later release that treats these rows differently without adding, removing or changing a line that holds one of the words. The words of this record are in `accepted.go`. For the reviewer: would each line that reads or sends such a row hold one of them?

Two words that I left out, and why:

- **The bare `DesignGatesPublish`** also stands in the list of outbox kinds in `record/outbox.go`, which changes with each new kind, as it did in 58.0.0. `DesignGatesPublish{` and `record.DesignGatesPublish` find the lines that build, decode or send one.
- **`"decisions"`** stands in the example values of `api/answers.go`, which #20252 changes. `removedDecisionsStep` finds the daemon's own use of the word.

## Contract change census

- **Rows of the step** in the daemon's database. Writers: none since the contract entry `20261202213731_decisions-step-gone`. Readers: the filters marked `design-gate-rows`, which this change deletes with their line in `root-deletes.txt`. Search: `git grep -n "design-gate-rows\|design_gates\|readmitted_approvals\|ready_pending" -- packages/daemon`.
- **The queued publication** (`design_gates_publish`). Dispatch takes it, and still drops the step from a write, so an old daemon that sends one is answered as before.
- **The record of `migration-rollback-check`** gets the optional field `words`. It is compiled in, and only the check reads it. The other records have no words and mean what they meant.
- **The answers `IssueDesignGate.step` and `SupersededApprovalGate.step` of Dispatch's API** name `criteria` and `spec` alone. Readers: the `dispatch` command (`advice.ts` and `dispatch-write-rows.ts` in `packages/envoy-client/src`), which takes any string, and the types of the web page. Search: `git grep -n "design_gates\|SupersededApprovalGate\|IssueDesignGate" -- packages plugins`. None needs a change.
- **`DocumentRoleSchema`** of `packages/contracts` is gone. Nothing used it: `git grep -n DocumentRoleSchema`.
- **Rollout:** any order, and each daemon by itself. Dispatch waits for no daemon. To go back a release, run the way back in the migration's header: it deletes the migration's own version row and brings no row back, since the release before passes over such rows.

@VERIFICATION@
