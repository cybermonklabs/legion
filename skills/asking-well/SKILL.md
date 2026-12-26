---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
---

# Asking well

Ask only for the decision or act the person must provide, with context to answer from their inbox.

**Done when:** a fresh reader understood the question, its facts and consequences from the ask alone, in about 20 seconds.

## 1. Decide whether a question is needed

Research what the code, commands, approved request and established practice can settle.
Use your own access before asking for an act you can do yourself.
Do not ask again a question a person answered while its underlying facts and factors remain unchanged.
Their answer settles only that question: cite it as `skill://using-dispatch` says, and never call their words a rule unless they did.
Read `skill://using-dispatch` to find existing work and answers.

Make routine implementation choices within the approved request yourself.
When the default is clear, take it and record what you did.
Ask when the remaining question needs the person's authority, taste, risk judgment or something only they can provide.

## 2. Draft an answerable question

The person reads the question and options in about 20 seconds and answers without opening a record.
Aim at about 60 visible words; above about 80, cut unneeded text.
Reading time excludes linked records, document review and deciding.

Use this order of priority:

1. Keep the command's limits: at most 1,000 UTF-16 code units of raw Markdown (with line breaks) in a standalone question; one sentence for a reapproval summary.
2. Keep every answer-changing fact, decision-support item and required warning, including conditions, risks and uncertainty.
3. The writing aids below give way only when they would remove something in item 2.

Part limits are ceilings, not allocations.
Check the whole question and all its options even when each part meets its limit.

Draft in this order:

1. **State one decision or act.**
   Keep one decision in one ask.
   Give each real choice an option: a label and, where needed, one or two sentences (20 words or fewer total) for costs and risks the label omits, including work taken from other work (such as staff time).
   State risks as what can happen. Say when facts show no extra cost. A complete label needs no description.
   Offer only real choices. Use a fixed count only if your role requires one. Open-ended questions take no options.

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
   In an ask block, give each condition a short sentence in a paragraph of its own: Dispatch reserves its final list for options.
   For standalone conditions and steps, follow the list rules of `skill://asd-ste100`.
   Records hold background: locations, methods, history, how a number was found, and implementation schedules that do not change the answer.

3. **Add the decision-support list.**
   Include every valid `skill://dispatch-decision-support` item as one short dated sentence, linking the words stating the earlier answer or principle.
   For an earlier answer to the same question, state what changed since, or that nothing changed.
   State failed or unavailable reads as uncertainty warnings, and include any failed-validation warning from `skill://dispatch-decision-support` without copying invalid answers; keep full quotes and context in the linked source.
   An empty list adds no item and proves neither complete reads nor absence of earlier answers.
   For approval, omit items and required warnings from the summary, and post them as one immediate reply in the request's thread; send no reply only when both items and warnings are absent.

4. **Link the supporting records.**
   Put each link on words the ask already needs that say what the record holds or name the fact it supports, as `skill://plain-words` says; add no word only for a link.
   Open each link, and link records that hold the other supporting facts.
   If the person cannot open the source, link a readable record with the same evidence.
   If access is unknown, keep every needed fact in the ask.

5. **Count, cut and restore.**
   Count visible words in the question, options and link labels; hidden addresses add none, bare displayed addresses add one.
   Above about 60 words, cut background, duplicates and inferable words.
   After each cut, verify every choice, cost, risk, condition, uncertainty, changed limit, new bound, new protection, list item and warning.
   Restore required content and keep strict English.
   Recount and repeat until no unnecessary word remains.
   Exceed about 80 words only for content priority 2 protects.

6. **Check English and count.**
   Use `skill://asd-ste100`'s strict mode, checklist and revision process on the final question, labels, descriptions, conditions and approval summaries.
   Each has a subject and a verb, except that a label may be a name or value without a verb.
   Apply `skill://asd-ste100`'s "No ellipsis" and "Verb, not noun" checks to phrases as well as sentences.
   A needed technical term keeps its name and gets a short definition.
   Count the final ask, including English-pass changes.
   Return to step 5 if unnecessary words remain.

- **Check facts:** measure claims that need measurements. Call an approach unavailable only with evidence that its precondition fails.
- **Request an act:** explain what only the person can do, its effect and how to do it. Offer no options, or `Done` and `Can't` as completion responses.
- **Recommend a trade-off:** explain why one option is preferable, not merely that you wrote the document. Recommendations are optional unless your role requires one.

**Approval summary:** apply these steps to `dispatch request-approval --summary`.
Say only what the person approves, in one to three sentences; the command adds the question.
After an earlier approval, use one sentence within `skill://asd-ste100`'s descriptive-sentence limit for answer-changing changes: old and new outcomes, each removed limit's new bound, and each new protection by result.
Keep every change that can affect the answer, and leave only details that do not affect it in the approval card's diff.

Read `skill://asking-well/references/examples.md` for examples, block syntax and reading estimates.

## 3. Get a fresh reading of the draft

1. Give a fresh subagent the draft and its inline content, without your working context.
2. Ask it to state the decision or act and current state from the draft alone.
   Have it check section 2 before cutting background. The ask must remain answerable without links and must not introduce the writer.
3. Ask it to count visible words and check the 20-second reading target.
4. Ask it to open every link, check claims against records, and confirm the person can open them.
5. Read its answer with `wait`. Fix each valid finding.

## 4. Put the checked draft where the person can answer

Put a spec question in an `:::ask` block at its relevant decision.
Keep needed facts in paragraphs, supporting background lists beside the block or behind links, and only options in its final bullet list.
Omit that list when there are no options.

For a question with no relevant document, use a standalone ask.
Use `dispatch ask --question '...'` and repeat `--option 'Label: The choice has this consequence.'` for each real choice.
Do not list the choices in the question instead of setting options.
An answered ask stays fixed. A new decision needs a new ask.
Read the command's help for editing, approval and reply operations.

An ask reaches its asked-of person, else the issue's assignee, else the project default.
A project document without an issue uses that default.
A person's name in prose does not retarget the ask.
Read the write's answer to confirm the person it waits on.
When an answer's text and selected option disagree, follow the text.
