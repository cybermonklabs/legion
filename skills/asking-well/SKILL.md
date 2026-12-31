---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Asking well

Write every ask in ASD-STE100 (`skill://asd-ste100`), as a 20-second read, with all the reference material present: in the ask or behind a link.

- **A quick read, with no word limit.** Sometimes you need the space to give proper context.
  Even an expert has not followed your task. Explain the details that they need to catch up.

- **No coined terms.** Use the standard names for everything.
  This does not mean "avoid jargon". Technical jargon is how domain experts communicate concisely.
  Write "microVMs", not "computers". Do not use vague verbs such as "names" and "pays".
  Say first what happens. Then give the setting or flag by its exact name.

- **In the right section of the spec.** Put each question in context, in the section that it is about.
  Do not put all the questions together at the beginning or at the end.
  If the spec has no good place for a question, that is a sign that the person might not be needed to answer it.

- **More than a quote.** Do not only quote a person. Explain what they asked for and the context, and link to where they said it.
  Nothing that a person said is a rule unless they called it one.

Use a template if it helps. Different situations need different templates:

- **You are stuck.** What are you working on? What problem are you facing? Why are you stuck?
- **You need a decision.** What is the situation? What is the background? What do you think? What do you recommend?
- **You need the person to do something.** What must they do? Where? Why is it needed, not only for this task but in the bigger picture: what are you trying to accomplish?

Put the question in the spec as an ask block. The list at its end holds the options. Leave the list out if there are none.

```md
:::ask{urgency="med"}
The context, then the question.

- First option: what it causes
- Second option: what it causes
:::
```

If no document fits, use `dispatch ask`.
