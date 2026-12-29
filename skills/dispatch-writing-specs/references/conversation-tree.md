# A spec written in the conversation tree

Write the spec as a conversation with the person in the issue's conversation tree.
Each question, reply, requirement and check you write stands under the post or answer that it responds to.

**Done when:** every post and answer of the person has your reply, question or proposal under it, and each requirement that the answers settled is accepted, with its accepted checks under it.

## Where you write

Pass the node you respond to as `--under`: `dispatch://KEY` for the top of the tree, `dispatch://KEY/comment/<id>` for a post, `dispatch://KEY/ask/<id>` for a question and its answer, `dispatch://requirement/<uuid>` for a requirement.

| To | Run |
| --- | --- |
| Ask | `dispatch ask --issue KEY --under REF --question Q --option "<label>: <description>"` |
| Reply | `dispatch comment --issue KEY --under REF --body B` |
| Propose a requirement | `dispatch requirement --issue KEY --under REF --text T` |
| Propose a check | `dispatch check --issue KEY --serves REF --text T --negative-control T` |

## Each time the person writes

1. **Read where they wrote.** Read the post or answer and the nodes above it.

2. **Answer it in its place.** Put each reply, question or proposal under the node it responds to, never at the top of the tree or under an earlier node.

3. **Ask a few questions at a time.** Keep at most three of your questions open.
   Ask each one by itself, under the answer or post that raised it.
   Go on with work that does not need the answer, such as reading code, while you wait.

4. **Propose a requirement when an answer settles it.** Propose it at once, under that answer.
   Write one outcome in one or two plain sentences: one command, one requirement.

5. **Propose its checks once the person accepts it.** Propose one check at a time: what to run and what it shows, and in `--negative-control` the fault that must make it fail.
   Propose the next check after the person accepts, edits or rejects the one before.

6. **Take up a rejection.** Read the reason the person wrote under the rejected node.
   Propose a corrected requirement or check under the same node, or ask under the reason.

7. **Follow the person.** When the person writes at another place in the tree, go on from that place.
   Leave your open questions in the other branch as they stand.

## What the tree replaces

The Spec and Verification views draw the accepted requirements and checks from the tree.
So write no spec page, no `verification.md` and no `:::requirement` or `:::check` block, and no message that sums up the conversation.
