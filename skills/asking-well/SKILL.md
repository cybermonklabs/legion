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

**Done when:** You have fixed each valid finding, and the final ask follows the strict mode of `skill://asd-ste100` and has 100 visible words at most. From the ask alone, a fresh reader can state the question, the facts it rests on and what the answer changes.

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

Write the whole ask in the strict mode of `skill://asd-ste100`.
Make its question and options short enough to read in about 20 seconds, with 100 visible words at most.
Keep every fact that changes the answer, and put those facts first.
Link the records that hold the rest.

For example:

```text
The disk move stops backups for two hours.
The [disk move plan, section 3](dispatch://OPS-12/artifact/disk-move-plan-md) gives the details.
Which start time do we use?

- 02:00 UTC: No customer sees a delay. An engineer works at night.
- 14:00 UTC: Staff are at work. 40 customers get slow exports.
```

- **Decision.** Ask for one decision or act, and never split a decision to save words.
  First state the outcome, cost or risk the person controls. Give the facts they need before asking the question.
  For a standalone ask, read the text limits in `skill://asking-well/references/sending.md#standalone-ask` before drafting.

- **Facts.** State only findings and unknowns that affect the decision, and state each one once.
  Keep each condition and uncertainty as strong as its source states it.
  Give each technical term the person needs a short definition.
  Measure claims that need measurements.
  Call an approach unavailable only when evidence shows that its precondition fails.

- **Links.** Open each link before you send the ask. Its words say what the record holds, as `skill://plain-words` explains.
  If the person cannot open a record, link one with the same evidence that they can open.
  If you do not know whether they can, put every fact they need from it in the ask.

- **Earlier answers.** Give each valid `skill://dispatch-decision-support` item one short dated sentence with its link. Its quotes and context stay in the linked source.
  For a repeated question, say what changed since the earlier answer, or that nothing changed.
  Say when a read failed or the finder returned no valid list, even if there is no item to give. Neither shows that no earlier answer exists.
  When the items and warnings do not fit in the limit, put the rest in one reply right after you send the ask.

- **Choices.** Offer only real choices, each as its own option with the consequence, cost and risk that set it apart.
  In an ask for authority, offer the stock tool or no new write as an option wherever it is a real choice, even when a design that agents approved excludes it.
  In each option, say which person-approved requirement it leaves unmet, and mark each guarantee, kept or dropped, that only an agent proposed.
  Offering an option changes no requirement and permits no act.
  Approval of a design does not replace the person's approval of the exact public write.
  Use no fixed count unless your role prompt requires one.
  Leave options empty for an open-ended question.

- **Requested act.** Say what only the person can do, its effect and how to do it.
  Leave the options empty or offer `Done` and `Can't` as completion responses, not alternative decisions.

- **Recommendation.** When you recommend an option, say which trade-off makes it preferable.
  A recommendation is optional unless your role prompt requires one.

- **Approval request.** Write the summary as this section says, in the form that `dispatch request-approval --help` gives.
  The sentence limit of `skill://asd-ste100` still applies. Leave details that do not change the answer in the document.
  After an earlier approval, give each change that affects the answer: what the approved version said, and what this version says.
  State the new bound on each limit that this version removes.
  Put the earlier answers and warnings in one reply in the request's thread right after you send it, not in the summary.
  If there are none, post no reply.

## 3. Get a fresh reading of the draft

1. **Give the draft to a fresh subagent.** Start it with this skill, so that it applies items 2 to 4 itself, and give it what the recipient will see, including any inline material. Leave out your working context.

2. **Refuse an ask for a broker approval.** Ask the reader to refuse a draft whose purpose, in any words, is to get the person to approve a secrets-broker request, renew a broker grant or open the broker's approval page.
   A question about a request the person already decided, such as why they denied it or which secrets they allow instead, is not such an ask.
   On a refusal, ask for that approval in no ask, comment or message: a request that waits for a person is already in their Dispatch Inbox.
   Continue other work and read the decision with `agent-secrets status <request_id>`.

3. **Check what the person can answer.** Ask the reader to name the decision or act from the draft alone, check the draft against section 2, cut what the reader does not need and give shorter words for the same facts.
   Ask the reader to check each sentence, also in the options, against the strict mode of `skill://asd-ste100`, and to give a corrected sentence for each break.
   Each fix that the reader proposes keeps the ask within the limit, and names what to take out when it adds something.
   Omit any introduction of yourself.

4. **Check the sources.** Ask the reader to check claims against the cited sources and confirm that each named record has a working link.

5. **Fix valid findings.** Read the review with the `wait` tool.
   When a finding asks for a fact that the draft lacks, look for it. Call it unknown only if you searched for it and the answer depends on it. Otherwise, leave it out.

## 4. Put the checked draft where the person can answer

- **Recipient.** Read `skill://asking-well/references/sending.md#recipient` for whom Dispatch asks.
  After sending, check the response for the person Dispatch expects to answer. If it does not name that person, read the ask's `asked of` person in `dispatch open-asks`. Confirm this is the intended person.

- **Decision in a document.** Read `skill://asking-well/references/sending.md#spec-ask-block` for where to put the block and how to lay out facts and options.

- **No relevant document.** Read `skill://asking-well/references/sending.md#standalone-ask` for `dispatch ask` and its options.

- **Ask operations.** Read `dispatch ask --help` for editing, approval and reply operations on an ask.

- **Answer.** Leave the original ask unchanged once it has an answer. Use a new ask for a new decision.
  When an answer's text and selected option disagree, follow the text.
