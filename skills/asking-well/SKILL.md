---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Asking well

Ask for the decision or act only the person can provide.
Give them enough context to answer from their inbox.
They triage many issues and may not remember this one.

**Done when:** A fresh reader can state the question, the facts it rests on and what the answer changes from the ask alone, in about 20 seconds. You have fixed each valid finding.

## 1. Decide whether a question is needed

Read `skill://using-dispatch` to find existing work and answers.
Settle what you can from the code, commands, approved request and established practice.
Use your own access for acts you can do yourself.

Reuse an earlier answer if the facts and reasons for it still hold.
The answer settles only that question: cite it as `skill://using-dispatch` says, and call the person's words a rule only if they did.

Make routine implementation choices within the approved request yourself.
When the default is clear, use it. Record the choice with the work as `skill://using-dispatch` describes.
Ask when the remaining question needs the person's authority, taste, risk judgment or something only they can provide.
Do not ask a person to approve a secrets-broker request, renew a broker grant or open the broker's approval page: a request that waits for a person is already in their Dispatch Inbox (`skill://agent-secrets`).

## 2. Draft an answerable question

The person reads the question and options in about 20 seconds and answers without opening a record.
Aim at about 60 visible words; above about 80, cut unneeded text.
Reading time excludes linked records, document review and deciding.

Use this order of priority:

1. Keep the command's limits: at most 1,000 UTF-16 code units of raw Markdown (with line breaks) in a standalone question; one sentence for a reapproval summary.
2. Keep every fact that changes the answer and every decision-support item, including conditions, risks, unmet requirements and uncertainty.
3. The writing aids below give way only when they would remove something in item 2.

Draft in this order:

1. **State one decision or act.**
   Keep one decision in one ask.
   Give each real choice an option: a label and, where needed, one or two sentences (20 words or fewer total) for costs and risks the label omits, including work taken from other work (such as staff time).
   State risks as what can happen. Say when facts show no extra cost. A complete label needs no description.
   Offer only real choices. Use a fixed count only if your role requires one. Open-ended questions take no options.
   In an ask for authority, offer the stock tool or no new write as an option wherever it is a real choice, even when a design that agents approved excludes it.
   In each option, say which person-approved requirement it leaves unmet, and mark each guarantee, kept or dropped, that only an agent proposed.
   Offering an option changes no requirement and permits no act.
   Approval of a design does not replace the person's approval of the exact public write.

2. **Select and place the facts.**
   Apart from step 3, include a fact only if its absence could change the choice or hide cost or risk.
   Keep each threshold, needed current value, whole condition with its timing, and pending evidence's expected date and what it will settle.
   Keep uncertainty at the source's strength.
   Put each fact once: in its one option, or before the question if several options need it.
   Put at most three shared sentences before the question, each 15 words or fewer.
   Put a distinguishing value (in its shortest form) and the current state in the relevant option's label.
   An ask without options states its current state in a sentence.
   Name a shared unit once in the question.
   State a limit as either a shared threshold or its consequence for an option, not both.
   In an ask block, give each condition a short sentence in a paragraph of its own, linked on its value: Dispatch reserves its final list for options.
   For standalone conditions and steps, follow the list rules of `skill://asd-ste100`.
   Records hold background: locations, methods, history, how a number was found, and implementation schedules that do not change the answer.

3. **Add the decision-support list.**
   Include every valid `skill://dispatch-decision-support` item as one short dated sentence, linking the words stating the earlier answer or principle.
   For an earlier answer to the same question, state what changed since, or that nothing changed.
   State failed or unavailable reads as uncertainty; keep full quotes and context in the linked source.
   An empty list adds nothing (no reply on an approval request).
   For approval, omit items from the summary and post the list as one reply in the request's thread right after it.

4. **Link the supporting records.**
   Put each link on words the ask already needs that say what the record holds or name the fact it supports, as `skill://plain-words` says; add no word only for a link.
   Open each link, and link records that hold the other supporting facts.
   If the person cannot open the source, link a readable record with the same evidence.
   If access is unknown, keep every needed fact in the ask.

5. **Count, cut and restore.**
   Count visible words in the question, options and link labels; hidden addresses add none, bare displayed addresses add one.
   Above about 60 words, cut background, duplicates and inferable words. Recount after each cut.
   Exceed about 80 words only for content priority 2 protects.
   Verify every choice, cost, risk, condition, uncertainty, changed limit, new bound, new protection and list item; restore cut content.

6. **Check English and count.**
   Use `skill://asd-ste100`'s strict mode, checklist and revision process on the final question, labels, descriptions, conditions and approval summaries.
   Each has a subject and a verb, except that a label may be a name or value without a verb.
   A needed technical term keeps its name and gets a short definition.
   Count the final ask, including English-pass changes.

- **Check facts:** measure claims that need measurements. Call an approach unavailable only with evidence that its precondition fails.
- **Request an act:** explain what only the person can do, its effect and how to do it. Offer no options, or `Done` and `Can't` as completion responses.
- **Recommend a trade-off:** explain why one option is preferable, not merely that you wrote the document. Recommendations are optional unless your role requires one.

**Approval summary:** apply these steps to `dispatch request-approval --summary`.
Say only what the person approves, in one to three sentences; the command adds the question.
After an earlier approval, use one sentence within `skill://asd-ste100`'s descriptive-sentence limit for answer-changing changes: old and new outcomes, each removed limit's new bound, and each new protection by result.
Leave mechanics and other details in the approval card's diff.

Read `skill://asking-well/references/examples.md` for examples, block syntax and reading estimates.

## 3. Get a fresh reading of the draft

1. **Give the draft to a fresh subagent.** Start it with this skill, so that it applies items 2 to 5 itself, and give it what the recipient will see, including any inline material. Leave out your working context.

2. **Refuse an ask for a broker approval.** Ask the reader to refuse a draft whose purpose, in any words, is to get the person to approve a secrets-broker request, renew a broker grant or open the broker's approval page.
   A question about a request the person already decided, such as why they denied it or which secrets they allow instead, is not such an ask.
   On a refusal, ask for that approval in no ask, comment or message: a request that waits for a person is already in their Dispatch Inbox.
   Continue other work and read the decision with `agent-secrets status <request_id>`.

3. **Check what the person can answer.** Ask the reader to name the decision or act and the current state from the draft alone, check the draft against section 2 and cut what the reader does not need.
   The ask must remain answerable without links.
   Omit any introduction of yourself.

4. **Check the reading length.** Ask the reader to count the visible words and check the 20-second reading target.

5. **Check the sources.** Ask the reader to open every link, check claims against the cited sources and confirm that the person can open each named record.

6. **Fix valid findings.** Read the review with the `wait` tool.

## 4. Put the checked draft where the person can answer

- **Recipient.** Read `skill://asking-well/references/sending.md#recipient` for whom Dispatch asks.
  After sending, check the response for the person Dispatch expects to answer. If it does not name that person, read the ask's `asked of` person in `dispatch open-asks`. Confirm this is the intended person.

- **Decision in a document.** Read `skill://asking-well/references/sending.md#spec-ask-block` for where to put the block and how to lay out facts and options.

- **No relevant document.** Read `skill://asking-well/references/sending.md#standalone-ask` for `dispatch ask` and its options.

- **Ask operations.** Read `dispatch ask --help` for editing, approval and reply operations on an ask.

- **Answer.** Leave the original ask unchanged once it has an answer. Use a new ask for a new decision.
  When an answer's text and selected option disagree, follow the text.
