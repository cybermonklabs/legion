# Check results

Read this whole before deciding, qualifying, recording or carrying results, making tester/reviewer cleanup, or authoring live checks.

1. **Decide from the ordinary read:** `dispatch results --issue <issue>`, without `--at`.
   Use `--json` for recording sessions and original controls.
   `--at` substitutes one named commit for the issue's required heads, including its supported repository scope.
   Use it only for diagnosis, then return to the ordinary read for decisions.
   While parts remain open, use the approved check-to-part/head mapping. Claim no issue-wide aggregate pass.
   Judge assigned checks at each actual part head. Wait for no writable `branches` attribute.
   Before the last merge, every before-merge obligation needs a qualifying pass at its own final head.
   With none open, the final head decides the issue's standing answer and close.
   Without approved allocation, use all applicable open heads, else the last merged PR's final head.
   `ci_repo` limits a CI check to that repository. No pull request is not a pass.
   An unordered merge set or failed read leaves the answer unknown. Other heads decide nothing.
   Apply branch scope only after its code is enabled, as the scope reference below says.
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
   A `ci_check` remains CI's: read its derived result, and never manually run or record it.
   A CI-derived pass counts for both implementer and tester.

3. **Record what the run observed.**
   Run each non-CI check on its named real surface with its negative control.
   A unit test is no result for that surface.
   Record with `dispatch result --issue <issue> --check <id> --commit <head>`. Pass no `--role`: the command does not send it.
   Capture output. A run without it confirms or clears nothing.
   Run checks from one fixed-path clone for your role under `$TMPDIR`, and check out each head there.
   If the check needs the workspace itself, run it there instead; the reviewer's own clone already isolates it.
   Without `-trimpath`, Go's build-cache key includes the package's directory, so a new checkout path recompiles it even with a shared `GOCACHE`.
   Before recording a result, run `git diff --quiet <head> -- <files the check reads>` in the tree that the check used.
   If no surface reaches the changed path, reuse an existing rig before asking the architect to have one built.
   Read observations from that head's output, never an external expected list.
   Expected values may come from outside the head.
   The control breaks the proved behaviour: remove its rule/property, or supply input that the rule must refuse.
   Merely wrong, empty or missing input is insufficient.

4. **At a changed head, run each check whose inputs the change can affect.**
   Use the diff from each check's own qualifying prior pass.
   With no qualifying prior pass, run the check.
   Carry only an unaffected pass to the new head.
   In `--observed`, identify the earlier pass, its head and why the change cannot affect it.
   A parent's carry also names the tested base SHA of that earlier pass, read from its result, never from the base's tip.
   Preserve that pass's exact `negative_control` from the ordinary JSON read in `--negative-control`.
   Do not rerun an unaffected carried check, its control, or its work inside another run.
   A quick or sanity run is still a new run, not a carry.
   For a base merge, follow the impact procedure in `skill://legion-pr-state/references/merge-the-base.md`.
   A pass whose record alone is missing at the new head, such as a carry that left out its tested base SHA, is a missing record.
   The deciding worker records it again from the earlier result, with no new run and no new round.

5. **Use this neutral-cleanup procedure for tester and reviewer fixes.**
   Any proven behaviour-neutral cleanup is eligible, including a misspelled code identifier, a comment, wording, formatting or a document.
   Put all cleanup of the round in one commit.
   The tester first runs its checks at the original head.
   Before passing the cleanup head, give an independent subagent the SHA, `git show <sha>` and every applicable non-CI `before_merge` check.
   Ask whether behaviour changes and which checks the commit can affect.
   Read its report with `wait` before proceeding.
   A cleanup that can affect one of those checks is not neutral for this procedure.
   If neutrality is uncertain or disputed, or behaviour changes, return the change to implementation.
   The tester fails the round, and the reviewer requests changes.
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
   Keep each repository's workflow-file, protection and last-push-approval restrictions.

6. **Mark live checks only where compatible.**
   Write both `subject` and `program` only when `dispatch deploys --repo <repo>` lists the applicable program.
   Use `subject=production`, or `subject=graph` for Dispatch's stored graph.
   If no program is listed, or either attribute is refused, write neither mark.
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

## Enabled branch scope

After branch scoping is enabled, read `skill://legion-pr-state/references/check-scope.md`.
It defines branch/repository matching, final merged heads and whole-issue deferral.
