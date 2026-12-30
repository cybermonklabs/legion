# Send an ask

Keep the parsed question and option labels and descriptions within 32,000 UTF-16 code units combined.

## Spec ask block

Insert the block at the decision it concerns in the document that records it. If no document records the decision, use the issue's spec.
Dispatch shows the block when the person selects the ask in their Inbox.
Put the facts before the question. Write the item descriptions and all other facts in paragraphs inside the block.
Use bullets only for the final list of selectable options.
Write each option as `- Label: consequence`.
Omit that list when there are no options.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.
:::
```

## Standalone ask

Write one question.
Use at most three short sentences of context when they can hold all the facts the person needs.
Keep the context and question together at or below 1,000 UTF-16 code units, counting their raw Markdown and line breaks.
If the question with its context exceeds that limit or Dispatch refuses it as too long, put a [spec ask block](#spec-ask-block) in the document that records the decision or in the issue's spec. Keep the facts the person needs to decide inside the block.

Use `dispatch ask` and repeat `--option 'Label: consequence'` for each real choice.
For example, use `--option 'Keep: no downtime' --option 'Replace: one restart'`.

## Recipient

Dispatch asks the person explicitly assigned to answer, if any.
Otherwise, it asks the issue's assignee. If the issue has no assignee, it asks the project's default assignee.
A project document with no issue uses the project default when no person is assigned to answer.
A person's name in the prose does not affect routing.
