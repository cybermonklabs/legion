# Changes after approval

1. **Get a person's approval, through the root route, only when the wording of a statement changes.**
   A check that you add, change or make stronger for an unchanged statement needs no person's approval.
   Treat a person's request to change the deliverable as a proposed change to the statements.
   Put a fix that changes no statement, check or scope in the plan or a comment.

2. **Change a check with a recorded pass only where it has to run again anyway.** A change to a check's text, or to an attribute other than `branches`, ends each pass recorded for the check.
   It does not end the pass that CI gives a `ci_check`.

3. **Reopen a closed design gate.** A stale approval of a root issue's document closes its tree's design gate.
   It then holds each first-phase start and merger start in that tree, but not a running merger.
   Dispatch reads only the approved version's checks.
   If no statement's wording changed, only two routes reopen the gate without the person:
   - Restore the approved text, except for changes that Dispatch carries, such as a changed `run`.
   - Request approval again, and say that no statement's wording changed. An owner's proxy, where the deployment runs one, can approve it in the person's name.
