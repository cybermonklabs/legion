# Changes after approval

1. **Put the change in the right record.** Put changes to an outcome, its limits, the scope, what a check shows, cost, risk or a person's decision in one version.
   Put order, staging and test procedure in the plan. If a procedure changes what an approved check shows, follow the approval rule for a changed check.
   Put other fixes in the plan or a comment.

2. **Restore or renew approval.** Restoring the approved text exactly can restore approval.
   Check the document's approval status with `dispatch read --issue KEY --artifact FILE`.
   A new or changed requirement or check needs the person's decision, whether the check is stronger or weaker.

3. **Version other changes only when they cannot wait.**
   If Dispatch does not carry approval to the new version, the document's approval goes stale.
   If approval no longer satisfies a Legion tree's design gate, the gate holds each issue's first-phase start.
   The same gate holds merger starts in that tree. It does not stop a running merger.
   If the work needs approval and it no longer stands, request it again. State that the version changes no requirement or check.
