# Pi Envoy architecture

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads: the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, and the Dispatch context it adds to model requests.
A Legion pane also loads `@sjawhar/pi-legion`, which reaches this plugin only through the interface `packages/pi-shared/ARCHITECTURE.md` describes, with the rules both plugins follow.
claude-envoy is the same design for Claude Code.
`AGENTS.md` has the rules for working here, and `README.md` how each part behaves.

## Parts

- The extension: the session's registration and role state at the listener, inbound delivery, a person's turns from Dispatch, and the model-request context.
  It publishes the plugin interface from its factory.

- The `dispatch` command: a second bundle of `@legion/envoy-client`'s CLI, on the session's `PATH`.
  The extension registers no Dispatch tool, so every host reaches Dispatch through one executor.

## Invariants

- Registration and role state change only inside `src/registration-state.ts`: through its two serial queues, reconcile passes and role moves, or through a named operation it makes on purpose outside any queue, such as `refreshRegistration`.
  Each queued step goes through a handle that refuses it past the deadline or once its session is no longer open, so a pass the host left writes nothing.
  Every registration goes through the extension's one `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`).
  A pass's registration is checked against its pass each time it is sent, so a pass that may no longer act sends nothing.
  Each pass and its inbound-open state belong to the lane's visit, not the session id, so leaving and returning to an id reopens its relay and cannot revive an old pass.
  A subscribe tool owns its visit's registration answer; only state-only callers can move to another visit.
  A subscribe or unsubscribe whose registration was not sent before the host left its session answers that it was not sent yet, that the session keeps it, and that the session registers it when it is active again.
  An unsubscribe the listener took before the host left answers that, and that the session registers again when it is active again.

- Each session id the process visits has one record of its own follow state: one fate for each subject it knows, and its tool topics no answer has settled.
  A subject's fate changes only through the named transitions of `src/subject-fates.ts`.
  A subject's fate is undecided with the clock its session file or its last relay kept, followed with the clock the session itself has followed it since, or excluded because the session unsubscribed it, a refusal named it, or a task subagent took it while the session did not know it.
  Registration topics, recovery and the topics sent to the listener read that one fate, and the relay's clocks, the clocks a closing relay keeps and the frames shown read it beside the role's clocks, so an undecided subject keeps its clock across registrations until a decision rules it in or out.
  Recovery decides only undecided subjects and never follows an excluded one; an exclusion ends only when the session itself follows the subject again.
  Once it has decided the session's role, recovery decides each subject it left undecided: it rules one out when the listener's row, the session file's record or recorded removal, or the read of the role's holder shows it is not the session's, and keeps one undecided, with its clock, only while the read that would decide it failed, and a failed read of a role's holder keeps only that role's subjects.
  Nothing else discards an undecided subject: the check of the role's topics takes them out of the listener's row and leaves their clocks.
  A session switch never empties or rebuilds a record: it changes which record is active, and registration and the relay read only the active record.
  A session's registrations carry its agent subject, its own record and the role it holds, and nothing another session follows, opens, claims or is answered.
  A session the host returns to gets back exactly its record: the listener's row and the session file add only subjects it does not know, its relay starts from the clocks its record and the role kept for it, and a subject the parent shares with a task subagent keeps the parent's own clock.
  A tool topic stays in its own session's record until an answer decides it there, whenever that answer comes: an acceptance or a row read that holds it keeps it followed, and a refusal that names it excludes it.
  An answer decides only what its own send carried, as it was sent: an acceptance settles the tool topics that send carried, and a refusal excludes only a subject whose fate has not changed since.
  Every read of the session's own row that a pass makes, for its recovery, its role decision or its role-topic check, settles the tool topics it holds.
  A 503 or a lost answer decides nothing, because the listener can write the row before it answers 503, so the session's registrations carry the topic until it is decided, on a return too.
  An answer tells the session and writes its session file only while the host is on the visit that sent it; otherwise the record owes the write.
  A change to a session's follows is written to its session file once its visit's ledger is open and the host is on that session; a change made otherwise waits for that.
  A pass opens its session's relay before it reads the listener, and after each await it acts only while its visit is the open one, so a pass the host left writes nothing in another visit.

- A role lives with its hold, not in any session's record: the opening of its configured topics, the refusals that keep a subject out of that opening until it closes, the plugin notices marked for it and the hold itself.
  A registration adds the opening's subjects and notices only where the opening is the active session's own opening of a role it does not hold, whichever role another session holds, or where the hold continues into the active session, and each registration decides that, so a move with no session event carries a continuing hold from its first registration.
  A hold that continues into another session stays open, with its refusals and notices, and closes only when the hold ends.
  An opening of a role the session does not hold stays that session's when the host leaves it: its subjects that the session's own record does not follow leave that session's listener row, and it closes once that session's recovery or role check rules the role out, an opening of another role replaces it, or a claim of the same role lands for another session.
  Whether a subject is only the role's is judged against the record of the session whose listener row is cleaned.
  A refusal takes a subject out of the role only while the host is on the session that sent the refused registration and the opening that registration carried still stands.
  A removal the listener makes of a subject the role follows takes it out of the opening until the role opens it again.
  The role keeps each session's delivery clock for the subjects it follows, starting from the clock the session's record or relay already had for the subject, so a session the host returns to while the role still follows them starts from its own clock; a ruling-out forgets that session's clock, and the end of the hold forgets every session's.
  A notice subscription whose registration fails takes back only the marks it took, and only while the hold that took them lasts.
  A role move answered after its hold continued into another session leaves that hold alone; any other late answer to a move or a claim is adopted as it lands when the hold has not changed since it was asked or the host is back on the session that asked, and is handed back otherwise.

- The session receives only from its durable consumer's relay subject, and answers `done` only once the host wrote the frame or skipped it on purpose.
  So a frame a stop or crash cut off comes back, and the session file's delivery ledger drops a repeat.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  The parent also routes ordinary topics to the main-thread conversations that follow them.
  Subagent interests are not restored as the parent's on resume.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch message is first checked against Dispatch's stored copy.

- Every path that runs per model request, per watch or per history page follows pi-shared's read-once rule (`packages/pi-shared/ARCHITECTURE.md`): a typed turn's tag and a card's details are read once per process, and the projection of a card names the entry it wraps (`STORED_SOURCE`), so its readers share that read.
  A model request's card ages and failed replies, and a history page's handled deliveries and history start, are walked only over the entries the session gained since the last walk (pi-shared's grown fold).
  Before a main-loop request reads its branch, the walk of its cards' ages is advanced over what the branch gained in slices that yield the event loop, one request after another so each still decides in the order it came (`readCardTimesAhead`): the first request after a resume would otherwise read every entry of a long session in one block.
  A request whose host moved to another session while it waited on that walk writes nothing into the session the host moved to.

- The agent stream's history source hands the same array of the active branch's messages, and only appends to it, while the branch only grows at its tip, as the publisher's page index needs; a branch move, a cut, or a runtime note that goes after a message it names hands a new array.
  The first watch's projection of the branch is made as the stream's walk of the whole transcript reads it, so the walk's slices of the event loop hold its work too.

- The bundle loads on our pinned fork and on upstream Oh My Pi, each of which refuses a whole extension for one statically imported name its module lacks, and upstream also for a dynamically imported `@oh-my-pi/pi-tui/` subpath it does not serve.
  So the message renderer returns rows drawn at a width, the one form both hosts take, and imports nothing from `@oh-my-pi/pi-tui` statically; the pack check (`scripts/pack-check.sh`) holds the packed bundle to what upstream serves (`scripts/host-exports.json`), and the `*-omp` suites load the extension in the fork `.omp-pin` names.

- On Linux, at load, before Oh My Pi takes the snapshot of `process.env` it builds every command's and every service's environment from, the extension sets `OMP_SERVICE_REQUESTER` to name its own process, `<boot id>:<pid>:<start ticks>`, over any inherited value (`src/service-requester.ts`).
  agent-secrets-helper signs a service under Oh My Pi's service broker as the session of the process that value names, so the services this process asks for name it rather than a value it inherited (its limits: `packages/envoy/cmd/cipher/README.md`, `register`); where `/proc` cannot name it the value is empty, which the helper refuses.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs both Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and this plugin's share of `skills/` (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
