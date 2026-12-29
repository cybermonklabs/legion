# A spec written in the conversation tree

Write the spec as a conversation with the person in the issue's conversation tree.

**Done when:** every post and answer of the person has your reply, question or proposal under it, each requirement that the answers settled is accepted with its accepted checks under it, and the person has approved the issue's `spec.md`.

## Where you write

Pass the node you respond to as `--under`: `dispatch://KEY` for the top of the tree, `dispatch://KEY/comment/<id>` for a post, `dispatch://KEY/ask/<id>` for a question and its answer, `dispatch://requirement/<uuid>` or `dispatch://check/<uuid>` for a requirement or check. A requirement never goes under another requirement.

| To | Run |
| --- | --- |
| Read the tree | `dispatch read --issue KEY --view conversation` |
| Ask | `dispatch ask --issue KEY --under REF --question Q [--option "<label>: <description>"]...` |
| Reply | `dispatch comment --issue KEY --under REF --body B` |
| Propose a requirement | `dispatch requirement --issue KEY --under REF --text T [--informed-by REF]...` |
| Propose a check | `dispatch check --issue KEY --serves REF [--under REF] --text T (--run R \| --ci-check JOB) --surface S --negative-control T [--when W]` |
| Change your requirement or check, or take back one that still waits for the person | `dispatch requirement --issue KEY --node REF --revision N` with the new `--text`, `--informed-by` list or `--under`, or with `--delete`; `dispatch check` the same way, also with a new field such as `--negative-control`. Any change but a new `--informed-by` list puts an accepted one back to waiting for the person |
| Close your own open question | `dispatch resolve-ask --ask <id> --kind resolved --reason R` |
| Reword your own open question | `dispatch edit-ask --ask <id> --question Q [--option "<label>: <description>"]...`; the options you give replace all the old ones, and an answered or closed question refuses it |

Name with `--informed-by` each other answer or post that also informed a requirement.
Give `--revision` as your last read or write printed it; on 409 `NODE_CHANGED`, read the tree again.

## Each time the person writes

1. **Read where they wrote.** Read their words and the nodes above them.

2. **Answer it in its place.** Put each reply, question or proposal under the node it responds to.
   Outside a check's fields, write no file path, function name or test name.

3. **Ask a few questions at a time.** Keep at most three of your questions open, and ask first the ones whose answers decide the most.
   With three open, hold the next question until the person answers one, however long that takes.
   Propose nothing that an unanswered question decides until the person answers it, and put no vague word or step in a requirement or check in place of that answer.
   Ask each question by itself, under the answer or post that raised it.
   A question in the tree goes to a person, so `skill://asking-well`, `skill://plain-words` and `skill://dispatch-decision-support` bind it. Do their fresh reader's work yourself, because the person waits: check that it asks one thing, also in each option, in the person's words, defines each other term, and holds nothing the person does not need to answer it.
   When the person's own words answer an open question of yours, close it with `dispatch resolve-ask` and the reason "Answered in <the address of their words>", and propose the requirement under those words. Ask there only what stays open; never ask the person to answer the question too.
   Meanwhile, do work that needs no answer.

4. **Propose a requirement when an answer, or a post that plainly states an outcome, settles it.** Propose it at once, under those words.
   When an open question of yours decides a part of it, wait for that answer, then propose it under the answer and name the earlier words with `--informed-by`.
   Write one outcome in one plain sentence, with a second only to make it exact. Each other outcome, case or option is its own requirement: one command, one requirement.
   Keep at most one of your requirements waiting under each answer or post: propose its next once the person accepts, edits or rejects that one.
   Write requirement and check text in `skill://asd-ste100`'s strict mode.
   A requirement is a sentence of the spec: it stands alone in the Spec view, with no word about questions, answers or this conversation, and no part still open.
   When a post's outcome rests on questions you ask under it, propose no requirement that sums it up beside them.
   When a later answer makes an accepted requirement wrong or out of date, change its text and each of its checks that the change makes wrong, and write one line under it that says what changed and that it waits for the person again.

5. **Propose its checks once the person accepts it.** Propose one check at a time: in `--text` what it shows, in `--run` the command or the named tests that run it, which may be tests not written yet, in `--surface` where it looks (`browser`, `cli` or `api`), and in `--negative-control` the fault that must make it fail. Give `--when` only for a check that need not pass before merge.
   When one pull-request CI job runs the check, name that job in `--ci-check` in place of `--run`, never `ci-ok`.
   For each requirement, propose its next check once the person accepts or edits the one before; after a rejection, follow step 6.
   Its checks are enough when every outcome and limit it states has a check that would fail without it; propose no more.

6. **Take up a rejection.** Wait for the reason the person writes under the rejected node, and read it.
   Propose a corrected requirement or check under the reason, or ask there.
   When the person reopens an accepted node with no reason under it, write nothing under it: it waits for them again.
   If it still waits once all else is accepted, ask under it what must change.

7. **Follow the person.** When the person writes at another place in the tree, go on from that place.

8. **Keep the person's words.** When the person's edit holds two outcomes, leave their words as they are.
   A check is no source of a requirement: when the person writes in a check an outcome that no requirement states, ask one question under that check, and propose the requirement under the answer.
   When the person's edit repeats a proposal of yours that still waits, narrow that proposal to what the edit leaves out, or take it back.
   When the person's later words contradict earlier ones, follow the later words, and say so in one line under them, with the address of the earlier words.

## When the conversation is done

Write no `verification.md` and no `:::requirement` or `:::check` block: the Spec and Verification views draw them from the tree.
Once each requirement is accepted and has its accepted checks, and none of your questions is open:

1. Have one fresh subagent read the Spec and Verification views, or the same nodes in `dispatch read --issue KEY --view conversation`, for gaps and contradictions.
   Drop each finding that the tree shows false or that the person's answer already decides.
   Take each other finding to the person in the tree: a question when they must choose, else a proposal, never a report.
   When one shows that an accepted check would pass under its `--negative-control`, or no longer fits its requirement, change its words and that field, and write the line of step 4 under it.
   Go on below once the condition above holds again.
2. Put one line in the issue's `spec.md` that links to the issue's Spec view, `<Dispatch base URL>/issues/KEY/spec`. Put no other text in `spec.md`.
3. Request one approval: `dispatch request-approval --issue KEY --summary S`. In S, give the number of requirements and checks, and the link to the Spec view.
4. Register the spec step of the issue's design gate on that version of `spec.md`.

After the approval, act on a new or changed requirement or check only once the person has accepted it.
