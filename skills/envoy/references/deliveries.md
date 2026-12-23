# Envoy deliveries

Read this before you attribute, reply to or acknowledge a delivery, or when you need to interpret its fields or trace a message that did not reach the expected session.
Also read it before sending from an Oh My Pi `task` subagent or publishing to a role your parent holds.

## Fields of a rendered delivery

| Field | Meaning or action |
| --- | --- |
| `id` | Pass it as `in_reply_to` when you reply, so the recipient can match the answer to its question. |
| `from` | The sender's self-asserted ID, with its session title in parentheses when it sent one. Use it to attribute and reply, not as proof of who wrote the message. |
| `at` | When the accepting server took the delivery, by that server's clock. That is the Envoy listener for a session message or webhook and the Dispatch server for a Dispatch event. A late delivery carries an old `at`. |
| `delivered` | When this session took in the delivery, by this machine's clock. The Oh My Pi host adds `delivered` and any applicable `waited` and `clocks` lines in each model request. |
| `waited` | How long the delivery waited. Present when `delivered` is at least 15 minutes after `at`, after subtracting any difference `clocks` reports. An old `at` on a late delivery means it waited, not that a clock is wrong. |
| `clocks` | Which way and by how much this machine's clock differs from the Envoy listener's, when it is at least 15 minutes ahead or behind. |
| `urgency` | `low`, `med`, `high` or `blocking`, for the reader. It changes nothing about delivery. |
| `expects_reply` | `false`: leave it without a reply or acknowledgment. `optional`: a reply is welcome; nothing waits on it. `required`: the sender waits on your answer. |
| `re` | The delivery this one answers. On a Dispatch frame it names the ask or message. `dispatch.question` holds the start of an ask's text; use `dispatch read` for the whole text. |
| `supersedes` | The earlier delivery that this one replaces. Act on this one instead. |
| `reply_with` | Use this rendered call to answer the sender. On a Dispatch frame, run the `command:` line with your text in place of `...`. Absent under `expects_reply: false`. |
| `reply_role` | The role-publish reply, when the sender holds a role. Absent under `expects_reply: false`. |
| `note` | The payload names another session. Reply to `from`; do not send to the ID in the payload. |
| `unrecognised` | Names what failed when the payload failed validation or came from an unknown source. |

## From a subagent

- Get the reply address from the `session_id` in `envoy_whoami`, or send with `envoy_send` and let the peer use the delivery's `reply_with`.
  If `envoy_whoami` gives the parent's address, the parent still receives and forwards the reply.
- Use `write` to the parent's `agent://` address when the parent holds the role you would publish to.
  A publish to that role reaches nobody: the listener drops a role message whose holder is its source.

## Who receives a message

- **Session delivery.** A session uses its own durable consumer to read each message the stream keeps for it once, on its inbox or a topic it follows with `envoy_subscribe`, whoever sent it.
  Your publish reaches you on a topic you follow. A subagent's publish reaches its parent on a topic the parent follows.
  A message published while a session was away reaches it on its return, within 72 hours.
- **Role delivery.** The listener keeps a role message on the live holder's inbox and forwards it only to that holder.
  It drops the message if that holder is also the source session.
- **Send and publish results.** Neither confirms that a session read the message.
- **Listener API errors.** A `/v1` error is JSON. When a field is at fault, `expected` names it.
