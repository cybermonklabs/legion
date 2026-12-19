# Check results

Read it before you decide, qualify, record or carry a check result, and before a neutral cleanup.

1. **Decide from the ordinary read:** `dispatch results --issue <issue>`, without `--at`.
   Use `--json` for recording sessions and original controls.
   `--at` substitutes one named commit for the issue's required heads and repository scope: use it only for diagnosis.
   A `before_merge` check needs a pass at every open issue pull-request head.
   With none open, it needs a pass at the final head of the last pull request to merge.
   `ci_repo` limits a CI check to that repository's heads.
   No pull request is not a pass.
   An unordered merged set or a failed read leaves the answer unknown.
   Results at other heads do not decide those gates.
   `after_merge` and `default_branch` checks run at their own times, not in a testing round.
   Copy each head's printed `Pull request line` into that head's own pull request body.

2. **Qualify the evidence before using a pass.**
   Require current check words, correct placement, no retraction and no exclusion.
   An ordinary pass and fail at one required head leave the answer unknown until the false evidence is retracted.
   Plain output hides the session of a result that names a role, so read sessions with `--json`.
   Read implementation sessions with `git log --format='%h %(trailers:key=Legion-Role,valueonly) %(trailers:key=Omp-Session,valueonly)' <merge base>..<head>`.
   `Legion-Role: implementer` marks implementation commits, and `Omp-Session:` names their sessions.
   Exclude those sessions' passes from tester and reviewer decisions and from architect acceptance.
   Dispatch does not enforce that exclusion.
   Neither a role name nor an aggregate standing-pass answer proves independence.
   If your deciding session authored implementation, disqualify yourself at that head.
   Decide no check, review or acceptance there, and tell the architect.
   Judge implementation proof separately from independent evidence.
   A `ci_check` remains CI's: read its derived result, never run or record it; its pass counts for implementer and tester.
   Only the CI App's run counts: the App `.dispatch/ci-checks.yaml` names for the name under `apps`, else its `app_id`, else GitHub Actions.
   Of GitHub Actions runs, only those GitHub counts for the pull request count: a run whose workflow ran on `push`, `pull_request`, `pull_request_review`, `pull_request_target`, `deployment` or `deployment_status`.
   A run of another event, such as a hand-dispatched run, proves a name only where the file's `workflows` member names that run's workflow file for the name; that entry then holds at every head, and a run of any other workflow proves nothing.
   A skipped run counts for nothing, so it never replaces a run of its name.
   Where the counting runs of a name are of one workflow file, the suite of the name's latest run decides; runs of one suite that concluded alike decide.
   Other disagreeing runs read `ambiguous`: read the runs its detail names, and ask for the `workflows` entry in a pull request of that repository.
   A pull request that renames a CI job maps the old name to the new ones under `checks` there, and each must pass; the newest import of the default branch sets its version.
   An entry names only check runs that each prove the old name, never the roll-up `ci-ok` and never a packed leg such as `test-x86_64 (3)`.

3. **Record what the run observed.**
   Run checks from one fixed-path clone for your role under `$TMPDIR`, checking out each head there, unless the check needs the workspace itself.
   Without `-trimpath`, Go's build cache keys on the directory, so a new checkout path recompiles even with a shared `GOCACHE`.
   Before recording a result, run `git diff --quiet <head> -- <files the check reads>` in the tree that the check used.
   If no surface reaches the changed path, reuse an existing rig before asking the architect to have one built.
   Read observed values from the tested head's own output, never an external expected list or file.
   Expected values can come from outside the head.
   A negative control breaks the behaviour proved: remove its rule or property, or give an input the rule must refuse.
   Merely wrong, empty or missing input is insufficient, and Dispatch refuses a pass with none.

4. **At a changed head, run each check whose inputs the change can affect.**
   Use the diff from each check's own qualifying prior pass.
   With no qualifying prior pass, run the check.
   Carry only an unaffected pass to the new head.
   In `--observed`, identify the earlier pass, its head and the diff range or search that shows the change cannot affect it.
   Preserve that pass's exact `negative_control` from the ordinary JSON read in `--negative-control`.
   Do not rerun an unaffected carried check, its control, or its work inside another run.
   A quick or sanity run is still a new run, not a carry.
   For a base merge, follow the impact procedure in `skill://legion-pr-state/references/merge-the-base.md`.

5. **Use this neutral-cleanup procedure for tester and reviewer fixes.**
   Any proven behaviour-neutral cleanup is eligible, including a misspelled code identifier, a comment, wording, formatting or a document.
   Put all cleanup of the round in one commit.
   A reviewer's deletion of the comment, doc and prompt lines that its prompt names is a second commit that holds only those deletions.
   The tester first runs its checks at the original head.
   Before passing the cleanup head, give an independent subagent each cleanup commit's SHA and `git show <sha>`, and every applicable non-CI `before_merge` check.
   Ask whether behaviour changes and which checks the commit can affect.
   For the deletion commit, ask whether it deletes anything else; that a reader or a role no longer reads a deleted line is no behaviour change.
   Read its report with `wait` before proceeding.
   A cleanup that can affect one of those checks is not neutral for this procedure.
   If neutrality is uncertain or disputed, or behaviour changes, return the change to implementation.
   The tester fails the round, and the reviewer requests changes; in the one pass after the third round, they give the change to the implementer on Envoy instead.
   Run no check on that rejected own commit as a substitute for returning it.
   After independent neutrality and impact review, record your own valid carries at the cleanup head.
   Each `--observed` identifies the earlier qualifying pass, cleanup SHA and independent report.
   Preserve each original negative control, and read CI at the new head.
   With no preceding tester, the reviewer runs its non-CI checks at the resulting head instead of borrowing implementation passes.
   The next deciding role that did not create the cleanup head assesses the carries.
   This is the reviewer after tester cleanup, or the architect after reviewer cleanup or when no reviewer precedes acceptance.
   The subagent's neutrality review does not replace that decision.
   An accepted neutral cleanup needs neither an implementer-answer round nor an invented red regression test.
   It never permits approval of behaviour implemented by the deciding session.
   Keep each repository's protection and last-push-approval restrictions, read as part 2 of `skill://legion-pr-state` says.

6. **Before you mark or record a live `after_merge` or `default_branch` check, read `skill://legion-pr-state/references/live-checks.md`.**
