# Before and after: agent output

Each example shows the source, the flags, the rewrite and the decisions behind it.
Word counts are whitespace-separated tokens.

## A. Tool description (strict)

**Before:**
> This tool will attempt to synchronize state across the various backends that have been configured, and if a conflict is detected it may resolve it automatically depending on the strategy that has been set, or otherwise it will surface the conflict for manual review.

**Flagged:** Two instructions in one sentence (synchronize, and resolve or surface a conflict).
The relative clauses use present perfect ("have been configured", "has been set").
The sentence has 44 words, over the 25-word cap.

**Kept:** "will attempt to" and "may resolve" are hedges.
The rewrite keeps both uncertainties instead of promising success.

**After:**
> The tool tries to synchronize state across the configured backends. If it finds a conflict, it reads the configured strategy. If the strategy allows automatic resolution, the tool may resolve the conflict without a user. If the tool does not resolve the conflict, it reports the conflict for manual review.

The last sentence depends on whether the tool resolved the conflict, not on whether the strategy lets it try.
That is what "or otherwise" meant.

## B. Error message (strict)

**Before:**
> An error may have occurred while processing your request due to a possible mismatch in the expected data format, which could be caused by an outdated client version.

**Flagged:** One sentence of 28 words carries three claims: an error, a format mismatch and a client version.

**Kept:** "may have occurred" and "could be caused by" both show that the system does not know what went wrong.

**After:**
> Your request may have failed. The cause may be a data format that does not match what the server expects. An outdated client can cause this mismatch. Check your client version.

A rewrite can read better and still change the meaning.
"The request failed" asserts a failure the system only suspects.
"An outdated client is the most common cause" invents a frequency the source did not give.
"May have failed" keeps a compound verb form because modality takes precedence over tense.

## C. Instruction to an agent (strict)

**Before:**
> Once the upstream job has completed and assuming no errors were raised, the downstream agent should proceed to consume the output artifact, though it is worth noting that partial artifacts are sometimes produced under timeout conditions.

**Flagged:** Present perfect ("has completed") and stacked subordinate clauses ("assuming...", "though it is worth noting...").
The sentence carries three facts in 36 words, over the 20-word cap.

**After:**
> Wait for the upstream job to finish with no errors. Then read the output artifact. Warning: a timeout can produce a partial artifact. Check that the artifact is complete before you use it.

**Rewrite decisions:**

- "should proceed to consume" became the imperative "read".
  The text instructs the agent that acts.
  The same change is wrong in descriptive text.

- The last sentence adds content: it tells the agent how to act on the warning.
  Say when you add an instruction like this, and omit it if the source left it out on purpose.

## D. README prose (STE-flavored)

**Before:**
> Our caching layer is designed to slot seamlessly into your existing stack with minimal friction and no vendor lock-in; it leverages semantic similarity to dramatically reduce the cache misses that traditionally plague LLM workloads.

**Flagged:** Unmeasured marketing claims ("seamlessly", "minimal friction", "dramatically"), a semicolon joining two ideas, and soft phrasing ("is designed to slot into", "leverages").
The sentence has 34 words.

**After:**
> A normal cache matches requests by exact text, so a small change in wording causes a cache miss. This cache compares the meaning of a new prompt against the prompts it already holds. It runs alongside your current stack and stores no data outside it.

This STE-flavored rewrite keeps the explanatory rhythm without forcing one term per concept.
It still cuts the marketing words, removes the semicolon and shortens the text.
