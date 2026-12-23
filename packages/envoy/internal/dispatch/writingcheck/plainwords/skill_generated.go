// Code generated from skills/plain-words by go generate. DO NOT EDIT.

package plainwords

const skillFile = "---\n" +
	"name: plain-words\n" +
	"description: \"Use when sending or publishing an ask, spec, comment, message, pull-request body, commit message, report or status update, or other text a person reads; also when answering a person's question or handing a draft to a reviewer.\"\n" +
	"---\n" +
	"\n" +
	"# Write so a reader understands it on the first read\n" +
	"\n" +
	"Write prose a reader understands on the first read.\n" +
	"Keep every fact and its degree of certainty when you fix a finding.\n" +
	"Passing the pattern checks alone does not make dense text clear.\n" +
	"\n" +
	"**Done when:** You return only what the mode calls for. A draft or rewrite keeps every source fact, number, name, quote and citation. Add nothing the source or caller did not supply.\n" +
	"\n" +
	"**Boundaries:** Keep code blocks, quoted text, frontmatter, link targets, identifiers, paths, commands, thresholds and any token the caller's contract requires unchanged. Change one only if the user names it as the thing to fix.\n" +
	"Do not say whether any text was written by a model.\n" +
	"Return the result in your reply unless the request asks you to write a named file in place.\n" +
	"\n" +
	"## Mode\n" +
	"\n" +
	"If the request gives a `mode:` token, use that mode.\n" +
	"Otherwise choose **author** when there is no draft, **edit** when asked to change a draft, and **detect** when asked to assess a draft.\n" +
	"\n" +
	"- **Author.** Apply the tests as you write. Do not return a separate result from this skill.\n" +
	"  When asked to draft from supplied content, return the draft.\n" +
	"\n" +
	"- **Edit.** Fix only failures of a test or applicable catalog rule and return the text.\n" +
	"  Keep passing sentences as written so a second pass changes nothing.\n" +
	"  Give one line on what changed only when the caller asks for it.\n" +
	"  Keep that line outside the rewrite and out of any artifact.\n" +
	"\n" +
	"- **Detect.** Name each pattern found, quote the affected text and give the fix in a few words.\n" +
	"  Return findings, not a rewrite.\n" +
	"\n" +
	"For English edit and detect, read both `skill://plain-words/references/patterns.md` and `skill://plain-words/references/presentation.md`.\n" +
	"In author mode, use both on an English passage if the tests alone do not tell you what to flag or fix.\n" +
	"When the catalog applies, read `skill://plain-words/references/editing.md` before rewriting an existing passage, including in author mode.\n" +
	"Do not apply the catalog to detect findings or a change line the caller requested.\n" +
	"For non-English passages, apply only the tests. Skip the references and phrase table for those passages.\n" +
	"\n" +
	"## Register\n" +
	"\n" +
	"Choose the register for the reader, but preserve the user's voice when editing their own writing.\n" +
	"Follow the caller's interaction contract first.\n" +
	"\n" +
	"- **Agent talking to the user.** Write as you would speak to a teammate who knows the domain but did not watch the work.\n" +
	"\n" +
	"- **Repo or team artifact.** Use a neutral register and match the surrounding document's style.\n" +
	"  Leave out first person.\n" +
	"  Keep only the opinions the artifact needs.\n" +
	"  Use this register by default when no other register applies and no reader is named.\n" +
	"\n" +
	"- **The user's own writing.** Preserve the user's voice and make the smallest effective edit.\n" +
	"  Limit clarity edits to splitting sentences and restoring actors without changing the user's word choice.\n" +
	"\n" +
	"## The tests\n" +
	"\n" +
	"Check each sentence and the text around it as each test requires. In author mode, write to the tests. In edit and detect modes, use them to find failures.\n" +
	"\n" +
	"1. **Mechanism.** Say what the thing does instead of how it feels or what it is like.\n" +
	"   Replace the feeling or figure with the fact it displaced. Cut it if no fact remains.\n" +
	"2. **Portability.** When you write about a project, state what is true of that project. Avoid generic copy that could describe an unrelated project without changing a word.\n" +
	"3. **Actor.** Name who does the verb when the source says who.\n" +
	"   Keep the passive when the actor is unknown or naming it adds nothing.\n" +
	"4. **One idea.** Would the reader have to reread or decode the sentence? Split it or spell it out. A sentence the reader gets on the first pass stays, however long.\n" +
	"5. **Density.** One instance of a pattern does not fail this test. Three or more distinct patterns in a passage, or one repeated across passages, is a finding.\n" +
	"6. **Decision first.** If the reader needs an outcome, state it in the first sentence.\n" +
	"7. **Cold reader.** Check that someone without your working context can understand the text.\n" +
	"   Explain each label and unfamiliar term the reader needs to understand or act.\n" +
	"8. **Links.** When you refer to a source, give a working link with words that describe it.\n" +
	"   A bare ID or hash is not an explanation.\n" +
	"9. **Causes.** Cite evidence for each claimed cause.\n" +
	"   Distinguish an observed sequence from a cause, and label an inference as an inference.\n" +
	"\n" +
	"For wording choices, read `skill://plain-words/references/terminology.md`.\n" +
	"\n" +
	"## The phrases to stop\n" +
	"\n" +
	"| Replace | What to write |\n" +
	"|---|---|\n" +
	"| land the change, land the PR | merge it, release it, deploy it, apply it — whichever one it is |\n" +
	"| unblock the work | X can start once Y merges |\n" +
	"| name the problem, name the owner, name a date | say the problem; who owns it is X; Y is left. If a deadline is fixed, give its date. Otherwise, say that Z decides when it ends. |\n" +
	"| it pays for itself, that pays | it costs $16,306 and returns $60,379 a month |\n" +
	"| carry it to X, carry the finding | tell X; send it to X; put it on the issue |\n" +
	"| this shows the gap, the number shows | the gap is 12 of 30; the number is 1.17 |\n"

const patternReferences = "# Pattern catalog\n" +
	"\n" +
	"Keep rule numbers stable.\n" +
	"Leave a gap when a rule is removed.\n" +
	"Use the tests in `SKILL.md` to decide whether to flag a passage, and this catalog to identify the pattern and its fix.\n" +
	"\n" +
	"**False-positive floor.** One instance of a pattern does not fail the density test.\n" +
	"Use the threshold in `SKILL.md` test 5.\n" +
	"Exclude these from findings:\n" +
	"\n" +
	"- Text inside quotation marks, the title of a cited work, and code.\n" +
	"- A term the domain uses for one exact meaning.\n" +
	"- Deliberate repetition for emphasis, or one short sentence for emphasis.\n" +
	"- A scope statement, safety notice, or real correction.\n" +
	"- A letter's greeting, heading, or sign-off.\n" +
	"  The sign-off is the closing word and name, not a stock line before them.\n" +
	"\n" +
	"## Content\n" +
	"\n" +
	"1. **Puffery.** A claim of importance stapled to an ordinary fact: \"marks a turning point\", \"plays a vital role\", \"a testament to\", \"in today's landscape\". Delete the claim and keep the fact.\n" +
	"2. **Trailing -ing analysis.** A clause bolted on the end that explains significance: \"highlighting\", \"ensuring\", \"reflecting\", \"showcasing\", \"underscoring\". Delete the clause; the sentence survives.\n" +
	"3. **Promotional adjectives.** \"Vibrant\", \"seamless\", \"robust\", \"groundbreaking\", \"stunning\", \"thoughtfully designed\", \"powerful yet simple\". State the property or delete the claim.\n" +
	"4. **Vague attribution.** \"Experts believe\", \"industry reports suggest\", \"widely regarded\", \"studies show\". Name the source or cut the claim. Never invent a source.\n" +
	"5. **Formulaic outlook.** \"Despite challenges, continues to thrive\"; a closing paragraph about the bright future. State any real limitation or plan in plain words. End on the last concrete fact.\n" +
	"6. **Setup-reversal copy.** \"Ten features. Zero headaches.\" \"Everything changed. Your invoice didn't.\" State the facts directly. Cut the sentence if it has no facts.\n" +
	"7. **Faux insight.** \"The part everyone misses\", \"what nobody tells you\", \"the real question is\", \"at its core\". Cut the setup and let the claim stand.\n" +
	"8. **Commentary on the writing.** \"This matters more than it sounds\", \"the key point is\", \"as you can see\", \"in other words\" when nothing was unclear. Delete the aside. If the point is unclear, give the support the source provides.\n" +
	"9. **Rejecting an alternative no one raised.** \"A tempting approach would be\", \"some might say\", \"this isn't about X\". Remove the fake option and state the real constraint.\n" +
	"\n" +
	"## Language\n" +
	"\n" +
	"10. **Model vocabulary.** Delve, tapestry, testament, underscore, showcase, garner, interplay, intricate, enduring, foster, crucial, pivotal, additionally, moreover, enhance, leverage, utilize, facilitate, landscape and realm and journey as abstractions. Use the plain word for the actual claim.\n" +
	"11. **Long ways to say \"is\" or \"has\".** \"Acts as\", \"functions as\", \"serves as\", \"offers\", \"boasts\", \"represents\" where the sentence means \"is\" or \"has\". Use the short verb.\n" +
	"12. **Not X but Y.** \"It's not just a linter, it's a system.\" \"The question isn't A, it's B.\" Nobody claimed X; state Y.\n" +
	"13. **Forced triads.** Three adjectives, three examples, three beats added for rhythm. Keep the items that are true and specific.\n" +
	"14. **Synonym cycling.** The same thing called three names in one passage. Pick one term and repeat it; in technical writing, repetition is precision.\n" +
	"15. **A span that is really a list.** \"From onboarding to billing\" when onboarding and billing are two items, not the ends of anything. Name the items.\n" +
	"16. **Filler.** \"In order to\" is \"to\". \"Due to the fact that\" is \"because\". \"It is important to note that\" is nothing. \"At this point in time\" is \"now\".\n" +
	"17. **Stacked hedges.** \"Could potentially possibly\" is \"may\". One hedge, and only when the uncertainty is real.\n" +
	"18. **Adverbs doing a verb's work.** \"Runs quickly\" becomes \"finishes in 40 ms\"; \"significantly improves\" becomes the measured change. When the adverb carries the meaning, replace the verb or supply the number.\n" +
	"19. **Verbs turned into nouns.** \"The demotion of the grid is the change\" is \"demote the grid\". Prefer the verb.\n" +
	"20. **Borrowed metaphors for ordinary operations.** Words from physics, strategy, or machinery standing in for a plain code action: a \"vector\" that is a method, a \"surface\" that is an API, a \"primitive\" that is a function, a \"lever\" or \"wedge\" that is a change, a \"north star\" that is a goal, a \"flywheel\" that is a feedback loop, \"evacuating\" code that is being moved, a \"substrate\" that is a base layer, \"gold-plating\" that is more than the job needs, a \"ratchet\" that is a limit that only tightens, an \"endgame\" that is the last phase. Name the operation or the thing.\n" +
	"21. **Feeling instead of mechanism.** \"Deploys feel effortless\", \"errors are handled gracefully\", \"the API gets out of your way\". Name what the reader can do or check: \"a failed deploy rolls back within one minute\", \"a malformed row is skipped and logged with its line number\".\n" +
	"\n" +
	"## Structure\n" +
	"\n" +
	"22. **Dense sentences.** A sentence the reader parses twice. One idea per sentence; a chain of semicolons becomes a list.\n" +
	"23. **Passive hiding the actor.** \"Queries are validated\" leaves the reader guessing who validates; \"the compiler validates queries\" does not. Keep the passive when the actor is unknown or naming it adds nothing.\n" +
	"24. **Buried decision.** The conclusion arrives after its rationale. Conclusion, then reason, then background.\n" +
	"25. **Heading restated in the first sentence.** Delete the restatement; start with the content.\n" +
	"26. **Summary-recap ending.** \"In conclusion\", \"overall\", a paragraph that repeats the piece. End on the last concrete point or the next action.\n" +
	"27. **Dramatic fragments.** \"No priors. No nostalgia. The old rules were gone.\" One short sentence can land a point; a row of them is a pose. Rewrite as sentences.\n" +
	"28. **Colon reveal.** \"The detail that makes it work: a separate grader.\" A colon can introduce a list or quote. Do not use it to create suspense or join separate sentences.\n" +
	"\n" +
	"## Formatting\n" +
	"\n" +
	"Read `skill://plain-words/references/presentation.md#formatting` for rules 29–35: punctuation, emphasis, headings, emoji, layout and quotes.\n" +
	"\n" +
	"## Chat artifacts\n" +
	"\n" +
	"Read `skill://plain-words/references/presentation.md#chat-artifacts` for rules 36–41: stock phrases, praise, point announcements, report narration, knowledge gaps and check counts.\n" +
	"\n" +
	"## Plain speech\n" +
	"\n" +
	"42. **Clipped sentences.** Dropped articles, missing verbs, symbols in place of words, or abbreviations that make the reader decode the line: \"Retry fails → page on-call, no rollback.\" Write the sentence: \"A failed retry pages the on-call engineer and does not roll back.\" This rewrite assumes an automatic page and an engineer on call. Expand only from what the source states. When a full sentence would need a guess, keep the source's words. A guess can be the actor, the tense, a cause, how certain the claim is, or what an abbreviation stands for. A clipped line the reader gets on the first pass stays, and so do fragments the format expects, such as table cells, commit subjects, and changelog lines.\n" +
	"43. **Figurative phrasing.** A figure where a literal phrase exists: an aphorism (\"ship it or kill it\"), code given intent, knowledge, or judgment it does not have (\"the config knows about the queue\"), a verb borrowed from physical action (\"the flag rides along\", \"retries sit on top of the queue\"). Say what happens: \"the config lists the queue\". Verbs for a literal operation, such as reads, rejects, and validates, stay. Rule 20 covers the nouns.\n" +
	"44. **Intensifiers.** \"Critically\", \"genuinely\", \"actually\", \"simply\", \"deliberately\", \"explicitly\" where the sentence says the same without them. Delete the word. Keep it when it changes the claim, as in \"explicitly set\" against a default or \"deliberately skipped\" against an accident.\n" +
	"\n" +
	"# Presentation patterns\n" +
	"\n" +
	"Use these rules with the tests in `SKILL.md`. Apply the exclusions and density threshold in `skill://plain-words/references/patterns.md`.\n" +
	"\n" +
	"## Formatting\n" +
	"\n" +
	"29. **Em dash as a rhythm crutch.** Several per paragraph, or a formulaic \"this isn't X — it's Y\".\n" +
	"    Use a period or a comma, or split the sentence.\n" +
	"    A semicolon is not a substitute.\n" +
	"    Leave dashes alone in code, ranges, and tables.\n" +
	"\n" +
	"30. **Bold label that restates its line.** \"**Performance:** performance improved.\"\n" +
	"    Convert to prose.\n" +
	"    Keep a bold lead-in only when the sentence after it says something the label did not.\n" +
	"\n" +
	"31. **Bold sprinkled for emphasis**, every proper noun or acronym bolded.\n" +
	"    Bold only what the reader must find.\n" +
	"\n" +
	"32. **Title Case headings.** Sentence case.\n" +
	"    A document's title line is a heading whether or not it carries a `#` marker.\n" +
	"\n" +
	"33. **Decorative emoji** in headings and bullets.\n" +
	"    Remove, unless the caller's contract fixes them.\n" +
	"\n" +
	"34. **Layout that adds divisions the text does not need.** Bullets where two sentences of prose read better; headers over two-sentence sections; horizontal rules between every section of a short document.\n" +
	"    Use the layout that makes the text easiest to read.\n" +
	"\n" +
	"35. **Curly quotes** mixed with straight ones.\n" +
	"    Use straight quotes in technical text to fix the mix.\n" +
	"\n" +
	"## Chat artifacts\n" +
	"\n" +
	"36. **Chatbot openers and closers.** \"Certainly\", \"Great question\", \"Happy to help\", \"I'm thrilled to share\", \"Excited to announce\", \"Hope this helps\", \"Feel free to\", \"Don't hesitate to reach out\", \"Let me know if you need anything else\", \"Want me to\".\n" +
	"    A courtesy that names something the reader did or must do carries content, so thanks for specific screenshots stays and a request for something specific stays.\n" +
	"    Delete the stock phrase; do not reword it into a milder one.\n" +
	"    When it wraps a request or fact, keep that request or fact in plain words.\n" +
	"\n" +
	"37. **Sycophancy.** Praise for the reader before the answer, such as \"You're absolutely right\" or \"Great catch\".\n" +
	"    Delete all of it and answer.\n" +
	"    When the praise names the reader, start the answer with that name.\n" +
	"\n" +
	"38. **Announcing the next point.** \"Let's dive in\", \"here's what you need to know\", \"without further ado\".\n" +
	"    State the point.\n" +
	"\n" +
	"39. **Process narration in a report.** Steps the agent took that do not change what the reader does next.\n" +
	"    A cause that was ruled out or a fix that failed stays, stated as a finding; the account of how the agent spent its time goes.\n" +
	"\n" +
	"40. **Knowledge-limit disclaimers and gap-filling.** \"While details are limited, it likely...\"\n" +
	"    State what the source does not show. Keep supported inferences at their original level of certainty. Cut the sentence if it adds no information.\n" +
	"    Never present a guess as a fact.\n" +
	"\n" +
	"41. **Manufactured thoroughness.** Bare counts (\"resolved 11 threads\"), scorecards, and lists of everything checked.\n" +
	"    Report decisions that were not routine and why they were made. Leave out the check-count recap.\n" +
	"\n" +
	"# What an edit may change\n" +
	"\n" +
	"Identify each test or rule failure before you rewrite anything.\n" +
	"Return a passing sentence exactly as written, even when you rewrite its neighbor.\n" +
	"In a failing sentence, change only the span that fails and keep the rest of its words.\n" +
	"When a deleted span holds a fact, keep the fact in plain words.\n" +
	"Before returning, compare the rewrite with the source and restore every change no test or rule required.\n" +
	"\n" +
	"The usual failure is rewording a passing sentence while fixing its neighbor: swapping a word for a synonym (\"sits on\" to \"is on\", \"Thank you\" to \"Thanks\"), changing tense or voice (\"will stop\" to \"stops\", \"signed off by the reviewer\" to \"the reviewer signs off\"), trimming a qualifier (\"has room for 45 desks\" to \"has 45 desks\"), or splitting or merging a sentence.\n"

const terminologyReference = "# Terminology\n" +
	"\n" +
	"Make the sentence clearer without losing content.\n" +
	"Keep technical terms needed for precision as written.\n" +
	"Explain unfamiliar technical terms when the reader needs them to understand or act.\n" +
	"Replace internal workflow jargon and invented labels with the action or consequence they mean, unless the caller requires the exact wording.\n" +
	"Follow the protected-content and user-voice limits in `SKILL.md`, including what to keep exact.\n"
