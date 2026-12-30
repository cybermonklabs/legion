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

**Done when:** A fresh reader can state the question, the facts it rests on and what the answer changes without other reading. You have fixed each valid finding.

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

Read `skill://plain-words` before drafting. Apply its definition guidance where a term first appears in the question, facts or choices.
When the facts name a requirement without describing its effect, read the cited source. Say what the requirement calls for.

- **Decision.** Ask for one decision or act.
  For a request to keep, route or repair existing items, ask which items should stay and what to do with the ones the person keeps. If a person-approved decision already settles which items stay, ask what to do with those items.
  First state the outcome, cost or risk the person controls. Give the facts they need before asking the question.
  For a standalone ask, read the text limits in `skill://asking-well/references/sending.md#standalone-ask` before drafting.

- **Facts.** State only findings and unknowns that affect the decision.
  In the text the person sees when they open the ask from their Inbox, identify each item the decision covers and say what it is and does.
  Measure claims that need measurements.
  Call an approach unavailable only when evidence shows that its precondition fails.
  Link each record you name with words that describe it.

- **Choices.** Give each real choice its own option, with its consequence and cost there rather than in the question.
  When the decision includes which items should stay, give deletion its own option. Ask the person to name the items to delete in their answer and say what stops.
  Deletion removes the item itself. Offer disabling, muting or leaving it without a route separately when that choice is available.
  In an ask for authority, offer the stock tool or no new write as an option wherever it is a real choice, even when a design that agents approved excludes it.
  In each option, say which person-approved requirement it leaves unmet, and mark each guarantee, kept or dropped, that only an agent proposed.
  Offering an option changes no requirement and permits no act.
  Approval of a design does not replace the person's approval of the exact public write.
  Use no fixed count unless your role prompt requires one.
  Leave options empty for any other open-ended question.

- **Requested act.** Say what only the person can do, its effect and how to do it.
  Leave the options empty or offer `Done` and `Can't` as completion responses, not alternative decisions.

- **Recommendation.** When you recommend an option, say which trade-off makes it preferable.
  A recommendation is optional unless your role prompt requires one.

## 3. Get a fresh reading of the draft

1. **Apply the language check.** Use `skill://asd-ste100` in strict mode.

2. **Give the draft to a fresh subagent.** Start it with this skill, so that it applies items 3 to 5 itself, and give it what the recipient will see, including any inline material. Leave out your working context.

3. **Refuse an ask for a broker approval.** Ask the reader to refuse a draft whose purpose, in any words, is to get the person to approve a secrets-broker request, renew a broker grant or open the broker's approval page.
   A question about a request the person already decided, such as why they denied it or which secrets they allow instead, is not such an ask.
   On a refusal, ask for that approval in no ask, comment or message: a request that waits for a person is already in their Dispatch Inbox.
   Continue other work and read the decision with `agent-secrets status <request_id>`.

4. **Check what the person can answer.** Ask the reader to name the decision or act, check the draft against step 2 and cut what the reader does not need.
   Have the reader reject the draft if the text the person sees when they open the ask from their Inbox uses a count or category in place of identifying each item.
   Have the reader apply the `skill://plain-words` cold-reader test and return the draft for any unfamiliar term left unexplained on first use.
   When the person can choose which items stay, have the reader return a draft that omits a choice to remove the items or leaves out what would stop.
   Omit any introduction of yourself.

5. **Check the sources.** Ask the reader to check claims against the cited sources and confirm that each named record has a working link.

6. **Fix valid findings.** Read the review with the `wait` tool.

## 4. Put the checked draft where the person can answer

- **Recipient.** Read `skill://asking-well/references/sending.md#recipient` for whom Dispatch asks.
  After sending, check the response for the person Dispatch expects to answer. If it does not name that person, read the ask's `asked of` person in `dispatch open-asks`. Confirm this is the intended person.

- **Decision in a document.** Read `skill://asking-well/references/sending.md#spec-ask-block` for where to put the block and how to lay out facts and options.

- **No relevant document.** Read `skill://asking-well/references/sending.md#standalone-ask` to choose between `dispatch ask` and a spec ask block.

- **Ask operations.** Read `dispatch ask --help` for editing, approval and reply operations on an ask.

- **Answer.** Leave the original ask unchanged once it has an answer. Use a new ask for a new decision.
  When an answer's text and selected option disagree, follow the text.
