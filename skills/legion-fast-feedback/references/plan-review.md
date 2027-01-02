# As a plan-review lens

For each change other than a comment-or-prose-only change as defined in `skill://legion-fast-feedback`, ask:

1. Does the task name a small case or slow proof for the change, and one final run of the affected tests?
2. Does that final run test the change?
3. If the plan uses a slow proof, does it omit why it is necessary or what would make a faster case possible?
4. Does the plan drop a required check?
   Moving a check to a smaller place where its fault still shows, such as from staging to a local stack, is not a drop.

A "no" to either of the first two questions is a finding. A "yes" to either of the last two is also a finding.
