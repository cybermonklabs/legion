# A finding outside your issue

Read it when you find a problem that your issue does not cover.
Such a problem is a defect in another component, repository or tool, or a gap in Legion itself.
Read it also when another agent needs an action, or when a production check look fails.
It holds for every Legion role and its subagents, and replaces the filing step of `skill://dispatch-first`.
A child's own architect opens no ask itself.
It sends the finding to the architect above it, and the root's architect opens the ask.

## Fix it yourself, else write to the controller, and ask only for a decision

A finding outside your issue never becomes a `dispatch issue` you file, except the cross-project route below.
Take the first step that fits:

1. **Fix it yourself.**
   A defect that stops your work, and a defect with a clear fix, are your tree's to fix.
   Your tree fixes it in any repository your credentials reach, in a separate pull request from the default branch.
   The implementer makes the fix.
   A tester or a reviewer sends it to the implementer with its evidence.
   A tester sends its red test, and the reviewer writes it in its review.
   Say so in the PR body.
   A phase worker whose issue cannot carry the fix sends it to the architect that owns its issue with `envoy_publish`.
   That architect puts it in its own pull request from the default branch or files a child.
   If your fix touches files that another tree's open pull request changes, tell that tree's architect.
   Write a comment on the issue of that pull request that mentions its role, `role:legion-<its project>-<its root's key, lower case>-architect`.
   The comment names your pull request and says that you make the fix.
   Then go on: do not wait for an answer.

2. **Write to your controller, or file for another project.**
   For a defect in a repository your token does not reach, read the project that repository maps to.
   If it is another project, file a Dispatch issue there with the evidence.
   File a Dispatch ask there instead when it needs a person's decision.
   Do not message that project's controller.
   If it maps to your own project or none, write to your own controller, which files it.
   After the merge, the tester writes each clear defect that a production check finds in the same way.
   How: [Write by a mention](#write-by-a-mention).

3. **Ask.**
   A defect goes to a person only if it needs their decision, a deploy window, or work far beyond yours.
   So does a finding that needs a person's authority, taste or risk appetite.
   Examples are whether it is wanted, which design, and a change of scope, cost or risk.
   It is a `dispatch ask` (*What the ask says*).
   An upgrade of Legion or another tool needs no window from a person.
   That holds also when it restarts or replaces a daemon, running sessions or pods.
   It takes no ask.

A human-only to-do, such as a deploy that only a person may make, is a `dispatch ask` too.

A problem inside your issue is fixed in your change.
A phase worker's problem inside its tree but outside its issue goes to the architect its `Legion addressing` line names.
A fault of Legion's own machinery that holds your phase is a finding too.
It is never a request to another session to act on your agent or your session.
Tell the owning architect too where a stop rule says so.

Search first (`skill://dispatch-first`).
An open issue that tracks the problem gets your evidence, or what you fixed, as a comment.
Wait only when it is claimed and `in_progress`, and its holder said on Envoy that it works on it now.
Then tell that holder what you need and by when, and fix it yourself once that time has passed.
An open ask about it (`dispatch open-asks --project <PROJECT>`) gets your evidence as a reply on that ask: `dispatch comment --issue <the ask's issue> --reply-to-ask '<ask id>' --body-file -`.

## Write by a mention

Write on Dispatch: a comment that mentions a role.
Dispatch delivers the mention and retries it, so check no liveness first.
The controller forwards no message from one agent to another.
For another project's controller, use the Dispatch issue or ask of step 2 instead.

Where a rule sends the defect to another tree, write to that tree's root architect:

1. Find the issue: the issue of an open pull request on a `legion/<KEY>` branch that changes that code.
   Or take the open issue that `dispatch search` finds for it.
   Read the open pull requests' files as `skill://legion-worker/references/github-reads.md` says, never one `gh` call each.
2. Walk its `child_of` links up to the top of the tree that holds it.
   Stop before the first parent of another project.
   `dispatch read` names each parent under `Links:`.
3. Post the evidence on that issue, and mention the architect of that tree.
   Its role is `role:legion-<project>-<key of that tree, lower case>-architect`.
   The tree's key is the last issue that the walk reached.
   `<project>` is the Legion project that runs the tree.
   For your own project, it is the word after `legion-` in your role token.
   The comment says:

   ```text
   Clear defect from <your role token>
   <what went wrong, where and to whom, with the numbers; the issue it came from, in plain words, with its dispatch://<KEY> link after them; the repository and component; the fix; why you do not make it yourself>
   ```

To write to your own controller, post the same comment on your project's report issue, and mention `role:legion-<project>-controller`.
The report issue is the one that the deployment instructions name for Legion's reports, else the project's `Legion daily report`.
A closed one takes a comment too, and with none, use your own issue.
Your controller replies under the comment and mentions your role:

- A `Filed` reply names the issue it filed or put the evidence on by its link.
- On a reply that starts `Not filed: Legion already works on` (or the older `Not filed: dispatch://<KEY>; role:<token> is mentioned here`), write nothing.
- On `Not filed: it stops your work, so it is yours to fix`, fix it.
- On any other `Not filed:` reply, open the ask yourself (step 3 of the first section).

Apart from that reply, file nothing and wait for nothing.
A production check's result names your comment, `dispatch://<KEY>/comment/<id>`.

## Another agent that needs an action

The actions on an agent are stop, retry, suspend, resume the agent, compact, and start it in a fresh session.
They are the project's controller's alone: neither you nor your architect can take one.
When another agent needs one, ask the controller in a `dispatch comment` on that agent's issue, `<KEY>`.
The comment mentions the controller's role.
Read its form in `skill://legion-worker/references/findings-steps.md#another-agent-that-needs-an-action` before you write the comment.
Send the controller no `envoy_publish` for it: Dispatch delivers the mention and retries it.
The controller replies under your comment with what it ran, or why it ran nothing.
Wait for nothing.

## What the ask says

The question stands alone in at most 2,000 characters, the `Ref:` line `--ref` appends included; `--ref` appends none when the question already holds its link.
Its first line is `Finding from <your role token>`.
Then the concrete case: what went wrong, where and to whom (the issue in plain words with its `dispatch://<KEY>` link after them, the machine, file, command or session, the numbers).
Then where the fix belongs, saying plainly when it is not Legion's.
Then the decision a person must make, and each option's effect.
`skill://asking-well` says how to write the rest of the ask, and when a recommendation helps.
Evidence the decision does not need goes in a comment posted first, named in the question in plain words with its link after them, and cited by `--ref`.
Read the commands in `skill://legion-worker/references/findings-steps.md#what-the-ask-says` before you post.

## Tell the controller about the ask

The answer reaches only the ask's followers.
Once the ask is open, `envoy_publish` `dispatch://<ASK KEY>/ask/<id>` to the controller topic with `expects_reply: false`.
The controller files what the answer asks for, and you file nothing.
When the listener only kept that publish, do nothing more: the controller's catch-up finds it.
An ask on your own issue holds its acceptance.
A production check look names the comment or the ask in its result and summary.
