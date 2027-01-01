# Changes after approval

1. **Put the change in the right record.** Put changes to an outcome, its limits, the scope, what a check shows, cost, risk or a person's decision in one version.
   After approval, treat a person's request to change the deliverable as a proposed change to the statements of this spec.
   If a procedure changes what an approved check shows, follow the approval rule for a changed check.
   A change to a check's text, or to an attribute other than `branches`, ends each pass that was recorded for the check, but not the pass that CI gives a `ci_check`: change a check with a recorded pass only where it has to run again anyway.
   Put other fixes in the plan or a comment.

2. **Restore or renew approval.** Restoring the approved text exactly can restore approval.
   Check the document's approval status with `dispatch read --issue KEY --artifact FILE`.

3. **Version other changes only when they cannot wait.**
   If approval no longer satisfies a Legion tree's design gate, the gate holds each issue's first-phase start.
   The same gate holds merger starts in that tree. It does not stop a running merger.
   If the work needs approval and it no longer stands, request it again. Say that the version changes the wording of no statement.
