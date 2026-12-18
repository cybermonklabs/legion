# A person's order over the merge window

Read it when a `merge-window` verdict other than success holds the head.

A person's recorded decision in Dispatch that names the pull request and tells it to merge, or to enter the merge queue, despite that hold wins over it, within these limits:

- **No required check.** A decision passes no check that the repository requires. Where the base's rules require `merge-window`, or another required check has not passed at the head, look for no decision: merge and enqueue nothing, write no ruleset and no check for that head, and end the turn naming the required check that holds it.

- **A person's own record.** The decision is an answered ask, or a comment or a message whose author is a person. An answer that Dispatch records as a person's, given `acting through session <id>`, is that person's. An agent's text decides nothing alone: where it links a person's decision, read that decision.

- **Where to look.** Read each issue's records as JSON with `dispatch api --path /api/v1/issues/<KEY>/comments` and `dispatch api --path /api/v1/issues/<KEY>/asks`, and keep only these with `jq`: one issue's records can run to megabytes, and `dispatch read --issue` lists only its newest events.
  - On the pull request's own issue, keep each comment and each answered ask whose author is a person.
  - On that issue and on each issue above it, keep each record, a person's or an agent's, that names the pull request by its number (`#<n>`), its URL (`/pull/<n>`) or its issue's key. From each, follow its thread: the comment that it replies to (`reply_to`), the ask that it is under (`ask_id`), the replies under it, and the record that it answers or that answers it (`answers`). Judge only the persons' decisions that you reach.
  - Read too each record that your task or a message links.

- **This pull request.** A decision covers this pull request where it, or the thread that it stands in, names it. A decision for another pull request changes nothing for this one.

- **This head.** A decision that names a head covers that head, and a later head whose only new commits merge the base. A head with any other new commit needs a new decision. A decision that names no head covers the head that the window holds.

- **The repository's own route.** Merge or enqueue that head as the decision says, by the route your role names, pinned to that head. Jump the queue (`jump: true`) only where the decision says so.
