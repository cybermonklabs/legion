---
name: spec-statement-review
description: "Use when reviewing a change request of The Spec (proposed statements, checks and terms before its approval request), even if `dispatch artifact check` finds nothing."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Spec statement review

Review a proposed change to statements, checks and terms under a Dispatch spec root (The Spec).
Look for the nine kinds of finding below.
Review only a request you did not write: its author reads the words with the meaning they intended.

**Done when:** you have checked the whole request and reported each finding or `NO FINDING`, or a failed command has stopped the review with `NOT REVIEWED`.

## Steps

If a command exits 1 or 2, print `NOT REVIEWED: <the command> failed: <the first line of its error>` and stop.
Exit 3 of `dispatch artifact check` is not a failed command: it is the answer with form findings, so take those findings and go on with the review.
Form findings are not command failures. Without the term list, `NO FINDING` would hide an incomplete noun review.

1. **Run the form check.** Run `dispatch artifact check <REF>`, where `<REF>` is the document's reference, such as `<KEY>/spec`.
   `dispatch artifact check <KEY>` checks the spec and the Verification document of the issue together.
   It exits 0 when it finds nothing and 3 when it prints findings.
   Step 6 covers forms the tool misses.
   Do not repeat its findings: `- <kind> <node> in <document> version <n>: <detail>.`.
   With no finding, Dispatch prints how many statements, claims, purposes and definitions it read.
   Add `--terms` to that command for the root's approved terms instead.
   Dispatch prints one line per term: `<term>: <definition> (<document> version <n> of <KEY>)`.

2. **Read the request.** Run `dispatch read <REF>`.
   Use these forms to identify statements, checks and terms. Treat all other text as prose.

   - **Statement:** a requirement block such as `:::requirement{#door-close}` or an entry line such as ``- **The kiosk beeps once for each key.** `kiosk-beep` · under: `kiosk` ``.
     An entry line needs the bold statement, its id in code font and `· under:`.
     Use its id.

   - **Check:** a check block such as `:::check{#v-door-close run="…"}`.
     Use its id. The block text states the claim, `run` or `ci_check` the procedure and `serves` the linked statement ids.

   - **Term:** a line under a heading Terms, in the form `- **<term>**: <definition>`.
     Its bold name identifies the term.

   Run `dispatch read <KEY>` to list the issue's documents.
   If they include `verification.md`, run `dispatch artifact check` and `dispatch read` with the reference of `verification.md` too, or run `dispatch artifact check <KEY>` for both documents.
   Include that document in the manual review.

3. **Check each statement for a specific of the system.** A specific says what a part of the system does, holds or refuses.
   A check must be able to show it in a concrete case.
   Accept a rule for how the code is built ("only one component writes the phase of an issue"), a description of how the code works ("the daemon keeps its waiting line in memory"), or both.

   - `principle`: Flag a value, aim or quality with no act a check can show ("the daemon is reliable"), or a quantity with no limit or unit ("Legion answers fast").
     A statement that names a quantity gives both the limit and the unit, as in "at most 20 findings" or "after 10 minutes".

   - `agent-choice`: Flag a statement that only an agent's choice can make true ("the planner reads the goals before it writes a plan").
     A direction to an agent working on the code is not a statement about the software.
     A rule the software enforces or an action it takes for an agent can be a specific ("the daemon gives each planner the goals in its first prompt").

4. **Check each statement's system nouns.** A system noun names a thing Legion, Dispatch or Envoy makes, keeps, sends or shows, including a role or state.
   Replace the noun with its usual English meaning. It is a system noun if this loses part of the statement's meaning.
   Otherwise it is a common noun, such as page, minute, file or database.
   The names Legion, Dispatch and Envoy and words in code font are outside this category.
   A system noun in the term list is a term; its singular and plural both match.

   - `undefined-noun`: Report a system noun defined by neither the list nor the request's terms.
     Write one line per noun, at the first statement that uses it.

   - `other-meaning`: Report a listed term used for a different system meaning.
     Write one line per term, at the first statement that uses that other meaning.

   - `repeated-meaning`: Report a new term with the same meaning as a term in the list. Use `terms` as the node.
     Leave a second definition of a listed term to the form check.

5. **Compare each check with the statements it serves.** Report these findings:

   - `wide-claim`: A claim must be narrower than its statement. Report a claim that covers its entire statement.
     Also report a case, actor, route or limit the linked statements do not support.

   - `agent-where-program`: Use an agent only when deciding the claim requires a judgment a program cannot make.
     Report an agent procedure if a program can decide the claim from a status code, count, field, exact text or order of events.

   - `unrun-claim`: Report a procedure that does not run the claim's exact case.
     For a `ci_check`, inspect the current job or target, or the proposed test and expected result where the plan will add them.

   Accept several checks for one statement, such as a normal case, a boundary and a failure. Those claims are no reason to split the statement.
   Accept a claim narrower than its statement. Accept an agent check that needs a judgement of meaning, such as whether a text states a principle.
   Of the three procedure kinds (program, query, agent), only a program check names a test and job.

6. **Check forms that Dispatch can miss.** Read `skill://spec-statement-review/references/form-limits.md` before scanning for these forms.
   Scan every statement, check and term, and the prose outside them. Use the rules that apply to each part.
   Use the applicable rule as the subject of any `form-limit` finding.

7. **Print the review.** Print one line for each finding and no other text:

   ```text
   FINDING <kind> <node> <subject>: <one sentence>
   ```

   - `<kind>` is one of these nine kinds, in output order: `principle`, `undefined-noun`, `other-meaning`, `repeated-meaning`, `wide-claim`, `agent-choice`, `agent-where-program`, `unrun-claim`, `form-limit`.

   - `<node>` is the statement or check id without `#`, `terms` for a definition, or `prose`.

   - `<subject>` is the noun or term as written for the three kinds of step 4, the rule for `form-limit`, or `-` for the other five kinds.

   State the defect. Name the document if the node alone cannot locate it.

   If the manual review finds nothing, print `NO FINDING` and no other text.

   One line of each kind, then the line for no finding and the line for a failed command:

   ```text
   FINDING principle lease-safety -: It states an aim, and no act of the daemon that a check can show.
   FINDING undefined-noun slot-release slot: Neither the list nor the terms of the request define slot.
   FINDING other-meaning phase-timeout phase: The list defines phase as a step of the workflow of an issue, and this statement uses it for a time window.
   FINDING repeated-meaning terms work item: Its definition gives the meaning of issue, which the list defines.
   FINDING wide-claim v-lease-expiry -: The claim holds the lease of each role, and its statement holds only the lease of a planner.
   FINDING agent-choice planner-reads-goals -: Only the choice of the planner can make it true.
   FINDING agent-where-program v-claim-refused -: An agent reads an exit status, which a program can compare with 1.
   FINDING unrun-claim v-door-close -: The named job runs no test that closes the door.
   FINDING form-limit prose pull-request: The paragraph under the title names a pull request as 见#12.
   NO FINDING
   NOT REVIEWED: dispatch artifact check ACME-4/spec --terms failed: Dispatch did not answer
   ```
