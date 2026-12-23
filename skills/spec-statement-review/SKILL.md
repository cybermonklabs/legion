---
name: spec-statement-review
description: "Use when reviewing a change request of The Spec (proposed statements, checks and terms before its approval request), even if `dispatch spec-form` finds nothing."
---

# Spec statement review

Review the proposed statements, checks and terms of a change request of The Spec for what Dispatch cannot judge or can miss.
Review only a request you did not write: its author reads the words with the meaning they intended.

**Done when:** you have checked the whole request and reported each finding or `NO FINDING`, or a failed command has stopped the review with `NOT REVIEWED`.

## Steps

If any command fails, print `NOT REVIEWED: <the command> failed: <the first line of its error>` and stop.
For example, without the term list, you cannot check for undefined nouns and `NO FINDING` would mislead the author.

1. **Run the form check.** Run `dispatch spec-form --issue <KEY> --artifact <document>`.
   It checks statements, checks, component purposes and term definitions for sentence and word counts, hard findings from the ASD-STE100 program `ste-lint`, instructions in procedures, links to Dispatch records, and names of incidents, pull requests and people.
   A clean result covers only the forms those rules recognize; step 6 covers the forms they miss.
   Dispatch prints each finding as `- <kind> <node> in <document> version <n>: <detail>.`; leave those findings out of your report.
   With no finding, Dispatch prints how many statements, claims, purposes and definitions it read.
   Run the same command with `--terms` to get the term list instead, one line per term: `<term>: <definition> (<document> version <n> of <KEY>)`.

2. **Read the request.** Run `dispatch doc-read --issue <KEY> --artifact <document>`.
   Identify its statements, checks and terms by these forms; treat other text as outside them.

   - **Statement:** a requirement block such as `:::requirement{#door-close}` or an entry line such as ``- **The kiosk beeps once for each key.** `kiosk-beep` · under: `kiosk` ``.
     Use its id.

   - **Check:** a check block such as `:::check{#v-door-close run="…"}`.
     Use its id. The block text is its claim, `run` its procedure and `serves` the ids of its statements.

   - **Term:** a line under a heading Terms, in the form `- **<term>**: <definition>`.
     Its bold name identifies the term.

   Run `dispatch read --issue <KEY>` to list the issue's documents.
   If they include `verification.md`, run `dispatch spec-form` and `dispatch doc-read` with `--artifact verification.md` too.

3. **Check each statement for a specific of the system.** A specific says what a part of the system does, holds or refuses in a case a check can show.
   Accept a rule for how the code is built ("only one component writes the phase of an issue"), a description of how the code works ("the daemon keeps its waiting line in memory"), or both.

   - `principle`: Flag a value, aim or quality with no act a check can show ("the daemon is reliable"), or a quantity with no limit or unit ("Legion answers fast").
     A statement that names a quantity gives both the limit and the unit, as in "at most 20 findings" or "after 10 minutes".

   - `agent-choice`: Flag a statement that only an agent's choice can make true ("the planner reads the goals before it writes a plan").
     A statement cannot prescribe what an agent may or may not do while working on the code.
     What the software does for an agent is a specific ("the daemon gives each planner the goals in its first prompt").

4. **Check each statement's system nouns.** A system noun names a thing Legion, Dispatch or Envoy makes, keeps, sends or shows, including a role or state.
   Substitute its usual English meaning: if the statement then says less or fails to say what the thing holds, it is a system noun.
   Otherwise it is a common noun, such as page, minute, file or database.
   The names Legion, Dispatch and Envoy and words in code font are outside this category.
   A system noun in the term list is a term; its singular and plural both match.

   - `undefined-noun`: Report a system noun defined by neither the list nor the request's terms.
     Write one line per noun, at the first statement that uses it.

   - `other-meaning`: Report a term used with a meaning other than its definition.
     Write one line per term, at the first statement that uses that other meaning.

   - `repeated-meaning`: Report a new term whose definition gives the meaning of a term in the list. Use `terms` as the node.
     Leave a second definition of a listed term to the form check.

5. **Compare each check with the statements it serves.** Report these findings:

   - `wide-claim`: A claim must be narrower than its statement.
     Report a claim that adds a case, actor, route or limit its statements do not hold.

   - `agent-where-program`: An agent is a valid procedure only where no program can decide the claim.
     Report an agent procedure that reads something a program can decide: a status code, count, field, exact text or order of events.

   Accept several checks for one statement, such as a normal case, a boundary and a failure; those claims are no reason to split it.
   Accept a claim narrower than its statement and an agent check that needs a judgement of meaning, such as whether a text states a principle.
   Accept a query or agent check that names no test.
   Only a check that a program runs names its test and its job.

6. **Check forms that Dispatch can miss.** Read `skill://spec-statement-review/references/form-limits.md` before scanning for these forms.
   Apply every rule there to each statement, check and term and to the prose outside them.
   Use the applicable rule as the subject of any `form-limit` finding.

7. **Print the review.** Print one line for each finding and no other text:

   ```text
   FINDING <kind> <node> <subject>: <one sentence>
   ```

   - `<kind>` is one of these eight kinds, in output order: `principle`, `undefined-noun`, `other-meaning`, `repeated-meaning`, `wide-claim`, `agent-choice`, `agent-where-program`, `form-limit`.

   - `<node>` is the statement or check id without `#`, `terms` for a definition, or `prose`.

   - `<subject>` is the noun or term as written for the three kinds of step 4, the rule for `form-limit`, or `-` for the other four kinds.

   - The sentence says what is wrong.

   When you find nothing, print `NO FINDING` and no other text.

   One line of each kind, then the line for no finding and the line for a failed command:

   ```text
   FINDING principle lease-safety -: It states an aim, and no act of the daemon that a check can show.
   FINDING undefined-noun slot-release slot: Neither the list nor the terms of the request define slot.
   FINDING other-meaning phase-timeout phase: The list defines phase as a step of the workflow of an issue, and this statement uses it for a time window.
   FINDING repeated-meaning terms work item: Its definition gives the meaning of issue, which the list defines.
   FINDING wide-claim v-lease-expiry -: The claim holds the lease of each role, and its statement holds only the lease of a planner.
   FINDING agent-choice planner-reads-goals -: Only the choice of the planner can make it true.
   FINDING agent-where-program v-claim-refused -: An agent reads an exit status, which a program can compare with 1.
   FINDING form-limit prose pull-request: The paragraph under the title names a pull request as 见#12.
   NO FINDING
   NOT REVIEWED: dispatch spec-form --issue ACME-4 --artifact spec.md --terms failed: Dispatch did not answer
   ```
