# Changes after approval

1. **Put the change in the right record.** Put changes to an outcome, its limits, the scope, what a check shows, cost, risk or a person's decision in one version.
   If a procedure changes what an approved check shows, follow the approval rule for a changed check.
   Put other fixes in the plan or a comment.

2. **Restore or renew approval.** Restoring the approved text exactly can restore approval.
   Check the document's approval status with `dispatch read --issue KEY --artifact FILE`.

3. **Version other changes only when they cannot wait.**
   If approval no longer satisfies a Legion tree's design gate, the gate holds each issue's first-phase start.
   The same gate holds merger starts in that tree. It does not stop a running merger.
   If the work needs approval and it no longer stands, request it again. State that the version changes no requirement or check.

4. **Give each delivery a finish line.** Do not add recurring duties to a delivery in progress.
   After approval, treat a person's request to change the deliverable as a proposed requirement change to this spec.
   A new issue is only for work a person must see or decide separately.
   Resolve circular release conditions with a recorded decision.
   If a release condition follows from a person's decision, get that person's decision before changing it.
