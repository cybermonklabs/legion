# Envoy in a subagent

## Reply address and the parent

In an Oh My Pi `task` subagent, use `session_id` from `envoy_whoami` to give your reply address without sending a message.
If it is the parent's address, the parent receives and forwards the reply.
If you send with `envoy_send`, the peer can use `reply_with` instead.
To contact the parent, use `write` to its `agent://` address instead of publishing to its role.
The listener drops a role message whose source holds that role.

## Wait for CI or a merge

Do not end your turn to wait for an event: your final reply is your result, and it ends your run before the event comes.
A subscription alone gives Oh My Pi's `wait` nothing to block on: `wait` returns at once unless a background job or service of yours runs or an agent you messaged owes you a reply.
A Claude Code or Codex subagent gets no Envoy event: its host session gets it.

1. **Choose who waits.** Wait yourself only in an Oh My Pi `task` subagent, and only while a background job or service that your task needs runs.
   Otherwise, subscribe to nothing and go to step 3.
2. **Wait yourself.** Subscribe to the topic that step 1 of "Wait for CI or a merge" in `skill://envoy` names, and check it in `envoy_list` before you read GitHub.
   Call `wait`: an event that you subscribed to arrives as a message and ends the wait.
   `wait` also returns on a timeout, on another message, or when a job or service ends: after each return, check whether the event came.
   Until it comes, call `wait` again while that job or service runs, and go to step 3 when none runs.
   Start no job only to keep `wait` blocking.
   When the event comes, unsubscribe from the topics that you added for this wait.
3. **Hand the wait back.** If you subscribed, unsubscribe first: in Oh My Pi, an event that wakes you after you return gives a result that the parent does not see.
   Read GitHub once, then return as your result the pull request's URL, the head's `sha`, the topic and event to wait for, and what GitHub showed.
   For CI, the event is a `checks` event with the head's `sha` on `notifications.github.<owner>.<repo>.pr.<n>.checks`.
   For a merge, it is a `closed` event with `merged: true` on `notifications.github.<owner>.<repo>.pr.<n>`.
   Tell the parent to subscribe to that topic, then read the pull request once itself.
