# Pattern catalog

Keep rule numbers stable.
Leave a gap when a rule is removed.
Use the tests in `SKILL.md` to decide whether to flag a passage, and this catalog to identify the pattern and its fix.

**False-positive floor.** One instance of a pattern does not fail the density test.
Use the threshold in `SKILL.md` test 5.
Exclude these from findings:

- Text inside quotation marks, the title of a cited work, and code.
- A term the domain uses for one exact meaning.
- Deliberate repetition for emphasis, or one short sentence for emphasis.
- A scope statement, safety notice, or real correction.
- A letter's greeting, heading, or sign-off.
  The sign-off is the closing word and name, not a stock line before them.

## Content

1. **Puffery.** A sentence adds importance to an ordinary fact, as in "marks a turning point", "plays a vital role", "a testament to" or "in today's landscape". Keep the fact and remove the claim of importance.
2. **Trailing -ing analysis.** A clause at the end of a sentence says why the fact matters: "highlighting", "ensuring", "reflecting", "showcasing", "underscoring". Remove that clause. The sentence is complete without it.
3. **Promotional adjectives.** Words that sell, such as "vibrant", "seamless", "robust", "groundbreaking", "stunning", "thoughtfully designed" or "powerful yet simple". Give the property that the reader can measure or see, or remove the claim.
4. **Vague attribution.** A claim credited to an unnamed or vague source: "experts believe", "industry reports suggest", "widely regarded", "studies show". Name the source, or remove the claim. Do not make up a source.
5. **Formulaic outlook.** "Despite challenges, continues to thrive"; a closing paragraph about the bright future. State any real limitation or plan in plain words. End on the last concrete fact.
6. **Setup-reversal copy.** "Ten features. Zero headaches." "Everything changed. Your invoice didn't." State the facts directly. Cut the sentence if it has no facts.
7. **Faux insight.** A phrase that frames the claim as a hidden or deeper truth: "the part everyone misses", "what nobody tells you", "the real question is", "at its core". Remove the framing and give the claim alone.
8. **Commentary on the writing.** "This matters more than it sounds", "the key point is", "as you can see", "in other words" when nothing was unclear. Delete the aside. If the point is unclear, give the support the source provides.
9. **Rejecting an alternative no one raised.** The text argues against an option that nobody proposed: "a tempting approach would be", "some might say", "this isn't about X". Remove that option and say what the real constraint is.

## Language

10. **Model vocabulary.** Words that language models use too often: delve, tapestry, testament, underscore, showcase, garner, interplay, intricate, enduring, foster, crucial, pivotal, additionally, moreover, enhance, leverage, utilize, facilitate, and landscape, realm or journey used as abstractions. Write the plain word for what the sentence claims.
11. **Long ways to say "is" or "has".** "Acts as", "functions as", "serves as", "offers", "boasts" or "represents" where the meaning is "is" or "has". Write "is" or "has".
12. **Not X but Y.** "It's not just a linter, it's a system." "The question isn't A, it's B." Nobody said X. Say Y.
13. **Forced triads.** Three adjectives, three examples, three beats added for rhythm. Keep the items that are true and specific.
14. **Synonym cycling.** One thing gets three names in one passage. Choose one term and use it each time. In technical text, the same word each time tells the reader that it is the same thing.
15. **A span that is really a list.** "From onboarding to billing", where onboarding and billing are two separate items and not two ends of a range. List the items.
16. **Filler.** Write "to" for "in order to", "because" for "due to the fact that" and "now" for "at this point in time". Remove "it is important to note that".
17. **Stacked hedges.** "Could potentially possibly" means "may". Use one hedge, and only when you are not sure.
18. **Adverbs doing a verb's work.** "Runs quickly" and "significantly improves" hide the measurement. Write "finishes in 40 ms", or give the measured change. If the adverb holds the meaning, change the verb or give the number.
19. **Verbs turned into nouns.** "The demotion of the grid is the change" means "demote the grid". Use the verb.
20. **Borrowed metaphors for ordinary operations.** A word from physics, strategy or machines names a plain code action. Examples: a "vector" for a method, a "surface" for an API, a "primitive" for a function, a "lever" or "wedge" for a change, a "north star" for a goal, a "flywheel" for a feedback loop, "evacuating" for moving code, a "substrate" for a base layer, "gold-plating" for more than the job needs, a "ratchet" for a limit that only gets tighter, an "endgame" for the last phase. Say the operation or the thing.
21. **Feeling instead of mechanism.** "Deploys feel effortless", "errors are handled gracefully", "the API gets out of your way". Say what the reader can do or check, for example "a failed deploy rolls back within one minute" or "the parser skips a malformed row and logs its line number".

## Structure

22. **Dense sentences.** The reader must read a sentence twice to understand it. Put one idea in each sentence. Change a chain of semicolons to a list.
23. **Passive hiding the actor.** "Queries are validated" leaves the reader guessing who validates; "the compiler validates queries" does not. Keep the passive when the actor is unknown or naming it adds nothing.
24. **Buried decision.** The text gives the reasons before the conclusion. Give the conclusion first, then the reason, then the background.
25. **Heading restated in the first sentence.** The first sentence says the heading again. Remove that sentence and start with the content.
26. **Summary-recap ending.** "In conclusion", "overall", or a last paragraph that says the piece again. Stop at the last concrete point or the next action.
27. **Dramatic fragments.** "No priors. No nostalgia. The old rules were gone." One short sentence can make a point. A series of them is only for effect. Write full sentences.
28. **Colon reveal.** "The detail that makes it work: a separate grader." A colon can introduce a list or quote. Do not use it to create suspense or join separate sentences.

## Formatting

Read `skill://plain-words/references/presentation.md#formatting` for rules 29–35: punctuation, emphasis, headings, emoji, layout and quotes.

## Chat artifacts

Read `skill://plain-words/references/presentation.md#chat-artifacts` for rules 36–41: stock phrases, praise, point announcements, report narration, knowledge gaps and check counts.

## Plain speech

42. **Clipped sentences.** Dropped articles, missing verbs, symbols in place of words, or abbreviations that make the reader decode the line: "Retry fails → page on-call, no rollback." Write the sentence: "A failed retry pages the on-call engineer and does not roll back." This rewrite assumes an automatic page and an engineer on call. Expand only from what the source states. When a full sentence would need a guess, keep the source's words. A guess can be the actor, the tense, a cause, how certain the claim is, or what an abbreviation stands for. A clipped line the reader gets on the first pass stays, and so do fragments the format expects, such as table cells, commit subjects, and changelog lines.
43. **Figurative phrasing.** A figure of speech where a literal phrase exists. Examples: an aphorism ("ship it or kill it"); prose that gives code an intent, knowledge or judgment it does not have ("the config knows about the queue"); a verb of physical action ("the flag rides along", "retries sit on top of the queue"). Say what happens: "the config lists the queue". Keep verbs for a literal operation, such as reads, rejects and validates. Rule 20 covers the nouns.
44. **Intensifiers.** "Critically", "genuinely", "actually", "simply", "deliberately" or "explicitly" where the sentence means the same without the word. Remove the word. Keep it when it changes the claim, as in "explicitly set" against a default, or "deliberately skipped" against an accident.
