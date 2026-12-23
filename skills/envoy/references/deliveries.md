# Envoy deliveries

Use this reference if a delivery field is unclear or a message did not reach the expected session.

## Fields of a rendered delivery

| Field | Meaning or action |
| --- | --- |
| `id` | Pass it as `in_reply_to` when you reply, so the recipient can match the answer to its question. |
| `from` | The sender's self-asserted ID, with its session title in parentheses when it sent one. Use it to attribute the delivery, not as proof of authorship. For a session reply without `reply_with`, use the ID in `from`. |
| `at` | When the accepting server took the delivery, by that server's clock. That is the Envoy listener for a session message or webhook and the Dispatch server for a Dispatch event. A late delivery carries an old `at`. |
| `delivered` | When this session took in the delivery, by this machine's clock. The Oh My Pi host adds `delivered` and any applicable `waited` and `clocks` lines in each model request. |
| `waited` | The gap is `delivered - at`, minus the reported offset from the Envoy listener's clock, including for Dispatch. The host shows `waited` if the result is at least 15 minutes. |
| `clocks` | Reports this machine's offset from the Envoy listener's clock when it is at least 15 minutes in either direction. If the adjusted gap is at least 15 minutes negative, the line reports that too, with or without an offset. |
| `urgency` | `low`, `med`, `high` or `blocking`, for the reader. It changes nothing about delivery. |
| `expects_reply` | `false`: leave it without a reply or acknowledgment. `optional`: a reply is welcome; nothing waits on it. `required`: the sender waits on your answer. |
| `re` | The delivery this one answers. On a Dispatch frame it names the ask or message. `dispatch.question` holds the start of an ask's text; use `dispatch read` for the whole text. |
| `supersedes` | The earlier delivery that this one replaces. Act on this one instead. |
| `reply_with` | Use this rendered call to answer the sender. On a Dispatch frame, run the `command:` line with your text in place of `...`. Absent under `expects_reply: false`. |
| `reply_role` | A rendered `envoy_publish` to the sender's role, if the sender holds one. It addresses the role, not the session. Absent under `expects_reply: false`. |
| `note` | The payload names another session. Do not use the ID in the payload as the reply address. |
| `unrecognised` | Names what failed when the payload failed validation or came from an unknown source. |

## From a subagent

See **From a subagent** in `skill://envoy` for reply addresses and messages to the parent.
A subagent's publish reaches its parent on a topic the parent follows.

## Who receives a message

- **Session delivery.** A session's durable consumer reads each retained message once, regardless of sender. The consumer reads the session's inbox and topics it follows with `envoy_subscribe`. Rendered deliveries can still repeat.
  Your publish reaches you on a topic you follow.
  A session that returns within 72 hours of publication receives a message published while it was away.
- **Role delivery.** The listener keeps a role message on the live holder's inbox and forwards it only to that holder.
  It drops the message if that holder is also the source session.
- **Send and publish results.** Neither confirms that a session read the message.
- **Listener API errors.** A `/v1` error is JSON. When a field is at fault, `expected` names it.
