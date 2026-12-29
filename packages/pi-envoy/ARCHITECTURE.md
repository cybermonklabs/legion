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

- `src/role-authority.ts` is the single owner of role authority.
  Its transition function is also the schedule explorer's model.
  It owns the hold, installed projection, per-session proof and replay masks, observation versions, cleanup debt, refusal exclusion, admission phase and exact hand-back obligations.
  `src/registration-state.ts` supplies the two serial queues and performs listener I/O.
  `src/role-topics.ts` reads and changes the same owner; it keeps no second opening or mask state.
  The extension feeds actual transcript, session, send, answer, deadline and independent-input events and applies the returned effects in order.
  Independent subscriptions, child interests and plugin notice subjects remain external inputs, not another source of role authority.
  Each queued step goes through a handle that refuses it past the deadline or once its session is no longer open.
  A physical role-move queue running a pass claim keeps that claim's logical actor and exact send identity through completion or abandonment.
  A queued automatic claim is validated by its captured owner claim at the physical send; a newer claim cannot authorize an older effect.
  When the queue outlasts the pass that queued a claim, that claim's end finishes its own pass only while no newer pass has started.
  An explicit role set claims no role when inbound messages are off, since the session cannot receive its role mail.
  Every registration goes through the extension's one `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`).
  A pass's registration is checked against its pass each time it is sent, so a pass that may no longer act sends nothing.
  Each pass and its inbound-open state belong to the lane's visit, not the session id, so leaving and returning to an id reopens its relay and cannot revive an old pass.
  A subscribe tool owns its visit's topics and registration answer; only state-only callers can move to another visit.
  A tool follows its new topics at the call, tagged with its visit until a registration of that visit carrying them is accepted; the session-id change undoes every tagged topic in the same synchronous step, before the next visit's first registration reads the followed set.
  That step also empties the followed set, so a session never follows or registers a topic that only the session it left asked for.
  Only what something other than the left session holds may cross a switch: the agent subject of each session this process knows, and a held role's subjects until that hold ends.
  Held-role carriage derives the actual holder's admitted subjects from its authority and addressed replay refusal, only while the arriving session continues that hold.
  Another owner's temporary projection supplies no held contribution.

- Independent follow ownership is distinct from shared live follows and temporary role openings.
  The host records independent topics only after their subscribe tool's final answer.
  A current-visit pending independent acquisition protects its live subjects from obsolete-opening cleanup before acceptance, without granting ledger credit.
  A registration credits only the waiting operations its send represented, at their call-time owners, for its captured public and qualifying private subjects.
  Earlier acceptance remains operation-specific until the tool finishes.
  Refusal removes the refused subjects and earlier credit of every waiting operation told that refusal, without cancelling distinct prior rights or later acquisitions.
  Surviving terminal credit becomes accepted-but-unwritten ownership without retaining operation history.
  Ledger writes project recorded and accepted-but-unwritten ownership, so another caller removing a shared live follow cannot erase its owner's record.
  Listener-row recovery records qualifying independent ownership even when another caller already made the topic live.
  A removal or unsubscribe cancels only the addressed session's pending, accepted, saved and recorded rights, even if the live follow is already absent.
  Forgetting an agent subject cancels every session's rights to that subject.
  Saved cancellation applies before eager restoration and writes only through its owning session's transcript.
  Replayed removal cancels rights only after its addressed freshness gate accepts it.
  Independently owned private follows saved on departure return only in the same process, never from a cold process's transcript.
  A subscribe or unsubscribe tool answers that it subscribed or unsubscribed only once its ledger write has landed; when the session is stopping or the write fails, it answers that a restart does not keep the change.
  A removal the listener refuses as superseded restores its follows and is not replayed by a heartbeat or resume; only another explicit unsubscribe asks for it again.
  A superseded role hand-back remains a stop obligation rather than an automatic settlement retry.
  A subscribe credits the session the host is on, also after a move no session event announced; until a pass applies that move, the local follow set holds the host's subscribes.
  A pass that finds the host back on the local session undoes every pending follow another session owns that no accepted registration carried, as a session change does.
  A returning local pass also reads away role subjects carried only for another owner's accepted silent-move subscription, without cancelling that owner's independent right.
  A removal clears the ledger's unfollowed mark of its topics only when it carried the session's short-key map, or a read shows no short form, so the next recovery still removes a short form an unmapped removal left.
  A known recovery row retires debt for absent raw short keys without cancelling a canonical interest that remains in the row.

- A saved opening's proof is separate from independent public and private rights.
  Cancelling independent ownership cannot erase proof for an opening that unsubscribe reports as kept.
  An unheld opening is restored only after its evidence check, before the first registration.
  With an unknown holder, the check requires the same listener role identity and every configured subject in the saved opening proof and known listener row.
  A known different holder or incomplete row cannot restore that opening.
  Restoring an opening or continuing a role hold grants no independent ownership.
  Ending the opening or hold removes its role-derived subjects unless a separate right survives.
  Saved proof belongs to the addressed session, not the process-global active opening or its live follows.
  A tentative unheld projection supplies new saved proof only for subjects its live parent projection contributed while current at capture and answer to an accepted registration of its establishing visit, never from independent-only or child-only carriage or an empty-live-follow fallback.
  A noncarrying answer preserves undecided proof, and an old answer cannot widen proof after fresh narrowing.
  An actual addressed hold with topic authority supplies its own proof; an actual end, same-role owner transfer or definitive claim/reassert refusal retires that owner's matching proof and replay refusal.
  A known different holder immediately withdraws addressed topic admission and suspends matching saved proof, even when the interest row is unavailable.
  A read naming the open hold with topic authority that the session continues, with no other process, names no different holder: it confirms that carriage's source and neither withdraws nor confirms the session's own authority.
  A contradicted hold becomes unconfirmed without losing its truthful hand-back obligation.
  Newer same-owner claim counterevidence or a self or absent-holder read clears only the transient proof contradiction and invalidates older recovery.
  Same-owner claim counterevidence neither creates or widens saved proof nor confirms hold authority.
  Permanent proof and replay-refusal retirement requires an affirmative addressed refusal, unwanted-role or no-role decision, actual end or owner transfer.
  An affirmative unwanted-role or no-role decision retires that owner's proof, witness and replay refusal, even if its installed projection is absent.
  Unknown reads and undecided passes do not end addressed authority.
  Projection displacement alone retires neither an undecided owner's proof nor its replay refusal.
  Withdrawing insufficient saved evidence after an inconclusive read ends neither a live hold nor its replay refusal.

- Replay refusal belongs to the addressed session and canonical role independently of the installed projection.
  Its retirement requires an affirmative addressed decision, not the absence of saved or installed copies.
  A genuine confirmed grant clears its own matching refusal even when another owner's projection is installed.
  A successful current-owner explicit grant also retires that owner's other canonical roles' addressed evidence, including replay refusals whose saved proof is absent.
  Failed claims, reconnect, recovery, unconfirmed re-adoption and another owner's grant do not retire those other roles' evidence.
  All local hold, refusal, predecessor and release-ledger comparisons use the listener's canonical role identity, so equivalent default-project spellings do not end a hold or clear replay refusal.
  Distinct projects remain distinct, and release records retain the exact claimed topic for wire requests.
  A continuing fork establishes the successor's plugin-notice binding from its landed hold before the outgoing owner's notice contribution closes.
  A late outgoing closure preserves that new binding, independent rights and child interests.
  An unrelated same-role transfer creates no successor notice binding, and a new conversation inherits neither the role nor its notices.
  A fresh parent removal preserves a child's listener-row interest; an independent unsubscribe reported as kept preserves opening proof.
  Destructive opening cleanup expands wildcard subjects once and selects exact removable subjects separately for parent delivery and shared listener interest.
  Parent-local drops preserve independent and pending parent follows, plugin notices and the surviving admitted parent projection, but not the outgoing opening's own authority.
  Automatic role-topic cleanup never drops, unfollows or unregisters a subject of the session's own hold with topic authority, even when its reads are unknown or incomplete or the transcript names another role; those subjects leave with that hold's end.
  Child rights preserve child delivery and shared listener interest, not an ended parent follow.
  Queued listener cleanup rechecks surviving parent and child rights before sending only exact unprotected subjects.
  Short registry keys cannot add a protected base to the unsubscribe request.
  A settlement's row read leaves a role subject whose removal this process already asked for, still queued or in flight, to that removal: it sends no second removal, and the subject becomes owed again only if a later read still finds it.

- Role replacement is prepared without following the new subjects or closing the prior opening.
  Recovery completes prerequisite cleanup, then revalidates its evidence and the prepared opening before committing its effects.
  Exact unfinished prerequisite subjects remain owed on their addressed session, independently of saved proof and projection validity.
  A still-live failed cleanup remains owed without installing the replacement.
  Automatic replacement claims, heartbeat reclaim requests and ended-hold re-adoption use the same addressed readiness decision for prerequisite cleanup outside the target role's subjects.
  A confirming holder read remains permitted.
  A gated automatic claim or heartbeat reclaim returns undecided without retiring addressed evidence, clearing registration-failure state or downgrading its landed hold.
  Only the same held owner's admitted opening bypasses that owner's prerequisite cleanup; another owner's matching role supplies no exception.
  A landed grant remains held truthfully, with its hand-back obligation intact, while its configured replacement topics wait for that cleanup.
  Automatic opening prepares outgoing projection cleanup before admission and remains withheld until that cleanup is answered; explicit grants, independent rights and child interests keep their existing semantics.
  A project refusal of a role subject that the session's last accepted registration carried owes the settlement's row read, and a hold whose target lacks that subject opens only after a removal or a known read shows it gone; the claim itself goes ahead.
  Existing valid continuing holds and independent or child-held interests retain their authority.
  Every role-derived admission lacking a confirmed grant or genuinely continuing hold consults the same live addressed exclusion, including tentative recovery and unconfirmed ended-hold re-adoption.
  An unconfirmed hold alone or a same-role continuation flag supplies no exception.
  Recovery of withheld configured topics requires actual hold authority, and withholding those topics leaves the real release obligation intact.
  The authority owner keeps deferred, in-flight, failed and superseded release obligations visible until actual adoption or an accounted release.
  A refusal cannot end an unrelated hold, and a successful displaced grant retains every exact hand-back obligation.
  The hand-back ledger owns only in-flight I/O and captures each exact obligation's answer callback before sending.
  A pass awaits each captured hand-back answer before sending the next hand-back or deciding its next claim.
  Every settlement continuation waits for an active explicit role move and recomputes its decision after that move.
  Session and visit checks prevent an old settlement from continuing after a move.
  Each settlement visits exact obligation instances once, while accepting genuinely new late grants during an earlier release.
  Re-adopting an already visited failed instance cannot resend it in that settlement.
  Deferring adoption for cleanup does not remove the obligation or count as adoption.
  Unconfirmed adoption fills only an empty hold slot.
  Settlement discards an exact duplicate of the current canonical role and owner before considering closed-session release, without downgrading authority.
  Unrelated closed-session obligations still release, while another open owner's obligation remains pending.
  A pending hold and an abandoned release never coexist for one canonical role and session key.
  A newly recorded pending hold supersedes stale abandoned release state, and retry adoption never replaces a pending hold.
  Shutdown attempts each explicit role-lane hand-back without waiting for an abandoned role move or another release's response; session deletion is not that attempt.
  An abandoned cleanup checks its task before handling either result and cannot change another visit's recovery.

- Recovery decisions remain valid only while their observed owner, operation and listener evidence remains current.
  Every awaited observation captures the authority owner's addressed version and independent inputs before the await and checks them together with task liveness after it.
  Named independent-input events preserve changes even when cancellation markers or operation credit retire and the input values return to their earlier values.
  Another session's independent change does not invalidate the observation.
  Recovery then reads the listener again and recomputes current owner facts within the same pass and visit deadline.
  It validates before each local follow mutation and after awaits before ownership promotion or cleanup.
  Its own synchronous restoration or ledger mutation precedes the token for the ensuing wait, so completing valid work cannot make recovery restart forever.
  Pending pass effects retain their session, visit and awaited owner step; a later task cannot consume them.
  After an asynchronous interest read, a stale settlement cannot retire proof or replay refusal, or close an opening belonging to a newer same-visit decision.
  An unknown replacement read fails the pass and leaves recovery owed rather than authorizing work from an old row.
  A failed inbound opening sends no recovery effects and leaves the visit unopened for its next pass.
  Each real process starts a new owner incarnation, including sessions discovered later.
  Post-restart row fencing, configured-role reads, renewed-process hand-back protection and retained restart evidence remain disabled until the ordered-interest dependency is merged into main and integrated.

- A hold landing for a session the host left cannot displace the current host's installed opening.
  Ending a hold closes the installed opening only for that hold's matching owner and canonical role.
  Closing an ending hold keeps subjects that the surviving current opening still admits.
  Each installed opening records its authority, so an unconfirmed projection alone cannot confer held-topic authority.
  Each unheld projection witness records the canonical role, owner, establishing visit, observed transcript role and admitted subject set, even when known-holder acquisition precedes a readable interest row.
  Closing or replacing the witnessed owner's opening invalidates its witness.
  Payload capture checks those values synchronously, including state-only riders and project-refusal resends.
  An equivalent or narrower uninterrupted reopening remains valid, but added subjects or changed owner, role, visit or transcript role require recovery.
  That comparison uses the addressed session's branch, not another session's branch after an unannounced host move.
  Stale capture refuses its send, drops obsolete role-only follows, withdraws their plain-relay eligibility unless a child holds them, and keeps exact cleanup and recovery owed.
  Recovery and topic-turn cleanup run in the existing pass outside the in-flight registration lane, never inside capture.
  Every unknown interest-row read leaves row recovery owed, including a never-left session whose recovery ran.
  The next existing pass or heartbeat retries row recovery; a reconnect renews the relay epoch and sends state-only registration.
  A new empty-branch session starts no unrelated recovery.
  A benign same-role tree change does not revoke independent or continuing-hold rights.

- When stale opening capture interrupts a project-refusal resend, its refused subjects join one live exclusion for the same session and exact visit.
  A second interrupted resend in that visit unions still-owed subjects and invalidates current recovery observations.
  Each recovery refresh reads the current scope and applies it to independent restoration and role-derived admission, without changing replay refusal or confirmed and genuinely continuing holds.
  A benign same-visit rebind invalidates observations without ending the exclusion.
  A still-current acting recovery records that it applied the scope on normal or error exit; an abandoned handle does not.
  The first subsequent live pass's registration decision retires that applied scope even when the pass needs no new row read.
  Exact scope identity prevents an older completion from retiring a replacement scope.
  Every exclusion change that affects restoration invalidates active recovery for its owner, including retirement and partial removal by a later acquisition, so refresh reconsiders previously skipped subjects.
  A resolved registration, a listener error without `notSent`, or an unanswered attempted request is a decision.
  Local pre-fetch credential failure, `notSent`, reached-nothing, guard, fence, stale-capture, missing-relay and stopping exits are not decisions.
  The exclusion preserves distinct ownership and still ends earlier on a genuine later acquisition or session/visit change.
  An ordinary terminal refusal creates no cross-pass exclusion.
  Within one registration call, a topic's earlier project refusal remains excluded until a genuine later confirmed admission or explicit acquisition advances its addressed subject version.
  The relay-registration helper reads that owner version before each capture and excludes a newly refused version again.

- The session file's delivery clocks date follows but do not name them, since a registration writes its topics there before it is sent.

- The session receives only from its durable consumer's relay subject, and answers `done` only once the host wrote the frame or skipped it on purpose.
  So a frame a stop or crash cut off comes back, and the session file's delivery ledger drops a repeat.

- Where Oh My Pi writes a resume record at each compaction, it copies into the record every entry before the cut of a `custom` or `custom_message` type no carry rule names.
  The plugin registers no session reducer, so Oh My Pi reads the whole session before the plugin's hooks run, and the plugin's readers never take the record's copies.
  So the extension declares, where the host offers `registerCarryRule`, that the record carries none of each kind the plugin writes or once wrote (`extensions/envoy.ts`, `src/carry-rules.ts`), and a new kind joins that list.
  If the plugin registers a session reducer, or a host stops reading the whole session for it, these rules must be decided again from what each reader takes back.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  A revived child's dedupe starts empty, so the parent's ledger records each direct message a child took, and the parent drops a copy it holds before any revive.
  The parent also routes ordinary topics to the main-thread conversations that follow them.
  Subagent interests are not restored as the parent's on resume.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch post to it is first checked against Dispatch's stored copy.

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
