# Pi Envoy Extension

`@sjawhar/pi-envoy` is the Oh My Pi extension for Envoy messaging and the `dispatch` command,
the plugin every session loads. It shares the Envoy HTTP client, tool contract, envelope parsing,
and subject helpers with the other Legion adapters while keeping OMP's direct NATS subscriptions
and Pi delivery local (an inbound message reaches an in-flight turn at its next step instead of
waiting for it to end). The Legion lifecycle — the entry a Legion pane boots a root architect, a
phase worker or the controller with — is the separate plugin `@sjawhar/pi-legion` (`packages/pi-legion`), installed
beside this one in a Legion deployment; it reaches this plugin through the in-process interface
described in `packages/pi-shared/src/interface.ts`.

A topic subscription is an interest registered with the listener, which filters the session's own
durable consumer on it; the session's NATS connection holds one subject, the relay the listener
serves that consumer on. A role claim is
different: the listener arbitrates the core-NATS role lane for the current live holder, then
forwards the message with its original role topic to the holder's direct agent subject.
`envoy_unsubscribe` manages only normal topic subscriptions; it does not relinquish a held role,
and it keeps open, listing them as kept, the subscriptions another plugin holds for that role.
The stream captures every agent subject, so it stores each forward there, and the holder's own
consumer delivers it once — also after a restart or a dropped connection (below). No session
answers a receipt: a message sent through the listener's `POST /v1/messages/publish` waits only
for the stream's acknowledgement that it stored the forward, and answers the sender with an error
once four seconds pass without one. A role message no live holder can take is kept for one
hour: the next session to hold the role live in that hour is handed it once, and the publish
answers 202 with `kept_until`, the end of that hour. If no session takes it, the listener drops
it and sends a dead letter, an Envoy card that names it, to the session the publish named as its
source, unless it drops it more than an hour late. A `notifications.team.<name>` topic is stored
like any other followed topic. The listener refuses, by name, a publish to any other
`notifications.` topic that the stream does not capture, because no session would ever be
delivered it.

This extension claims the role for the session the host has open, and every automatic claim but
the launch role's (below) is soft: it names the session it continues, which is a fork's or
branch's parent, or the session this process last held the role under. The listener moves the
role off that predecessor only when the predecessor has no live registration, when its live
registration carries this extension instance's own client instance id, or when either side
carries no instance id. A predecessor another process still runs keeps the role, and the claim
is refused naming that holder. A claim
of a role already held under this session's own id is decided on the standing claim rather than
on the registration: the listener grants it to the process that claim names, grants it once
nobody renewed the claim inside its live window, and otherwise refuses it naming this very
session. A session refused a role another live session holds keeps running and stays registered,
without the role: it does not claim again at each heartbeat, and it takes the role on its next
session event once the holder is gone. A refusal naming this session's own id is never recorded
as one of those, since it is that other process's standing claim, which the listener grants the
moment that process stops renewing it: nothing is said, and the next heartbeat claims again.
Each healthy heartbeat also re-asserts a role this session already holds, and confirms it only
when the lookup names this session and this process and reports no hand-back; a re-assertion the listener refuses naming
this session's own id is that same standing claim, so the role stays held here, nothing is
recorded, nothing is said, and the next heartbeat asks again, while a refusal naming a different
session ends the role here. A lookup that answers `handed_back` is a role this process does not
hold, however exactly it names this session and this process: a client built before a release
stated its process hands a role's lane topic back under this session id without being able to
free the claim, and the listener marks the claim rather than freeing it, after which no
registration renews it. The pass that reads the mark claims the role again at once, and that
grant writes a fresh record with no mark, so a hold marked this way is back before the role
claim reaper could free it. Each extension instance mints its client instance id when it starts
and sends it on every registration, on every claim and release, and on the deregistration at
shutdown, where the listener removes the registration only while it carries the same id or none.
A registration also renews every role claim this session holds that names this same instance,
whatever topics it carries and unless the listener has marked that claim handed back;
a release frees only the claims naming it, so a second process that resumed
this session's id neither ends this one's role nor outlasts it. A hand-back the listener could
not make — a release its own holder's renewal beat under each of its three conditional deletes,
which fails the route rather than reporting a release it did not make — is sent again by the
next heartbeat, so the role is not left standing while this process's registrations renew its
claim. The transcript's `envoy-role-claim` entry names the session claimed for and this process
too: a release another process wrote on the same transcript ends no role here, and a claim
another process wrote is pressed only while this process holds none. The shared role state
behind all of this, its two serial queues and the handle each queued task acts through are
`src/registration-state.ts`, beside the extension's other `src/` modules. It builds the queues
from the generic serial queue of `src/task-queue.ts`, which holds each task's deadline timer. A
queued task acts through a handle that refuses every step past the task's deadline, or once its
session is no longer the open session.

A session pod's launch names the role its session holds in `ENVOY_SESSION_ROLE`, and that
session in `ENVOY_SESSION_ROLE_SESSION`: the id the pod starts the agent with (`omp
--session-id`). The deployment repository's sessions workload sets both. Unless the named
session's newest record is its own move to another role, made while it ran under that role, every
pass that registers the session — its start, each session event and each heartbeat — claims that
role for it outright, last-claim-wins, under the session's own credential, which the listener holds
to that very session. Any other record does not outrank the launch: a session moved into a pod
(`theorem-session launch --move ... --role <role>`) whose transcript's newest record names another
role, or a release, claims the launch's role, and so does a fork launched into the role whose
copied branch records its parent's move. A holder that is another session is stale or wrong, such
as an evicted pod's session the registry still lists as live for some minutes, so the role comes
back to the live session at its next registration. The claim writes its transcript record once: a
later claim the newest record already names writes none. A move the model makes with
`envoy_role_set` is a record of its own, which names the session and the launch's role
(`launch_role`), and no pass undoes it: a restart, or a relaunch of the same session under the
same role, keeps it. A record another process wrote on the same transcript leaves this process's
own move standing. Without the variables no pass claims a role the session's records do not name.

The role is that one session's alone, and each pass compares the session open then. Nothing
takes the variables out of the environment, so every process the agent starts in the pod gets
them, such as an `omp -p` review, whether it was started from the shell's environment or by a
`Bun.spawn` that names no `env`; so does an ACP host's other session, another extension instance
of the same process. Each of those is another session id, as is an id a `/new`, a `/fork` or a
tree branch mints, and none of them claims the role by any path: not at a registration, not from
the record of the claim a fork's or a branch's transcript copies, and not through `envoy_role_set`
or the Legion plugin's claim, which refuse it. A session the process moves to from the named one
hands the role back, and a resume of the named session claims it again. (A `task` subagent's
instance registers nothing at all, so it never claims a role.) A launch that names the role and
no session, or an empty one, names no holder, and no session claims it; an empty role names no
role. The first time a session the process decides for is refused the role, the process logs one
line, once for the process: `envoy: ENVOY_SESSION_ROLE <role> belongs to session <id or "none">;
this session <id> claims nothing`. Each refused session also shows the person one notice on
screen: `envoy: role <role> stays with the pod's session <id>; messages to the role are not
delivered here. /resume <id> takes it back`, or, when the launch names no session, `envoy: role
<role> is the pod's, but the pod names no session for it, so no session claims it; messages to
the role are not delivered here`. A role name given to `envoy_role_set` or the Legion claim is read
with the white space Go's `strings.TrimSpace` takes trimmed from both ends, as the listener reads
it (U+0085 included), so a padded name is the same role.

So a `/new`, a `/fork` or a tree branch in a pod moves the person off the role: its messages are
not delivered to the new session. The process hands the role back when it leaves the named
session, so nobody holds it until the named session runs again. The listener keeps a message sent
to a role nobody holds for an hour, unless its sender set `keep: false`, and hands it to the next
session that claims the role, so `/resume <id>` of the named session within that hour still gets
them: that session's own record of the claim is acted on, and it claims the role again.

A deployment can name, for each role, topics its holder follows while it holds the role:
`ENVOY_ROLE_TOPICS`, a JSON object from role name to a list of topics, which a pod's launch sets
as it sets `ENVOY_SESSION_ROLE`. For example, every message posted in a private Slack channel,
mention or not, for the session holding an alert owner's role:

```sh
ENVOY_ROLE_TOPICS='{"ops-owner": ["notifications.slack.*.C0ALERTS.message"]}'
```

Each time a hold of a named role lands in this process, however it was taken (the launch's role,
`envoy_role_set`, the Legion plugin's claim, a hold restored after a hand-back), the session
follows that role's topics and registers them at once, so its consumer is filtered on them from
the claim on rather than from the next heartbeat. A subject can be wanted twice, by the role and
by the session itself (a topic it followed with `envoy_subscribe`, or one its transcript
remembers), and it stays followed while either wants it. When the role ends, the subjects only
the role wanted are closed, each exactly, and taken out of the listener's registry, as a plugin's
role notices are; the session's own stay followed, the base of a `>` topic included. So a
relaunched session follows them again as soon as it takes the role, a new session that claims it
follows them too, and a session holding any other role follows none of them, though every pod
carries the same variable. `envoy_unsubscribe` of a subject the held role wants keeps it, saying
it lasts while the session holds the role, and drops only the session's own want of it;
`envoy_subscribe` of one makes it the session's own too, so the role's end leaves it.
`envoy_role_set` says which it now follows. They are not one plugin's: a move to another role
with `envoy_role_set` closes them and follows the new role's. A topic an edge listener refuses
leaves the role's and is not followed again for it until the role ends.

A process that ends closes nothing, so the listener's row still holds the role's topics when that
session id resumes. The resumed session follows as its own only what its transcript remembers as
its own. The topics of the role it wants (its launch's role, its transcript's, else the role lane
its own row holds) it opens before its first registration, so the follow stamps the transcript
restored carry over and a post the stream kept while it was down is shown, but only where the
listener names this session or nobody as the role's holder: where another session holds the role,
the backlog on its topics is that session's, and nothing opens. A read that fails, and a 404 that
names a lapsed holder which is another session, open nothing for the same reason; the claim opens
them where it lands, so what the stream kept meanwhile is lost to this session rather than read by
two. A claim refused naming this same
session id (another process's claim, standing until its live window ends) keeps them open, so a
post sent meanwhile is shown once the claim lands; a claim refused naming another holder closes
them. Once after a resume, the pass reads the session's row and takes out every role topic nothing
follows, reading again on a later pass if the read fails. A resumed Legion controller, which
unregisters every GitHub topic and every Slack channel's mention topic an earlier session registered
and its transcript does not remember as its own, keeps the role's by the same rule.

A role name is read as the listener reads a claim's. If both spellings of a role are configured,
their topics are combined. Each topic must be one the notification stream stores and no subject
private to one session, no longer than the listener's 4,032 bytes, with a wildcard only as a whole
token and `>` only as the last one, a rule stricter than the listener's own. A value that is not
such an object, a repeated role name after trimming whitespace, or a topic refused this way refuses
the whole variable: no role follows any topic of it, the plugin logs `envoy: ENVOY_ROLE_TOPICS is
refused, so no role follows a topic it names: <why>`, and each session start says the same. Unset,
no role follows anything.

`envoy_list()` shows the union of the local subscriptions and the listener's persisted interest
registry. Each reported interest identifies whether it is `live`, `registry`, or `both`, so
temporary registration drift does not hide the extension's actual delivery state.

## Inbound delivery

Pi renders every Envoy envelope through the shared `@legion/envoy-client/delivery` renderer. The
result is one TOON block with recognized routing and delivery fields such as `to`, `from`, `at`,
`id`, and `summary`; a structured `payload` appears once as `message`. Invalid JSON is represented
as a safe `unrecognised` value rather than exposed as raw bytes.

A collapsed card shows its first 12 lines and, when the words its sender wrote sit past them, the
line that holds them: an Envoy message's `message`, or its `summary` when it carries no message,
and a Dispatch message's `body` (`readInboundCard` in `@legion/envoy-client/inbound-card`). Ctrl+O
shows the rest. Every card the session displays also reaches Dispatch's live view of the session,
on the agent stream (`@legion/pi-shared/agent-stream`), as a user message that says who sent it
and holds those words, with the card's `note` and `body_note` under them; a card with no such
words, such as a Dispatch notification, an empty message or one of the plugin's own notices, shows
there whole and verbatim. A card that delivers a Dispatch message to the session names that
message in its `details` (`dispatchMessageId`), whoever wrote it: a person, another session or an
issue. The stream carries such a card in the shape Claude Code and Codex publish theirs: a user
message tagged with that message (`dispatchMessageId`) that names who wrote it (`sender`), whose
first text part is the heading `Envoy message from <sender>:`, its second the message's body, then
each of the card's notes as a part of its own and a placeholder for each picture. The body is the
stored body, or, where the card's event carried it in part and the session could not read it
whole, the part the event carried, with the card's `body_note` after it. The live view checks the
body part against its stored copy and draws the message where the session took it, under its
author; a card whose words it cannot check that way is drawn there under its sender. The agent's
copy of a person's `!command` report names its message too and stays out of the stream, since the
report's own frame already places that message.

`envoy_inbox` returns the 50 most recent delivered envelopes as metadata (`event_id`, `at`, `from`,
and `summary`) for recovery after an interrupt. `envoy_role_get` returns the current holder and
last-seen timestamp for a role. `envoy_subscribe` reports listener warnings in both its text and
details result, including subscriptions whose stream currently has no matching event.
`envoy_role_set` does the same with the listener's warnings about the claim, one
`Listener warning:` line each, such as a handover of the replaced session it did not make. Every
role claim the plugin makes, the tool's, a pass's, a heartbeat's or the Legion plugin's, logs
each warning of a claim that landed at warn level with the role and the session.

The session's messages come from a durable consumer the listener keeps for it on Envoy's
notification stream and relays on `notifications.envoy.deliver.<session id>`, which
the session subscribes before it registers: its own agent subject, the stored copies of role
messages to a role it holds, and every followed topic, in stream order.
No session receives from any other NATS subscription.
The session answers each frame `received` as it decodes.
It answers `done` after writing the card or turn to the session file (`message_end`).
It also answers `done` when it deliberately skips the frame.
It answers `nak` when the host leaves the frame unwritten and unsettled.
After a stop or disconnect, frames without `done` return for up to 72 hours.
A frame published while the session is stopped or disconnected also waits for replay.
Each frame is shown once unless the session skips it.
A `notifications.team.<name>` topic is stored and delivered like any other followed topic.
`sessionRelays` in `packages/envoy/cmd/listener/session_relay.go` implements the listener's side for every host.

A message published while the session's NATS connection was down, or while the session was not
running, waits in that consumer: nothing has to be fetched back. It is shown once when the
session returns, as a card whose last line says it was published while the connection was down.
The session pings NATS every 10 seconds
and drops a connection that leaves two pings unanswered, so a connection that stops answering
without closing is left within 30 seconds and redialed, and the listener restarts the relay at
the consumer's ack floor. A targeted Dispatch
delivery shown this way (BTW, Aside, Steer, a person's Send) is shown as that card only and
runs nothing. If the relay already received a side question but closed before it could start,
the original session posts one refusal instead. That question does not return as a card.
When Dispatch stored no try of a side question's answer or of a command's outcome in a direct post,
the session gets a notice with its text and the command that sends it again; the notice starts no
turn. For a message on an issue only the log says so.
What the consumer does not hold: anything older than 72 hours, anything published
before the session followed the topic, and anything published before the session first
registered. A message the session
fails to show three times is replaced by one card naming it and saying how to read it. The
session file keeps what it was shown (the delivery ledger), and a frame the ledger already holds
is dropped, so a restart at the consumer's ack floor shows nothing again (up to 20,000 messages
shown in 72 hours); a crash between
showing a message and recording it can show it twice, never lose it. A registration the listener
can give no consumer is refused by name, and the session says once that Envoy inbound is
unavailable and asks again at every heartbeat. When a registration is accepted after that, the
session says once that Envoy inbound is restored and that what the stream stored meanwhile
arrives now. A registration the listener answers with the bus-outage 503 (its message bus did not
answer) is held for two minutes from the first such answer, also where its retry got no answer or
a 5xx that names no reason; after that the session is told once that its registration is not
recorded for certain, since the retry may have landed, and, when one is accepted, that the
listener recorded one. A retry the listener refuses with a reason, such as `consumer_limit`, is
told at once as Envoy inbound unavailable. A refusal or a lost relay subject after that
notice is told once more, as Envoy inbound unavailable, and the accepted registration after it
says that Envoy inbound is restored. An edge listener's 503 `repositories_unknown` (it could not
read the repositories of the session's projects) is told at once as Envoy GitHub topics withheld:
the listener withholds the messages of the session's GitHub topics. If the listener already held
the session's registration, it kept that registration and the session's consumer, so the session
receives its other messages; if it held none, the session receives nothing until a registration
is accepted. The notice, the pane note and the log line say both. The accepted registration after
it says that the listener follows those topics again. A refusal or a lost relay subject after that
notice is told once more, as Envoy inbound unavailable. At the session's start the first NATS
dial can fail: the start warns in the pane that the session is not registered and keeps trying in
the background, but the session is told that Envoy inbound is unavailable only when no
registration is accepted within two minutes. The log does not wait: the first registration that
finds no relay subject
writes a warning at once, `envoy: a registration found that this session holds no relay subject`,
with why the relay subject could not be opened, and a later one of the same outage writes no
second one. A session whose stop has begun registers nothing, and is told neither that
Envoy inbound is unavailable nor that it is restored.

## A person's message from Dispatch

A person's Send or Aside becomes the session's own user turn only through `acceptUserTurn`
(`@legion/pi-shared/accept-user-turn`), which claude-envoy runs too. Only Dispatch's 200 to the
accept makes a turn, and the turn runs the stored body that answer carries, never the frame's own
text. Other messages stay cards unless the recipient check stops an accept for a command
candidate. The attempt record keys on the attempt a frame names. A client on the bus that
reads the `message.created` event and names that attempt first can prevent the person's turn.

A post of the session's direct conversation can also be a comment, in a `comment.created` frame that names the session in `direct_session_id`, or that names no issue and no document.
It is taken the same way, at `PUT /api/v2/comments/{id}/deliveries/{attempt}/state`.
While a Dispatch process without that route answers, the take is sent again after about 1, 2 and 4 s, and then the post arrives as a card.
Every other comment stays a card.

If Pi closes the relay before handing an accepted plain Send or Aside to the host, it replies
from the original session. The message can still appear as a card when that session resumes,
without a second accept.

If a confirmed `!` loses its relay and returns before 60 seconds from confirmation on the host
clock, Pi runs it once. Waiting for an earlier shell does not block cards or turns. If it has
not returned at the deadline and Pi is still running, the original session replies that the
command did not run. A later return does not run it. It posts that reply only if Dispatch did not
store it before, so a reply that waits for the return brings the session no notice.

When the relay closes before a confirmed `/` reaches the host, the original session replies
that it did not run, without waiting for the host or redelivery. If Dispatch confirms the `/`
after the relay closes, Pi replies as soon as the accept succeeds. Pi still refuses a command
on return if the recipient check stopped its first accept POST. When a `!` accept answers after
the host has left, Pi replies that it did not run and never runs it on return. A host without
`sendUserInput` treats `!` lines as ordinary text and still refuses slash commands.

If Pi stops during or after shell launch without delivering a result, it does not run the
command again on return. The Dispatch reply says the result is unknown. If Dispatch already
stored a reply, that reply stands. A reply still in flight across a session switch can finish
before Pi settles the returned frame. The agent does not receive the raw line of a command
Pi handles as a command on return.

The live view tags the person's message with its Dispatch id, read from the injected-user-turn
record (`matchInjectedUserTurn` in `@legion/pi-shared/injected-user-turns`), and Dispatch's page
shows an untagged turn twice: once from the stream and once as the message Dispatch stored. A
turn goes untagged when the record misses it: a typed turn the host starts under a new session
id, and, on a host without `sendUserInput`, where the record finds a turn by its text until the
run ends, a Send the host runs as a turn of its own after the run's `agent_end` and a prompt
template or file command, whose stream carries the expanded text. A turn read back from the
transcript (below) is tagged by the tag the host wrote on it, where the transcript records that
the session handled that Dispatch message; a `!command` report, which the host never writes as a
turn, is not read back, and the page shows the person's line and the session's reply from
Dispatch's store instead.

## Stop a turn from Dispatch

Select **Stop** in the live view to end the running turn without closing Oh My Pi or changing
sessions. The request names that turn, so a late request cannot stop the next one. Dispatch
confirms the stop when the turn ends. A build that does not let the plugin abort a turn reports
that Stop is unavailable.

On a host with `ctx.withdrawQueued`, Stop first withdraws that session's pending Dispatch Sends
and Asides, then aborts the turn without awaiting anything between those steps.
This includes accepted inputs whose pictures are still loading or whose ordered handoff has not
started.
A Send or Aside whose accept Dispatch has not yet answered when Stop arrives is withdrawn once
Dispatch accepts it. The turn is aborted at once, and the stopped answer waits for the accept,
within the accept's own time limit, and names the message. If Dispatch refuses the accept, the
message is not withdrawn and the answer does not name it. If the abort throws, the message is not
withdrawn either and runs as the next turn. The live view shows the turn's end at once, and a run
that starts during that wait is a turn of its own, with its own Stop.
The stopped answer names each withdrawn message once, and Dispatch shows it as **Not run**.
Cards and inputs the host already wrote or sent to the model stay untouched.
Once the abort call returns successfully, the plugin records the withdrawn frames as finished,
so they do not return as cards, and writes a private `envoy-stop-withdrawn` transcript entry with
the turn id, message ids and time: one for what it withdrew at once, and one for each message
whose accept was answered after it. No such entry reaches the model or a card.
If abort throws synchronously, the frames are released for redelivery without either record,
as after Escape. Their canceled preparation cannot later hand them to the host.
A stopped answer can arrive through Dispatch's late-answer window, with or without withdrawals:
the initial five-second deadline plus sixty seconds, so a turn whose abort outlasts the five
seconds still reports that it stopped. Past that cutoff the reply expires, and its warning names
each withdrawn message id, since those messages neither run nor show as **Not run**.
Neither path waits on the promise returned by abort.

These hosts reserve at most 100 pending model inputs before accepting them from Dispatch.
At the bound, a new input gets a delivery error asking the person to resend later, without being
accepted or queued.
Writing, withdrawing or refusing an input frees its slot.
Shell commands and cards use no slot.
Before exempting a shell-looking frame, the plugin reads the message from Dispatch.
Direct-message bodies cannot be edited, so that stored classification stays valid through
acceptance; the frame's text alone never exempts model input from the bound.
You can send a new message immediately after Stop, even while a withdrawn picture load finishes.

On a host without the withdrawal operation, Stop only aborts, as before.
Its queued Send can start another turn, and its queued follow-up waits for the next turn.

## The live view after a restart

The live view's replay is the session's answer from a ring of its newest messages held in the
process (`AgentStreamPublisher` in `@legion/pi-shared/agent-stream`). A process that takes up a
session whose transcript already holds turns (a pod's restart and `omp --continue`, a
`--resume`, a `/resume`, a fork) fills that ring from the session's live context when it takes
the session up (`restoreLocalSessionState`): the branch from the latest compaction's first kept
entry on, or from the compaction itself where that entry does not stand before it on the branch,
with no body before the cut read. A `/clear` (a `reset_boundary` entry) after that compaction, or
on a branch with none, cuts it instead, and the ring is filled from the turns after the `/clear`
(`liveContext` in `@legion/pi-shared/delivery-pictures`). It keeps to the ring's bounds: the
newest 200 messages it carries, and 512 KiB for the replay's `frames` array, which the reply's
envelope adds a few bytes to. So a person who opens the session after a restart sees the turns
after that cut, within those bounds. Oh My Pi's terminal draws a resumed session from the same
compaction cut by default (`display.collapseCompacted`), but where the cut left the first kept
turn partial and a later user turn starts before the compaction, it hides that partial turn; the
replay does not trim it. The process before the restart may have replayed more: its ring kept the
turns from before a compaction it ran. A session that starts fresh has no turns to read back.

Each message the ring keeps from the transcript is a copy, made as Oh My Pi copies a message for
`message_end`, because Oh My Pi rewrites its own objects in place: a prune pass blanks a stale tool
result's content with a placeholder (`blankToolResult`), such as `[Superseded by a newer read of
this file]` or `[Uneventful result elided]`. So a restored tool result the session prunes after it
is taken up keeps its output in the replay, as a result this process recorded does. A result
pruned before the restart shows the placeholder: the prune is recorded in the transcript, and Oh
My Pi blanks the result as it loads the session, before the ring can copy it, where the process
before the restart still showed the output. The ring keys a card that names no id, such as one of
the plugin's own notices, by what it says, since Oh My Pi hands `message_end` a copy of the
message `message_start` was handed.

Each message keeps one time (`at`) in the live view, a replay, a page of earlier turns and after a
restart: its place in the order the session's journal holds it, which is its own stamp or a
millisecond after the message before it, whichever is later. A viewer that orders messages by that
time alone therefore draws them in journal order, messages the session wrote in one millisecond
included. A message the live view shows before the journal holds it, such as an answer as it
streams, moves to that place once the journal holds it.

On a host whose `sessionReducerReads` is 1 or more, the extension declares its historical readers synchronously at factory load.
On any other host it registers no reducer, also where `registerSessionReducer` is offered: one registered reducer would tell the host that the extension's hooks can take a session read from its newest compaction on, and the host has not said that its own readers can.
The first copy registers each reducer id once per process and shares its registered object through interface version 13 in `@legion/pi-shared`.
Later factory bindings and same-interface plugin copies, including independent bundles, hand the host that object instead of registering their own, add no carry rule, and read through those canonical objects on their own session managers.
The host registers the object again for a later binding of its owner, and joins it for a copy at another path where the host has the join, so their hooks read from the newest compaction on as the first copy's do.
An older host refuses a copy at another path with its ownership error; the copy catches only that refusal and declares nothing.
The first owner's module hashes and the host's reducer digest rules stay in force.
A copy that finds another interface version declares nothing, leaving the first publisher and the existing warn-once behavior intact.
The copy that registered the reducers also declares that a compaction's resume record keeps no entry of any Envoy entry kind (carry rule `none`): on a host that takes the reducers every reader of those kinds reads one, whose state the record keeps, and on any other host with carry rules the plugin keeps full-history admission.
Version-12 objects may lack the reducer contract; a version-12/version-13 pair is refused before a worker claims or exposes the `legion` tool.
A copy at another path on an older host is not marked reducer-backed: the host still admits full history before hooks of an extension that registered no reducer, and unrelated extensions still cannot take a reducer id.
Each reads its own derived state and the loaded tail through `readReducer`, not a transcript rebuilt from picked entries.
Path reducers exclude abandoned branches; file reducers retain their file-wide behavior.
Handled attempts, command receipts, replay topics and sparse consumer follows have no new expiry.
Handled-attempt keys and command receipts keep a 72-hour storage window.
So do the Dispatch messages that a host record (`envoy-host-record`) says were shown, and those accepted, or ended without a display, that a later entry can still show.
The replay ledger keeps its newest 128 records and written cards, within 16 KiB, and puts each older one younger than 72 hours in one of nine 9-hour slices, each a 2 KiB filter, dropped once everything it can hold is 72 hours old.
Card times keep one row of each card event an entry named, the delivery, ledger time or card time its reads take; each entry that names an event moves its row to the newest end, touched at the reducer's clock, the newest time of any entry, so a delivery recorded before its card's message after an idle gap is as young as its own time.
A resume record stores these rows by column, each event known by the first 10 bytes of its id's SHA-256, each time as the difference to the row before, and each touch in whole minutes.
After each step, rows leave from the least recently named end, into a slice of the same kind by the clock then: past 1,536 rows whatever their age, and past 1,024 rows each one touched 72 hours or more before the clock, a slice being forgotten once the clock is 72 hours past it.
An event named again while a slice may hold it starts a fresh row whose reads load full history, as does a clock difference recorded with a delivery time 72 hours or more before the clock for an event with no row, whose earlier delivery may have been forgotten; the step decides each move from the entries alone, so a record built on the one before is always the one built from every entry, and a quiet session under 1,024 rows keeps every row however old it is.
Card-wake status keeps the newest 64 card ids within 8 KiB and every card id shown in such slices, so a card shown again never makes the next record rebuild from every entry; a slice 72 hours old, counted back from the record's time or from the newest message before its cut when that is earlier, goes into one slice that is never forgotten, so a check that asks about an older card no longer among the 64 loads full history rather than counting it unread.
For card times, the stream keeps a message 72 hours, so it shows a card again only within them.
A request can still show a card whose slice was forgotten, where a session was not compacted since, so the state keeps the end of the newest slice forgotten: a card with no row and in no slice loads full history if its message is older than that, and has no time to give if it is younger.
Held notices keep the 16 ids handed last, a notice handed again moving to the end, and a 1 KiB filter of every id that window displaced; a notice held again after its id was displaced is read from the whole history.
The stale-ask ledgers keep the newest valid ledger of each session id the file's ledgers name, with no bound: a ledger replaces its session's, and names only the asks that session had open when it was written.
These are storage bounds, not reader limits: a query that might need dropped state throws the host's `SessionHistoryNotLoadedError`, loads full history and retries only that pure read before effects.
Card folds use keyed indexes without changing duplicate ordering or persisted JSON keys.
The stream and picture readers use the live context without reading pre-cut message bodies.
A read of the stream's branch alone reads no message body.
The pictures read the live bodies only when a reader asks for them, inside that reader's history read.
The to-do list reducer keeps the branch's newest list as the live view sends it, 8 KiB at most, counts the tasks past that as omitted, and keeps whether a turn started after it, so a start, a watch, a run's start and a move along the session tree read no older entry for it.
The live-context reducer, version 3, also keeps metadata of the entries before the cut.
It keeps their count, the latest `/clear`'s place and id, the live view's navigation marker after it, whether a message follows that `/clear`, and the newest Dispatch instructions entry after it, which the live view shows first when the live context starts after it.
So a resumed session names the same conversation as a read of its whole branch, and it observes the same `/clear` and navigation moves.
A viewer's first watch of a ring restored behind the cut, a rebuild of a ring a viewer watches, and a page of older turns wait for the session's older entries before they read them.
A branch refresh or a viewer's answer that waits for them acts only while its session is still the one the host has open.
The stream's own restore at the session's start reads none of those entries.
The start still loads them first where another reducer's declared bound cannot answer its read, such as a live turn's tag first handled more than 72 hours before the resume record.
The host package remains external to the bundle so the fence has one constructor.
Every other host runs the same reducers over full history and keeps its existing carry behavior.

`extensions/session-reducer-copies-omp.test.ts` runs two independently bundled copies of both real plugins on a reducer-capable Oh My Pi, then repeats with hard-linked bundles.
It forwards and counts actual host registrations, checks for load errors, seeds nonempty role and phase-stall records in the real session, and compares both copies' host reads and canonical-object identities.
It checks that each later copy, and each copy a task subagent binds again, hands the host the object the first copy registered, never its own lookalike.
The host registers that object again for the owner that registered it.
A host with the join registers it for a copy at another path too; an older host refuses it with its ownership error, which the plugin catches, and the case accepts either answer.
Run the focused copy check from the repository root with `LEGION_TEST_OMP` naming the host:

```sh
bun test --preload @legion/test-fixtures/row-deadline --timeout 375000 packages/pi-envoy/extensions/session-reducer-copies-omp.test.ts
```

For the source control, prepare a private source-bound assembled tree and a new evidence path under `/legion/scratch/tmp`, outside that tree.
With `LEGION_TEST_OMP` naming the host and `LEGION_TEST_OMP_SHA256` its checksum, run:

```sh
bun packages/pi-envoy/test/session-reducer-copies-control.ts <private-tree> <new-evidence-directory>
```

The helper removes only the block that hands the host the shared object, runs the same whole test file, restores the exact source bytes even on failure, and reruns it.
It accepts the control only when both cases fail on the actual host's refusal of the second `pi-envoy.role-record` owner, then both restored cases pass.
It records each arm's exact command, exit, stdout, stderr, bundle hashes, read/registration reports and host binary hash.
Its before/arm/after inventories cover regular source files in the three plugin packages, plus `bun.lock`, `package.json` and `biome.json`.
It leaves the host and every existing test unchanged.
It does not replace `test/resume-real-host-omp.test.ts`.

## A `task` subagent

A `task` subagent runs its own instance of this extension inside its parent's process.
When it runs on the main thread, it can use `envoy_subscribe`, `envoy_unsubscribe` and `envoy_list` for its own topic subscriptions.
The parent's listener registration carries those topics, but a matching event reaches the
subagent's conversation, not the parent's unless the parent also follows it.
The subagent's subscriptions end when its session shuts down.

On a listener with direct subagent support, `envoy_whoami` and `envoy_send` register the subagent's private address on the parent's relay.
The host roster or transcript ancestry identifies the parent, including after it switches sessions.
Worker threads ask the main thread to register the address and pass replies to them.
The reply hint names the subagent, and direct replies do not appear in the parent's `envoy_inbox`.
The parent can revive a parked subagent to deliver a reply.
The parent records each direct message a subagent took in its own session file (`envoy-replay-delivered`), so a redelivered copy of that message is dropped without reviving the subagent.
The tools use the parent's address only after a successful registration with a listener that has never advertised direct subagent support.
Once the listener advertises that support, failed registration or a missing capability returns an error instead of using the parent's address.

A subagent that cannot be woken is given up when it has taken none of its direct messages for 30 seconds, counted from the first one it could not take.
So is one that ends for good while a message for it waits.
A subagent that is at work and slow to write a message keeps its address, and the listener sends the message again.
The parent then gets one card with the subagent's name, each sender and what they wrote, and the plugin answers those messages as delivered only once the card is in the conversation.
Later mail for the address reaches the parent in short cards.
Mail that comes in the first 30 seconds after the end shares one card at the end of that time, because the listener can hold a refused message back that long.
Once no mail has come for 60 seconds of one unbroken connection, the plugin takes the address out of the registration, and the listener answers a send to it with 404.
A subagent that comes back to work ends the count.
One that comes back later takes its address back, and with it the mail that no card to its parent holds.
A text the card had to cut is whole in the session file, in an `envoy-ended-subagent-mail` entry.
After a restart the plugin keeps the addresses of the subagents that ran before it until each comes back, or until its waiting mail has reached the parent the same way.
That card names the subagent by its address when it has not been back since the restart, since names are not recorded.

`envoy_publish` uses the parent's session as the source when it can find the parent.
The listener forwards a role message to no holder that is the message's own source, so a
subagent's `envoy_publish` to a role its parent holds reaches no session.
The subagent reaches its parent with a `write` to the parent's `agent://` address.

## Session identity

Run `/whoami` to copy the active session ID to the clipboard. OMP copies through its host
clipboard API, which sends OSC 52
first for tmux and SSH sessions. The notification shows the session ID even if the copy fails.

For tmux to accept OSC 52 clipboard writes, enable clipboard support in the tmux server:

```tmux
set -g set-clipboard on
```

## What every model request carries

A session with Dispatch configured sends the `dispatch-first` skill after any compaction summary.
Envoy still delivers people's answers and messages to the session.
Run `dispatch answers` to read what people wrote to the session in the last 72 hours.

## The run-end self-check

A run that a person's input armed (a typed prompt, or a Dispatch card from a person) ends with
one side turn over the conversation, which answers WAITING or PROCEEDING. The self-check prompt
lists up to five of the session's open asks, each with its formatted age before its first line.
Only a reply whose first word is WAITING steers the agent to open a question in Dispatch. The
parse is strict because a false WAITING has the agent page a person for nothing, while a false
PROCEEDING is only silence. A Legion-driven session, a `task` subagent and a run with no UI
context are never checked.

The self-check is on by default.
Either switch turns it off:

- Set `ENVOY_ASK_NUDGE=off` in the session's environment.
- Set `"askNudge": { "enabled": false }` in the session's own `envoy.json`.
  A checkout's `.envoy/envoy.json` cannot set this switch.

Either form turns the check off, even if the other setting enables it.
Disabled sessions make no open-asks query for this check, start no hidden side turn, and send no reminder.
Dispatch and Envoy keep their own settings.
The plugin reads both settings once at startup.
A change takes effect after Oh My Pi restarts.
An unset, empty or `on` environment value and a missing file or section leave the check on.
The environment value is trimmed.
An unknown value produces a startup warning naming the variable, value and accepted values.
An invalid file setting produces a startup warning naming the file and `askNudge.enabled`.
Each warning says the check stays on only when neither form disables it.
Otherwise, it says which form turns the check off.
A checkout's `askNudge` section is ignored with a startup notice naming the section and file.

## The turn-end stale-ask check

When a main agent's turn settles, the plugin's `session_stop` handler reads the session's open
asks from Dispatch (`GET /api/v1/asks/open?author_session=<id>`, bounded at 3 seconds). When at
least one open ask is at least 24 hours old and no reminder has named it within that same span,
the handler continues the turn once with a reminder listing the session's open asks with their
ages, links and per-case instructions (whether a person replied, an approval moved, or a question
or approval is waiting). `ENVOY_STALE_ASK_HOURS` sets the threshold and cooldown in hours, and
`0` turns the check off. The run-end self-check's switches (`ENVOY_ASK_NUDGE`,
`askNudge.enabled`) do not turn this check off.

The cooldown is written to the session transcript (`envoy-stale-asks-prompted`, keyed by session
id) only when the continuation's run starts (`agent_start`), after an `agent_end` said the host
goes on with it (`willContinue`). An `agent_end` without `willContinue` drops it. A cancellation
of the continuation before its run starts drops it too: Esc, `/new`, a switch to another session,
a session reset and `/btw` abort the signal the host handed the `session_stop` pass, and a move
along the session tree, which aborts nothing and keeps the session id, emits `session_tree`. A
`/fork` or a branch into a new session needs neither: it moves to a new session id, whose runs
never write the old id's cooldown, and the way back to the old id is a session switch, which
aborts first. So neither a mandatory stop that discards continuations, nor a continuation the host
drops after announcing it (it then publishes the same `agent_end` again without `willContinue`),
nor one cancelled before it runs silences asks the agent did not see. Reading across every branch
of the session file preserves the cooldown across resume and branch navigation, while a `/fork`
mints a new session id and inherits no cooldown. The check reads the cooldown through a session
reducer (`pi-envoy.stale-asks`), so a session opened from its newest compaction reads the one a
read of every entry gives; where the resume record cannot answer, the check first loads the
session's older entries, and acts only if the host still has the same session open, not shutting
down, with the pass not aborted. Multiple loaded copies of the plugin coordinate
in-process so one stop makes at most one read and one continuation. The check runs in Legion
sessions as well, stays quiet after a session answers `ready_for_update` until its next run
starts, and skips `task` subagents, headless runs (`!hasUI`) and continuation stops
(`stop_hook_active`). It continues only a turn that settled normally (the last reply's
`stopReason` is `stop`): a stop after a provider refusal or other error, a truncation, an abort,
a reply ending on a tool call, or no reply at all makes no read, and its asks stay due for the
next normal stop.

## Development install

This package declares one OMP extension entry in `package.json`, `extensions/envoy.ts`: Envoy
messaging, subscriptions, inbound delivery, and the Dispatch tools. For local development, link
the entry into OMP:

```sh
ln -sfn "$PWD/packages/pi-envoy/extensions/envoy.ts" \
  ~/.omp/agent/extensions/envoy.ts
```

The repository root `package.json` likewise loads `extensions/envoy.ts` for dev sessions inside
this repo. The Legion entry (`packages/pi-legion/extensions/legion.ts`) is inert without
`LEGION_TREE`/`LEGION_ROLE`/`LEGION_CONTROLLER` in the environment and is not loaded there; the
Legion daemon spawns every root and phase-worker process, and `legion controller start` the
controller, with both installed packages already active (`packages/pi-legion/README.md`).

## Local checks

From this directory:

```sh
bun run test
bun run test:main extensions/envoy.test.ts -t "<name>"   # one test, under the scripts' guard
bun run typecheck
bun run lint
bun run build
```

The real-binary tests (`extensions/*-omp.test.ts`) skip unless `LEGION_TEST_OMP` names an Oh My Pi
binary and, for those that start a session on NATS, `LEGION_TEST_NATS_URL` names a NATS server; the
tmux place test's row in a pane (`extensions/tmux-place-omp.test.ts`) also needs `LEGION_TEST_TMUX`,
the tmux it runs and reads the layout of (tmux 3.8 writes its layout as JSON, an older tmux in the
old form). It resolves a bare command name on the caller's PATH, or a relative path against the
caller's working directory, before it links that absolute path into the session's PATH. On GitHub
Actions they never skip. `bun run test:omp` runs them in one process, under the one
`--timeout 50000` and the row-deadline preload.
The short test resumes a 52,606-step transcript, sends through 2 s after the turn, and watches
the event loop for 2 s after the stopped turn ends. It sends at least 20 messages.
`bun run test:omp-long` keeps the full acceptance windows: 90 s after the turn and 10 s after Stop.
It is a plain script (`test/live-stop-long-session-full.ts`), not a test file: it runs the same case
and checks, and exits 0 on a pass, 1 on a failure, and 2 when either variable is unset. Its waits
and its own timer share one deadline, 266 s: a wait running at that deadline usually ends the case
first, as a failure (exit 1), and the timer's exit 124 ends a run stuck outside any wait.

```sh
LEGION_TEST_OMP=<omp> LEGION_TEST_NATS_URL=nats://127.0.0.1:<port> LEGION_TEST_TMUX=<tmux> bun run test:omp
LEGION_TEST_OMP=<omp> LEGION_TEST_NATS_URL=nats://127.0.0.1:<port> bun run test:omp-long
```

Bazel runs each real-binary file as a target of its own, `bun_test_<file>` (for example
`//packages/pi-envoy:bun_test_session_answers_omp`), and needs none of the three variables: each
target runs the pinned Oh My Pi as the declared `omp` tool, a file that starts a session on NATS
starts a NATS server of its own (the `nats` service), and the tmux place target runs the pinned tmux
(the `tmux` tool, which sets `LEGION_TEST_TMUX`). The targets are `small` with `--timeout 50000`.
Each starts from `omp_test_cache`, which Bazel builds once for them all: that Oh My Pi's unpacked
natives and its parse of the plugin's sources, which a first start would otherwise make inside the
test's time.
Oh My Pi stores the parsed files in the order its parses end, so the build sorts them: two builds of
the same sources on processors of one kind (with or without AVX2) give the same bytes, and Bazel can
reuse the tests' results. The build starts Oh My Pi twice, to unpack its natives and to load the
plugin, and kills either start after 300 s. The load took 23 s in a busy pod and the unpacking less,
so only a hang reaches that.
Bazel declares the `omp` tool for linux x86_64 alone (the pinned release's only Linux archive is
linux-x64), so Bazel skips these targets on another machine. Every test file that no other target
names runs in `bun_test`. `bun_test_lifecycle` and `bun_test_registration` name their files, because
one 60 s target does not hold them all on a busy machine. The three are `small`, with
`--timeout 50000`. `bun_test_older_entries` is `small` too and runs one file, which drives the hooks of
`pi-envoy` and `pi-legion` on a session resumed from its newest compaction: a pull request runs no
`medium` target, and `pi-legion`'s plugin tests are `medium`. `extensions/envoy.test.ts` runs in three targets, each a part of its rows by name:
`bun_test_envoy_host_switches`, `bun_test_envoy_a_rows` and `bun_test_envoy`.

## Published package

Released installs come from npm as `@sjawhar/pi-envoy`:

```sh
omp plugin install @sjawhar/pi-envoy
```

A session that had the pre-split package installed (the one package that carried both entries
until 7.x) uninstalls it and installs this one once; `CHANGELOG.md`, this package's history, gives
the two commands in the entry that renamed the package. A Legion deployment installs
`@sjawhar/pi-legion` as well (`packages/pi-legion/README.md`); the daemon's boot gate refuses a
pane that still loads the pre-split package beside the new ones.

The tarball is self-contained: it ships `dist/envoy.js` — bundling every dependency except the OMP
host packages (`@legion/pi-shared`, `@legion/contracts` and `@legion/envoy-client` are inlined) —
`dist/THIRD_PARTY_NOTICES`, and twelve skills staged from the repository's `skills/` at `dist/skills`.
`using-dispatch` explains the work record, `asking-well` covers questions for a person, and
`dispatch-writing-specs` covers specs and plans.
`dispatch-decision-support` finds linked earlier answers and repository principles for the caller's ask, without choosing for the person.
The injected `dispatch-first` routes sessions to those skills.
`envoy`, `agent-secrets`, `asd-ste100` and `plain-words` cover messaging, credentials and writing.
`spec-statement-review` is read only by a reviewer of a change request of The Spec, before its
approval request.
The reviewer's pair, `thermonuclear-code-quality` and `thermonuclear-deep-review`, ships here so
one copy of each rubric reaches both harnesses.
The manifest declares `omp.skills: ["dist/skills"]` alongside `omp.extensions`:
OMP's own plugin discovery only reads `skill://`-resolvable skills from `<plugin root>/skills` or
from directories a manifest's `omp.skills` array names, and this package ships skills at
`dist/skills` (not the plugin root itself), so the field is required for every session to see them
at all. `extensions/envoy.ts` reads `dist/skills/dispatch-first/SKILL.md` at load (in a repository
checkout, the same file under `skills/`) for the `dispatch-first` context it injects, so a package
without it fails to load naming the file. The Legion skills and the task agents Legion's prompts
dispatch ship in `@sjawhar/pi-legion`.
Links between plugins use names such as `skill://using-dispatch`, which resolve once both are installed.

`scripts/pi-plugin-prepack.sh` at the repository root is the Oh My Pi plugins' `prepack`. This
package ships the skills its list there names and each skill whose front matter names `pi-envoy`
(`skills/AGENTS.md`). It builds this
package's one entry, writes the notices, stages this package's skills into `dist/skills`,
and takes group and other write from every
path the pack ships (each `files` entry, the manifest and the root's README and licence files),
so the tarball's modes do not depend on the packer's umask. The published manifest exposes
`dist/envoy.js` for `omp.extensions` (only `omp.skills` ships as committed, since `dist/skills` is
its path in both a repo checkout after the prepack and the published tarball), while the committed
manifest keeps the TypeScript entry for repo checkouts. In `.github/workflows/release.yaml`, the
`pi_envoy_build` job rewrites the manifest before `bun pm pack` and uploads the tarball (its tree
is discarded, nothing is restored); the `publish` job publishes that tarball, and nothing commits
a version: the committed manifest's `.version` stays where it last was, and the `pi-envoy-v` tag
the release makes is what records the release, with this release's changelog entries in its
GitHub release notes.
Packing with the committed source manifest is refused by the prepack, because such a tarball would
point OMP at an extension file it does not contain.

The notices use Bun's recorded build inputs, not comments in the emitted JavaScript.
The packaging check compares the notices with metadata captured from the same build inside the pack's Bash lifecycle, without requiring Node, and verifies that the captured bundles match the tarball.

The bundle loads on two hosts: the Oh My Pi fork the repository pins (`.omp-pin`) and upstream Oh
My Pi, which a person's own install may run. Each host serves an extension its own modules for
`@oh-my-pi/*`, and refuses to load the whole extension when the bundle statically imports a name its
module lacks. Upstream also resolves a dynamic `import()` of an `@oh-my-pi/pi-tui/` subpath while it
loads the extension, and refuses the extension when it does not serve that subpath; any other
dynamic import rejects only when it runs. So neither a namespace import nor a dynamic import makes it
safe to use something only one host has: the code checks at run time that what it got is there,
and a pi-tui subpath it imports must be one upstream serves.

`scripts/host-exports.json` records what upstream Oh My Pi serves, with the source tag and binary it
was read from: it is the one host no CI binary loads. The fork is held by the `*-omp` suites, which
load the extension in the binary `.omp-pin` names. The pack check (`scripts/pack-check.sh`, the
`//packages/pi-envoy:pack` target) runs `scripts/host-imports.ts` on the packed bundle, which fails
on a static import of a name or module the record does not serve and on a dynamic import of a
pi-tui subpath it lacks. To record upstream, run the probe extension under its binary, from this
directory:

```sh
HOST_EXPORTS_OUT=<file> HOME=<empty dir> <omp> --no-extensions -e scripts/host-exports-probe.ts -p probe
```

The probe writes the file while the host loads it; with an empty `HOME` the run then exits 1 with
"No default model selected". It imports only the pi-tui subpaths the bundle imports, since upstream
would refuse the probe too for one it does not serve; a subpath the bundle comes to import joins
the probe first. Replace the host's `modules` with the file's lists and its `recorded` with the
binary they came from.

The prepack and `bun run build` build `extensions/envoy.ts` with the same flags, its whitespace
minified (`--minify-whitespace`) and no source map: every identifier, function name and literal
stays, so a stack trace from the plugin still names each function, but its line and column point
into the minified `dist/envoy.js`. The Dispatch CLI's `dist/dispatch.js` is built unminified.

## The `dispatch` command

The extension registers no Dispatch tool. Agents reach Dispatch through the `dispatch` command in
their shell: `dispatch --help` lists its commands, `dispatch <command> --help` each one's flags and
an example, and the `using-dispatch` skill teaches when to use each. The package ships `bin/dispatch`, a
shim that runs the bundled `dist/dispatch.js` (built from `@legion/envoy-client`'s
`bin/dispatch.ts`) with `bun`. The manifest's `omp.bin` names that `bin/`, so an Oh My Pi that
supports the field puts it on `PATH` under the plugin's installed path, which keeps working when a
symlinked plugins root is re-pointed and its old target removed; under an older Oh My Pi the
extension puts `bin/` first on `PATH` itself at load. The extension also sets `DISPATCH_HOST=omp`
and hands the session's envoy.json on as `ENVOY_CONFIG_FILE`; each session start, switch and
branch sets `DISPATCH_SESSION_ID` to the session's id, so a command acts as the session whose shell
ran it and reads the file that session reads. It also sets `DISPATCH_STATE_DIR` when it is not
set, so a command that changes `HOME` or `XDG_STATE_HOME` still finds the session's state
directory. On Linux it sets `OMP_SERVICE_REQUESTER` at load to name its own process
(`<boot id>:<pid>:<start ticks>`), over any value the process inherited, so the `bash` services
Oh My Pi's service broker runs for the session name this process, and agent-secrets-helper signs
them as this session, within the limits `packages/envoy/cmd/cipher/README.md` lists under
`register` (a project `.env` that declares the variable, a service started with its own value, a
requester that exits); where `/proc` cannot name the process the value is empty, which the helper
refuses, and the extension logs why.

A session reads one envoy.json, with a section for Dispatch and one for Envoy:

```json
{
  "dispatch": {
    "enabled": true,
    "serverUrl": "https://dispatch.example",
    "token": "!secrets get DISPATCH_TOKEN"
  },
  "envoy": {
    "enabled": true,
    "url": "http://127.0.0.1:9020",
    "natsUrls": ["nats://nats.internal.example:4222"],
    "natsSeed": "!secrets get NATS_NKEY_SEED"
  }
}
```

An Oh My Pi profile (`OMP_PROFILE` other than `default`) reads `$PI_CODING_AGENT_DIR/envoy.json`;
any other session reads the file `ENVOY_CONFIG_FILE` names, else
`${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`. The session's `dispatch` command reads the file
the session chose, which the extension hands it in `ENVOY_CONFIG_FILE` (`dispatch login` reads
none, and `dispatch proxy` none without `DISPATCH_TOKEN_BROKER=1`). The `dispatch` section of a
`<cwd>/.envoy/envoy.json` merges over it: its server is used only with the token written beside it,
and its token only beside its own server. An `envoy` section there is not read, which the start
notice says, and a checkout's file that is not valid refuses Dispatch alone, and only while
`DISPATCH_URL` is unset. Each section is resolved on its own: `enabled: false` turns it off, and a
missing file contributes nothing, so each section is then on only when its variables name it. A
`token` or `natsSeed` starting with `!` is a command whose trimmed output is the value (10 s, its
exit status deciding; never run from a checkout's file). `DISPATCH_URL`, `DISPATCH_TOKEN_FILE`,
`DISPATCH_TOKEN`, `ENVOY_URL`, `ENVOY_NATS_URL`, `ENVOY_TOKEN_FILE`, `ENVOY_TOKEN`,
`NATS_NKEY_SEED_FILE`, `NATS_NKEY_SEED`, `NATS_AUTH` and `ENVOY_INBOUND` each override their own
field; a file's token goes with
`DISPATCH_URL` or `ENVOY_URL` only when it names the file's own server, and a file's seed with
`ENVOY_NATS_URL` only when it names the file's NATS servers, so another server needs its own token
or seed variable. A `wss://` NATS URL uses TLS WebSocket; see
`packages/envoy-client/README.md`, "NATS connection", for certificate trust and reconnects.
`ENVOY_INBOUND=listener` (or `"inbound": "listener"` in the `envoy` section)
takes inbound messages through the listener's relay socket, `<ENVOY_URL>/v1/sessions/<id>/relay`,
over HTTPS alone, with the session's own broker token, rather than over NATS: for an agent on a
machine with no NATS connection to the deployment. It is refused beside `ENVOY_NATS_URL` or
`envoy.natsUrls`, naming both, with a bearer for the listener, with no broker route, and for a
process that names no session. With the setting, a listener at a plain http address of another
machine turns Envoy off as a whole, its tools included, a NATS server named or not (the token
would cross the network unencrypted; a conflict with a NATS server is named first; this machine's
own listener may be plain http, and a session not set to `listener` keeps plain http); the
socket carries no live view, so the session opens none and the start notice says so (the
`@legion/envoy-client` README, "The listener's relay socket"). `DISPATCH_TOKEN_FILE` (a path
whose trimmed contents are the token — how the Legion daemon delivers it to a pane) never falls
back when unreadable. Omitting
`dispatch.serverUrl` while `dispatch.enabled` is true targets `http://localhost:8766`, the Go
server's listen address. With Envoy off the session has no Envoy tools and takes no inbound
messages; with Envoy on and no NATS server, or with its NATS seed refused (a seed that pairs with
other servers, a failing `natsSeed` command, a seed variable that cannot be read), it keeps the
tools and `/whoami`, takes no inbound messages, connects to no NATS server, and refuses
`envoy_subscribe` and the Legion role claim with `inbound messages are off for this session: <why>`,
the claim before any listener call, so a Legion process stops rather than hold a role
whose tasks reach nobody. When a
section is off for a reason worth saying, the session says so once at its start:
`envoy: no envoy.json at <path>: Dispatch and Envoy are off`, the lost `DISPATCH_URL` when
`DISPATCH_TOKEN_FILE` is set and no server is named (`DISPATCH_TOKEN_FILE is set and DISPATCH_URL
is not, so Dispatch is off: …`, which a `dispatch` call that resolves Dispatch also prints), the
section's error, what a checkout's file holds that is not read, or that inbound messages are off
and why. A `dispatch` call resolves Dispatch when it is a spec command's call, but not its
`--help`, a call refused for its arguments or its session, or a dry run that asks Dispatch nothing
(every dry run but `dispatch result`'s of a record), or when it is a `dispatch proxy` run or
`--dry-run` under `DISPATCH_TOKEN_BROKER=1` whose arguments and session the proxy takes. Invalid
configuration, an invalid URL, or an empty token makes such a call exit 2 naming the source of the
error. A dry run that asks Dispatch nothing reads the file only for the server URLs that a
dashboard-URL ref is read against, and refuses nothing for what it holds; `dispatch login` reads
none of it.

`~/.config/opencode/envoy.json` and a checkout's `.opencode/envoy.json` are not read. While the old
user file is there and the session's file is missing, Dispatch and Envoy stay off unless a variable
names one, and the start notice says the old file is not read and what to do: for
`~/.config/legion/envoy.json`,
`mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`; for a profile's
own file, copy or link the old file to it, or write it; under a relocated `XDG_CONFIG_HOME`, only
that it is not read there. While a checkout has no `.envoy/envoy.json`, the start notice and the
`dispatch` command name the rename of its `.opencode/envoy.json`. A top-level `natsUrls` is
refused, naming `envoy.natsUrls`.

A command that writes to an owner names either an issue (`--issue`, a native `KEY` or an external
`owner/repo#n` reference) or an unlinked project document (`--project` plus `--artifact`). A Legion
session may omit `--issue`: `LEGION_ISSUE` names its issue, and a bare issue number there is read
against the GitHub repository of the working directory. `dispatch doc-read` and `dispatch read`
also accept `--ref` with a `dispatch://` reference, including `dispatch://PROJECT/artifact/<slug>`.
`dispatch search` needs only `--query`. `dispatch edit-ask`, `dispatch resolve-ask` and
`dispatch answer` instead identify an existing ask with `--ask`, and `dispatch resolve-comment`,
`dispatch reopen-comment`, `dispatch accept-suggestion` and `dispatch reject-suggestion` a comment
with `--comment`; `dispatch artifact-rename` names its document as a document write does, with
`--issue` or `--project` plus `--artifact`, and the new name with `--name`;
`dispatch follow` and `dispatch unfollow` each take one of the two, `--ask` for an ask or
`--comment` for the comment thread that comment is in. No result carries a subscription topic:
opening an ask, or replying to one with `dispatch comment --reply-to-ask`, makes the session a
follower of that ask (its answer and replies reach the session directly, server-side), and the
command prints `Following ask <id> on <owner>: …` after its result the first time the session
follows that ask. Writing a comment in a thread makes the session a follower of that thread in
the same way: its later replies, and their edits and deletes, reach the session. The command says
`You now follow this thread`, with the `dispatch unfollow --comment <id>` that leaves it, on the
write that first makes the session follow, and a copy sent to it for following the thread carries
`why` with that command. The thread's
resolution and reopening reach the author of its first comment, and a person's also reach the
issue's claim holder and the session the issue is routed to. `dispatch unfollow --comment <id>`
stops what reached the session as the thread's follower, including what reached it as a writer of
the thread's document or of the issue's spec. After it, a reply that mentions the session still
reaches it, and the session's next comment in the thread rejoins it, as does
`dispatch follow --comment <id>`. The session that holds the issue's claim keeps getting every
reply until it releases the claim (`dispatch claim --release`), and a session the issue is routed
to keeps getting them while the route names it. `dispatch followers --comment <id>` lists each
session that followed the thread with `dispatch follow --comment` (`explicit`), wrote a comment in
it (`writer`), or is credited by the thread's document (`document`) or, while the issue has no
route and no session claimant, by the issue's spec (`spec`), each once, under the first of these
that names it. It does not list a session whose leave stands (`dispatch unfollow --comment`, and
nothing written in the thread since). The claim holder, the route holder and a session a reply
mentions are reached by their own rules and are not listed, and on an issue a session claims, a
session the thread's document alone credits is still listed as `document`, though a person's
comment does not reach it.
`dispatch followers --issue <KEY>` lists the sessions subscribed to an issue.
Whole-issue or whole-document subscription is the model's own `envoy_subscribe` of the topic a
write result names (`notifications.dispatch.issue.<PROJECT>.<KEY>.>` or
`notifications.dispatch.document.<PROJECT>.<SLUG>.>`), which it names only when none of the
session's subscriptions, as the Envoy listener records them, covers that owner.

The shared specs in `@legion/contracts` supply the description and flags of each command they
define: `@legion/envoy-client`'s `dispatch-command.ts` derives one command per spec and one flag
per field. `dispatch proxy` and `dispatch login`, which no spec defines, carry their own help
(`@legion/envoy-client`'s README, "`dispatch proxy`" and "The `dispatch` command").

`dispatch artifact` takes at most one upload source: a local `--path`, or inline `--content`.
With neither, it makes an empty document under `--name`, which a person or an agent writes in
afterwards with `dispatch doc-edit`. For example, an architect can post a specification directly,
its text on stdin. Every issue is created with a `spec.md`, and the command refuses an upload
under the name of a document the issue already holds, so this one carries `--force`, which writes
the next version of it, and the token of the version it replaces, which
`dispatch doc-read --issue LEGION-1` prints:

```sh
dispatch artifact --issue LEGION-1 --name spec.md --content-file - --force \
  --precondition-json '{"document":"sha256:…"}' <<'EOF'
# Design
EOF
```

Inline content is stored as a Markdown document, so `--content`, `--content-file` and a call with
neither flag take only a `--name` whose extension is `.md` or `.markdown`, or one with no
extension. The command refuses any other name (`rows.jsonl`, `sizes.tsv`, `rows.jsonl.1`) before
it sends anything and names `--path`, which stores the file as its bytes, unchanged, under that
name, whatever its path. A document title with a dot near its end takes `--content` once it ends
in `.md`.

A `--path` upload is sent as the type its `--name` says. A name whose extension is `.md` or
`.markdown` is sent as Markdown whatever the path's extension, so `--name plan.md --path plan.txt`
stores a document. A name with any other extension is sent as that extension's type whatever the
path, so `--name cases.txt --path cases.md` stores a file whose bytes are the file's. Only a name
with no extension is sent as the path's type, so `--name 'Design notes' --path notes.md` stores a
document. A name's trailing extension of the digits 0 to 9 alone does not count, so `Plan v1.2`
has no extension and `rows.jsonl.1` has `.jsonl`. A path skips no such extension: the path, as the
command resolves it, must itself end in `.md` or `.markdown`, so `--name plan --path plan.md.1`
stores a file. The answer names the kind Dispatch stored: `a document (kind doc; …)`,
`a file (kind file; …)` or `a picture (kind image; …)`.

An upload over a document the owner already holds under that name replaces every word of it, so it names the token of the version it replaces.
That token is the one `dispatch doc-read` prints as `Document token: sha256:…`, and it travels in `--precondition-json '{"document":"sha256:…"}'`, beside the `--force` that asks the command for the document's next version.
The same read prints `Delete count: <n>` under the token; the upload sends it as `--delete-count <n>`, so Dispatch refuses it `409 DOCUMENT_DELETED_SINCE_READ` if the document was deleted since that read.
`--precondition-json` holds no count: a `delete_count` inside it is refused before anything is sent.
An upload that names no count reads the document's text just before it writes and sends that read's count.
A token behind the live document is refused `409 PRECONDITION_FAILED` and nothing is written: the refusal tells you to read the document again with `dispatch doc-read`, which prints the token the document carries now, and to upload again naming that token.
An upload that names no token is taken for now, unchecked, since older `dispatch` commands cannot name one; Dispatch will refuse it `400 PRECONDITION_REQUIRED` again once every deployed command sends one, so name the token.
A first upload of a name replaces no version, so it names no token.

`dispatch handoff-write --issue <KEY> --phase <phase> --body-file <path>` records a Legion phase
handoff on its issue as this session: the file's text, one JSON object, is stored as written,
with each CR LF and lone CR of its whitespace written as a line feed, which leaves its JSON value
unchanged, and each write is the phase's next version. Keep the file outside the workspace (such
as `$TMPDIR/<KEY>-<phase>.json`), since jj snapshots every file in it.
`dispatch handoff-read --issue <KEY> --phase <phase>` prints one line naming the record's version,
id, session and time, then the body exactly as stored; `--version <n>` reads an earlier version.

Lifecycle and scope decisions between Legion roles go through `envoy_publish` to the owning
architect's role topic; Dispatch is for durable questions to the human and the shared
document, not for coordination between roles.
