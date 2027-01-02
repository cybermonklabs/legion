# Envoy in a subagent

## Reply address and the parent

In an Oh My Pi `task` subagent, use `session_id` from `envoy_whoami` to give your reply address without sending a message.
If it is the parent's address, the parent receives and forwards the reply.
If you send with `envoy_send`, the peer can use `reply_with` instead.
To contact the parent, use `write` to its `agent://` address instead of publishing to its role.
The listener drops a role message whose source holds that role.

## Wait for an event

Do not end your turn to wait for CI or a merge: ending it ends your run and returns your result to the parent before the event comes.

1. **Wait while your task's own work runs.** In an Oh My Pi `task` subagent, call `wait` while a background job or service that your task needs runs.
   An Envoy event that you subscribed to arrives as a message and ends the wait.
   If `wait` returns without the event, call it again while that job or service runs.
   Start no job only to keep `wait` blocking.
2. **Hand the wait back.** `wait` returns at once when no job or service of yours runs and no agent you messaged owes you a reply.
   A Claude Code or Codex subagent gets no Envoy event at all: its host session gets it.
   In either case, return as your result the pull request's URL, the head's `sha`, the event you wait for (a `checks` event for the head, or the close that merges the pull request) and what GitHub showed when you read it.
   Tell the parent to subscribe and then read the pull request once itself.
   In Oh My Pi, unsubscribe before you return: an event that wakes you later gives a result that the parent does not see.
