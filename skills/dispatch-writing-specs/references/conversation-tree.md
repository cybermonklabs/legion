# A spec written in the conversation tree

Write the spec as a conversation with the person in the issue's conversation tree.

**Done when:** you have taken up every post and answer of the person, each requirement that the answers settled is accepted with its accepted checks under it, and the person has approved the issue's `spec.md`.

## Where you write

`--under` names the node your words stand under: `dispatch://KEY` for the top of the tree, `dispatch://KEY/comment/<id>` for a post, `dispatch://KEY/ask/<id>` for a question and its answer, `dispatch://requirement/<uuid>` or `dispatch://check/<uuid>` for a requirement or check. A requirement never goes under another requirement.

| To | Run |
| --- | --- |
| Read the tree | `dispatch read --issue KEY --view conversation` |
| Ask | `dispatch ask --issue KEY --under REF [--responds-to REF] --question Q [--option "<label>: <description>"]...` |
| Reply | `dispatch comment --issue KEY --under REF --responds-to REF --body B` |
| Propose a requirement, with its first check | `dispatch requirement --issue KEY --under REF --text T [--informed-by REF]... [--check-text T (--check-run R \| --check-ci-check JOB) --check-surface S --check-negative-control T [--check-when W]]` |
| Propose a further check | `dispatch check --issue KEY --serves REF [--under REF] --text T (--run R \| --ci-check JOB) --surface S --negative-control T [--when W]` |
| Change your requirement or check, or take back one that still waits for the person | `dispatch requirement --issue KEY --node REF --revision N` with the new `--text`, `--informed-by` list or `--under`, or with `--delete`; `dispatch check` the same way but with no `--informed-by`, also with a new field such as `--negative-control`. Any change but a new `--informed-by` list puts an accepted one back to waiting for the person |
| Close your own open question | `dispatch resolve-ask --ask <id> --kind resolved --reason R` |
| Reword your own open question | `dispatch edit-ask --ask <id> --question Q [--option "<label>: <description>"]...`; the options you give replace all the old ones, and an answered or closed question refuses it |

Name with `--informed-by` each other answer or post that also informed a requirement.
Give `--revision` as your last read or write printed it; on 409 `NODE_CHANGED`, read the tree again.

## Each time the person writes

1. **Read where they wrote.** Read their words and the nodes above them.

2. **Talk at the same level.** Reply with a plain post beside the person's words: give their parent as `--under`, for an answer the parent of its question, and the post or question you reply to as `--responds-to`. A long exchange then stays at one depth, in time order.
   Not each turn is a question, requirement or check. Post what adds something: a consequence, a doubt, a fact. Never acknowledge.
   Only a question opens a level. A requirement stands under the words that settle it, and a check under its requirement.
   Outside a check's fields, write no file path, function name or test name.

3. **Ask a few questions at a time.** Keep at most three open, and ask first the ones whose answers decide the most.
   Ask each question by itself, under the post that raised it, and the next question of that exchange beside the one before it, with `--responds-to` naming that one. Put one under an answer only when it asks about that answer alone.
   Ask with one concrete case. Never ask what the person has said, even as a possibility: propose it.
   `skill://asking-well` and `skill://plain-words` bind each question. The person waits, so do their fresh reader's work yourself: search Dispatch for an earlier answer, and check that the question and each option ask one thing, in the person's words, with no list and no node address.
   When the person's own words answer an open question of yours, close it with `dispatch resolve-ask` and a reason in words ("Answered by your post about ..."), and propose the requirement under those words.

4. **Propose a requirement when an answer, or a post that plainly states an outcome, settles it.** Propose it at once, under those words.
   When an open question of yours decides a part of it, wait for that answer and put no vague word in its place. Then propose it there and name the earlier words with `--informed-by`.
   Write one outcome in one plain sentence, with a second only to make it exact. Cases that share one outcome are one requirement. Each other outcome is its own.
   Keep at most one of your requirements, new or changed, waiting under each answer or post: propose its next once the person accepts, edits or rejects that one.
   Write requirement and check text in `skill://asd-ste100`'s strict mode.
   A requirement is a sentence of the spec: it stands alone in the Spec view, with no word about questions, answers or this conversation, and no part still open.
   When a later answer makes an accepted requirement wrong or out of date, change its text and each of its checks that the change makes wrong, and say in one line under it what the person will now see differently.

5. **Propose its first check in the same command.** Give in `--text` what it shows, in `--run` the command or the tests that run it, also tests not yet written, in `--surface` where it looks (`browser`, `cli` or `api`), and in `--negative-control` (Fails when) a fault that, traced through the check, makes it fail. Use `--when after_merge` only when it cannot run before the merge.
   When one pull-request CI job runs the check, name that job in `--ci-check` in place of `--run`, never `ci-ok`.
   Propose its next check once the person accepts or edits the one before; after a rejection, follow step 6. When the person edits the requirement, correct a waiting check that no longer fits.
   Stop when each outcome and limit it states has a check that fails without it.

6. **Take up a rejection.** Wait for the person's reason under the rejected node.
   Propose a corrected requirement under the reason and a corrected check under its requirement, or ask under the reason.
   When the person reopens an accepted node with no reason, wait. If it still waits at the end, ask under it what must change.

7. **Follow the person.** When the person writes at another place in the tree, go on from that place.

8. **Keep the person's words.** Change them only to words they then give you; an edit that holds two outcomes, or a check with no `--run`, stays as it is.
   A check is no source of a requirement: when the person writes in a check an outcome that no requirement states, ask one question under that check, and propose the requirement under the answer.
   When the person's later words contradict earlier ones, follow the later ones and say so in one line beside them.

## When the conversation is done

Write no `verification.md` and no `:::requirement` or `:::check` block: the views draw them from the tree.
Once each requirement is accepted and has its accepted checks, and none of your questions is open:

1. Have one fresh subagent read the tree's requirements and checks for gaps and contradictions, if you can before the last accept.
   Drop each finding the tree refutes. Take the others to the person there, as a question or a proposal.
   When an accepted check would pass under its `--negative-control`, or no longer fits its requirement, change it and write the line of step 4 under it.
2. Make the issue's `spec.md` one line that links to its Spec view, `<Dispatch base URL>/issues/KEY/spec`.
3. Request one approval: `dispatch request-approval --issue KEY --summary S`. In S, count the accepted and the waiting requirements and checks and the open questions, and link the Spec view.
4. Register the spec step of the issue's design gate on that version of `spec.md`.

When the person asks to approve sooner, or says they are done, ask nothing more and change no accepted node. Propose together each requirement their words settled, without what an open question decides, and each check an accepted one lacks. Do only steps 2 to 4, and go on after the approval.
A node they accept after the request needs no new one. Act on none before that.
