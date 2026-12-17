# Check results

Read it before you decide, qualify, record or carry a check result.
Also read it before a tester's or reviewer's neutral cleanup, and before you mark or record a live check.

1. **Decide from the ordinary read:** `dispatch results --issue <issue>`, without `--at`.
   Use `--json` for recording sessions and original controls.
   `--at` substitutes one named commit for the issue's required heads, including its supported repository scope.
   Use it only for diagnosis, then return to the ordinary read for decisions.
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
   Read recording sessions in `dispatch results --issue <issue> --json`.
   Plain output hides the session of a result that names a role.
   Read implementation sessions with `git log --format='%h %(trailers:key=Legion-Role,valueonly) %(trailers:key=Omp-Session,valueonly)' <merge base>..<head>`.
   `Legion-Role: implementer` marks implementation commits, and `Omp-Session:` names their sessions.
   Exclude those sessions' passes from tester and reviewer decisions and from architect acceptance.
   Dispatch does not enforce that exclusion.
   Neither a role name nor an aggregate standing-pass answer proves independence.
   If your deciding session authored implementation, disqualify yourself at that head.
   Decide no check, review or acceptance there, and tell the architect responsible for independent acceptance.
   Judge implementation proof separately from independent evidence.
   A `ci_check` remains CI's: read its derived result, and never record it by hand.
   A CI-derived pass counts for both implementer and tester.
   Where the repository's CI tests a head only once an approving review stands, a `ci_check` that names a test job or `ci-ok` has no result before that approval, which starts those tests: it holds no review, and the merge waits for its pass.
   A `ci_check` whose derived fail comes from a `ci-ok` that tested nothing counts as no result: one whose annotation is titled "Not tested: the merge window holds this pull request", whether or not the hold still stands, or one from a draft's run, read as part 2 step 4 of `skill://legion-pr-state` says. It is no fail, holds no review or pass, and costs no round.

3. **Record what the run observed.**
   Run checks from one fixed-path clone for your role under `$TMPDIR`.
   Check out each head there.
   If the check needs the workspace itself, run it there instead.
   Without `-trimpath`, Go's build-cache key includes the package's directory.
   A new checkout path recompiles it even with a shared `GOCACHE`.
   Before recording a result, run `git diff --quiet <head> -- <files the check reads>`.
   Run it in the tree that the check used.
   If no surface reaches the changed path, reuse an existing rig before asking the architect to have one built.
   Read observed values from the tested head's own output, never an external expected list or file.
   Expected values can come from outside the head.
   A negative control breaks the behaviour proved: remove its rule or property, or give an input the rule must refuse.
   Merely wrong, empty or missing input is insufficient.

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
   A reviewer's deletion of the comment, doc and prompt lines that its prompt names (false, or restating the code, narrating the change, recording history or an incident, quoting a Dispatch issue or leaving a TODO) is a second commit that holds only those deletions.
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

6. **Mark live checks only where compatible.**
   For a live `after_merge` or `default_branch` check, use `subject=production`, or `subject=graph` for Dispatch's stored graph.
   Add `program` only when `dispatch deploys --repo <repo>` lists the applicable program.
   If none is listed, or either attribute is refused, write neither attribute.
   Unmarked checks keep ordinary branch semantics.

7. **Record a live observation at the current program deploy commit shown by `dispatch results`.**
   A live pass requires that deploy to contain the merge.
   If no deploy exists or none contains the merge, record a failed live result at the merge commit.
   State the missing deploy evidence, not an unobserved behaviour failure.
   Dispatch then reads the live check as not known.
   The look verdict is separate: production missing the merge can mean `pending`.
   With no `after_merge` check, invent no result for one, and name the gap.
   The newest eligible observation at the current program deploy decides, including fail after pass.
   Keep earlier valid observations: supersession needs no retraction.
   Retraction remains available to correct false evidence.
   Other `after_merge` results need a commit containing the merge on a compared branch.
   A new deployment or changed observation input requires a new live observation.
   Unchanged pre-merge inputs retain the unaffected-carry rule of step 4.
