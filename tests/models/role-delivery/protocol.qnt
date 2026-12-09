// The role-delivery decisions that INFRA-6266 states: an outbox row's wait, its bound and the
// action at the bound (R4 and record.WaitPolicies), the executors that deliver to a role
// (roleMessage, hookPrompt, deliverHeld, controllerNotice, the status write's settle), the rows
// the folded issues add (a design gate's move, the leave message, a review's delivery), a
// direct message to a role between production-check looks, and the plugin's refusal latch,
// frame settle and session-store report. External answers (the listener's, Dispatch's, a
// claim's next state) are inputs; each decision says what the code does with one of them. The
// README maps each decision to the Go it states and to the clauses its properties hold.
module delivery_protocol {
  const MAX_EVENTS: int
  pure val FAULT = ""

  // Time is counted in ticks of half an hour. BOUND is R4's hour for the message, write and
  // runtime groups, HOUR the kept prompt's hour (keptRoleMessageHoldBound).
  pure val BOUND = 2
  pure val HOUR = 2
  // fault.Backoff and record.RetryBackoff: 1 s doubled per attempt, at most 64 s.
  pure val CAP = 64
  // SessionConsumerMaxAckPending (1024), at the smallest size where its rule acts.
  pure val MAX_FRAMES = 2
  // INFRA-5660 R2: more than five claims of one project beginning to fail within five minutes.
  pure val CLAIMS = 6
  pure val BURST = 5
  pure val WINDOW = 5

  type Event = { name: str, row: int, answer: str }
  pure def ev(name: str): Event = { name: name, row: 0, answer: "" }
  pure def at(name: str, row: int, answer: str): Event = { name: name, row: row, answer: answer }
  pure def attempt(row: int, answer: str): Event = at("run", row, answer)
  pure val IDLE = ev("idle")

  // One outbox row: its kind, its payload's marks, the wait record R4 adds (record.OutboxWait,
  // wait_told_at, wait_held_for), the pause's mark, and what the listener stored for it.
  type Row = {
    kind: str, live: bool, end: str,
    open: bool, gateStep: int, seq: int, version: int, generation: int,
    to: str, author: str, body: str, reviewState: str, head: int, stale: bool, asks: bool,
    waiting: bool, key: str, bound: int, recipient: str, goesOn: bool,
    waited: int, hour: int, told: bool, logged: bool, due: bool, attempts: int, delay: int,
    pauseMark: bool, forWake: bool, stored: int, calls: int, toldLaunch: int, keep: bool
  }
  pure val NO_ROW: Row = {
    kind: "", live: false, end: "",
    open: false, gateStep: 0, seq: 0, version: 0, generation: 0,
    to: "", author: "", body: "", reviewState: "", head: 0, stale: false, asks: false,
    waiting: false, key: "", bound: 0, recipient: "", goesOn: false,
    waited: 0, hour: 0, told: false, logged: false, due: true, attempts: 0, delay: 0,
    pauseMark: false, forWake: false, stored: 0, calls: 0, toldLaunch: 0, keep: false
  }
  pure def newRow(kind: str, target: str): Row = { ...NO_ROW, kind: kind, live: true, to: target }

  // The role's claim as the machine's View gives it, the role's resume and start, the issue's
  // slot, gate, phase and generation, the pause, and the recipients a bound tells.
  type Env = {
    claim: str, launch: int, resume: bool, start: str, slot: bool, gate: bool,
    paused: bool, pauseStopped: bool, inPhase: bool, inWorkflow: bool, generation: int,
    suspendAtTurnEnd: bool, gateSeq: int, gateVersion: int,
    otherGate: bool, otherSeq: int, otherVersion: int, architect: bool,
    registered: bool, controllerLive: bool, superseded: bool,
    lookAt: int, messagePending: bool, messageArrived: bool,
    leaseLost: bool, toldIssue: int, refusalNotices: int,
    reviewer: bool, floor: str, reviewHead: str, sentLaunch: int,
    callback: str, creditUnnamed: bool, forward: bool
  }
  pure val ENV: Env = {
    claim: "idle", launch: 1, resume: false, start: "none", slot: true, gate: false,
    paused: false, pauseStopped: false, inPhase: true, inWorkflow: true, generation: 1,
    suspendAtTurnEnd: false, gateSeq: 0, gateVersion: 1,
    otherGate: false, otherSeq: 0, otherVersion: 1, architect: false,
    registered: false, controllerLive: false, superseded: false,
    lookAt: 1, messagePending: false, messageArrived: false,
    leaseLost: false, toldIssue: 0, refusalNotices: 0,
    reviewer: false, floor: "ok", reviewHead: "current", sentLaunch: 0,
    callback: "none", creditUnnamed: false, forward: false
  }

  // pi-envoy's refusal latch (refusedRoles) and envoy_role_set's answer, against the listener's
  // holder of the role: this session, another live one, one past its live window, a gone one, none.
  type Latch = { held: bool, refused: bool, holder: str, readFails: bool, answer: str, answerHolder: str, answerRetried: bool }
  pure val LATCH: Latch = { held: false, refused: false, holder: "none", readFails: false, answer: "", answerHolder: "", answerRetried: false }

  // pi-envoy's frames of one process: offered and unsettled, recorded at message_end, settled
  // (acknowledged), settled with no store write, and handed back to the next process.
  type Frames = { hasFlush: bool, storeOk: bool, offered: int, recorded: int, acked: int, lost: int, requeued: int, progress: bool, began: bool }
  pure val FRAMES: Frames = { hasFlush: true, storeOk: true, offered: 0, recorded: 0, acked: 0, lost: 0, requeued: 0, progress: false, began: false }

  // INFRA-5660 R2: each claim's session-store failure as its activity reports it, its age in
  // minutes, whether its architect was told this hour and whether a burst named it.
  type Failing = { failing: bool, age: int, told: bool, named: bool, ever: bool }
  pure val CLEAN: Failing = { failing: false, age: 0, told: false, named: false, ever: false }
  type Report = { claims: List[Failing], controllerTold: int, architectTold: int, burstTold: bool }
  pure val REPORT: Report = { claims: List(CLEAN, CLEAN, CLEAN, CLEAN, CLEAN, CLEAN), controllerTold: 0, architectTold: 0, burstTold: false }

  type World = { case: str, env: Env, rows: List[Row], latch: Latch, frames: Frames, report: Report }

  pure def cap(n: int, bound: int): int = if (n > bound) bound else n
  pure def inc(n: int, bound: int): int = cap(n + 1, bound)

  // ---------------------------------------------------------------------------------------
  // The wait table (record.WaitPolicies, part p7a): each kind's bound in ticks, its action at the
  // bound, whether the row goes on, and whether the bound is the kind's own end, which tells the
  // issue as today (the hook prompt's hour, tellHookPromptUndelivered).
  type Entry = { bound: int, recipient: str, goesOn: bool, own: bool }
  pure val NO_ENTRY: Entry = { bound: 0, recipient: "", goesOn: true, own: false }
  pure def entry(kind: str): Entry =
    if (kind == "controller_notice")
      (if (FAULT == "table-without-controller-notice") NO_ENTRY else { bound: BOUND, recipient: "log", goesOn: true, own: false })
    else if (kind == "wait_bound") { bound: BOUND, recipient: "log", goesOn: true, own: false }
    else if (kind == "hook_prompt") { bound: HOUR, recipient: "architect", goesOn: false, own: true }
    else if (kind == "dispatch_status")
      { bound: BOUND, recipient: "architect", goesOn: FAULT != "write-ends-at-bound", own: false }
    else { bound: BOUND, recipient: "architect", goesOn: true, own: false }
  // Whom a bound tells: the issue's architect, the controller for a row that is the architect's
  // own, or the log and `legion state` for the controller's own row.
  pure def recipient(r: Row): str = {
    val e = entry(r.kind)
    if (e.recipient == "architect" and r.to == "architect") "controller" else e.recipient
  }
  // The events a keyed wait names, each recorded by the daemon itself, whose transaction makes the
  // row due (record.Store.ExpediteWaits): the claim's ready, any change of the claim, the
  // role's start run or removed, the slot, the gate's opening, the controller's registration and
  // the architect's claim. "time" names a moment (wait.Until); "backoff" is a failure or a wait
  // whose end the daemon cannot see, which keeps the doubling retry.
  pure val EVENT_KEYS = Set("ready", "claim", "start", "slot", "gate", "controller", "architect")
  pure def backoffOf(attempts: int): int =
    if (FAULT == "backoff-constant") 1
    else if (FAULT == "backoff-uncapped") (if (attempts >= 6) 2 * CAP else if (attempts == 5) 32 else if (attempts == 4) 16 else if (attempts == 3) 8 else if (attempts == 2) 4 else if (attempts == 1) 2 else 1)
    else if (attempts >= 6) CAP else if (attempts == 5) 32 else if (attempts == 4) 16 else if (attempts == 3) 8 else if (attempts == 2) 4 else if (attempts == 1) 2 else 1

  // ---------------------------------------------------------------------------------------
  // Reads of the claim (supervise.ClaimView) and of the issue.
  pure def gone(v: Env): bool = Set("suspended", "failed", "retired", "looking").contains(v.claim)
  pure def failedOrRetired(v: Env): bool = Set("failed", "retired").contains(v.claim)
  pure def saidReady(v: Env): bool = Set("ready", "turn", "idle").contains(v.claim)
  pure def unregistered(v: Env): bool = Set("queued", "launching", "parked").contains(v.claim)
  // wakeUnderWay (INFRA-4480 R2): the role's resume is open, its issue can be woken, and its claim
  // is released with a start of the role still queued, or has left released after that resume.
  pure def underWay(v: Env): bool =
    v.resume and v.inWorkflow and not(gone(v)) and (v.claim != "released" or v.start == "queued")
  // wakeComing (keptRoleMessageEnded): a released claim of a wakeable issue, a launch the pacing
  // parked, or a launch under an open resume.
  pure def wakeComing(v: Env): bool =
    (v.claim == "released" and v.inWorkflow) or v.claim == "parked" or (v.claim == "launching" and v.resume)
  // heldMessageOwed (R4 of INFRA-3759): a row a pause held, for a role a pause stopped after its
  // last release, while the claim is not gone or is released with a wakeable issue.
  pure def owed(r: Row, v: Env): bool =
    r.pauseMark and v.pauseStopped and not(gone(v)) and (v.claim != "released" or v.inWorkflow)
  // A message names an aggregate standing-gate transition. Per-step state always changes,
  // but closing another step of an already closed gate emits no second close message.
  // Either step's next aggregate move supersedes the preceding consumer-visible message.
  pure def stale(r: Row, v: Env): bool = {
    val seq = v.gateSeq + v.otherSeq
    val closed = v.gate or v.otherGate
    val version = if (r.gateStep == 0) v.gateVersion else v.otherVersion
    r.seq != seq or r.open == closed or (r.open and r.version != version) or r.generation != v.generation
  }
  // INFRA-3128: a session holds the branch's role while its claim is neither taken over, failed
  // nor retired; a released pod's session is intact.
  pure def holds(v: Env): bool = not(gone(v)) and v.claim != "queued"
  pure def pauseHeld(kind: str): bool =
    Set("role_message", "gate", "hook_prompt", "merge_queue_removal", "merge_forward", "leave", "review", "wait_bound").contains(kind)
  pure def needsSlot(kind: str): bool = Set("role_message", "hook_prompt", "review").contains(kind)

  // What holds a row's time out of its bound (R4): the project's pause over a kind it holds, a
  // closed design gate over the start the row waits on (or a released merger's), and the admission
  // line over a start that needs the slot the issue lacks.
  pure def heldBy(r: Row, v: Env): str = {
    val onStart = r.kind == "hook_prompt" or (r.kind == "role_message" and v.claim == "released" and v.resume)
      or (r.kind == "review" and r.to == "role" and v.claim == "released")
    if (v.paused and pauseHeld(r.kind) and FAULT != "count-paused-time") "pause"
    else if (onStart and v.start == "queued" and v.gate) "gate"
    else if (Set("merge_queue_removal", "merge_forward").contains(r.kind) and v.claim == "released" and v.gate) "gate"
    else if (onStart and v.start == "queued" and needsSlot(r.kind) and not(v.slot) and FAULT != "count-line-time") "line"
    else if (r.kind == "hook_prompt" and v.start == "given" and not(v.slot) and FAULT != "count-line-time") "line"
    else ""
  }

  // ---------------------------------------------------------------------------------------
  // An executor's answer: finished (done), finished as a failure no retry repairs (permanent,
  // finishRefused), a wait naming its key, a failure (retried), or "ask": the run reaches a
  // listener or Dispatch call whose answer is the event's.
  type Out = { o: str, end: str, key: str, published: bool, keep: bool, follow: str }
  pure def done(end: str): Out = { o: "done", end: end, key: "", published: false, keep: false, follow: "" }
  pure def sent(keep: bool): Out = { o: "done", end: "published", key: "", published: true, keep: keep, follow: "" }
  pure def wait(key: str): Out = { o: "wait", end: "", key: if (FAULT == "unnamed-wait" and key == "claim") "" else key, published: false, keep: false, follow: "" }
  pure val FAIL: Out = { o: "fail", end: "", key: "backoff", published: false, keep: false, follow: "" }
  pure val ASK: Out = { o: "ask", end: "", key: "", published: false, keep: false, follow: "" }
  pure def permanent(end: str, follow: str): Out = { o: "permanent", end: end, key: "", published: false, keep: false, follow: follow }
  type Run = { out: Out, env: Env, row: Row }
  pure def keep(r: Row, v: Env, o: Out): Run = { out: o, env: v, row: r }

  // roleMessage's publish without keep, and what each answer does to the row: a holder that took
  // it ends the row; an unresponsive holder waits; no holder ends it, except for a row a pause
  // owes its role, which waits for the role's return, and a row that waited for its role's wake
  // (INFRA-4480 R2, R4) whose woken session said it is ready and has not taken its topic's name
  // yet (#5912's roleNameBound); a refused delivery mode or a denied grant ends it; anything else
  // is retried.
  pure def rolePublish(r: Row, v: Env, answer: str, debt: bool): Out =
    if (answer == "-") ASK
    else if (answer == "ok") sent(FAULT == "role-message-kept")
    else if (answer == "unresponsive") wait("backoff")
    else if (answer == "noholder" and debt) wait("claim")
    else if (answer == "noholder" and r.forWake and v.claim == "ready") wait("time")
    else if (Set("noholder", "refused", "denied").contains(answer)) done("undelivered")
    else FAIL

  // outbox.roleMessage over a role message or a design gate's move (record.RoleMessage with its
  // gate mark), in the order of fix/INFRA-4480's roleMessage rebuilt on the wait table (p7b):
  // the gate row's staleness first, then the pause's debt, then the gate row's end rule and its
  // wait for its released holder, then R2's wait for a wake already under way.
  pure def roleMessageRun(r: Row, v: Env, answer: str): Run = {
    val debt = owed(r, v)
    if (r.kind == "gate" and stale(r, v) and FAULT != "gate-stale-published") keep(r, v, done("unpublished"))
    else if (debt and v.claim == "parked") keep(r, v, wait("time"))
    else if (debt) keep(r, v, rolePublish(r, v, answer, true))
    else if (r.kind == "gate") {
      if (gone(v) or not(v.inWorkflow) or not(v.inPhase)) keep(r, v, done("undelivered"))
      else if (v.claim == "released" and FAULT == "gate-wakes-holder")
        { out: wait("claim"), env: { ...v, claim: "launching", resume: true }, row: { ...r, forWake: true } }
      else if (v.claim == "released") keep({ ...r, forWake: true }, v, wait("claim"))
      else if (v.claim == "parked") keep({ ...r, forWake: true }, v, wait("time"))
      else if (not(saidReady(v)) and FAULT != "gate-before-ready") keep({ ...r, forWake: true }, v, wait("ready"))
      else keep(r, v, rolePublish(r, v, answer, false))
    } else {
      val wakeOn = underWay(v)
      if (v.claim == "released" and (not(wakeOn) or FAULT == "role-message-ends-under-wake")) keep(r, v, done("undelivered"))
      else if (v.claim == "released") keep({ ...r, forWake: true }, v, wait("claim"))
      else if (wakeOn and v.claim == "parked") keep({ ...r, forWake: true }, v, wait("time"))
      else if (wakeOn and not(saidReady(v))) keep({ ...r, forWake: true }, v, wait("ready"))
      else keep(r, v, rolePublish(r, v, answer, false))
    }
  }

  // deliveryWake for a released claim of a wakeable issue: the take, then RequestRuleResume,
  // after which the claim is launching under the resume the take opened; the row waits for the
  // claim's change. A start already queued brings the role back itself (a routine wait of 30 s).
  pure def deliveryWake(r: Row, v: Env): Run =
    if (v.start == "queued") keep(r, v, wait("time"))
    else { out: wait("claim"), env: { ...v, claim: "launching", resume: true }, row: r }

  // hookPrompt (part p7b, INFRA-4480 R1) over publishKeptToRole: the round its move back opened
  // (moveRound) first; then keptRoleMessageEnded (a failed or retired claim, or its hour with no
  // wake coming); then deliveryWake; then the publish with keep.
  pure def hookRun(r: Row, v: Env, answer: str): Run =
    if (v.start == "queued" and FAULT != "hook-before-start") keep(r, v, wait("start"))
    else if (not(v.inPhase) or not(v.inWorkflow)) keep(r, v, done("unpublished"))
    else if (not(v.slot) and FAULT != "hook-before-start") keep(r, v, wait("slot"))
    else if (failedOrRetired(v)) keep(r, v, permanent("undelivered", "issue"))
    else if ((not(wakeComing(v)) or FAULT == "hook-ends-while-waking") and r.hour >= HOUR) keep(r, v, permanent("undelivered", "issue"))
    else if (v.claim == "parked") keep(r, v, wait("time"))
    else if (v.claim == "released" and v.inWorkflow) deliveryWake(r, v)
    else if (answer == "-") keep(r, v, ASK)
    else if (answer == "ok") keep(r, v, sent(true))
    else if (answer == "noholder") keep(r, v, wait("claim"))
    else if (answer == "unresponsive") keep(r, v, wait("backoff"))
    else keep(r, v, FAIL)

  // deliverHeld: a failed or retired claim ends the row; a released role waits behind a closed
  // design gate (mergerWaitsForTheDesignGate for a merger, designGateClosed for another role) and
  // is otherwise woken; a launch not yet registered is waited for; the publish without keep is
  // delivered only to the session of the claim's current launch.
  pure def endHeld(r: Row, v: Env, delivered: bool, credit: int): Run = {
    val ended = if (delivered) sent(false) else done("undelivered")
    if (v.callback == "error" and FAULT != "held-callback-ignored")
      keep(r, v, { ...FAIL, published: delivered })
    else keep({ ...r, toldLaunch: if (v.callback != "none" and delivered) credit else r.toldLaunch }, v, ended)
  }
  pure def floorAnswer(r: Row, v: Env): Run =
    keep(r, v, if (v.floor == "error") FAIL else wait("claim"))
  pure def heldRun(r: Row, v: Env, answer: str): Run =
    if (failedOrRetired(v)) endHeld(r, v, false, 0)
    else if (v.reviewer and v.floor != "ok" and v.claim != "released" and FAULT != "held-floor-ignored") floorAnswer(r, v)
    else if (v.claim == "released" and v.gate and FAULT != "held-wakes-through-gate") keep(r, v, wait("gate"))
    else if (v.claim == "parked") keep(r, v, wait("time"))
    else if (v.claim == "released" and v.inWorkflow) deliveryWake(r, v)
    else if (v.reviewer and v.floor != "ok" and FAULT != "held-floor-ignored") floorAnswer(r, v)
    else if ((v.launch == 0 or unregistered(v)) and FAULT != "held-before-registration") keep(r, v, wait("claim"))
    else if (v.launch < v.sentLaunch and FAULT != "held-old-launch-told") endHeld(r, v, false, 0)
    else if (v.reviewer and v.reviewHead != "current" and FAULT != "held-head-ignored")
      keep(r, v, if (v.reviewHead == "error") FAIL else wait("claim"))
    else if (answer == "-") keep(r, v, ASK)
    else if (answer == "ok") endHeld(r, v, true, v.launch)
    else if (answer == "unnamed") endHeld(r, v, true, if (v.creditUnnamed or FAULT == "held-unnamed-credited") v.launch else 0)
    else if (answer == "elsewhere" and FAULT == "held-elsewhere-delivered") endHeld(r, v, true, v.launch)
    else if (Set("elsewhere", "noholder").contains(answer)) keep(r, v, wait("claim"))
    else if (answer == "unresponsive") keep(r, v, wait("backoff"))
    else keep(r, v, FAIL)

  // mergeQueueRemoval: the issue left merging at the row's head (mergingAt) ends the row, then
  // deliverHeld.
  pure def mergeRun(r: Row, v: Env, answer: str): Run =
    if ((not(v.inPhase) or not(v.inWorkflow)) and FAULT != "removal-outlives-merging") endHeld(r, v, false, 0)
    else heldRun(r, v, answer)

  // A notice to the architect (the review row with no branch holder, a wait_bound notice).
  pure def architectRun(r: Row, v: Env, answer: str): Run =
    if (not(v.architect)) keep(r, v, wait("architect"))
    else if (answer == "-") keep(r, v, ASK)
    else if (answer == "ok") keep(r, v, sent(false))
    else keep(r, v, FAIL)

  // INFRA-3128's delivery (part p7c): to the session holding the branch's role, as a held
  // message, or, where no session holds it, at its write or since, to the tree's architect.
  pure def reviewRun(r: Row, v: Env, answer: str): Run =
    if (r.to == "role" and not(holds(v)) and FAULT != "review-lost-with-holder") architectRun({ ...r, to: "architect" }, v, answer)
    else if (r.to == "role" and not(holds(v))) keep(r, v, done("undelivered"))
    else if (r.to == "role") heldRun(r, v, answer)
    else architectRun(r, v, answer)

  // controllerNotice: a relayed changes request the person's approval followed ends unpublished;
  // the notice waits until the session registered as the project's controller holds the
  // controller's role live (controllerHolds), a read of the holder that fails being a failure; the
  // publish without keep then ends the row or waits for a live holder.
  pure def controllerRun(r: Row, v: Env, answer: str): Run =
    if (r.asks and v.superseded) keep(r, v, done("unpublished"))
    else if (not(v.registered)) keep(r, v, wait("controller"))
    else if (answer == "-") keep(r, v, ASK)
    else if (answer == "lookupfail") keep(r, v, FAIL)
    else if (answer == "notlive" and FAULT == "controller-unchecked") keep(r, v, sent(false))
    else if (answer == "notlive") keep(r, v, wait("backoff"))
    else if (answer == "ok") keep(r, v, sent(false))
    else if (Set("noholder", "unresponsive").contains(answer)) keep(r, v, wait("backoff"))
    else keep(r, v, FAIL)

  // The status write's executor as settle reads it: Dispatch's 503 is a failure retried on the
  // doubling backoff (an end the daemon cannot see), and its permanent refusal
  // (dispatch.PermanentRefusal) ends the row and tells the architect (statusWriteRefused).
  pure def statusRun(r: Row, v: Env, answer: str): Run =
    if (answer == "-") keep(r, v, ASK)
    else if (answer == "ok") keep(r, v, sent(false))
    else if (answer == "503") keep(r, v, FAIL)
    else keep(r, v, permanent("refused", "architect"))

  // The leave message (part p7c, INFRA-3433 R2): it reaches only a claim in a turn at delivery,
  // of the generation it was written for, and wakes nothing.
  pure def leaveRun(r: Row, v: Env, answer: str): Run =
    if (r.generation != v.generation and FAULT != "leave-reaches-rerun") keep(r, v, done("undelivered"))
    else if (v.claim != "turn" and FAULT != "leave-wakes-released") keep(r, v, done("undelivered"))
    else if (v.claim == "released") deliveryWake(r, v)
    else if (v.claim != "turn" and not(saidReady(v)) and FAULT != "leave-wakes-released") keep(r, v, done("undelivered"))
    else keep(r, v, rolePublish(r, v, answer, false))

  // A wait_bound notice: to the architect as a notice, to the controller as a controller notice,
  // which this case reads as present (the controller case models its delivery).
  pure def waitBoundRun(r: Row, v: Env, answer: str): Run =
    if (r.to == "architect") architectRun(r, v, answer)
    else if (answer == "-") keep(r, v, ASK)
    else if (answer == "ok") keep(r, v, sent(false))
    else keep(r, v, FAIL)

  pure def execute(r: Row, v: Env, answer: str): Run =
    if (r.kind == "role_message" or r.kind == "gate") roleMessageRun(r, v, answer)
    else if (r.kind == "hook_prompt") hookRun(r, v, answer)
    else if (r.kind == "merge_queue_removal" or r.kind == "merge_forward") mergeRun(r, v, answer)
    else if (r.kind == "controller_notice") controllerRun(r, v, answer)
    else if (r.kind == "dispatch_status") statusRun(r, v, answer)
    else if (r.kind == "leave") leaveRun(r, v, answer)
    else if (r.kind == "review") reviewRun(r, v, answer)
    else waitBoundRun(r, v, answer)

  // ---------------------------------------------------------------------------------------
  // outbox.settle over one run's answer, with p7a's wait record: the first wait records its key,
  // bound, recipient and whether the row goes on (WaitSince); a run at or past the bound tells its
  // recipient once in the settle's transaction (wait_told_at, a wait_bound row or the log), and
  // the row goes on or ends as its entry says; a keyed wait's next run is its bound, so only its
  // event or its bound runs it; a failure keeps the doubling backoff; a permanent refusal ends the
  // row with today's follow-up; anything else finishes it. tell is the recipient of a notice
  // written beside the settle, "" for none.
  type Settled = { row: Row, tell: str }
  pure def settle(r: Row, o: Out): Settled =
    if (o.o == "done") { row: { ...r, live: false, end: o.end }, tell: "" }
    else if (o.o == "permanent") { row: { ...r, live: false, end: o.end }, tell: "" }
    else {
      val e = entry(r.kind)
      val begun = if (r.waiting) r else { ...r, waiting: true, bound: e.bound, recipient: recipient(r), goesOn: e.goesOn }
      val atBound = not(e.own) and begun.bound > 0 and begun.waited >= begun.bound and not(begun.told)
      val keyed = EVENT_KEYS.contains(o.key)
      val ends = atBound and not(begun.goesOn)
      { row: { ...begun, key: o.key,
          told: begun.told or atBound, logged: begun.logged or (atBound and begun.recipient == "log"),
          due: not(keyed) or FAULT == "keyed-row-polled",
          attempts: inc(r.attempts, 7), delay: if (o.key == "backoff") backoffOf(r.attempts) else r.delay,
          live: not(ends), end: if (ends) "bound" else "" },
        tell: if (atBound and Set("architect", "controller").contains(begun.recipient)) begun.recipient else "" }
    }

  pure def firstFree(rows: List[Row]): int =
    if (rows.nth(0).kind == "") 0 else if (rows.nth(1).kind == "") 1 else if (rows.nth(2).kind == "") 2 else 3
  pure def write(w: World, r: Row): World = {
    val marked = { ...r, pauseMark: false, generation: if (r.generation == 0) w.env.generation else r.generation }
    { ...w, rows: w.rows.replaceAt(firstFree(w.rows), marked) }
  }
  pure def storedAfter(r: Row, o: Out): int =
    if (not(o.published)) r.stored
    else if (FAULT == "keyless-publish") inc(r.stored, 2)
    else 1

  // One run of row i: the executor, its outside effects (the listener's copy, a delivery wake),
  // then settle. A settle whose transaction does not commit leaves the row leased and due again
  // when its lease expires; what the run did outside the transaction stands.
  pure def runRow(w: World, i: int, answer: str): World = {
    val r = w.rows.nth(i)
    val x = execute(r, w.env, answer)
    val stored = storedAfter(x.row, x.out)
    val calls = if (answer != "-") r.calls + 1 else r.calls
    if (w.env.leaseLost) {
      ...w, env: { ...x.env, leaseLost: false }, rows: w.rows.replaceAt(i, { ...r, stored: stored, calls: calls, due: true })
    } else {
      val s = settle({ ...x.row, stored: stored, calls: calls, keep: if (x.out.published) x.out.keep else x.row.keep }, x.out)
      val follow = x.out.follow
      val v = { ...x.env,
        toldIssue: if (follow == "issue") inc(x.env.toldIssue, 2) else x.env.toldIssue,
        refusalNotices: if (follow == "architect") inc(x.env.refusalNotices, 2) else x.env.refusalNotices }
      val placed = { ...w, env: v, rows: w.rows.replaceAt(i, s.row) }
      if (s.tell == "") placed else write(placed, newRow("wait_bound", s.tell))
    }
  }

  // ---------------------------------------------------------------------------------------
  // The claim's and the issue's events, and the rows each one's transaction makes due.
  pure def expedite(rows: List[Row], signals: Set[str]): List[Row] =
    if (FAULT == "wake-after-commit") rows
    else rows.foldl(List(), (acc, r) => acc.append(
      if (r.live and r.waiting and signals.contains(r.key)) { ...r, due: true } else r))
  pure def firedKeys(a: Env, b: Env): Set[str] =
    (if (b.claim != a.claim or b.launch != a.launch or b.floor != a.floor or b.reviewHead != a.reviewHead
      or b.callback != a.callback) Set("claim") else Set())
      .union(if (b.claim == "ready" and a.claim != "ready") Set("ready") else Set())
      .union(if (a.start == "queued" and b.start != "queued") Set("start") else Set())
      .union(if (b.slot and not(a.slot)) Set("slot") else Set())
      .union(if (a.gate and not(b.gate)) Set("gate") else Set())
      .union(if (b.registered != a.registered) Set("controller") else Set())
      .union(if (b.architect and not(a.architect)) Set("architect") else Set())

  pure def heldEnv(v: Env, e: str): Env =
    if (e == "as-reviewer") { ...v, reviewer: true }
    else if (e == "as-forward") { ...v, forward: true, callback: "ok" }
    else if (e == "floor-blocks") { ...v, floor: "wait" }
    else if (e == "floor-read-fails") { ...v, floor: "error" }
    else if (e == "floor-ready") { ...v, floor: "ok" }
    else if (e == "head-changes") { ...v, reviewHead: "old" }
    else if (e == "head-read-fails") { ...v, reviewHead: "error" }
    else if (e == "machine-busy") { ...v, reviewHead: "busy" }
    else if (e == "head-current") { ...v, reviewHead: "current" }
    else if (e == "sent-at-next-launch") { ...v, sentLaunch: 2 }
    else if (e == "callback-fails") { ...v, callback: "error" }
    else if (e == "callback-ok") { ...v, callback: "ok" }
    else if (e == "credit-unnamed") { ...v, creditUnnamed: true }
    else if (e == "relaunch") { ...v, launch: 2, claim: "registered" }
    else v
  pure def envEffect(v: Env, e: str): Env =
    if (e == "release") { ...v, claim: "released", resume: false, pauseStopped: false }
    else if (e == "wake") { ...v, resume: true, start: "queued" }
    else if (e == "resume") { ...v, claim: "launching", resume: true }
    else if (e == "give-start") { ...v, start: "given", launch: 1,
      claim: if (Set("released", "looking").contains(v.claim)) "launching" else v.claim }
    else if (e == "slot-on") { ...v, slot: true }
    else if (e == "slot-off") { ...v, slot: false }
    else if (e == "gate-close") { ...v, gate: true }
    else if (e == "gate-open") { ...v, gate: false }
    else if (e == "park") { ...v, claim: "parked" }
    else if (e == "unpark") { ...v, claim: "launching" }
    else if (e == "first-launch") { ...v, claim: "launching", launch: 1 }
    else if (e == "register") { ...v, claim: "registered" }
    else if (e == "ready") { ...v, claim: "ready" }
    else if (e == "turn") { ...v, claim: "turn", resume: false,
      messageArrived: v.messageArrived or v.messagePending, messagePending: false }
    else if (e == "end-turn") { ...v, claim: if (v.suspendAtTurnEnd) "suspended" else "idle", suspendAtTurnEnd: false }
    else if (e == "takeover") { ...v, claim: "suspended", resume: false }
    else if (e == "fail") { ...v, claim: "failed", resume: false }
    else if (e == "retire") { ...v, claim: "retired", resume: false }
    else if (e == "leave-phase") { ...v, inPhase: false, start: if (v.start == "queued") "none" else v.start }
    else if (e == "leave-workflow") { ...v, inWorkflow: false }
    else if (e == "pause-on") { ...v, paused: true }
    else if (e == "pause-off") { ...v, paused: false }
    else if (e == "pause-stop") { ...v, claim: "released", resume: false, pauseStopped: true }
    else if (e == "architect-up") { ...v, architect: true }
    else if (e == "controller-register") { ...v, registered: true }
    else if (e == "controller-live") { ...v, controllerLive: true }
    else if (e == "controller-lapse") { ...v, controllerLive: false }
    else if (e == "approve") { ...v, superseded: true, gateVersion: inc(v.gateVersion, 3) }
    else if (e == "approve-other") { ...v, otherVersion: inc(v.otherVersion, 3) }
    else if (e == "lease-lost") { ...v, leaseLost: true }
    else heldEnv(v, e)

  // A direct Envoy message to the role (INFRA-3493, part p7b): the listener's wake, whose
  // wakeReleased takes a released claim of a wakeable issue and, from p7b, a claim the daemon
  // suspended between its production check's looks; the look schedule is not touched.
  pure def message(v: Env): Env =
    if ((v.claim == "looking" and FAULT != "look-message-waits") or (v.claim == "released" and v.inWorkflow and not(v.resume)))
      { ...v, resume: true, start: "queued", messagePending: true,
        lookAt: if (FAULT == "message-moves-look") inc(v.lookAt, 3) else v.lookAt }
    else { ...v, messagePending: true }

  // putGateTold persists each step and computes news, then tellGateMoved writes a message
  // only when the aggregate standing gate changes. Each step keeps its own version and
  // opening/move count; their sum is the message audience's aggregate sequence.
  pure def gateMove(w: World, open: bool, step: int): World = {
    val beforeClosed = w.env.gate or w.env.otherGate
    val changed = if (step == 0) { ...w.env, gate: not(open) } else { ...w.env, otherGate: not(open) }
    val afterClosed = changed.gate or changed.otherGate
    val emits = beforeClosed != afterClosed or FAULT == "gate-notifies-every-step"
    val v = if (not(emits)) changed
      else if (step == 0) { ...changed, gateSeq: changed.gateSeq + 1 }
      else { ...changed, otherSeq: changed.otherSeq + 1 }
    val moved = { ...w, env: v }
    if (not(emits) or not(w.env.inWorkflow)) moved
    else write(moved, { ...newRow("gate", "role"), open: not(afterClosed), gateStep: step,
      seq: v.gateSeq + v.otherSeq,
      version: if (step == 0) v.gateVersion else v.otherVersion, generation: v.generation })
  }

  // A leave (workflow's leave, part p7c): the issue leaves the workflow and every claim is
  // suspended, a claim in a turn at its turn's end. R1's leaves tell a role in a turn, on its own
  // topic, with the status and the generation; R3's leaves tell nobody.
  pure def leave(w: World, tells: bool): World = {
    val v = w.env
    val inTurn = v.claim == "turn"
    val left = { ...v, inWorkflow: false, suspendAtTurnEnd: inTurn,
      claim: if (inTurn or failedOrRetired(v)) v.claim else "suspended", resume: false }
    val told = tells and (inTurn or FAULT == "leave-tells-idle")
    if (told) write({ ...w, env: left }, newRow("leave", "role")) else { ...w, env: left }
  }

  // A review on the tree's pull request (Engine.review, part p7c): one row naming the review's
  // author, state and head, to the session holding the branch's role, or to the architect.
  pure def review(w: World, author: str, staleHead: bool): World = {
    val target = if (holds(w.env) or FAULT == "review-skips-architect") "role" else "architect"
    val routed = if (author == "ci" and FAULT == "review-by-app-dropped") w
      else write(w, { ...newRow("review", target), author: author,
        body: if (author == "person") "person body" else if (author == "ci") "CI body" else "App body",
        reviewState: if (author == "person") "changes_requested" else "commented",
        head: if (staleHead) 1 else 2, stale: staleHead and FAULT != "review-stale-unflagged" })
    routed
  }

  // ---------------------------------------------------------------------------------------
  // The plugin's refusal latch (INFRA-3551, part p2): claimRole answers a refusal by a live holder
  // with the holder and that the claim is retried once the listener reaps it, and records the
  // refusal; reassertRole and claimRole ask again on the next heartbeat when the holder named is no
  // longer live, a read that fails proving nothing; a role this session held that another live
  // session took is ended and latched.
  pure def latchSet(l: Latch): Latch =
    if (l.held) { ...l, answer: "holding" }
    else if (l.holder == "live")
      { ...l, refused: true, answer: if (FAULT == "role-set-says-holding") "holding" else "refused", answerHolder: "live", answerRetried: true }
    else { ...l, held: true, holder: "self", refused: false, answer: "holding", answerHolder: "", answerRetried: false }
  pure def heartbeat(l: Latch): Latch =
    if (l.refused and not(l.readFails) and (l.holder != "live" or FAULT == "latch-takes-live-role")
        and FAULT != "latch-never-clears")
      { ...l, held: true, holder: "self", refused: false }
    else if (l.held and l.holder == "live") { ...l, held: false, refused: true }
    else l
  pure def latchEffect(l: Latch, e: str): Latch =
    if (e == "set") latchSet(l)
    else if (e == "heartbeat") heartbeat(l)
    else if (e == "other-takes") { ...l, holder: "live" }
    else if (e == "holder-lapses") { ...l, holder: "lapsed" }
    else if (e == "holder-dies") { ...l, holder: "gone" }
    else if (e == "holder-reaped") { ...l, holder: "none" }
    else if (e == "read-fails") { ...l, readFails: true }
    else if (e == "read-ok") { ...l, readFails: false }
    else l

  // pi-envoy's settle (INFRA-5660 R1, part p2): a frame settles after message_end and a flush that
  // resolves; a flush that throws keeps every frame unsettled and answers progress; a session
  // manager with no flush settles at message_end; the listener offers nothing new at the bound;
  // a process that ends hands its unsettled frames to the next process.
  pure def framesEffect(f: Frames, e: str): Frames =
    if (e == "no-flush") { ...f, hasFlush: false }
    else if (e == "deliver") { ...f, began: true,
      offered: if (f.offered < MAX_FRAMES or FAULT == "frames-unbounded") inc(f.offered, MAX_FRAMES + 1) else f.offered }
    else if (e == "message-end") {
      val recorded = f.recorded + 1
      if (not(f.hasFlush) or FAULT == "settle-at-message-end")
        { ...f, offered: f.offered - 1, acked: inc(f.acked, 3), lost: if (f.storeOk) f.lost else inc(f.lost, 3) }
      else { ...f, recorded: recorded }
    }
    else if (e == "flush")
      (if (f.storeOk) { ...f, acked: cap(f.acked + f.recorded, 3), offered: f.offered - f.recorded, recorded: 0, progress: false }
       else { ...f, progress: true })
    else if (e == "store-fails") { ...f, storeOk: false }
    else if (e == "store-recovers") { ...f, storeOk: true }
    else if (e == "process-ends") { ...f, requeued: cap(f.requeued + (if (FAULT == "frames-dropped-at-exit") 0 else f.offered), 3), offered: 0, recorded: 0, progress: false }
    else f

  // The session-store report (INFRA-5660 R2, part p2): a claim's activity reports its store's
  // failure and its start, and a report that reads none clears it; each minute, a failure that has
  // stood a minute tells its issue's architect, at most once per claim an hour, unless more than
  // five claims began failing within five minutes, which tells the controller once and names them,
  // and no architect of a claim the burst names. A notice sent is never taken back.
  pure def reportDecision(p: Report, minutesPass: bool): Report = {
    val aged = p.claims.foldl(List(), (acc, c) => acc.append(
      if (c.ever and minutesPass) { ...c, age: inc(c.age, WINDOW + 1) } else c))
    val inBurst = aged.select(c => c.ever and c.age < WINDOW).length() > BURST
    val tellController = inBurst and not(p.burstTold)
    val named = aged.foldl(List(), (acc, c) => acc.append(
      if (inBurst and c.ever and c.age < WINDOW) { ...c, named: true } else c))
    val told = named.foldl(List(), (acc, c) => acc.append(
      if (minutesPass and c.failing and c.age >= 1 and not(c.told)
          and (not(c.named) or FAULT == "burst-tells-architects")
          and FAULT != "store-failure-told-at-once")
        { ...c, told: FAULT != "store-failure-told-repeatedly" } else c))
    val newly = told.indices().filter(i => told.nth(i).told and not(named.nth(i).told)).size()
      + (if (minutesPass and FAULT == "store-failure-told-repeatedly")
          named.select(c => c.failing and c.age >= 1 and not(c.named)).length() else 0)
    { claims: told, controllerTold: if (tellController or (inBurst and FAULT == "burst-told-each-minute")) p.controllerTold + 1 else p.controllerTold,
      architectTold: p.architectTold + newly, burstTold: p.burstTold or inBurst }
  }
  pure def reportEffect(p: Report, e: Event): Report =
    if (e.name == "fail-new") {
      val i = p.claims.indices().filter(i => not(p.claims.nth(i).ever)).fold(CLAIMS, (m, i) => if (i < m) i else m)
      val first = { ...CLEAN, failing: true, ever: true, told: FAULT == "store-failure-told-at-once" }
      reportDecision({ ...p, claims: p.claims.replaceAt(i, first),
        architectTold: if (FAULT == "store-failure-told-at-once") p.architectTold + 1 else p.architectTold }, false)
    }
    else if (e.name == "fail-again") reportDecision({ ...p,
      claims: p.claims.replaceAt(e.row, { ...p.claims.nth(e.row), failing: true, age: 0 }) }, false)
    else if (e.name == "clear") { ...p, claims: p.claims.replaceAt(e.row, { ...p.claims.nth(e.row), failing: false }) }
    else if (e.name == "minute") reportDecision(p, true)
    else if (e.name == "hour") { ...p, burstTold: false,
      claims: p.claims.foldl(List(), (acc, c) => acc.append({ ...c, told: false, named: false, age: WINDOW + 1 })) }
    else p

  // ---------------------------------------------------------------------------------------
  // Time: a tick adds one to each live waiting row's counted wait and to a hook prompt's hour,
  // except while the pause, the gate or the admission line holds it.
  pure def tick(w: World): World =
    { ...w, rows: w.rows.foldl(List(), (acc, r) => acc.append({
        val counts = r.live and heldBy(r, w.env) == ""
        { ...r,
          waited: if (counts and r.waiting) inc(r.waited, BOUND + 1) else r.waited,
          hour: if (counts and r.kind == "hook_prompt") inc(r.hour, HOUR + 1) else r.hour }
      })) }
  // The resume of a pause marks every live row of a kind it holds (MarkPauseHeldRows).
  pure def markPaused(rows: List[Row]): List[Row] =
    rows.foldl(List(), (acc, r) => acc.append(if (r.live and pauseHeld(r.kind)) { ...r, pauseMark: true } else r))
  // A ready restarts a kept prompt's hour (keptRoleMessageEnded counts from the later of the row's
  // making and the role's last ready).
  pure def readied(rows: List[Row]): List[Row] =
    rows.foldl(List(), (acc, r) => acc.append(if (r.kind == "hook_prompt") { ...r, hour: 0 } else r))
  // A restart: every row and its wait record are the store's and stand; the outbox keeps nothing
  // of a wait in memory.
  pure def restart(w: World): World =
    if (FAULT == "told-in-memory") { ...w, rows: w.rows.foldl(List(), (acc, r) => acc.append({ ...r, told: false })) } else w

  pure def effect(w: World, e: Event): World = {
    val n = e.name
    if (n == "run") runRow(w, e.row, e.answer)
    else if (n == "write") write(w, newRow(if (w.case == "role") "role_message"
      else if (w.case == "merge") (if (w.env.forward) "merge_forward" else "merge_queue_removal")
      else if (w.case == "controller") "controller_notice" else "dispatch_status", "role"))
    else if (n == "write-asks") write(w, { ...newRow("controller_notice", "role"), asks: true })
    else if (n == "move-back") write({ ...w, env: { ...w.env, start: "queued", inPhase: true } }, newRow("hook_prompt", "role"))
    else if (n == "close") gateMove(w, false, 0)
    else if (n == "open") gateMove(w, true, 0)
    else if (n == "close-other") gateMove(w, false, 1)
    else if (n == "open-other") gateMove(w, true, 1)
    else if (n == "leave") leave(w, true)
    else if (n == "leave-quiet") leave(w, false)
    else if (n == "rerun") { ...w, env: { ...w.env, generation: w.env.generation + 1, inWorkflow: true, inPhase: true,
      claim: "turn", suspendAtTurnEnd: false } }
    else if (n == "review") review(w, e.answer, e.row == 1)
    else if (n == "message") { ...w, env: message(w.env) }
    else if (n == "look") { ...w, env: { ...w.env, lookAt: inc(w.env.lookAt, 3) } }
    else if (n == "tick") tick(w)
    else if (n == "restart") restart(w)
    else if (w.case == "latch") { ...w, latch: latchEffect(w.latch, n) }
    else if (w.case == "frames") { ...w, frames: framesEffect(w.frames, n) }
    else if (w.case == "report") { ...w, report: reportEffect(w.report, e) }
    else {
      val v = envEffect(w.env, n)
      val rows = if (n == "pause-off") markPaused(w.rows) else if (n == "ready") readied(w.rows) else w.rows
      { ...w, env: v, rows: expedite(rows, firedKeys(w.env, v)) }
    }
  }

  // ---------------------------------------------------------------------------------------
  // Which events each case offers: its writers, its rows' runs, and the claim's and issue's events
  // that its decisions read. Cases share no state, so an event of one case changes nothing another
  // reads; every interleaving within a case is offered.
  pure val ROLE_ENV = Set("release", "wake", "resume", "give-start", "slot-on", "slot-off", "gate-close", "gate-open", "park", "unpark",
    "register", "ready", "turn", "fail", "leave-workflow", "pause-on", "pause-off", "pause-stop", "architect-up", "tick", "lease-lost")
  pure val GATE_ENV = Set("release", "resume", "register", "ready", "turn", "park", "unpark", "takeover", "fail", "leave-phase",
    "leave-workflow", "rerun", "approve", "approve-other", "pause-on", "pause-off", "pause-stop", "architect-up", "tick")
  pure val HOOK_ENV = Set("release", "give-start", "slot-on", "slot-off", "gate-close", "gate-open", "park", "unpark", "register",
    "ready", "turn", "takeover", "fail", "leave-phase", "leave-workflow", "pause-on", "pause-off", "tick")
  pure val MERGE_ENV = Set("first-launch", "release", "gate-close", "gate-open", "park", "unpark", "register", "ready", "takeover",
    "retire", "leave-phase", "pause-on", "pause-off", "architect-up", "tick", "as-reviewer", "as-forward",
    "floor-blocks", "floor-read-fails", "floor-ready", "head-changes", "head-read-fails", "head-current",
    "machine-busy", "sent-at-next-launch", "callback-fails", "callback-ok", "credit-unnamed", "relaunch")
  pure val CONTROLLER_ENV = Set("controller-register", "controller-live", "controller-lapse", "approve", "tick", "restart")
  pure val STATUS_ENV = Set("architect-up", "tick", "restart")
  pure val LEAVE_ENV = Set("turn", "end-turn", "release", "rerun", "architect-up", "tick")
  pure val REVIEW_ENV = Set("release", "register", "ready", "turn", "takeover", "fail", "gate-close", "gate-open", "architect-up", "tick")
  pure val LOOK_ENV = Set("give-start", "register", "ready", "turn")
  pure val LATCH_EVENTS = Set("set", "heartbeat", "other-takes", "holder-lapses", "holder-dies", "holder-reaped", "read-fails", "read-ok")
  pure val FRAME_EVENTS = Set("no-flush", "deliver", "message-end", "flush", "store-fails", "store-recovers", "process-ends")
  pure val ANSWERS = Set("-", "ok", "unnamed", "noholder", "unresponsive", "refused", "denied", "other", "elsewhere", "lookupfail", "notlive", "503")
  pure def runs(n: int): Set[Event] = 0.to(n - 1).map(i => ANSWERS.map(a => attempt(i, a))).flatten()
  pure def named(names: Set[str]): Set[Event] = names.map(n => ev(n))
  pure def eventsOf(c: str): Set[Event] =
    if (c == "role") named(ROLE_ENV.union(Set("write"))).union(runs(2))
    else if (c == "gate") named(GATE_ENV.union(Set("close", "open", "close-other", "open-other"))).union(runs(4))
    else if (c == "hook") named(HOOK_ENV.union(Set("move-back"))).union(runs(1))
    else if (c == "merge") named(MERGE_ENV.union(Set("write"))).union(runs(2))
    else if (c == "controller") named(CONTROLLER_ENV.union(Set("write", "write-asks"))).union(runs(1))
    else if (c == "status") named(STATUS_ENV.union(Set("write"))).union(runs(2))
    else if (c == "leave") named(LEAVE_ENV.union(Set("leave", "leave-quiet"))).union(runs(2))
    else if (c == "review") named(REVIEW_ENV).union(Set("app", "ci", "person").map(a => Set(at("review", 0, a), at("review", 1, a))).flatten()).union(runs(2))
    else if (c == "look") named(LOOK_ENV.union(Set("message", "look")))
    else if (c == "latch") named(LATCH_EVENTS)
    else if (c == "frames") named(FRAME_EVENTS)
    else named(Set("fail-new", "minute", "hour")).union(0.to(CLAIMS - 1).map(i => Set(at("fail-again", i, ""), at("clear", i, ""))).flatten())

  // The listener's (or Dispatch's) possible answers to a run that reaches it, by the claim the
  // answer is about.
  pure def answersFor(r: Row, v: Env): Set[str] =
    if (r.kind == "dispatch_status") Set("ok", "503", "refused")
    else if (r.kind == "controller_notice") (if (v.controllerLive) Set("lookupfail", "ok", "noholder", "unresponsive", "other") else Set("lookupfail", "notlive"))
    else if (r.kind == "wait_bound" or (r.kind == "review" and r.to == "architect") or (r.kind == "review" and not(holds(v)))) Set("ok", "other")
    else if (r.kind == "merge_queue_removal" or r.kind == "merge_forward" or r.kind == "review")
      (if (saidReady(v) or v.claim == "registered" or v.claim == "suspended")
        Set("ok", "unnamed", "elsewhere", "noholder", "unresponsive", "refused", "denied", "other")
       else Set("noholder", "unresponsive", "other"))
    else if (r.kind == "hook_prompt")
      (if (saidReady(v)) Set("ok", "noholder", "unresponsive", "other") else Set("noholder", "unresponsive", "other"))
    else if (saidReady(v)) Set("ok", "noholder", "unresponsive", "refused", "denied", "other")
    else if (v.claim == "registered") Set("noholder", "other")
    else Set("noholder", "unresponsive", "other")

  pure def gateRows(w: World): int = w.rows.select(r => r.kind == "gate").length()
  pure def kindRows(w: World, k: str): int = w.rows.select(r => r.kind == k).length()

  pure def envCan(v: Env, n: str): bool =
    if (n == "release") Set("ready", "turn", "idle").contains(v.claim) and v.claim != "turn"
    else if (n == "wake") v.claim == "released" and v.inWorkflow and not(v.resume)
    else if (n == "resume") v.claim == "released"
    else if (n == "give-start") v.start == "queued" and v.slot and not(v.gate)
    else if (n == "slot-on") not(v.slot)
    else if (n == "slot-off") v.slot
    else if (n == "gate-close") not(v.gate)
    else if (n == "gate-open") v.gate
    else if (n == "park") v.claim == "launching" and not(v.paused)
    else if (n == "unpark") v.claim == "parked"
    else if (n == "first-launch") v.claim == "queued"
    else if (n == "register") v.claim == "launching"
    else if (n == "ready") v.claim == "registered"
    else if (n == "turn") Set("ready", "idle").contains(v.claim)
    else if (n == "end-turn") v.claim == "turn"
    else if (n == "takeover") not(gone(v))
    else if (n == "fail" or n == "retire") not(failedOrRetired(v))
    else if (n == "leave-phase") v.inPhase
    else if (n == "leave-workflow") v.inWorkflow
    else if (n == "pause-on") not(v.paused)
    else if (n == "pause-off") v.paused
    else if (n == "pause-stop") v.paused and saidReady(v)
    else if (n == "architect-up") not(v.architect)
    else if (n == "controller-register") not(v.registered)
    else if (n == "controller-live") not(v.controllerLive)
    else if (n == "controller-lapse") v.controllerLive
    else true
  pure def pluginCan(w: World, e: Event): bool = {
    val n = e.name
    if (n == "set") not(w.latch.held)
    else if (n == "heartbeat") w.latch.refused or w.latch.held
    else if (n == "other-takes") w.latch.holder != "live"
    else if (n == "holder-lapses") w.latch.holder == "live" and not(w.latch.held)
    else if (n == "holder-dies") Set("live", "lapsed").contains(w.latch.holder) and not(w.latch.held)
    else if (n == "holder-reaped") w.latch.holder == "gone"
    else if (n == "read-fails") not(w.latch.readFails)
    else if (n == "read-ok") w.latch.readFails
    else if (n == "no-flush") not(w.frames.began) and w.frames.hasFlush
    else if (n == "deliver") w.frames.requeued < 3
    else if (n == "message-end") w.frames.recorded < w.frames.offered
    else if (n == "flush") w.frames.hasFlush and w.frames.recorded > 0
    else if (n == "store-fails") w.frames.storeOk
    else if (n == "store-recovers") not(w.frames.storeOk)
    else if (n == "process-ends") w.frames.offered > 0
    else if (n == "fail-new") w.report.claims.select(c => not(c.ever)).length() > 0
    else if (n == "fail-again") w.report.claims.nth(e.row).ever and not(w.report.claims.nth(e.row).failing)
    else if (n == "clear") w.report.claims.nth(e.row).failing
    else if (n == "minute") w.report.claims.select(c => c.ever).length() > 0
    else if (n == "hour") w.report.architectTold + w.report.controllerTold > 0
    else true
  }
  pure def canTake(w: World, e: Event): bool = {
    val v = w.env
    val n = e.name
    if (n == "idle") true
    else if (not(eventsOf(w.case).contains(e))) false
    else if (n == "run") {
      val r = w.rows.nth(e.row)
      val dueNow = r.due or (r.waiting and EVENT_KEYS.contains(r.key) and r.waited >= r.bound and not(r.told))
      val asks = execute(r, v, "-").out.o == "ask"
      r.live and dueNow and not(v.paused and pauseHeld(r.kind))
        and (if (e.answer == "-") not(asks) else asks and answersFor(r, v).contains(e.answer))
    }
    else if (n == "write") kindRows(w, "role_message") + kindRows(w, "merge_queue_removal") + kindRows(w, "merge_forward")
      + kindRows(w, "controller_notice") + kindRows(w, "dispatch_status") == 0
    else if (n == "write-asks") kindRows(w, "controller_notice") == 0
    else if (n == "move-back") kindRows(w, "hook_prompt") == 0
    else if (n == "close") not(v.gate) and (v.otherGate or gateRows(w) < 2)
    else if (n == "open") v.gate and (v.otherGate or gateRows(w) < 2)
    else if (n == "close-other") not(v.otherGate) and (v.gate or gateRows(w) < 2)
    else if (n == "open-other") v.otherGate and (v.gate or gateRows(w) < 2)
    else if (n == "leave" or n == "leave-quiet") v.inWorkflow
    else if (n == "rerun") not(v.inWorkflow) and v.generation < 2
    else if (n == "review") kindRows(w, "review") == 0
    else if (n == "message") not(v.messagePending) and not(v.messageArrived)
    else if (n == "look") v.lookAt < 2
    else if (n == "tick" or n == "restart") w.rows.select(r => r.live).length() > 0
    else if (n == "approve") (if (w.case == "gate") not(v.gate) and v.gateVersion < 3 else not(v.superseded))
    else if (n == "approve-other") not(v.otherGate) and v.otherVersion < 3
    else if (n == "lease-lost") not(v.leaseLost) and w.rows.select(r => r.live).length() > 0
    else if (n == "as-forward") not(v.forward) and kindRows(w, "merge_queue_removal") + kindRows(w, "merge_forward") == 0
    else if (n == "as-reviewer") v.forward and not(v.reviewer) and kindRows(w, "merge_forward") == 0
    else if (n == "sent-at-next-launch") v.forward and v.sentLaunch == 0 and kindRows(w, "merge_forward") == 0
    else if (n == "credit-unnamed") v.forward and not(v.creditUnnamed) and kindRows(w, "merge_forward") == 0
    else if (n == "callback-fails") v.callback == "ok"
    else if (n == "callback-ok") v.callback == "error"
    else if (n == "relaunch") v.launch == 1 and (saidReady(v) or v.claim == "registered")
    else if (Set("floor-blocks", "floor-read-fails", "floor-ready", "head-changes", "head-read-fails", "head-current", "machine-busy").contains(n)) v.reviewer
    else envCan(v, n) and pluginCan(w, e)
  }

  // ---------------------------------------------------------------------------------------
  // The monitors below read the world before an event, the event and the world after it. They
  // are written apart from the decisions above, from the requirements' own terms.

  // R4's table by group: every message kind and every write waits an hour and goes on; the
  // controller's own row and a wait_bound notice are logged; a hook prompt's bound is its hour.
  pure def groupBound(kind: str): int = if (kind == "hook_prompt") HOUR else BOUND
  pure def groupGoesOn(kind: str): bool = kind != "hook_prompt"
  pure def groupTells(r: Row): str =
    if (r.kind == "controller_notice" or r.kind == "wait_bound") "log"
    else if (r.to == "architect") "controller"
    else "architect"
  pure val NAMED_WAITS = Set("ready", "claim", "start", "slot", "gate", "controller", "architect", "time", "backoff")
  // Whether R4 counts the time of a tick for row r: not under the pause of a kind it holds, not
  // behind the closed gate over the start it waits for or over a released merger, not in the
  // admission line of a start that needs the slot.
  pure def counted(r: Row, v: Env): bool = {
    val paused = v.paused and Set("role_message", "gate", "hook_prompt", "merge_queue_removal", "merge_forward", "leave", "review", "wait_bound").contains(r.kind)
    val waitsForStart = (r.kind == "hook_prompt" and v.start == "queued")
      or (r.kind == "role_message" and v.claim == "released" and v.resume and v.start == "queued")
      or (r.kind == "review" and r.to == "role" and v.claim == "released" and v.start == "queued")
    val gated = (waitsForStart and v.gate) or (Set("merge_queue_removal", "merge_forward").contains(r.kind) and v.claim == "released" and v.gate)
    val inLine = (waitsForStart and not(v.slot) and r.kind != "merge_queue_removal")
      or (r.kind == "hook_prompt" and v.start == "given" and not(v.slot))
    not(paused or gated or inLine)
  }
  pure def bounds(rows: List[Row]): int = rows.select(r => r.kind == "wait_bound").length()
  pure def publishedBy(a: Row, b: Row): bool = b.stored > a.stored or (a.live and not(b.live) and b.end == "published")
  pure def woke(a: Env, b: Env): bool = (not(a.resume) and b.resume) or (a.claim == "released" and b.claim != "released")

  pure def monitor(a: World, e: Event, b: World): Set[str] = {
    val i = if (e.name == "run") e.row else 0
    val isRun = e.name == "run"
    val ra = a.rows.nth(i)
    val rb = b.rows.nth(i)
    val va = a.env
    val vb = b.env
    val settled = isRun and not(va.leaseLost)
    val retried = settled and rb.live and rb.waiting
    val firstWait = retried and not(ra.waiting)
    val newBounds = bounds(b.rows) - bounds(a.rows)
    val bounded = settled and ra.waiting and ra.bound > 0 and ra.waited >= ra.bound and not(ra.told)
      and ra.kind != "hook_prompt" and (rb.live or rb.end == "bound")
    val keyedBefore = ra.waiting and Set("ready", "claim", "start", "slot", "gate", "controller", "architect").contains(ra.key)
    val keyedAfter = retried and Set("ready", "claim", "start", "slot", "gate", "controller", "architect").contains(rb.key)
    val keysFired =
      (if (vb.claim != va.claim or vb.launch != va.launch or vb.floor != va.floor or vb.reviewHead != va.reviewHead
        or vb.callback != va.callback) Set("claim") else Set())
        .union(if (vb.claim == "ready" and va.claim != "ready") Set("ready") else Set())
        .union(if (va.start == "queued" and vb.start != "queued") Set("start") else Set())
        .union(if (vb.slot and not(va.slot)) Set("slot") else Set())
        .union(if (va.gate and not(vb.gate)) Set("gate") else Set())
        .union(if (vb.registered != va.registered) Set("controller") else Set())
        .union(if (vb.architect and not(va.architect)) Set("architect") else Set())
    val envEvent = not(isRun) and Set("role", "gate", "hook", "merge", "controller", "status", "leave", "review").contains(a.case)
    val debt = ra.pauseMark and va.pauseStopped and not(Set("suspended", "failed", "retired", "looking").contains(va.claim))
      and (va.claim != "released" or va.inWorkflow)
    val ready = Set("ready", "turn", "idle").contains(va.claim)
    val wakeOn = va.resume and va.inWorkflow and not(Set("suspended", "failed", "retired").contains(va.claim))
      and (va.claim != "released" or va.start == "queued")
    val published = isRun and publishedBy(ra, rb)
    val ended = isRun and ra.live and not(rb.live)
    val la = a.latch
    val lb = b.latch
    val fa = a.frames
    val fb = b.frames
    val pa = a.report
    val pb = b.report
    val gateSequence = va.gateSeq + va.otherSeq
    val gateClosed = va.gate or va.otherGate
    val gateVersion = if (ra.gateStep == 0) va.gateVersion else va.otherVersion
    Set(
      // R4: every row that waits records, when its wait begins, an event or a time it waits for,
      // its bound and the action at its bound, as the table's group gives them.
      { rule: "everyWaitingRowHasItsBoundAndAction", ok: not(firstWait) or (NAMED_WAITS.contains(rb.key)
          and rb.bound == groupBound(ra.kind) and rb.recipient == groupTells(rb) and rb.goesOn == groupGoesOn(ra.kind)) },
      // R4: the action tells one named recipient once, and the row goes on or ends as the table
      // says; a wait_bound notice's own bound only logs; a restart keeps the told mark.
      { rule: "aBoundTellsOnce", ok:
          (if (bounded) rb.told and (if (ra.recipient == "log") rb.logged and newBounds == 0
              else newBounds == 1 and b.rows.select(r => r.kind == "wait_bound" and r.live and r.to == ra.recipient and not(r.waiting)).length() >= 1)
             and rb.live == ra.goesOn
           else newBounds <= 0 or (isRun and ra.kind != "wait_bound" and newBounds == 1 and bounded))
          and a.rows.indices().forall(j => not(a.rows.nth(j).told) or b.rows.nth(j).told) },
      // R4: the transaction that writes the ending event makes its keyed row due; a keyed row
      // runs only at its event or its bound, and is not polled between them.
      { rule: "aKeyedRowIsNotPolled", ok:
          (not(isRun and keyedBefore) or ra.due or (ra.waited >= ra.bound and not(ra.told)))
          and (not(keyedAfter) or not(rb.due))
          and (not(envEvent) or b.rows.indices().forall(j => {
                val x = a.rows.nth(j)
                not(x.live and x.waiting and keysFired.contains(x.key)) or b.rows.nth(j).due })) },
      // R4: time under the pause, behind a closed design gate or in the admission line is not
      // counted toward a bound; any other tick is.
      { rule: "pauseGateAndLineTimeIsNotCounted", ok: e.name != "tick" or a.rows.indices().forall(j => {
          val x = a.rows.nth(j)
          val y = b.rows.nth(j)
          val counts = x.live and counted(x, va)
          (not(x.waiting) or y.waited == (if (counts) inc(x.waited, BOUND + 1) else x.waited))
            and (x.kind != "hook_prompt" or y.hour == (if (counts) inc(x.hour, HOUR + 1) else x.hour)) }) },
      // R4: each kind keeps the end rules main and its folded issues give it: no row ends at a
      // bound of a group that goes on; a role message with no live holder, a refused mode or a
      // denied grant ends; a hook prompt ends at a failed or retired claim and at its hour with no
      // wake coming, and at nothing else before its publish; a held message never ends for want of
      // a holder; a controller notice has no time end; a status write ends on its write or on a
      // permanent refusal, which tells the architect.
      { rule: "eachKindKeepsItsEnd", ok: (not(ended) or (
          rb.end != "bound" or not(groupGoesOn(ra.kind))) and (
          if (ra.kind == "role_message" and not(debt) and not(wakeOn) and va.claim != "released" and ready)
            (if (e.answer == "ok") rb.end == "published" else if (Set("noholder", "refused", "denied").contains(e.answer)) rb.end == "undelivered" else false)
          else if (ra.kind == "hook_prompt")
            Set("published", "unpublished").contains(rb.end) or (rb.end == "undelivered"
              and (Set("failed", "retired").contains(va.claim) or (ra.hour >= HOUR and not((va.claim == "released" and va.inWorkflow)
                or va.claim == "parked" or (va.claim == "launching" and va.resume))))
              and vb.toldIssue == inc(va.toldIssue, 2))
          else if (ra.kind == "merge_queue_removal")
            rb.end == "published" or (rb.end == "undelivered" and (not(va.inPhase) or not(va.inWorkflow) or Set("failed", "retired").contains(va.claim)))
          else if (ra.kind == "controller_notice") rb.end == "published" or (rb.end == "unpublished" and ra.asks and va.superseded)
          else if (ra.kind == "dispatch_status")
            (e.answer == "ok" and rb.end == "published") or (e.answer == "refused" and rb.end == "refused" and vb.refusalNotices == inc(va.refusalNotices, 2))
          else true))
        and not(isRun and ra.kind == "dispatch_status" and e.answer == "503" and not(va.leaseLost) and not(rb.live))
        and (not(isRun and ra.kind == "merge_queue_removal" and not(va.leaseLost)
          and (not(va.inPhase) or not(va.inWorkflow))) or (ended and rb.end == "undelivered")) },
      // INFRA-4480 R1: a hook prompt of a move back publishes, and wakes a released role, only once
      // the phase start that move queued has been given to its worker, in the issue's slot; until
      // then it waits and wakes nothing.
      { rule: "hookPromptOnlyAfterItsPhaseStart", ok: not(isRun and ra.kind == "hook_prompt") or (
          (not(rb.calls > ra.calls or woke(va, vb)) or (va.start == "given" and va.slot and va.inPhase))
          and (va.start != "queued" or (rb.live and not(woke(va, vb)) and rb.stored == ra.stored))
          and (not(published) or rb.keep)) },
      // INFRA-4480 R2 with R8's exception: a role message to a released role waits while a wake of
      // it is under way, publishing nothing and waking nothing; it ends as today with no wake under
      // way; it publishes, without keep, only once the claim has said it is ready again.
      { rule: "roleMessageWaitsForAWakeUnderWay", ok: not(isRun and ra.kind == "role_message" and not(debt) and not(va.leaseLost)) or (
          not(woke(va, vb)) and (not(published) or not(rb.keep))
          and (if (va.claim == "released" and wakeOn) rb.live and not(published)
               else if (va.claim == "released") ended and rb.end == "undelivered"
               else if (wakeOn and not(ready)) rb.live and not(published)
               else true)) },
      // INFRA-4480 R4: only the newest move of the gate, as the gate stands, of the holder's
      // generation, is published; a move a later one outran ends unpublished.
      { rule: "onlyTheNewestGateMoveIsPublished", ok:
          (not(Set("close", "open", "close-other", "open-other").contains(e.name)) or {
            val afterClosed = if (Set("close", "open").contains(e.name))
              e.name == "close" or va.otherGate else va.gate or e.name == "close-other"
            val emits = (va.gate or va.otherGate) != afterClosed and va.inWorkflow
            kindRows(b, "gate") - kindRows(a, "gate") == (if (emits) 1 else 0)
          })
          and (not(isRun and ra.kind == "gate") or (
            (not(published) or (ra.seq == gateSequence and ra.open == not(gateClosed)
              and (not(ra.open) or ra.version == gateVersion) and ra.generation == va.generation))
            and (not(ra.seq != gateSequence or ra.open == gateClosed or (ra.open and ra.version != gateVersion)
                or ra.generation != va.generation) or va.leaseLost or (ended and rb.end == "unpublished")))) },
      // INFRA-4480 R4: a gate move to a holder whose claim is released waits and wakes nothing; it
      // ends when the claim is taken over, fails or retires, or the issue leaves the phase or the
      // workflow; it is published, without keep, once the claim is ready again.
      { rule: "aGateMoveReachesItsReleasedHolder", ok: not(isRun and ra.kind == "gate" and not(debt) and not(va.leaseLost)) or (
          not(woke(va, vb)) and (not(rb.calls > ra.calls) or ready) and (not(published) or not(rb.keep))
          and (not(va.claim == "released" and va.inWorkflow and va.inPhase and ra.seq == gateSequence and ra.open == not(gateClosed)
              and (not(ra.open) or ra.version == gateVersion) and ra.generation == va.generation) or rb.live)) },
      // INFRA-3493 R1: a direct message to a role suspended between production-check looks wakes
      // it and arrives in its session; the look schedule does not change.
      { rule: "aMessageWakesACheckRole", ok: (not(e.name == "message" and va.claim == "looking")
          or (vb.resume and vb.start == "queued" and vb.messagePending))
        and (e.name == "look" or vb.lookAt == va.lookAt) },
      // INFRA-3433 R1-R3: a leave of R1 tells the role only when it is in a turn, on its own topic,
      // with its generation; R3's leaves tell nobody; the message reaches only a claim in a turn at
      // delivery, of its generation, and wakes nothing.
      { rule: "aLeaveTellsOnlyARoleInATurn", ok:
          (if (e.name == "leave") kindRows(b, "leave") - kindRows(a, "leave") == (if (va.claim == "turn") 1 else 0)
            and b.rows.indices().forall(j => b.rows.nth(j).kind != "leave" or b.rows.nth(j).generation <= va.generation)
           else if (e.name == "leave-quiet") kindRows(b, "leave") == kindRows(a, "leave")
           else true)
          and (not(isRun and ra.kind == "leave") or (not(woke(va, vb))
            and (not(rb.calls > ra.calls) or (va.claim == "turn" and ra.generation == va.generation))
            and (va.leaseLost or (va.claim == "turn" and ra.generation == va.generation) or (ended and rb.end == "undelivered")))) },
      // INFRA-3128 R1, R2: every review on the tree's pull request, by any identity, is one row to
      // the session holding the branch's role, naming its author and whether its head is stale, or
      // to the architect where no session holds the role; it is never ended undelivered.
      { rule: "everyReviewReachesTheBranchHolderOrTheArchitect", ok:
          (e.name != "review" or (kindRows(b, "review") == kindRows(a, "review") + 1
            and b.rows.indices().forall(j => {
              val r = b.rows.nth(j)
              r.kind != "review" or (r.author == e.answer and r.stale == (e.row == 1)
                and r.head == (if (e.row == 1) 1 else 2)
                and r.body == (if (e.answer == "person") "person body" else if (e.answer == "ci") "CI body" else "App body")
                and r.reviewState == (if (e.answer == "person") "changes_requested" else "commented")
                and r.to == (if (not(Set("suspended", "failed", "retired", "looking").contains(va.claim)) and va.claim != "queued") "role" else "architect")) })))
          and (not(ended and ra.kind == "review") or rb.end == "published")
          and (not(published and ra.kind == "review") or (if (rb.to == "role") ready or va.claim == "registered" else va.architect)) },
      // INFRA-3551 R-latch: a recorded refusal holds only while the holder it names is live; with
      // no holder, or one not live, the next heartbeat asks again; a live holder or a read that
      // failed keeps the refusal, so no session takes a role from a live one.
      { rule: "aRefusalHoldsOnlyWhileItsHolderLives", ok:
          (not(e.name == "heartbeat" and la.refused) or (
            if (not(la.readFails) and la.holder != "live") lb.held and not(lb.refused) and lb.holder == "self"
            else lb.refused and not(lb.held) and lb.holder == la.holder))
          and (not(lb.refused and not(la.refused)) or la.holder == "live")
          and (not(lb.held and lb.holder == "self" and not(la.held)) or la.holder != "live") },
      // INFRA-3551 R1-R3: envoy_role_set answers a refusal with the holder the listener names and
      // that the claim is retried when the listener reaps it, never "Now holding role"; a claim
      // that succeeds keeps today's answer.
      { rule: "aRefusedRoleSetSaysSo", ok: e.name != "set" or (
          if (not(la.held) and la.holder == "live") lb.answer == "refused" and lb.answerHolder == "live" and lb.answerRetried and not(lb.held)
          else lb.answer == "holding" and lb.held) },
      // INFRA-5660 R1: a frame is settled only after the session store wrote its message (message_end
      // and a flush that resolved), or at message_end where the session manager has no flush; a
      // failed flush settles nothing; at the bound nothing new is offered; an ended process's
      // unsettled frames are offered to the next one.
      { rule: "aFrameSettlesOnlyAfterItsStoreWrite", ok:
          (not(fb.acked > fa.acked) or (e.name == "flush" and fa.storeOk) or (e.name == "message-end" and not(fa.hasFlush)))
          and (not(fb.lost > fa.lost) or not(fa.hasFlush))
          and fb.offered <= MAX_FRAMES
          and (e.name != "process-ends" or fb.requeued == cap(fa.requeued + fa.offered, 3)) },
      // INFRA-5660 R2: a session-store failure that has stood a minute tells its architect once in
      // an hour; one that clears inside the minute, and one that fails again inside the hour, tell
      // nobody more; a claim a burst names tells no architect.
      { rule: "aStoreFailureIsToldOnceAfterAMinute", ok: a.case != "report" or (
          pb.architectTold - pa.architectTold == pb.claims.indices().filter(j => pb.claims.nth(j).told and not(pa.claims.nth(j).told)).size()
          and pb.claims.indices().forall(j => {
            val x = pa.claims.nth(j)
            val y = pb.claims.nth(j)
            (not(y.told and not(x.told)) or (e.name == "minute" and x.failing and x.age >= 0 and y.age >= 1 and not(y.named)))
              and (not(e.name == "minute" and x.failing and y.age >= 1 and not(x.told) and not(y.named)) or y.told)
          })) },
      // INFRA-5660 R2: more than five claims of one project beginning to fail within five minutes
      // tell the controller once.
      { rule: "aBurstTellsTheControllerOnce", ok: a.case != "report" or (
          pb.controllerTold - pa.controllerTold == (if (Set("minute", "fail-new", "fail-again").contains(e.name)
            and not(pa.burstTold) and pb.claims.select(c => c.ever and c.age < WINDOW).length() > BURST) 1 else 0)) },
      // deliverHeld as today: a held message reaches only the session of the claim's current,
      // registered launch, never a released claim, and a released role behind a closed gate is
      // not woken.
      { rule: "aHeldMessageReachesItsCurrentLaunch", ok: not(isRun and
          (Set("merge_queue_removal", "merge_forward").contains(ra.kind) or (ra.kind == "review" and rb.to == "role"))) or (
          (not(rb.calls > ra.calls) or (va.launch > 0 and (ready or Set("registered", "suspended").contains(va.claim))
            and va.launch >= va.sentLaunch and (not(va.reviewer) or (va.floor == "ok" and va.reviewHead == "current"))))
          and (not(published) or Set("ok", "unnamed").contains(e.answer))
          and (not(va.claim == "released" and va.gate) or not(woke(va, vb)))
          and (va.callback != "error" or rb.live)
          and (not(ended and rb.end == "published" and va.callback == "ok") or
            rb.toldLaunch == (if (e.answer == "ok" or va.creditUnnamed) va.launch else 0))) },
      // controllerNotice as today: a controller notice is published only to the registered
      // controller session holding the controller's role live.
      { rule: "aControllerNoticeReachesTheRegisteredController", ok: not(isRun and ra.kind == "controller_notice") or (
          not(published) or (va.registered and va.controllerLive and e.answer == "ok")) },
      // R4: an end the daemon cannot see keeps the doubling retry: 1 s doubled per attempt, at
      // most 64 s.
      { rule: "anUnseenEndKeepsItsDoublingRetry", ok: not(retried and rb.key == "backoff") or (
          rb.delay == (if (ra.attempts >= 6) CAP else if (ra.attempts == 5) 32 else if (ra.attempts == 4) 16
            else if (ra.attempts == 3) 8 else if (ra.attempts == 2) 4 else if (ra.attempts == 1) 2 else 1)
          and rb.attempts == inc(ra.attempts, 7)) },
      // settle's lease: a run whose settle did not commit runs again under the same row key, and
      // the listener stores one copy of the row's message.
      { rule: "aRetriedPublishIsStoredOnce", ok: b.rows.indices().forall(j => b.rows.nth(j).stored <= 1) }
    ).filter(r => not(r.ok)).map(r => r.rule)
  }

  var w: World
  var broken: Set[str]
  var last: Event
  var scenario: int
  var pc: int
  pure def started(c: str): World = {
    val v = if (c == "merge") { ...ENV, claim: "queued", launch: 0 }
      else if (c == "leave") { ...ENV, claim: "turn" }
      else if (c == "look") { ...ENV, claim: "looking", inWorkflow: false }
      else ENV
    { case: c, env: v, rows: List(NO_ROW, NO_ROW, NO_ROW, NO_ROW), latch: LATCH, frames: FRAMES, report: REPORT }
  }
  action reset(c: str, which: int): bool = all { w' = started(c), broken' = Set(), last' = ev("init"), scenario' = which, pc' = 0 }
  action take(e: Event): bool = {
    val after = effect(w, e)
    all {
      canTake(w, e),
      w' = after,
      broken' = broken.union(monitor(w, e, after)),
      last' = e,
      scenario' = scenario,
      pc' = cap(pc + 1, MAX_EVENTS),
    }
  }
}
