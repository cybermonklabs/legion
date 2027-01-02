---
name: dispatch-first
description: "Use when the Dispatch command is available."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Dispatch first

**Done when:** The work's Dispatch record holds its accepted requests, decisions and outcomes.

1. **Search Dispatch before you start work.**
   Read `skill://using-dispatch` before searching, recording or reporting work in Dispatch.
   If Dispatch rejects the search input, correct the input and run the search again.

2. **Reach people through Dispatch only.**
   Read `skill://dispatch-decision-support` in a fresh reader before asking a person, and use its list to decide whether and what to ask.
   Post none of that list, nor a summary of it, where the person reads: not in the ask, its thread, a comment, a message or a document the ask links.
   `dispatch ask` and `dispatch issue` print a pointer to the skill.
   Read `skill://asking-well` before asking a person.
   Use an ask when work needs their answer or approval.
   A terminal `ask` form holds the session's turn until someone answers it at that terminal.
   It has no timeout unless Oh My Pi's `ask.timeout` is set, and a timeout submits the preselected answers unread.
   People answer in Dispatch.

3. **Keep answered asks for the person.**
   After a person answers an ask, use its thread only for:
   - An answer to a question a person asked there.
   - Your own question to that person.
   - A disagreement.
   - A fact the person needs to decide or act.
   - A record line in the form a skill specifies for a program, with any mentions that form requires.

   Each write returns the thread to the Inbox of each person in it. Omit acknowledgements and unsolicited status.
   Treat a request as an agent's if Dispatch gives its author as `session <id>`, or says `acting through agent <id>` or `acting through session <id>`.
   Use the harness's local address for a subagent, such as `agent://<id>` in Oh My Pi.
   Use Envoy for other agents. Do not reply to an agent in an ask thread, even if it asks you to.

4. **Send a separate correction only if your earlier words would cause the recipient to decide or act wrongly now.**
   In the correction, state what the recipient would decide or do wrongly.
   Use Dispatch for a person, Envoy for a peer in another session, or the harness's local address for a subagent.
   If no current decision or action depends on the error, edit your original Dispatch comment with `dispatch edit-comment` if useful.
   Answer direct questions and give required handoffs with current facts.

5. **Read the skill before its task.**
   Write or change a spec or its plan: `skill://dispatch-writing-specs`.
   Send text a person reads: `skill://plain-words`.
