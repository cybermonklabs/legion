---
name: asd-ste100
description: "Use when tool descriptions, error messages, agent instructions, system prompts, status reports or other English must be clear without a human to resolve ambiguity, when English is dense or easy to misparse, or when it needs an STE100 or plain-language rewrite. Not for creative or marketing copy."
---

# Simplified Technical English (ASD-STE100)

Rewrite English so each sentence has one reading. Keep ambiguous source wording if a change would require choosing one of its possible meanings.

**Done when:** every sentence meets the chosen mode and keeps the source's facts, scope and level of certainty.

## Process

1. **Pick the mode.** Use the mode the user names.
   Otherwise, choose by text type in [Two modes](#two-modes).

2. **Read for meaning.** Read the whole text once for meaning before changing any sentence.

3. **Flag issues.** Walk the text sentence by sentence.
   Flag each break of the rules and each habit in the [scan checklist](#scan-checklist).

4. **Rewrite each flagged sentence as the mode requires.** Keep its meaning. Preserve the force of each requirement or recommendation and of every hedge ("may", "could", "is likely to").
   State only causes, frequencies and mechanisms the source gives.
   Keep a longer form if the shorter one would drop a safety condition, a scope qualifier or a number. Split the sentence if it exceeds the word limit.

   When you want worked rewrites, read `skill://asd-ste100/examples/before-after.md` for examples of what to flag and what to keep.

5. **Stop at one reading per sentence.** Meet the rules of the chosen mode without changing the meaning. Shortness is not the stopping condition.
   If the text already complies, say so instead of rewriting it.
   If it has nothing to say, say so rather than polish it.

6. **Return the requested output.** Use the default or reasoning format in [Output](#output).

## Two modes

- **Strict:** procedures, error messages, tool and function descriptions, agent instructions, safety text and any case where a wrong reading has a cost.
  Apply every rule below.

- **STE-flavored:** READMEs, PR descriptions, changelogs and explanatory prose.
  Apply the structural and tense rules in full.
  Flag lexical issues, but do not enforce the lexical rules. Do not require a rewrite for a lexical issue alone.

## Structural rules

| Rule | Do | Don't |
|---|---|---|
| Use active voice in procedures and instructions | "The agent deletes the file." | "The file is deleted (by the agent)." Use passive only in descriptive text when the actor is unknown or irrelevant. |
| Safety first | Open a safety-critical instruction with its command or condition: "Stop the pump before you open the valve." | The command or condition buried mid-sentence |
| No phrasal verbs (Rule 9.3) | "Remove the panel." / "Start the job." | "Take off the panel." / "Spin up the job." |
| One instruction per sentence | "Open the file. Read line 3." | "Open the file and read line 3, then check if it matches." |
| Sentence length | ≤20 words for instructions and procedures, ≤25 for descriptions | Long compound or subordinate-clause sentences |
| No semicolons (Rule 8.1) | Separate sentences. Other punctuation is allowed. | Any semicolon. An em dash often marks a sentence to split. |
| Noun clusters | ≤3 nouns stacked ("fuel pump valve") | 4 or more ("high pressure fuel pump inlet valve assembly") |
| No ellipsis | Keep the subject, verb and article where the sentence needs them. | "Files not backed up will be lost" (which files?) |
| Keep modality | "The request **may have** failed." stays as it is | Turning a hedge into a fact, or adding a certainty the source did not state |
| Paragraphs | One topic, ≤6 sentences | Several topics in one paragraph |
| Lists for sequences | A numbered or bulleted list for 3 or more steps or conditions | A sequence buried in one sentence |

## Lexical rules

The Aerospace, Security and Defence Industries Association of Europe (ASD) publishes the dictionary behind these rules. It has about 900 approved words.
ASD does not let others reproduce the dictionary, so it is not included here.
Use the lexical rules according to the chosen mode. Never claim dictionary compliance.
For exact approved wording, get the standard from https://www.asd-ste100.org/ and check word by word.

- Use each word in one sense. Use one term for the same thing or action throughout the text.
- One part of speech per word: "Apply oil to the valve", not "Oil the valve".
- Verb, not noun (Rule 3.7): "Analyze the log", not "Perform an analysis of the log".
- Keep necessary technical terms, and define each once if it is not common English.

## Simple tenses

Use the infinitive, imperative, simple present, simple past, simple future, and past participle as an adjective: "we received the report", not "we have received the report".
Keep a compound form when the simple form would lose information, as in "the job has completed" for a current state or "may have failed" for a hedge.
Modality takes precedence over tense.

## Scan checklist

Scan for all six before you rewrite. The chosen mode governs the fixes. In STE-flavored mode, a lexical flag stays advisory even when you edit the sentence for a different issue.

1. **Synonym rotation:** Use one term for one thing, not "the user", "the customer" and "the client" for the same person.

2. **Hedge stacking:** Remove redundant qualifiers in phrases such as "it is important to note that this may potentially help". Keep the claim's uncertainty. Cut the phrase if there is no claim.

3. **Nominalization:** Use the verb in place of phrases such as "perform an analysis of" or "provides assistance to".

4. **Marketing adjectives:** Remove marketing adjectives such as seamless, robust, powerful and effortless, or replace them with the measurement.

5. **Run-on sentences:** Separate ideas joined by semicolons or em dashes. Keep one idea per sentence.

6. **Soft phrasal verbs:** Name the actual action. For example, use start, contact, read or begin instead of spin up, reach out, dive into or kick off.

## Output

Return only the rewritten text by default: no preamble, mode, count, summary or offer.
If you kept a longer form on purpose in step 4, add a single `Kept as-is:` line after the text.
Name each phrase you kept and the precision it preserves on that line.

When the user asks for the reasoning ("show the diff", "which rules did it break", "before/after"), print this table instead, then one line on what you did not simplify and why:

```markdown
| Rule violated | Original | Simplified |
|---|---|---|
| Present perfect tense | "We have received your request." | "We received your request." |
| Noun cluster (4+ words) | "the agent task queue priority handler" | "the handler that sets task-queue priority" |

Mode: Strict. 7 violations found.
```
