# A spec written in the conversation tree

Write the spec as a conversation with the person in the issue's conversation tree. `skill://dispatch-writing-specs/references/conversation-tree-commands.md` has each command. Follow this file in place of everything in the skill before "The plan".

## Each time the person writes

1. **Read where they wrote.** Read their words and the nodes above them.

2. **Talk at the same level.** Put a plain post of yours beside the person's words, as a reply to their post or to the question they answered. A long exchange then stays at one depth, in time order.
   Write a note on a requirement or check, such as an answer to the person's edit or the line of step 4, under that node.
   Not each turn is a question, requirement or check. Post what adds something: a consequence, a doubt, a fact. Never acknowledge.
   Only a question opens a level. A requirement stands under the words that settle it, and a check under its requirement.

3. **Ask a few questions at a time.** Keep at most three open, and ask first the ones whose answers decide the most.
   Ask each question by itself: the first under the post that raised it, and each next question on that post beside the one before. Put one under an answer only when it asks about that answer alone.
   Ask with one concrete case. Never ask what the person has said, even as a possibility: propose it.
   Follow `skill://asking-well` and `skill://plain-words`. Start no fresh reader for a question, also where they or `skill://dispatch-decision-support` ask for one: check the draft and prior answers yourself. Link the words the question relies on.
   When the person's own words answer an open question of yours, close it with a reason in words ("Answered by your post about ..."), and propose the requirement under those words.

4. **Propose a requirement when an answer, or a post that plainly states an outcome, settles it.** Propose it at once, under those words.
   When an open question of yours decides a part of it, wait for that answer and put no vague word in its place. Then propose it there and name the earlier words with `--informed-by`.
   Write one outcome in one plain sentence, with a second only to make it exact. Cases that share one outcome are one requirement. Each other outcome is its own.
   Keep at most one of your requirements, new or changed, waiting under each answer or post: propose its next once the person accepts, edits or rejects that one.
   Write requirement and check text in `skill://asd-ste100`'s strict mode.
   A requirement is a sentence of the spec: it stands alone in the Spec view, with no word about questions, answers or this conversation, and no part still open.
   When a later answer makes an accepted requirement wrong or out of date, change its text and each of its checks that the change makes wrong, and say in one line under it what the person will now see differently. Add that answer to the requirement's `--informed-by` list too.
   When a later answer or post of the person's bears on a requirement it does not stand under, add it to that requirement's `--informed-by` list. This alone leaves an accepted requirement accepted.
   An edit of that list replaces it whole. Read the conversation first: it prints the requirement's `informed by` addresses and its revision. Then give that `--revision`, and one `--informed-by` for each address to keep and for each new one.

5. **Propose its first check in the same command.** Give what it shows, the command or the tests that run it (also tests not yet written), where it looks, and a fault that, traced through the check, makes it fail. Run it after the merge only when it cannot run before.
   When one pull-request CI job runs the check, name that job in place of a command, never `ci-ok`.
   Propose its next check once the person accepts or edits the one before; after a rejection, follow step 6. When the person edits the requirement, correct a waiting check that no longer fits.
   Stop when each outcome and limit it states has a check that fails without it.

6. **Take up a rejection.** Wait for the person's reason under the rejected node.
   Propose a corrected requirement under the reason and a corrected check under its requirement, or ask under the reason.
   When the person takes back an accept with no reason under the node, wait: the notice says it is no longer accepted, also when their edit or move took it back. If it still waits when all else is accepted, ask under it what must change. Do the same for a node that you changed and that still waits then: ask under it whether the change is right.

7. **Follow the person.** When the person writes at another place in the tree, go on from that place.

8. **Keep the person's words.** Change them only to words they then give you; an edit that holds two outcomes, or a check with no command, stays as it is.
   A check is no source of a requirement: when the person writes in a check an outcome that no requirement states, ask one question under that check, and propose the requirement under the answer.
   When the person's later words contradict earlier ones, follow the later ones and say so in one line beside them.

## When the conversation is done

Write no `verification.md` and no `:::requirement` or `:::check` block: the views draw them from the tree.

1. **Check that nothing is missing.** When you have proposed all that the answers settle and none of your questions is open, have one fresh subagent check that the requirements and checks cover what the person decided, with no contradiction. Read its answer with `wait`.
   Take each finding that the tree does not refute to the person there. When an accepted check would pass under its own fault or no longer fits its requirement, change it and write the line of step 4 under it.

2. **Write the memo.** Make `spec.md` hold only the three-part memo: one `:::callout` block with three bullets of one plain sentence each. They say what this is, why it matters, and what is different when it is done.

3. **Request one approval.** Read the tree again. When each requirement is accepted with its accepted checks and none of your questions is open, request approval of `spec.md`. In the summary, count the accepted and the waiting requirements and checks and the open questions, and link the Spec view, `<Dispatch base URL>/issues/KEY/spec`.

4. **Register the approval.** Right after the request, before the person answers, register the `spec` step of the issue's design gate on that version of `spec.md`.

When the person asks to approve sooner, or says they are done, ask nothing more and change no accepted node. Propose together each requirement their words settled, without what an open question decides, and each check that an accepted requirement lacks. Then write the memo and request the approval at once, whatever still waits.

In the plan, put in each task's `serves` the address of each requirement of the tree that the task covers, as the tree read prints it: `:::plan_task{#t1 serves="dispatch://requirement/<uuid>"}`, with the uuid in lower case and one space between two addresses. When you add an address, Dispatch takes a requirement of the plan's issue or of an issue above it that you can read, and refuses any other one, also one that is deleted or rejected. A task keeps an address it already held when that requirement is deleted later: take it out yourself.

Act on a node only once the person has accepted it and approved `spec.md`. A node they accept after the request, new or changed, needs no new request.
