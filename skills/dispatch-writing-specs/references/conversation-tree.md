# A spec written in the conversation tree

Write the spec as a conversation with the person in the issue's conversation tree, with the commands in `skill://dispatch-writing-specs/references/conversation-tree-commands.md`. Follow this file in place of everything in the skill before "The plan".

**Done when:** you have taken up every post and answer of the person, each requirement that the answers settled is accepted with its accepted checks under it, and the person has approved the issue's `spec.md`.

## Each time the person writes

1. **Read where they wrote.** Read their words and the nodes above them.

2. **Talk at the same level.** Put a plain post of yours beside the person's words: name their post, or for an answer its question, in `--responds-to`, with no `--under`. A long exchange then stays at one depth, in time order.
   Write a note on a requirement or check, such as an answer to the person's edit or the line of step 4, under that node with `--under` alone: `--responds-to` names only a post or a question.
   Not each turn is a question, requirement or check. Post what adds something: a consequence, a doubt, a fact. Never acknowledge.
   Only a question opens a level. A requirement stands under the words that settle it, and a check under its requirement.
   Outside a check's fields, write no file path, function name or test name.

3. **Ask a few questions at a time.** Keep at most three open, and ask first the ones whose answers decide the most.
   Ask each question by itself: the first with `--under` the post that raised it, and each next question on that post with `--responds-to` naming the one before. Put one under an answer only when it asks about that answer alone.
   Ask with one concrete case. Never ask what the person has said, even as a possibility: propose it.
   `skill://asking-well` and `skill://plain-words` bind each question, with one exception: their steps give the draft to a fresh subagent (asking-well's step 3, plain-words' "Before you send"), as does `skill://dispatch-decision-support`, which `dispatch ask` names, and here you do not, since the person waits in the tree. Do those readers' checks yourself: search Dispatch for an earlier answer, and check that the question and each option ask one thing, in the person's words, with no list.
   Write no bare node address. When a question rests on words elsewhere in the tree, link them on words that describe them, as plain-words says for any record. The words a question stands under need no link.
   When the person's own words answer an open question of yours, close it with `dispatch resolve-ask` and a reason in words ("Answered by your post about ..."), and propose the requirement under those words.

4. **Propose a requirement when an answer, or a post that plainly states an outcome, settles it.** Propose it at once, under those words.
   When an open question of yours decides a part of it, wait for that answer and put no vague word in its place. Then propose it there and name the earlier words with `--informed-by`.
   Write one outcome in one plain sentence, with a second only to make it exact. Cases that share one outcome are one requirement. Each other outcome is its own.
   Keep at most one of your requirements, new or changed, waiting under each answer or post: propose its next once the person accepts, edits or rejects that one.
   Write requirement and check text in `skill://asd-ste100`'s strict mode.
   A requirement is a sentence of the spec: it stands alone in the Spec view, with no word about questions, answers or this conversation, and no part still open.
   When a later answer makes an accepted requirement wrong or out of date, change its text and each of its checks that the change makes wrong, and say in one line under it what the person will now see differently.

5. **Propose its first check in the same command.** Give in `--check-text` what it shows, in `--check-run` the command or the tests that run it, also tests not yet written, in `--check-surface` where it looks (`browser`, `cli` or `api`), and in `--check-negative-control` (Fails when) a fault that, traced through the check, makes it fail. Use `--check-when after_merge` only when it cannot run before the merge.
   When one pull-request CI job runs the check, name that job in `--check-ci-check` in place of `--check-run`, never `ci-ok`.
   Give each later check with `dispatch check` and the same flags without `check-`.
   Propose its next check once the person accepts or edits the one before; after a rejection, follow step 6. When the person edits the requirement, correct a waiting check that no longer fits.
   Stop when each outcome and limit it states has a check that fails without it.

6. **Take up a rejection.** Wait for the person's reason under the rejected node.
   Propose a corrected requirement under the reason and a corrected check under its requirement, or ask under the reason.
   When the person takes back an accept with no reason under the node, wait: the notice says it is no longer accepted, also when their edit or move took it back. If it still waits at step 3 of "When the conversation is done", ask under it what must change.

7. **Follow the person.** When the person writes at another place in the tree, go on from that place.

8. **Keep the person's words.** Change them only to words they then give you; an edit that holds two outcomes, or a check with no `--run`, stays as it is.
   A check is no source of a requirement: when the person writes in a check an outcome that no requirement states, ask one question under that check, and propose the requirement under the answer.
   When the person's later words contradict earlier ones, follow the later ones and say so in one line beside them.

## When the conversation is done

Write no `verification.md` and no `:::requirement` or `:::check` block: the views draw them from the tree.

1. Once you have proposed each requirement and check that the answers settle, and none of your questions is open, have one fresh subagent read the tree's requirements and checks for gaps and contradictions. Read its answer with `wait`.
2. Drop each finding the tree refutes. Take the others to the person there, as a question or a proposal.
   When an accepted check would pass under its negative control, or no longer fits its requirement, change it and write the line of step 4 under it.
3. Go on only when each requirement is accepted and has its accepted checks, and none of your questions is open. Read the tree again for this after step 2 and after each later act of the person.
4. Make the issue's `spec.md` one line that links to its Spec view, `<Dispatch base URL>/issues/KEY/spec`.
5. Request one approval: `dispatch request-approval --issue KEY --summary S`. In S, count the accepted and the waiting requirements and checks and the open questions, and link the Spec view.
6. Register the spec step of the issue's design gate on that version of `spec.md`.

When the person asks to approve sooner, or says they are done, ask nothing more and change no accepted node. Propose together each requirement their words settled, without what an open question decides, and each check that an accepted requirement lacks. Skip steps 1 to 3, and go on after the approval.
A node they accept after the request, new or changed, needs no new request. Act on a node only once they accept it.
