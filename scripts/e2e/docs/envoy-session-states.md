# envoy-session-states.sh

- `envoy-session-states.sh`

  a session is live, unresponsive or gone by its registration record's age alone, run in a Legion pod against a listener and a NATS of its own and real sessions of both plugin hosts
  — Oh My Pi on this checkout's `@sjawhar/pi-envoy` and Claude Code on its `packages/claude-envoy`:
  a `SIGSTOP`ped session reads `unresponsive` with its own `last_seen`, is left out of the default list and answered the old `no live session` 404, is listed by `include=unresponsive`, and is read the same by a second listener and across a restart, `SIGCONT` returning it to `live`;
  two stalled sessions keep their role claim and their issue claim across a three-minute bus outage;
  a send to a stalled self-subscribed session is accepted `recipient_state: unresponsive` and a send to a stalled session that receives on a serving port is refused `404` naming that state, while a stored mention and message each reach the session once when it answers again, with nothing on `notifications.envoy.exceptions.*`;
  a role publish to that stalled holder is kept `202` with `kept_reason: holder_lapsed` naming it, and the registration that makes the holder live again hands it to the session once, which the check waits up to a minute for after the stored mention and message have reached the session, keeping no margin for the five-minute sweep to stand in for that handover;
  five lookups, a publish, a direct NATS publish and a reaper pass leave `envoy_roles` holder and `claimed_at` untouched, each lookup answers `holder_lapsed` with `claim_released: false`, the publish is kept `202` with `kept_reason: holder_lapsed`, and only a soft claim takes the role;
  a person's comment on an issue that is routed to a role reaches the role's holder once, and one written while the holder is stalled is kept and reaches it once after `SIGCONT`, with the role claim untouched and no error about it in Dispatch's log;
  another agent's `dispatch claim` and release are refused naming the state and since when, which `dispatch read --issue` prints with the takeable time;
  a `SIGKILL`ed session is `unresponsive` until a 90-second gone horizon and then `gone`, the latency measured and printed, its role claim released only then, while `/clear` and `new_session` leave the id each replaces `gone` at once and `claude --resume` gets its topics back;
  both hosts show their model the peer's state and `last_seen`;
  and a listener of the run's own raising `ENVOY_SESSION_MAX_AGE` to 2 h reaches both running listeners' `/healthz`, a session stalled seven minutes after that raise reading `unresponsive` where the 5 minutes of a bucket an older listener created would already have dropped its key, and the rollback reaching both the same way.
  NATS asks every service and session of the run for a login ([`lib/nats-login.sh`](./lib/nats-login.md#libnats-loginsh)).
  A run that starts Dispatch starts Envoy's role service too, and Dispatch asks listener A for sessions over NATS.
  Dispatch reads a session as live for 5 minutes after its last registration and as gone after 1 hour, whatever windows the listeners have.
  So a check that needs Dispatch to read a stalled holder `unresponsive` waits up to 6 minutes for it.
  Legion pod only

- `envoy-session-states.sh --checks unchanged-heartbeats`

  one check of the script above, which a run without `--checks` makes too: a session that changes nothing keeps its heartbeats on the unchanged path, and takes the full path only when the listener's trust in its kept registration ends.
  A session of each host is started, given no turn, and held through a 16-minute window in which the run starts, stops and changes nothing.
  A listener trusts a kept registration for 10 to 15 minutes from the session's last full registration, so that trust ends inside the window for both sessions.
  A watcher of the session's key in the buckets `envoy_sessions`, `envoy_interests` and `envoy_known_sessions`, started before the window's first read, sees each write that a bucket stored, and none that it refused.
  Each session must take a full registration in the window, and can take a second one, since its trust can already be some minutes old when the window starts.
  Listener A's counter `envoy_listener_registrations_total` has no session label, so the check tells a session's full registration by the write of its known record, which a full registration makes once the trust has ended.
  Each such write must come 10 to 15 minutes after the one before it, plus at most 15 seconds for the heartbeat that takes the full path.
  A session's interest row may not be written more often than its known record.
  Neither record may be written more often than the counter's `{path="full"}` rose, and `{path="full"}` may not rise by more than the number of writes of the two known records.
  The known record's writes count until the watcher stops, a moment after the end read, since the counter rises before a full registration writes that record.
  The counter's `{path="unchanged"}` must rise by at least 290, which is 145 for each session.
  The two sessions' entry writes in `envoy_sessions` may together pass the rise of both paths by at most four, one heartbeat of each session at each of the window's two reads.
  An unchanged registration is one compare-and-swap of the session's entry, so each session must also have at least 145 entry writes after the writes that may be something else are taken off.
  Those are the two sessions' total less the rise of `{path="unchanged"}`, plus two, and never fewer than 0: the two are the other session's heartbeats that the rise can hold and the watcher not see inside the window, one at each read.
  Each session's `last_seen` at the end read must be at most 15 seconds old.
  The check's last line says for each full registration how long it came after the previous write of its session's known record.
  Both reads, the watcher's lines and their tally are kept as JSON under the evidence directory's `answers/`.
  Legion pod only
