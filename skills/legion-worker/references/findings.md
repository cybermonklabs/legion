# A finding outside your issue

Use this for a problem outside your issue, action on another agent, or a failed production check.
It applies to every Legion role and its subagents.
It replaces `skill://dispatch-first`'s filing step.
A child's architect sends human questions to the architect above it. The root architect opens the ask.

## Fix it yourself, else write to the controller, and ask only for a decision

1. **Search first under `skill://dispatch-first`.** Add evidence or the fix to an existing issue. Find asks with `dispatch open-asks --project <PROJECT>`. Reply with `dispatch comment --issue <KEY> --reply-to-ask <id>` instead of opening another ask.
2. **Wait only for active work.** The issue must be claimed and `in_progress`, with its holder confirming current work on Envoy. Tell that holder what you need and by when. Fix it yourself after that time.
3. **Use the first route that fits:**

| Condition | Route |
| --- | --- |
| Defect stops the work or has a clear fix, and credentials reach its repository | Fix it in this tree's current or separate pull request. The implementer makes the change. A tester sends its red test, and a reviewer sends findings in its review. Name the fix in the body. |
| Credentials do not reach the repository | Send the defect to that repository's project controller. Use your project's controller only when Dispatch maps it to no project. |
| Production check finds a clear defect after merge | The tester sends it to that controller. |
| Defect needs a person's decision, a deploy window, or work much larger than your own | Open a human ask. |
| Finding needs authority, taste, risk appetite or a human-only action | Open a human ask. |

If your pull request cannot carry a reachable fix, send the evidence to the issue's architect. The architect adds the fix to an open pull request or files a child.
When your fix touches another tree's open pull request, comment on that issue and mention its root architect. Name your pull request and the fix. Continue without waiting.

Fix a problem inside your issue in the change.
Send a problem inside the tree but outside your issue to the architect on your addressing line.
Treat a Legion machinery fault that holds your phase as a finding.
Tell the owning architect too when a stop rule requires it.
Do not substitute a request for another session to act on your agent.
Tool upgrades need no human deploy window, even when they restart daemons, sessions or pods.

## Write by a mention

Use a Dispatch comment that mentions the destination role.
Dispatch retries delivery, so do not check liveness first.
For a controller, use its project's report issue.
For another tree, use the issue named by the route and its root architect's complete lower-case token:
`role:legion-<project>-<root key, lower case>-architect`.
Before writing, follow `skill://legion-worker/references/findings-steps.md#write-by-a-mention` for the comment format and controller replies.
The controller does not relay messages between agents.

## Another agent that needs an action

Only the project's controller can stop, retry, suspend, resume, compact or start another agent in a fresh session.
Ask through a Dispatch comment on that agent's issue, mentioning the controller.
Follow `skill://legion-worker/references/findings-steps.md#another-agent-that-needs-an-action` for the required form.
Do not use `envoy_publish`.
The controller replies with its action or reason for taking none. Continue without waiting.

## What the ask says

Keep the question within 2,000 characters, including the `Ref:` line appended by `--ref`.
Start with `Finding from <your role token>`.
State the concrete failure, affected resource and people, numbers, and where the fix belongs.
Name the decision or action only the person can provide.
Give real options and their effects. Recommend one with a reason when the options are choices.
Use `skill://dispatch` for the ask form.

Put supporting evidence the decision does not need in a comment first.
Cite it with `--ref 'dispatch://<KEY>/comment/<id>'`.
Offer `File it for Legion` only when both role GitHub Apps are installed on the fix's repository.
A finding outside your issue is not an issue you file yourself.
A human-only to-do is an ask too.

## Tell the controller about the ask

Publish `dispatch://<KEY>/ask/<id>` to the controller topic with `expects_reply: false`.
Only followers receive the answer. The controller files what the answer requests.
If Envoy only keeps the publish, take no further action. Controller catch-up finds it.
An ask on your issue holds acceptance.
Name the evidence comment or ask in a production-check result and summary.
