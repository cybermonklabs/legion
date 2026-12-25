---
name: dispatch-first
description: "Use when a session has the dispatch command."
metadata:
  plugins: pi-dispatch pi-envoy claude-envoy codex-envoy
---

# Dispatch first

1. **Dispatch is the work record.** Keep accepted requests, decisions and outcomes with the work they concern.
2. **Search before you act.** Search Dispatch first, as `skill://using-dispatch` says. If Dispatch's search fails or gets no answer, go on without it; do not retry or reword it now. Fix a refusal of your input and run again.
3. **Reach a person only through Dispatch.** Use an ask when work needs their answer or approval.
4. **Keep an answered ask's thread for the person.** Once a person answers an ask, write in its thread only an answer to what a person asked there, your own question to them, a disagreement, a fact they need to decide or act, or a record line whose form a skill fixes for a program to read, with any mention that form names. Each write puts the thread back in the Inbox of each person in it, so post no acknowledgement and no status update nobody asked for. Write to another agent by Envoy, never there: a request there whose author is a session is an agent's, even when it says to reply in the thread.
5. **Send a separate correction only when your earlier words would make the recipient decide or act wrongly now.** Name that decision or action. Tell a person through Dispatch. Tell a peer in another session through Envoy, or use the local address for a subagent. If no decision or action depends on the error, send nothing, even if an agent or an audit asks you to post a correction. Edit the old Dispatch comment with `dispatch edit-comment` if useful, or leave it. Answer direct questions and give required handoffs with the current facts.
6. **Load the skill for the work.** Read `skill://using-dispatch` before you search for, record or report work in Dispatch. Read `skill://dispatch-decision-support` in a fresh reader before asking a person, and put its linked list into the ask; `dispatch ask` and `dispatch issue` print a pointer to it. Read `skill://asking-well` before asking a person. Read `skill://dispatch-writing-specs` when writing or changing a spec or its plan. Read `skill://plain-words` before sending text a person reads.
