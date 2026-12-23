---
name: plain-words
description: "Use when sending or publishing an ask, spec, comment, message, pull-request body, commit message, report or status update, or other text a person reads; also when answering a person's question or handing a draft to a reviewer."
---

# Write so a reader understands it on the first read

Write prose a reader understands on the first read.
Keep every fact and its degree of certainty while removing the patterns named by the tests and catalog.
Passing the pattern checks alone does not make dense text clear.

**Done when:** The output matches the mode, every source fact, number, name, quote and citation survives, and nothing was added that the source or caller did not supply.

**Boundaries:** Leave code blocks, quoted text, frontmatter, link targets, identifiers and tokens the caller's contract requires unchanged unless the user names that content as the thing to fix.
Do not say whether the text you are working on was written by a model.
Return the text unless the request asks you to write a named file in place.

## Mode

Use the `mode:` token when given.
Otherwise choose by request: no draft means **author**; an imperative on a draft means **edit**; a question about a draft means **detect**.

- **Author.** Apply the tests while the caller writes and return nothing.
  When the caller gives you content and asks you to draft it, write the draft under the same tests.

- **Edit.** Rewrite only the sentences that fail a test and return the text.
  Keep passing sentences as written so a second pass changes nothing.
  Give one line on what changed only when the caller asks for it.
  Keep that line outside the rewrite and out of any artifact.

- **Detect.** Name each pattern found, quote the line and give the fix in a few words.
  Return findings, not a rewrite.

For English text, read `skill://plain-words/references/patterns.md` in edit and detect modes, or when the tests alone do not settle an author passage.
When using the catalog, read `skill://plain-words/references/presentation.md` for formatting and for chat artifacts such as stock phrases, report narration, knowledge disclaimers or check counts.
When the catalog applies, read `skill://plain-words/references/editing.md` before rewriting an existing passage, including in author mode.
Apply the catalog throughout its scope except inside detect findings and a change line the caller requested.
For text that is not English, apply the tests only.

## Register

Choose the register by who reads the result.
Follow the caller's interaction contract first.

- **Agent talking to the user.** Write as you would speak to a teammate who knows the domain but did not watch the work.

- **Repo or team artifact.** Use a neutral register and match the surrounding document's idiom.
  Leave out first person.
  Keep only the opinions the artifact needs.
  Use this register when no reader is named.

- **The user's own writing.** Preserve the user's voice and make the smallest effective edit.
  Limit clarity edits to splitting sentences and restoring actors without changing the user's word choice.

## The tests

Apply these to every sentence, in author mode as constraints and in edit or detect mode as checks.

1. **Mechanism.** Say what the thing does instead of how it feels or what it is like.
   Replace a feeling or figure with the fact it displaced, or cut the sentence.
2. **Portability.** Could the sentence move to another project unchanged? Then it carries no fact about this one.
3. **Actor.** Name who does the verb when the source says who.
   Keep the passive when the actor is unknown or naming it adds nothing.
4. **One idea.** Would the reader have to reread or decode the sentence? Split it or spell it out. A sentence the reader gets on the first pass stays, however long.
5. **Density.** One device proves nothing. Three or more distinct patterns in a passage, or one repeated across passages, is a finding.
6. **Decision first.** Does the first sentence carry the outcome the reader needs?
7. **Cold reader.** Check that someone without your working context can understand the text.
   Explain each label and unfamiliar term by what it means for that reader.
8. **Links.** Give each pointer a working link with words that describe its target.
   A bare ID or hash is not an explanation.
9. **Causes.** Cite evidence for each claimed cause.
   Distinguish an observed sequence from a cause, and label an inference as an inference.

Keep exact identifiers, paths, commands and thresholds.
For wording choices, read `skill://plain-words/references/terminology.md`.

## The phrases to stop

| Replace | What to write |
|---|---|
| land the change, land the PR | merge it, release it, deploy it, apply it — whichever one it is |
| unblock the work | X can start once Y merges |
| name the problem, name the owner, name a date | say the problem; who owns it is X; Y is left, and Z decides when it ends |
| it pays for itself, that pays | it costs $16,306 and returns $60,379 a month |
| carry it to X, carry the finding | tell X; send it to X; put it on the issue |
| this shows the gap, the number shows | the gap is 12 of 30; the number is 1.17 |
