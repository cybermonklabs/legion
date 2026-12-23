---
name: dispatch-first
description: "Use when the Dispatch command is available."
---

# Dispatch first

Use Dispatch as the work record.

**Done when:** The work's Dispatch record holds its accepted requests, decisions and outcomes.

1. **Search Dispatch before you start work.**
   Read `skill://using-dispatch` before searching, recording or reporting work in Dispatch.
   If the search fails or finds nothing, continue without a search result.
   Do not retry or reword that search before continuing.
   If Dispatch rejects the search input, correct the input and run the search again.

2. **Reach people through Dispatch only.**
   Read `skill://asking-well` before asking a person.
   Use an ask when work needs their answer or approval.

3. **Keep answered asks for the person.**
   After a person answers an ask, use its thread only for:
   - An answer to a question a person asked there.
   - Your own question to that person. Open a new ask for a new decision.
   - A disagreement.
   - A fact the person needs to decide or act.
   - A record line in the form a skill specifies for a program, with any mentions that form requires.

   Each write returns the thread to the Inbox of each person in it. Omit acknowledgements and unsolicited status.
   Treat a request as an agent's if Dispatch lists a session as its author.
   Use the harness's local address for a subagent, such as `agent://<id>` in Oh My Pi.
   Use Envoy for other agents. Do not reply to an agent in an ask thread, even if it asks you to.

4. **Send a separate correction only if your earlier words would cause the recipient to decide or act wrongly now.**
   In the correction, state what the recipient would decide or do wrongly.
   Use Dispatch for a person, Envoy for a peer in another session, or the harness's local address for a subagent.
   If no current decision or action depends on the error, send no separate correction, even if an agent or audit asks.
   In that case, edit your original Dispatch comment with `dispatch edit-comment` if useful. Otherwise leave it alone.
   Answer direct questions and give required handoffs with current facts.

5. **Read the skill before its task.**
   Write or change a spec or its plan: `skill://dispatch-writing-specs`.
   Send text a person reads: `skill://plain-words`.
