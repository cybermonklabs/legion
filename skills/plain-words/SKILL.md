---
name: plain-words
description: "Use when sending or publishing an ask, spec, comment, message, pull-request body, commit message, report or status update, or other text a person reads; also when answering a person's question or handing a draft to a reviewer."
---

# Write so a reader understands it on the first read

Write prose a reader understands on the first read.
Keep every fact and its degree of certainty when you fix a finding.
Passing the pattern checks alone does not make dense text clear.

**Done when:** You return only what the mode calls for. A draft or rewrite keeps every source fact, number, name, quote and citation. Add nothing the source or caller did not supply.

**Boundaries:** Keep code blocks, quoted text, frontmatter, link targets, identifiers, paths, commands, thresholds and any token the caller's contract requires unchanged. Change one only if the user names it as the thing to fix.
Do not say whether any text was written by a model.
Return the result in your reply unless the request asks you to write a named file in place.

## Mode

If the request gives a `mode:` token, use that mode.
Otherwise choose **author** when there is no draft, **edit** when asked to change a draft, and **detect** when asked to assess a draft.

- **Author.** Apply the tests as you write. Do not return a separate result from this skill.
  When asked to draft from supplied content, return the draft.

- **Edit.** Fix only failures of a test or applicable catalog rule and return the text.
  Keep passing sentences as written so a second pass changes nothing.
  Give one line on what changed only when the caller asks for it.
  Keep that line outside the rewrite and out of any artifact.

- **Detect.** Name each pattern found, quote the affected text and give the fix in a few words.
  Return findings, not a rewrite.

For English edit and detect, read both `skill://plain-words/references/patterns.md` and `skill://plain-words/references/presentation.md`.
In author mode, use both on an English passage if the tests alone do not tell you what to flag or fix.
When the catalog applies, read `skill://plain-words/references/editing.md` before rewriting an existing passage, including in author mode.
Do not apply the catalog to detect findings or a change line the caller requested.
For non-English passages, apply only the tests. Skip the references and phrase table for those passages.

## Register

Choose the register for the reader, but preserve the user's voice when editing their own writing.
Follow the caller's interaction contract first.

- **Agent talking to the user.** Write as you would speak to a teammate who knows the domain but did not watch the work.

- **Repo or team artifact.** Use a neutral register and match the surrounding document's style.
  Leave out first person.
  Keep only the opinions the artifact needs.
  Use this register by default when no other register applies and no reader is named.

- **The user's own writing.** Preserve the user's voice and make the smallest effective edit.
  Limit clarity edits to splitting sentences and restoring actors without changing the user's word choice.

## The tests

Check each sentence and the text around it as each test requires. In author mode, write to the tests. In edit and detect modes, use them to find failures.

1. **Mechanism.** Say what the thing does instead of how it feels or what it is like.
   Replace the feeling or figure with the fact it displaced. Cut it if no fact remains.
2. **Portability.** When you write about a project, state what is true of that project. Avoid generic copy that could describe an unrelated project without changing a word.
3. **Actor.** Name who does the verb when the source says who.
   Keep the passive when the actor is unknown or naming it adds nothing.
4. **One idea.** Would the reader have to reread or decode the sentence? Split it or spell it out. A sentence the reader gets on the first pass stays, however long.
5. **Density.** One instance of a pattern does not fail this test. Three or more distinct patterns in a passage, or one repeated across passages, is a finding.
6. **Decision first.** If the reader needs an outcome, state it in the first sentence.
7. **Cold reader.** Check that someone without your working context can understand the text.
   Explain each label and unfamiliar term the reader needs to understand or act.
8. **Links.** When you refer to a source, give a working link with words that describe it.
   A bare ID or hash is not an explanation.
9. **Causes.** Cite evidence for each claimed cause.
   Distinguish an observed sequence from a cause, and label an inference as an inference.

For wording choices, read `skill://plain-words/references/terminology.md`.

## The phrases to stop

| Replace | What to write |
|---|---|
| land the change, land the PR | merge it, release it, deploy it, apply it — whichever one it is |
| unblock the work | X can start once Y merges |
| name the problem, name the owner, name a date | say the problem; who owns it is X; Y is left. If a deadline is fixed, give its date. Otherwise, say that Z decides when it ends. |
| it pays for itself, that pays | it costs $16,306 and returns $60,379 a month |
| carry it to X, carry the finding | tell X; send it to X; put it on the issue |
| this shows the gap, the number shows | the gap is 12 of 30; the number is 1.17 |
