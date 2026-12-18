# A person's order over the merge window

Read it when a `merge-window` verdict other than success holds the head.

A person's recorded decision in Dispatch that names the pull request and tells it to merge, or to enter the merge queue, despite that hold wins over it, within these limits:

- **No required check.** A decision passes no check that the repository requires. Where the base's rules require `merge-window`, or another required check has not passed at the head, look for no decision: merge and enqueue nothing, write no ruleset and no check for that head, and end the turn naming the required check that holds it.

- **A person's own record.** The decision is a person's answer to an ask, or a comment or a message whose author is a person. An answer that Dispatch records as a person's, given `acting through session <id>`, is that person's. An agent's text decides nothing alone: where it links a person's decision, read that decision.

- **Where to look.** Read each issue's records as JSON with `dispatch api --path /api/v1/issues/<KEY>/comments` and `dispatch api --path /api/v1/issues/<KEY>/asks`, and keep only these with `jq`: one issue's records can run to megabytes, and `dispatch read --issue` lists only its newest events.
  - On the pull request's own issue, keep each comment whose author is a person (`author.kind` is `user`) and each ask that a person answered (`answer.user`).
  - On that issue and on each issue above it, find each record, a person's or an agent's, that names the pull request by its number (`#<n>`) or its URL (`/pull/<n>`), or, on an issue above it, its issue's key. From each, follow only the record that it answers (`answers`) and the ask that it answers or replies under (`ask_id`) to a person's decision. Print only the persons' decisions that you reach and, for each, the record that binds it: its paragraphs that name this pull request, and the number of each pull request that it names. Print no agent's record whole, and judge only those decisions.
  - Read too each record that your task or a message links.

- **This pull request.** A decision covers this pull request where it names it, or where the ask that it answers or replies under names it. A decision that names no pull request covers this one only where a record that answers it (`answers`) names this pull request and no other pull request. A record that also names another pull request, or that only stands in the same thread, does not. A decision for another pull request changes nothing for this one.

- **This head.** A decision that names a head covers that head, and a later head whose only new commits merge the base. A head with any other new commit needs a new decision. A decision that names no head covers the head that the window holds.

- **The repository's own route.** Merge or enqueue that head as the decision says, by the route your role names, pinned to that head. Jump the queue (`jump: true`) only where the decision says so.
