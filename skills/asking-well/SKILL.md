---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Asking well

Write a question that a person understands on one quick read and can answer without opening anything else.
They have many issues open and may not remember yours.

**Done when:** The ask shows what the person must decide or do, why you need them and what their answer changes.

## 1. Decide whether you need the person

1. **Settle what you can.** Use `skill://using-dispatch` to find existing work and answers. Use the code, commands, the approved request, established practice and your own access. Make routine implementation choices yourself and record them with the work.
2. **Reuse an earlier answer** while its facts and reasons hold. Cite it. It settles that question only. Call the person's words a rule only if they did.
3. **Ask for what only a person has:** intent, authority, taste, risk judgment, or an act or fact you cannot get.
4. **Leave secrets-broker requests to the broker.** Never ask a person, in an ask, comment or message, to approve a broker request, renew a grant or open the approval page. The request is already in their Inbox. Read its state as `skill://agent-secrets` says. You may ask about a request they already decided.

## 2. Put the question where its answer goes

- **Use the section the answer changes.** Put an ask block beside the requirement or design choice it concerns, one decision to a block. Do not collect questions at the start or end of the spec.
- **If no section fits, doubt the question.** You can probably settle it yourself. Access, private information or a choice outside the design can still need a standalone ask.
- **Make it stand alone.** The person may open it from the Inbox. Keep needed facts in the ask. Use the final bullet list only for selectable options. Omit it for an open question.

## 3. Write it

- **Open with what you need:** the decision or the act. Then say what you are trying to do, the problem and why it needs them. Keep attempted solutions and results when they explain why you need help. Omit irrelevant investigation history and self-introduction.
- **Write for one quick read.** Apply `skill://asd-ste100` in strict mode to the question, options and approval summary. Use `skill://plain-words` for clarity and links. Claim no ASD-STE100 dictionary compliance. Cut repetition and irrelevant detail.
- **Use the space the context needs.** There is no word-count or reading-time limit. Keep every needed fact, condition, cost, risk and uncertainty as strong as its source. Keep one decision in one ask.
- **Use standard names:** those in the code, the tool's documentation, the specification or the team's own writing. Do not use a label that you or another agent made up for this work. Write "eval runs killed for memory before scoring", not "ghost runs".
- **Keep technical terms.** They are exact and short. Write "the microVM's root filesystem is full", not "the computer is full". Explain a term only when this reader needs it.
- **State what you know and how.** Check claims against sources. Measure what needs a measurement. Search for missing facts before calling them unknown. Call an approach unavailable only when evidence shows its precondition fails. Link records with descriptive words. Open each link. If the person cannot open it, link an accessible equivalent. If access is unknown, keep needed facts inline.
- **Show earlier answers in a line each.** For each valid `skill://dispatch-decision-support` item, give its date, link and relevance. Keep full quotes and context in the source. For a repeat, say what changed, including when nothing changed. Say when a read failed, or when the finder failed validation twice. Neither that nor an empty list shows that no earlier answer exists.

**Options and acts**

- Offer only real choices, each selectable. Put its consequence, cost, risk and difficulty reversing it in the option. Use no fixed count unless your role requires one. An open question has no options.
- When you ask for authority, offer the stock tool or no new write wherever it is real. Do so even when an agent-approved design excludes it. Say which person-approved requirement each option leaves unmet. Mark agent-proposed guarantees, kept or dropped. An option changes no requirement and permits no act. Design approval is not approval of the exact public write.
- If you recommend one, say which trade-off decides it. Recommendations are optional unless your role requires one.

- For a requested act, say what to do, how and its effect. Leave options empty or use `Done` and `Can't` as completion responses.

## 4. Templates

Pick the one that fits, mix them, or use none. They say what to cover. They are not headings.

| Situation | Cover |
| --- | --- |
| Choose between approaches | What must be decided? What facts bear on it? What does each option cause and cost? |
| You are stuck | What do you need from them? What are you working on? What problem are you facing, and what did you try? Why are you stuck? |
| Change something agreed | What changes, from what to what? What did you learn? What happens if it stays? |
| An act only they can do | What act, where exactly, and what does it enable? Use no options or `Done` and `Can't` as completion responses. |

A choice, as an ask block in the spec's storage section. Its last list holds only the options:

```md
:::ask{urgency="med"}
Which root filesystem size do we give the grading microVMs? Rust builds need 12 GiB. At today's 8 GiB they fail with `ENOSPC` and get no score. Both larger sizes exceed [the $100 a month you approved for storage](dispatch://KEY/ask/<id>), and we already spend all of it.

- 16 GiB: This fits every measured build. It adds $20 a month.
- 32 GiB: This leaves room for larger builds. It adds $60 a month.
- Keep 8 GiB: This stays within the approved spend. Rust builds still fail and get no score.
:::
```

Stuck:

> Do any customers depend on the row order of the CSV export? I plan to stream exported rows. Streaming returns them in primary-key order, and today they come in insertion order. The API documentation promises no order, and I cannot see customers' scripts. If nobody depends on it, I will stream. If somebody does, I will keep a sort that adds 40 seconds to the largest export.

## 5. Send it

- **Read it as the person.** Check facts, links and consequences. Revise until it matches this guide. No separate editorial reader is required.
- **No document to put it in:** use `dispatch ask --question '…'` with `--option 'Label: consequence.'` for real choices. Read its help for input limits, `dispatch edit-ask --help` for edits and `dispatch comment --help` for replies. For longer context, use an ask block beside the relevant problem in the issue's spec. Reconsider whether a person is needed when no part fits.
- **Approval of a document:** use `dispatch request-approval`. Follow its summary form. Say what becomes true, or what changed since approval, from what to what. When a limit changes, state the complete replacement behavior, including its new bound. Put earlier answers, warnings and any needed facts that do not fit that form in one immediate reply. With none of these, send no reply.
- **Recipient:** Dispatch asks the explicitly assigned person, else the issue assignee, else the project default. Without an assigned person, a project document uses the project default. A name in prose changes nothing. Check the response or `asked of` in `dispatch open-asks`.
- **After the answer:** leave the ask unchanged and open a new one for a new decision. Where the text and the chosen option disagree, follow the text.
