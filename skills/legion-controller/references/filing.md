# The issues you file

Part of `skill://legion-controller`, "Findings, and the issues you file".
Read it when you file or link an issue, and when a session tells you of an issue under a root on the backlog.
A clear defect and a finding ask: `skill://legion-controller/references/finding-asks.md`.

## The `Filed for` line

Every issue you file carries one line in its spec, which triage reads to tell your filing from another's label:

- for a person: `Filed for <person> at their request: <request>`. The request is `dispatch://<ASK KEY>/ask/<id>` for who answered it; `Slack <channel_id> message <ts>` for the mention's `<@user_id>` (`…, adopting message <earlier ts>` when the mention asks for an earlier message's request); or `direct message <id>`, the id its frame's `reply_with` names after `--in-reply-to` (for a message that came as your own user turn, `direct message to session <your session id>`).
- for a clear defect: `Filed for Legion from <role> on <issue>: <evidence reference>`.

## An issue's approved root

Before you file an issue or give one to a tree, find its approved root: a class root whose class holds it, or the root of a running tree whose unfinished work holds it.
Judge the class, its approval and the parent link by `skill://legion-architect/references/parent.md#class-roots-and-links`.

| Where the work belongs | What you do |
| --- | --- |
| The approved root's tree runs | Give it to that tree as step 3 of `skill://legion-controller/references/finding-asks-steps.md#file-a-clear-defect` says. |
| It is a Legion root whose tree does not run | File with `--parent <ROOT>` and no `legion` label; for a root on the backlog, take the steps below. |
| It fixes what a `done` issue delivered | File a root with no parent that asks for its own approval. |
| It belongs under any other unfinished issue | File a root with no parent that asks for its own approval. |

### Linking an issue already filed

1. Link an issue that belongs to an approved root's class or unfinished work: `dispatch issue-update --issue <KEY> --parent <ROOT>`.
2. For a linked issue that runs as a root of its own, write a Dispatch comment on it that mentions its architect's role (`skill://legion-controller/references/operations.md#a-request-to-another-session`).
   Give the ancestor's key and say that `skill://legion-architect/references/view.md` now applies to it.
   Dispatch delivers the mention to the architect's role topic.
3. In that comment and wherever you report the link, name all three costs: an open child holds the parent's first phase, holds each later phase start, and stops a phase under way at the next admission pass.
   Tell a root whose branch already carries code to put it in a child (`skill://legion-architect/references/parent.md#an-issue-with-children-has-no-code-of-its-own`).

### Filing a class root

1. File a class root that must take new members with `--label legion`, and state in its spec that it has no code of its own (`skill://legion-architect/references/parent.md#class-roots-and-links`).
2. Do this even when a request asks for an issue holding only a design: say that its new members need a Legion root to run them.
3. If the request says to start nothing yet, move the root to `backlog` at once.

### A member under a root on the backlog

Take these steps for a member filed under a root on the backlog, and when a root's architect tells you its root rests on a backlog ancestor (`skill://legion-architect/references/route.md`).

1. Filing the member moves no root.
   The filing session tells you the member and root, even when the person who parked the root works with that session.
2. Decide whether the root runs under `skill://legion-controller/SKILL.md#free-slots`.
   With no person's request or plan directive naming it, follow the deployment's instructions: where they let no session ask, decide without an ask and leave the root on the backlog; otherwise ask a person as step 3 says.
3. Open one `dispatch ask` per root on the report issue, with options `Run it now` and `Leave it on the backlog`, and a recommendation.
   Follow it (`dispatch follow --ask '<ref>'`); put a later member under the open ask, not a second ask.
4. On `Run it now`, `set_status` the root to `todo` at its `sequence` (`skill://legion-controller/references/session.md#sequence`) and cite the answer in a comment on it.
   On `Leave it on the backlog`, move nothing.
   Reply under the ask with first line `Started dispatch://<ROOT>` or `Left on the backlog dispatch://<ROOT>`.
5. Until the root runs, its member waits.
   File a fix that must run now with no parent and its own approval request; its spec names the class root and why it is not linked.
