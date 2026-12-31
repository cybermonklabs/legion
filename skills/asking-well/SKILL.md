---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Asking well

Write every ask in ASD-STE100 (`skill://asd-ste100`), as a 20-second read, with all the reference material present: in the ask or behind a link.

- **A quick read, with no word limit.** Sometimes you need the space to give proper context.

- **No coined terms.** Use the standard names for everything.
  This does not mean "avoid jargon". Technical jargon is how domain experts communicate concisely.
  Write "microVMs", not "computers".

- **In the right section of the spec.** Put each question in context, in the section that it is about.
  Do not put all the questions together at the beginning or at the end.
  If the spec has no good place for a question, that is a sign that the person might not be needed to answer it.

- **No list of all the earlier decisions.** Search the earlier decisions before you ask. Do not list them all back to the person.

Use a template if it helps. Different situations need different templates:

- **You are stuck.** What are you working on? What problem are you facing? Why are you stuck?
- **You need a decision.** What is the situation? What is the background? What do you think? What do you recommend?
- **You need the person to do something.** What must they do? Where? What can continue after that?

To send the ask, read `skill://asking-well/references/sending.md`.
