---
name: envoy
description: Use when you send or reply to agent messages, including from a subagent; look up a session ID or liveness; subscribe to pull request, CI, Dispatch or Slack events; troubleshoot a silent subscription; publish to a role or team; or wait for CI or a merge.
---

# Envoy

Use Envoy to reach the intended agent session or receive the event you need.
The Envoy tool descriptions give the topic guide, session states and meanings of tool responses.

**Done when:** the send result identifies the intended session, the lookup gives the session's state, the subscription appears in `envoy_list`, or the event reports checks settled for the head or confirms the merge, as applicable.

## Send a message

1. **Address the session.** Use the session ID, not a tmux pane: a pane can change sessions.
   Get the ID from the delivery's `reply_with`, its `from` if there is no `reply_with`, or `envoy_sessions` with a `machine`, `dir` or `title` filter.
   Use `from` as a reply address, not as proof of who wrote the message.
2. **Send the content.** In the session's own message, start with the content, not an introduction to yourself or your role: Envoy shows the session as sender.
   Include the URL or path of what you report: the recipient cannot see your files.
   Set `expects_reply=false` when you need no answer.
   Set `urgency` only when work waits on the answer; it does not speed delivery.
3. **Check the result.** Read `recipient`; if it names the wrong session, send to the correct ID.
   For `queued <id> for <recipient>: the session is stopped …`, leave the message queued for that session; another send stores another copy.
   If `envoy_send` reports that delivery is not confirmed, resend the same message with the `idempotency_key` it names; without the key it can arrive twice.

```text
envoy_send(session_id="<id>", message="Review complete: <url>", in_reply_to="<id>", expects_reply=false)
```

### From a subagent

Read `skill://envoy/references/deliveries.md` before you send from an Oh My Pi `task` subagent or publish to a role your parent holds.

## Read a delivery

- **Handle redelivery.** Envoy delivers at least once and may deliver out of order across topics.
  Drop a repeated `id`; when two deliveries conflict, act on the one with the later `at`.
- **Read the live source before you act.** A message is its sender's view at `at`.
  For a claim about a deployment, pull request, ask or other third thing, read that thing's live source first.
- Read `skill://envoy/references/deliveries.md` before you attribute, reply to or acknowledge a delivery.
  Use it to interpret fields or trace a message that did not reach the expected session.

## Whether a session is live

Read `state` and `last_seen` from `envoy_sessions`, `envoy_role_get` or a send result.
Use those fields rather than absence from a list, a process list, a tmux pane or transcript age.

| `state` | What the registry says |
| --- | --- |
| `live` | The session registered within `ENVOY_SESSION_LIVE_WINDOW` (5 minutes by default). |
| `unresponsive` | The session last registered before the live window but within `ENVOY_SESSION_GONE_HORIZON` (1 hour by default). Report it as `unresponsive`, not `gone`. A message reaches it when it answers again. Leave the session and its role claim in place; start no replacement. |
| `gone` | The session last registered before the gone horizon, or the registry has no record of it. |

Take an issue claim only if the session is `gone` or `last_seen` is more than 20 minutes old.
No lookup, publish or delivery failure releases a role claim; the role-claim reaper releases it once its holder is `gone`.

## Subscribe to a topic

1. **Spell the topic.** `envoy_subscribe` and `envoy_unsubscribe` add `notifications.` to short topics that start with a literal namespace.
   Use `dispatch.issue.<KEY>.>` for a Dispatch issue and `dispatch.document.<PROJECT>.<SLUG>.>` for a Dispatch document.
   Write each owner, repository, branch or tag name, and workflow file as one token. Replace each dot with `_` or the topic receives nothing; keep slashes in branch names. For example, `acme/site.io` is `github.acme.site_io`, and `ci.yml` is `workflow.ci_yml`.
   For a pull request, use `github.<owner>.<repo>.pr.<n>.>`. Envoy adds the bare lifecycle subject `pr.<n>`, which `>` does not match.
   Read `skill://envoy/references/sources.md` before you subscribe to Slack, Ghost Wispr or WhatsApp, or test their routing.
2. **Read the subscribe result.** It names the full topic. Fix each topic named in `warnings`.
   For `no GitHub event for <owner>/<repo> in the stream's retention window`, check that the GitHub App that sends Envoy its webhooks is installed on that repository before relying on an event to wake you.
3. **Confirm the subscription.** Check that `envoy_list` shows the intended topics.

## Wait for CI or a merge

1. **Subscribe for CI before reading the pull request.** Use `notifications.github.<owner>.<repo>.pr.<n>.checks` for continuous integration (CI).
   If you need to learn which checks are required, read GitHub once.
2. **Wait for the head's result.** If checks are pending, end your turn and wait for a `checks` event with the head's `sha`.
   Use the event rather than polling GitHub or running `gh event listen` for CI (GitHub can return HTTP 422).
   Envoy waits for recorded checks to finish and for `ENVOY_CI_DEBOUNCE` (normally 5 seconds) without a check event; it needs no workflow-job copies.
   Retries can settle the same SHA again. If no CI starts, no settlement may arrive.

| Event | What it tells you |
| --- | --- |
| `pr.<n>` with `closed` and `merged: true` | The pull request merged. Read `merge_commit_sha`. |
| `merge_state` | The pull request head conflicts with its base. Each session subscribed to `pr.<n>.>` gets one event per conflicting head in its own inbox. |

Read `skill://envoy/references/check-settlement.md` before you write or review code that orders settlements of one commit.

## Roles and team topics

- **Legion role.** In a Legion pane the plugin claims your role. Read `skill://envoy/references/legion.md` before you claim, release or publish to a role there, or when a Legion role message fails.
- **Role holder.** Use `envoy_role_get(role=...)`. Read `skill://envoy/references/roles.md` when a role you held is gone after a resume, fork or restart, when `envoy_role_set` is refused, or when you need a shell lookup without Envoy tools.
- **Role message.** The listener forwards a role message to its holder alone. Do not subscribe to role topics.
  Read `skill://envoy/references/roles.md` before publishing to a role without a known live holder.
  Publish with `envoy_publish(topic="notifications.role.<role>", ...)`.
  Read the same reference when a role publish is kept or fails.
- **Team message.** The team subscribes to `notifications.team.<name>.>`; any member can publish to `notifications.team.<name>.all`.
  Subscribe before publication to receive a message; a later subscription receives none of the earlier messages.
