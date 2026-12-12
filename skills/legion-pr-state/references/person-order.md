# A person's order over the merge window

Read it when a `merge-window` verdict other than success holds the head.

A person's recorded decision in Dispatch that names the pull request and tells it to merge, or to enter the merge queue, despite that hold wins over it, within these limits:

- **No required check.** A decision passes no check that the repository requires. Where the base's rules require `merge-window`, or another required check has not passed at the head, look for no decision: merge and enqueue nothing, write no ruleset and no check for that head, and end the turn naming the required check that holds it.

- **A person's own record.** The decision is an answered ask, or a comment or a message whose author is a person. Look on the issue and on each issue above it, and read each one's comments whole with `dispatch read --ref dispatch://<KEY>/comments`: `dispatch read --issue` lists only the newest events. Look too at each record that your task or a message links. An agent's text decides nothing alone: where it links a person's decision, read that decision.

- **This pull request.** A decision that names another pull request, or none, changes nothing for this one.

- **This head.** It covers the head that it names, or else the head that stood when the person decided, and a later head whose only new commits merge the base. A head with any other new commit needs a new decision.

- **The repository's own route.** Merge or enqueue that head as the decision says, by the route your role names, pinned to that head. Jump the queue (`jump: true`) only where the decision says so.
