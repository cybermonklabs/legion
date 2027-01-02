# Changes after approval

1. **Get a person's approval only for changed requirement wording.** Get it through the root route.
   A check that you add, change or make stronger for an unchanged requirement needs no person's approval.
   Treat a person's request to change the deliverable as a proposed requirement change.
   Put other fixes in the plan or a comment.

2. **Change a check with a recorded pass only where it has to run again anyway.** A change to a check's text, or to an attribute other than `branches`, ends each pass recorded for the check.
   It does not end the pass that CI gives a `ci_check`.

3. **Reopen a closed design gate.** A version that leaves the approval stale closes a Legion tree's design gate.
   The gate then holds each first-phase start and each merger start in that tree, but not a running merger.
   Check the approval with `dispatch read --issue KEY --artifact FILE`.
   If the version changes no requirement wording, only two routes reopen the gate without the person:
   - Restore the approved text. Dispatch then carries the approval.
   - Request approval again, and say that the version changes no requirement wording. An owner's proxy, where the deployment runs one, approves it in the person's name.
