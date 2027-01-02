# Changes after approval

1. **Get a person's approval, through the root route, only for changed requirement wording or a weaker check.**
   A check that you add, make stronger or change without weakening, for an unchanged requirement, needs no person's approval.
   In each request for approval again, name each check whose words changed, and say whether it now accepts a result that the approved version refused.
   Moving a check to a smaller place where its fault is still caught does not weaken it.
   Never reset a limit, such as a timeout, a cap or a deadline, from the reading that failed it.
   An edit of a check's `run` alone needs a new approval too: on a child, the parent's architect gives it with `dispatch parent-approve`, and on a root, request approval again as step 3 says.
   If the new `run` weakens the check, such as by a looser limit or a dropped statement of what must hold, get the person's decision through the root issue before you publish it: record that decision on the issue and link it from the change.
   Where Dispatch cannot tell whether a child's edited check stays as strong, a person decides, unless `dispatch parent-approve --help` gives that decision to the parent architect.
   Treat a person's request to change the deliverable as a proposed requirement change.
   Put a fix that changes no requirement, check or scope in the plan or a comment.

2. **Change a check with a recorded pass only where it has to run again anyway.** A change to a check's text, or to an attribute other than `branches`, ends each pass recorded for the check.
   It does not end the pass that CI gives a `ci_check`.

3. **Reopen a closed design gate.** A stale approval of a root issue's document closes its tree's design gate.
   It then holds each first-phase start and merger start in that tree, but not a running merger.
   Dispatch reads only the approved version's checks.
   If no requirement wording changed and no check is weaker, only two routes reopen the gate without the person:
   - Restore the approved text, except for changes that Dispatch carries, such as prose moved with its words unchanged.
   - Request approval again, and say that no requirement wording changed and no check is weaker.
     An owner's proxy, where the deployment runs one, can approve it in the person's name.
