---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
---

# Asking well

Ask for the decision or act the person must provide, with enough context to answer from their inbox.
They triage many issues and may remember none of this one's context.

**Done when:** a fresh reader understood the question, its facts and consequences from the ask alone, in about 20 seconds.

## 1. Decide whether a question is needed

Research what the code, commands, approved request and established practice can settle.
Use your own access before asking for an act you can do yourself.
Do not ask again a question a person answered while its underlying facts and factors remain unchanged.
Their answer settles only that question: cite it as `skill://using-dispatch` says, and never call their words a rule unless they did.
Read `skill://using-dispatch` to find existing work and answers.

Make routine implementation choices within the approved request yourself.
A function's return type is usually an engineering choice, not a person's decision.
When the default is clear, take it and record what you did.
Ask when the remaining question needs the person's authority, taste, risk judgment or something only they can provide.

## 2. Draft an answerable question

The question and all its options take about 20 seconds to read.
Aim at about 60 visible words.
At 238 words a minute, 20 seconds is about 79 words, and technical text and options need a second look.
This is reading time, not time to review linked records or decide.

1. **Start from the decision.**
   Write the question, then one option for each real choice.
   An option is a label and a description.
   The label names the choice and needs no verb.
   When the choices differ by a value, such as a price or a date, put that value in the label in its shortest form, such as "Express, $900".
   Name a unit that every label shares, such as "per week", once in the question, not in each label.
   The description is one or two short sentences, 20 words or fewer in all, for each cost or risk that the label does not show, such as "The banners arrive on Tuesday."
   An option whose label shows all of it has no description.
   Each option shows its whole cost or risk, and an option that costs nothing more says so, such as "No other date moves."
   Name each result, such as a cost or a delay, and what it takes from other work, such as staff time.
   Name each risk by what can happen, such as "Anyone with the old badge enters the building.", not only "The old badge still works."
   An open-ended question has no selectable options.

2. **Add only the facts that change the answer.**
   Add a fact only when, without it, the person could pick another option or miss what a choice costs or risks.
   These facts are a threshold that the options are compared with, a current value that the comparison needs, each deciding condition with the time when it must hold, the expected date of pending evidence with the question it will settle, and each statement of uncertainty.
   Put the current state in the option that keeps it, such as "Standard, as today", and not in a sentence before the question.
   Keep each condition whole, with every part that must be true and the time when it must be true, such as "The refund applies when the order shipped before May 1 and nobody opened it."
   Keep the source's strength: a "probable" cause stays probable, and a test still to run has no result yet.
   Add each fact once: in the one option it concerns, or before the question when it holds for two or more options.
   State a limit either as a threshold before the question or as a consequence in the one option it changes, not both.
   An option that meets every threshold says nothing about the threshold.
   Write at most three sentences of shared facts before the question, each of 15 words or fewer.
   Put two or more thresholds in one sentence, such as "The build needs 48 GB, and the tests need 56 GB."
   Give each of three or more conditions, such as price bands, a sentence in a paragraph of its own before the question, also in an open-ended question.
   Write each one as one short sentence that starts with its condition, and put the record's link on its value, such as "Above 50 guests, the hall [costs $300 more](dispatch://ACME-1/artifact/hall-prices-md)."
   Use paragraphs, not a numbered list or "label:" lines: an ask block holds only paragraphs and one final bullet list, which is its options.
   Stop when no missing fact would change the answer.
   The linked records hold the background: where a thing lives, how and when a change runs, how the answer will be used, how a number was found, when past events happened and how many parts are involved.

3. **Attach the evidence.**
   Put each link on words that the ask needs without it, such as a deciding fact or the noun of the question: "Which of the [print quotes] do we take?"
   Add no word and no sentence only to carry a link.
   The link's words say what the record holds or name the fact it supports, such as "the load test" or "fails above 48 GB", never only the name of the record's author, such as "the vendor".
   `skill://plain-words` says more about link words.
   Open each link.
   Where the person cannot open the source, link a readable record with the same evidence.
   Where access is unknown, keep each needed fact inline.

4. **Count and cut.**
   Count the actual visible words in the question, every option label, every option description and every link label.
   A hidden address adds no word.
   A bare displayed address counts as one word.
   Count sentence by sentence, and add the totals.
   Write the first draft at 60 words or fewer, and add words only for a deciding fact that it lacks.
   Above about 60 words, move each value that tells the options apart into its label and each fact about one option into that option.
   Then cut background, each fact that appears twice, and words that the reader can infer, such as a system's name or words that repeat a label.
   A cut leaves each remaining sentence complete: "The report names the cause", not "The report names".
   Count again after each cut, and cut again until no word can go without a deciding fact.
   About 80 words is the most that a person reads in 20 seconds, not a target to fill.
   Go above about 80 words only when the deciding facts need the words, and keep those facts together in one ask.
   Each cut preserves the conditions, risks and uncertainty.

5. **Apply strict STE.**
   Use `skill://asd-ste100` in strict mode for the question, each option description, each condition paragraph and each approval summary.
   Write each of them as sentences, each with a subject and a verb: write "The server restarts once", not "Restarts once" or "One restart".
   A label is a name, and it is the only text of the ask that can stand without a verb.
   Make a label the choice and its value, and no other word: write "Week 7", not "Week 7 slot".
   Give each word one part of speech in the whole ask: where one sentence says "the van stops", no other sentence uses "stop" as a noun.
   Use a verb, not a noun made from a verb: write "before the job deletes the file", not "before file deletion".
   Define a needed technical term once, in a short phrase.

6. **Check the draft before the fresh reading.**
   Point to the words that carry each choice, cost, risk, condition, statement of uncertainty, changed limit, new bound and new protection.
   Add back each one that a cut removed.
   Read each phrase for its own verb: write "the files that nobody copied", not "the files not copied", and "the report that is due on Friday", not "the report due Friday".
   Count the words again.

The standalone question also stays below the command's ceiling of 1,000 UTF-16 code units, including raw Markdown and line breaks.
That ceiling excludes options and does not replace the reading target.

This ask has 42 visible words.
It states the deadline once and puts each price in its label.
Its linked quotes hold the printers, the sizes and how each price was found:

```sh
dispatch ask --issue ACME-1 \
  --question 'The trade show opens on Friday. Banners that arrive after Thursday miss it. Which of the [print quotes](dispatch://ACME-1/artifact/print-quotes-md) do we take?' \
  --option 'Express, $900: The banners arrive on Tuesday.' \
  --option 'Standard, $500: The banners arrive on Thursday.' \
  --option 'Economy, $200: The banners arrive next week.'
```

**An approval summary** describes what the person approves, in one to three sentences.
Use the same steps for `dispatch request-approval --summary`.
The command adds the approval question.
After an earlier approval, write one descriptive sentence of 25 words or fewer about the changes that affect the answer, and count its words.
Name what the approved version allowed and what this version allows instead, the new bound on each limit it removes, and each new protection, by result rather than by how it works.
The approval card shows the earlier approval and a diff, so other details stay in the diff.
For example: "Version 6 removes the 8 GB upload limit, caps uploads at 15 an hour, and scans each file before the server stores it."

- **Check the facts.** State only findings and unknowns that affect the decision. Link to searches and evidence instead of recounting them. Measure claims that need measurements. Do not call an approach unavailable without evidence that its precondition fails.
- **Offer only real choices.** Do not invent options. Use no fixed count unless your role prompt requires one. Give an open-ended question no options. For a request for one act, you may offer `Done` and `Can't` as completion responses, not alternative decisions.
- **Explain a requested act.** Say what only the person can do, its effect and how to do it. For example: “The test account cannot publish reports. Can you enable report publishing for it under Settings → Permissions?” Leave the options empty or offer `Done` and `Can't`.
- **Make recommendations useful.** Say which trade-off makes an option preferable. Do not recommend approval merely because you wrote the document. A recommendation is optional unless your role prompt requires one.

## 3. Get a fresh reading of the draft

1. Give a fresh subagent the draft and its inline content, without your working context.

2. Ask it to state the decision or act and the current state from the draft alone.
   Have it check section 2 before it cuts background.
   The edited ask must still be answerable without opening a link and must not introduce the writer.

3. Ask it to count the visible words as section 2 says, and to say whether a person reads the ask in about 20 seconds.

4. Ask it to open each link and compare the draft with the records for unsupported claims or missing deciding facts.
   Ask it to confirm that the person can open each record.

5. Read its answer with `wait`. Fix each valid finding, such as missing context or an unsupported claim.

## 4. Put the checked draft where the person can answer

Put a spec question in an ask block at the relevant decision in that spec.
Put facts the reader needs in paragraphs inside the block.
Put supporting lists of facts next to it or behind a link.
Reserve the final bullet list inside the block for real options only.
Omit that list when there are no options.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Label A: The first choice has this consequence.
- Label B: The second choice has this consequence.
:::
```

For a question with no relevant document, use a standalone ask.
Use `dispatch ask --question '...'` and repeat `--option 'Label: The choice has this consequence.'` for each real choice.
For example, use `--option 'Keep: The service stays online.' --option 'Replace: The service restarts once.'`.
Do not list the choices in the question instead of setting options.
An answered ask stays fixed. A new decision needs a new ask.
Read the command's help for editing, approval and reply operations.

An ask reaches its asked-of person first.
Without one, it reaches the issue's assignee, then the project's default assignee.
A project document with no issue uses that project default.
A person's name in prose does not retarget the ask.
Read the write's answer to confirm the person it waits on.
When an answer's text and selected option disagree, follow the text.
