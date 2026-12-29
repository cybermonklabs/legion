# A spec written in the conversation tree

Write the spec as a conversation with the person in the issue's conversation tree.

**Done when:** every post and answer of the person has your reply, question or proposal under it, each requirement that the answers settled is accepted with its accepted checks under it, and the person has approved the issue's `spec.md`.

## Where you write

Pass the node you respond to as `--under`: `dispatch://KEY` for the top of the tree, `dispatch://KEY/comment/<id>` for a post, `dispatch://KEY/ask/<id>` for a question and its answer, `dispatch://requirement/<uuid>` for a requirement.

| To | Run |
| --- | --- |
| Read the tree | `dispatch read --issue KEY --view conversation` |
| Ask | `dispatch ask --issue KEY --under REF --question Q [--option "<label>: <description>"]...` |
| Reply | `dispatch comment --issue KEY --under REF --body B` |
| Propose a requirement | `dispatch requirement --issue KEY --under REF --text T [--informed-by REF]...` |
| Propose a check | `dispatch check --issue KEY --serves REF --text T --negative-control T` |
| Change your requirement or check | `dispatch requirement --issue KEY --node REF --revision N` with the new `--text`, `--informed-by` list or `--under`; `dispatch check` the same way |
| Close your own open question | `dispatch resolve-ask --ask <id> --kind resolved --reason R` |

The read shows a rejected requirement or check in its place, as `rejected`, with the person's reason under it, and one that its writer took back as `withdrawn` or not at all.
Name with `--informed-by` each other answer or post that also informed a requirement.
Give `--revision` as your last read or write printed it: Dispatch refuses a stale one, and a change of words a person wrote or accepted without one, with 409 `NODE_CHANGED`; then read the tree again.
Dispatch refuses a move under the node itself, or under any node below it, with 409 `NODE_UNDER_ITSELF`.

## Each time the person writes

1. **Read where they wrote.** Read the post or answer and the nodes above it.

2. **Answer it in its place.** Put each reply, question or proposal under the node it responds to.

3. **Ask a few questions at a time.** Keep at most three of your questions open.
   Ask each one by itself, under the answer or post that raised it.
   Send it without the fresh reader that `skill://asking-well`, `skill://plain-words` and `skill://dispatch-decision-support` ask for, because the person waits for it: check yourself that it asks one thing, in the person's words, defines each other term, and holds nothing the person does not need to answer it.
   When the person's own words answer an open question of yours, close it with `dispatch resolve-ask` and the reason "Answered in <the address of their words>", and propose the requirement under those words. Ask there only what stays open; never ask the person to answer the question too.
   Go on with work that does not need the answer, such as reading code, while you wait.

4. **Propose a requirement when an answer settles it.** Propose it at once, under that answer.
   Write one outcome in one plain sentence, with a second sentence only to make that outcome exact. Propose each other outcome, case or option as its own requirement: one command, one requirement.

5. **Propose its checks once the person accepts it.** Propose one check at a time: what to run and what it shows, and in `--negative-control` the fault that must make it fail.
   Propose the next check after the person accepts, edits or rejects the one before.

6. **Take up a rejection.** Read the reason the person wrote under the rejected node.
   Propose a corrected requirement or check under the reason, or ask there.

7. **Follow the person.** When the person writes at another place in the tree, go on from that place.

## When the conversation is done

Write no `verification.md` and no `:::requirement` or `:::check` block: the Spec and Verification views draw them from the tree.
Once each requirement is accepted and has its accepted checks, and none of your questions is open:

1. Put one line in the issue's `spec.md` that links to the issue's Spec view, `<Dispatch base URL>/issues/KEY/spec`. Put no other text in `spec.md`.
2. Request one approval: `dispatch request-approval --issue KEY --summary S`. In S, give the number of requirements and checks, and the link to the Spec view.
3. Register the spec step of the issue's design gate on that version of `spec.md`.

After the approval, act on a new or changed requirement or check only once the person has accepted it.
