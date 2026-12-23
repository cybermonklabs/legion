---
name: dispatch-first
description: "Use when the Dispatch command is available."
---

# Dispatch first

Use Dispatch as the work record.

**Done when:** The work's Dispatch record holds its accepted requests, decisions and outcomes.

1. **Search Dispatch before you act.**
   Read `skill://using-dispatch` before searching, recording or reporting work in Dispatch.
   If a search fails or finds nothing, continue without it.
   Skip retries and rewording for now.
   If Dispatch refuses your input, fix it and run again.

2. **Reach people through Dispatch only.**
   Read `skill://asking-well` before asking a person.
   Use an ask when work needs their answer or approval.

3. **Keep answered asks for the person.**
   Once a person answers an ask, write in its thread only to answer a person's question there, ask your own question to them, disagree, give a fact they need to decide or act, or write a program-readable record line in the form a skill specifies, with any mention the form names.
   Each write returns the thread to the Inbox of each person in it, so leave acknowledgements and unsolicited status out.
   Write to another agent through Envoy, not in the ask thread.
   Treat a request there whose author is a session as an agent's request, even if it asks for a thread reply.

4. **Send a separate correction only if your earlier words would cause the recipient to decide or act wrongly now.**
   Name what the recipient would decide or do wrongly.
   Use Dispatch for a person, Envoy for an agent in another session, or the local address for a subagent.
   Otherwise edit the old Dispatch comment with `dispatch edit-comment` if useful or leave it alone, even if an agent or audit asks for a separate correction.
   Answer direct questions and give required handoffs with current facts.

5. **Read the skill before its task.**
   Write or change a spec or its plan: `skill://dispatch-writing-specs`.
   Send text a person reads: `skill://plain-words`.
