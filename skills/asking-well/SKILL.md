---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Asking well

Write every ask in ASD-STE100 (`skill://asd-ste100`), as a 20-second read, with all the reference material present: in the ask or behind a link.
The list from `skill://dispatch-decision-support` is not reference material: use it to decide what to ask, and post none of it, nor a summary, where the person reads.

- **A quick read, with no word limit.** Sometimes you need the space to give proper context.
  Even an expert has not followed your task. Explain the details that they need to catch up.

- **Deletion as its own option.** When you ask whether existing items should stay, where they should go, who should own them or how to repair them, also offer to delete the ones that no rule or requirement keeps.
  Say what stops when they are gone.
  Disabling or muting an item does not delete it: where those are possible, offer them as options apart from deletion.
  Offer no option, an open one included, that deletes, disables or mutes an item that a rule or a requirement keeps.

- **No coined terms.** Use the standard names for everything.
  This does not mean "avoid jargon". Technical jargon is how domain experts communicate concisely.
  A name that only your project uses is its standard name there: keep it, and say what it means.
  Before you send, find each such name in the ask: requirement numbers, roles, events and the names that you gave to parts of your design.
  Say what each one is, not only what it does in this case. For a requirement number, say what the requirement asks for.
  Do not use vague verbs such as "names" and "pays". Say the literal thing.

- **In the right section of the spec.** Put each question in context, in the section that it is about.
  Do not put all the questions together at the beginning or at the end.
  If the spec has no good place for a question, that is a sign that the person might not be needed to answer it.

- **More than a quote.** Do not only quote a person. Explain what they asked for and the context, and link to where they said it.
  Nothing that a person said is a rule unless they called it one.

Use a template if it helps. Different situations need different templates:

- **You are stuck.** What are you working on? What problem are you facing? Why are you stuck?
- **You need a decision.** What is the situation? What is the background? What do you think? What do you recommend?
- **You need the person to do something.** Ask a person to act only when neither an agent credential nor the broker route in `skill://using-dispatch` can do it. What must they do? Where? Why is it needed, not only for this task but in the bigger picture: what are you trying to accomplish?

Put the question in the spec as an ask block. `dispatch doc-edit --help` shows how to write one. If no document fits, use `dispatch ask`.
