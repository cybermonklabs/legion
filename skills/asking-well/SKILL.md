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

1. **Settle what you can.** Use `skill://using-dispatch` to find existing work and answers, then the code, commands, approved request, established practice and your own access. Make routine implementation choices within the approved request yourself and record them with the work.
2. **Reuse an earlier answer** while its facts and reasons hold. Cite it. It settles that question only. Call the person's words a rule only if they did.
3. **Ask for what only a person has:** intent, authority, taste, risk judgment, or an act or fact you cannot get.
4. **Leave secrets-broker requests to the broker.** Never ask a person, in any words or place, to approve a broker request, renew a grant or open the approval page. The request is already in their Inbox. Continue other work and read its state as `skill://agent-secrets` says. You may ask about a request they already decided.

## 2. Put the question where its answer goes

- **Use the section the answer changes.** Put an ask block beside the requirement or design choice it concerns, in a spec you have read. Do not collect questions at the start or end of the spec.
- **If no section fits, doubt the question.** You can probably settle it yourself. Access, private information or a choice outside the design can need a standalone ask.
- **Make it stand alone.** Keep needed facts in the ask. Use the final bullet list only for selectable options. Omit it for an open question.

## 3. Write it

- **Open with what you need:** the decision or the act. Then say what you are trying to do, the problem and why it needs them. Keep attempts and results only if they explain why you need help. Omit self-introduction.
- **Write for one quick read.** Apply `skill://asd-ste100` in strict mode to the question, options and approval summary. Use `skill://plain-words` for clarity and links.
- **Use the space the context needs.** This guide sets no word limit. But `dispatch ask` refuses a question of more than 1,000 UTF-16 units, links included and options not counted. Put a longer question in an ask block in the issue's spec. If no section fits, cut words, not needed facts. Keep every needed fact, condition, cost, risk and uncertainty as strong as its source. Keep one decision in one ask.
- **Use standard names:** those in the tool's documentation or the team's everyday language. Code, a comment, plan, check or specification does not make a label standard. If a person who has not followed this work would not know a label, write what it means instead. In a quotation, write it beside the label. Write "eval runs killed for memory before scoring", not "ghost runs".
- **Keep technical terms.** Write "the microVM's root filesystem is full", not "the computer is full". Explain one only when this reader needs it.
- **State what you know and how.** Give only facts and unknowns that affect the answer. Check claims against sources. Measure what needs measuring. Search for missing facts before calling them unknown. Call an approach unavailable only when evidence shows its precondition fails, and a step necessary only when no other way works. Link each record you name with descriptive words. Open each link. If the person cannot, link one they can.
- **Do not list earlier answers back to the person.** Search with `skill://dispatch-decision-support` before you ask. Leave its list, quotations and failed reads out of the ask. For a repeat, link that one answer and say what changed, or that nothing did. If the new answer needs facts from earlier ones, put them all in one sentence with one link. If it needs one you could not read, say so.

**Options and acts**

- Give each real choice its own option. Invent none. Put in each option only what sets it apart: its consequence, cost, risk and difficulty reversing it, with each condition or step that could change the answer. State each fact once: in the question if it is why you ask, else in the option. Use no fixed count unless your role requires one.
- When you ask for authority, offer the stock tool or no new write where it is real, even when an agent-approved design excludes it. In each option, say which person-approved requirement it leaves unmet, unless the question says so of that option. Mark each guarantee, kept or dropped, that only an agent proposed. An option changes no requirement and permits no act. Design approval is not approval of the exact public write.
- If you recommend one, name its deciding effect in that option, again if needed. Recommendations are optional unless your role requires one.
- For a requested act, say what to do, how and its effect. Leave options empty or use `Done` and `Can't`.

## 4. Templates

Pick, mix or use none. They are not headings.

| Situation | Cover |
| --- | --- |
| Choose between approaches | What must be decided? What facts bear on it? What does each option cause and cost? |
| You are stuck | What do you need from them? What are you working on? What problem are you facing, and what did you try? Why are you stuck? |
| Change something agreed | What changes, from what to what? What did you learn? What happens if it stays? |
| An act only they can do | What act, where exactly, and what does it enable? |

A choice, as an ask block in the spec's storage section:

```md
:::ask{urgency="med"}
Which root filesystem size do we give the grading microVMs? Rust builds need 12 GiB. At today's 8 GiB they fail with `ENOSPC` and get no score. You approved [$100 a month for storage](dispatch://KEY/ask/<id>), and we already spend all of it.

- 16 GiB: This fits every measured build. It goes $20 a month over the approved amount.
- 32 GiB: This leaves room for larger builds. It goes $60 a month over the approved amount.
- Keep 8 GiB: Nothing changes, and the spend stays as approved.
:::
```

Stuck:

> Do any customers depend on the row order of the CSV export? I plan to stream exported rows. Streaming returns them in primary-key order, and today they come in insertion order. The API documentation promises no order, and I cannot see customers' scripts. If nobody depends on it, I will stream. If somebody does, I will keep a sort that adds 40 seconds to the largest export.

## 5. Send it

- **Read it as the person.** Check facts, links and consequences. Revise until it matches this guide. No separate editorial reader is required.
- **No section fits:** use `dispatch ask --question '…'` with `--option 'Label: consequence.'` for real choices. Read its help, `dispatch edit-ask --help` for edits and `dispatch comment --help` for replies.
- **Approval of a document:** use `dispatch request-approval`. In its summary, say what becomes true, or each change since approval that affects the answer, from what to what. Say why, what it improves and what it costs. When a limit changes or goes, say in the summary all that now applies, such as how a value changes over time and its new bound. Use as many short sentences as the changes need, within 1,000 units. Send one immediate reply only for needed facts that do not fit, and repeat nothing there.
- **Recipient:** Dispatch asks the explicitly assigned person, else the issue assignee, else the project default. A name in prose changes nothing. Confirm the intended person in `dispatch open-asks`.
- **After the answer:** leave the ask unchanged and open a new one for a new decision. Where the text and the chosen option disagree, follow the text.
