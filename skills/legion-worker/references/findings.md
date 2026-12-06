# A finding outside your issue

Read this for problems outside your issue, actions another agent needs, or a failed production check look.
Every Legion role and subagent uses it instead of `skill://dispatch-first`'s filing step.
A child's architect sends findings to the architect above it.
The root architect opens that ask.

## Fix, report or ask

File no `dispatch issue` for a finding outside your issue.
Take the first step that fits:

1. Fix blocking defects or defects with clear fixes wherever your credentials reach.
   The implementer makes your tree's separate pull request from the default branch.
   The tester or reviewer sends the implementer its red test or review.
   State the purpose in the PR body.
   Follow [Delivery, parts and independent repairs](#delivery-parts-and-independent-repairs) before attributing or reviewing it.
   If a phase worker's issue cannot carry the fix, notify its owning architect with `envoy_publish`.
   That architect makes its own pull request from the default branch or files a child.
   If another tree's open pull request touches those files, comment on its issue that you make the fix.
   Mention its architect (`--mention 'role:legion-<its project>-<its root's key, lower case>-architect'`).
   Name your pull request.
   Do not wait for an answer.

2. Report defects outside your token's access to the controller of the repository's project.
   Use your project's controller when Dispatch maps the repository to no project.
   That controller files them.
   After merge, the tester reports each clear defect a production check finds to that controller.
   Follow [Write by a mention](#write-by-a-mention).

3. Use `dispatch ask` only for a person's decision, a deploy window or work much larger than your own.
   This includes whether work is wanted, and authority, taste, risk appetite, scope, cost and design decisions.
   Follow [What the ask says](#what-the-ask-says).
   A Legion or tool upgrade needs no ask or window from a person, even when it restarts or replaces a daemon, running sessions or pods.

A human-only action, such as a deploy only a person may make, also needs a `dispatch ask`.

Fix problems inside your issue in your change.
Send a phase worker's other problems in its tree to the architect its `Legion addressing` line names.
Treat Legion machinery that holds your phase as a finding, not an agent or session action request.
Tell the owning architect too where a stop rule requires it.

Search first (`skill://dispatch-first`).
Comment your evidence or fix on an open issue that tracks the problem.
Wait only when it is claimed, `in_progress`, and its holder said on Envoy it works on it now.
Tell that holder what you need and by when.
Fix it yourself after that time.
Reply to an open ask about it (`dispatch open-asks --project <PROJECT>`) with your evidence:
`dispatch comment --issue <the ask's issue> --reply-to-ask '<ask id>' --body-file -`.
Open no second ask.

## Delivery, parts and independent repairs

1. Keep every pull request that delivers an issue requirement attributed to that issue.
   Gate each delivery head on every required `before_merge` check, except qualifying parts in step 2.
   Gate the completing head and acceptance on every required check at that head.
   Missing or failed evidence cannot remove delivery gates through a repair or part label.

2. Have the architect record each staged part and the completing pull request on the issue.
   Keep parts attributed.
   Apply part gates only if approved Verification requires the part on `main` before final issue checks can run.
   Require a clean exact-head technical review and green required repository checks.
   Require its own tests red on `main` and green at its head.
   Do not demand final issue checks at the part head.
   Part review completes neither issue review nor acceptance.

3. Require an independent repair to deliver none of the issue's requirements.
   Require its own defect proof, clean exact-head technical review and green required repository checks.
   Do not count it as that issue's delivery head.
   Do not demand that issue's final checks at the repair head.
   Its review completes neither issue review nor acceptance.

4. When the issue's repository adds automatic `Dispatch:` trailers, use a separate jj repository for the repair.
   Another workspace shares that scope.
   Keep `Omp-Session:` and `Legion-Role:` trailers.
   Disable no attribution or safety system.

5. Exclude the issue the repair was found in, `<KEY>`, from the repair's five attribution sources:
   - `<KEY>`'s structured external link to the pull request.
   - A GitHub issue `<KEY>` links and the PR body cites, including bare `#<number>` citations.
   - `<KEY>` in the branch name.
   - `<KEY>` in the PR title or body, including `Dispatch:` trailers.
   - `<KEY>` in any commit message, including a `Dispatch:` trailer.

6. The repair's implementer records its URL, exact head, proof and review in an ordinary issue or task comment.
   Add no structured external link.
   After Dispatch reads the repair, that implementer runs `dispatch results --issue <KEY>`.
   It confirms the repair is absent from that issue's heads.
   Record no check pass on repair code that lacks the work the check proves.

## Write by a mention

Write a Dispatch comment that mentions a role.
Dispatch delivers the mention and retries it.
Check no liveness first.
The controller forwards no message between agents.
Mention the repository's project controller on that project's report issue.
For a defect routed to another tree, mention its root architect on that tree's issue.
Read the steps, comment form and reply actions in `skill://legion-worker/references/findings-steps.md#write-by-a-mention` before writing.

## Another agent that needs an action

Only the project's controller stops, retries, suspends, resumes, compacts or starts an agent in a fresh session.
Ask through a `dispatch comment` on that agent's issue, `<KEY>`, mentioning the controller's role.
Read the form in `skill://legion-worker/references/findings-steps.md#another-agent-that-needs-an-action` before writing.
Send no `envoy_publish` for it.
The controller replies there with what it ran or why it ran nothing.
Wait for nothing.

## What the ask says

Write a self-contained question within 2,000 characters, including the `Ref:` line that `--ref` appends.
Start with `Finding from <your role token>`.
State the case: what failed, where, to whom and the numbers (`dispatch://<KEY>`, machine, file, command or session).
State where the fix belongs, including when it is not Legion's.
State the person's decision and each option's effect.
For real choices, give one recommendation with its reason.
Follow `skill://dispatch/SKILL.md#asks-and-ask-blocks`.
Offer only real choices.
Put other evidence in a comment first.
Cite that comment with `--ref`:

```bash
dispatch comment --issue '<ASK KEY>' --body-file - <<'EOF'
<the evidence: commands, output with its time, file:line, links>
EOF
# Offer `File it for Legion` only when both role GitHub Apps are installed where the fix belongs.
dispatch ask --issue '<ASK KEY>' --ref 'dispatch://<ASK KEY>/comment/<id>' --question-file - \
  --option 'File an issue: <what it would track, and who would work it>' \
  --option 'File it for Legion: Legion works it once it is filed' \
  --option 'Do not file: <what stays as it is, and what that costs>' <<'EOF'
Finding from <your role token>
<the case, fix location, decision, options and recommendation described above>
EOF
```

## Tell the controller about the ask

Only the ask's followers receive its answer.
`envoy_publish` the open ask (`dispatch://<ASK KEY>/ask/<id>`) to the controller topic with `expects_reply: false`.
Only the controller files what the answer requests.
If the listener only keeps the publish, leave it for the controller's catch-up.
An ask on your own issue holds acceptance.
Name the comment or ask in the production check look's result and summary.
