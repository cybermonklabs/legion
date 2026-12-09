module pod_protocol {
  import pod_policy.* from "./policy"
  const MAX_PODS: int
  const MAX_ROUNDS: int
  const HORIZON: int
  pure def cap(n: int, bound: int): int = if (n > bound) bound else n
  type Round = { id: int, ordinal: int, pod: int, opened: int, end: int, fixed: bool,
    askEnd: int, pause: int, askPause: int, heldAt: int, heldFor: int, boundLogged: bool,
    old: int, queued: int, published: int, withdrawn: int, tasksSent: int }
  pure val emptyRound: Round = { id: 0, ordinal: 0, pod: 1, opened: -1, end: -1,
    fixed: true, askEnd: -1, pause: 0, askPause: 0, heldAt: -1, heldFor: 0,
    boundLogged: false, old: 0, queued: 0, published: 0, withdrawn: 0, tasksSent: 0 }
  type Stop = { active: bool, kind: str, asked: int, pause: int, next: bool, turns: int,
    end: str, bounded: bool, owed: bool, resumed: bool, source: str, cause: str, waitedKinds: Set[str] }
  pure val noStop: Stop = { active: false, kind: "", asked: -1, pause: 0, next: false,
    turns: 0, end: "", bounded: false, owed: false, resumed: false, source: "", cause: "", waitedKinds: Set() }
  type Diagnostic = { pod: int, lastAnswer: int, conditions: List[{ name: str, status: str, at: int }],
    containers: List[{ name: str, restarts: int, lastState: str, at: int }], node: str,
    cpu: int, memory: int, metrics: str, execPod: str, execNeighbour: str }
  pure val NO_DIAGNOSTIC: Diagnostic = { pod: 0, lastAnswer: -1, conditions: List(),
    containers: List(), node: "", cpu: -1, memory: -1, metrics: "", execPod: "", execNeighbour: "" }
  pure val diagnosticFacts: Diagnostic = { pod: 0, lastAnswer: -1,
    conditions: List({ name: "Ready", status: "True", at: 41 }),
    containers: List({ name: "roles", restarts: 2, lastState: "OOMKilled", at: 35 }),
    node: "node-a", cpu: 27, memory: 512, metrics: "point", execPod: "timeout", execNeighbour: "ok" }
  type Hang = { lastAnswer: int, connected: bool, running: bool, detected: bool, target: int,
    lastHang: int, facts: Diagnostic, diagnostics: Diagnostic, metrics: str, comment: bool, noticeRecord: Diagnostic,
    deletes: int, grace: int, architect: int, controller: int, suspended: bool,
    relaunches: int, oldConnection: int, boundConnection: int, streamEvents: List[str], refusal: str }
  pure val noHang: Hang = { lastAnswer: 0, connected: true, running: true, detected: false, target: 0,
    lastHang: -1, facts: diagnosticFacts, diagnostics: NO_DIAGNOSTIC, metrics: "point", comment: true, noticeRecord: NO_DIAGNOSTIC,
    deletes: 0, grace: -1, architect: 0, controller: 0, suspended: false, relaunches: 0,
    oldConnection: 0, boundConnection: 1, streamEvents: List(), refusal: "" }
  type Services = { pgEnabled: bool, natsEnabled: bool, pg: bool, nats: bool,
    identity: int, downAt: int, lock: int, envPG: bool, envNATS: bool }
  pure val noServices: Services = { pgEnabled: true, natsEnabled: false, pg: true, nats: false,
    identity: 1, downAt: -1, lock: -1, envPG: true, envNATS: false }
  type Keys = { annotation: bool, was: List[int], current: List[int], readable: Set[int],
    reasons: Set[str], reads: Set[str], readCalls: int }
  pure val keys: Keys = { annotation: true, was: List(1, 1), current: List(1, 1),
    readable: Set(0, 1), reasons: Set(), reads: Set(), readCalls: 0 }
  pure val capacity: Capacity = { ownProject: true, phase: "Running", scheduled: "True",
    reason: "", transition: 0, created: 0, now: 0, timeout: 120,
    missingClaim: false, unbound: false, mountsClaim: true, rwop: false }
  pure val launchView: LaunchView = { live: true, stuck: false, replacement: "", shapeDrift: false,
    moved: false, covered: true, account: false, installing: false, leak: false, image: false,
    lacks: false, binding: "ok", ready: true, owned: true, olderTargetGone: false,
    roundEnds: false, templateRead: true, reviewerFloor: true, storeMoved: false,
    credential: true, resumeValid: true }
  pure val idleView: IdleView = { found: true, releasing: false, workflow: true,
    ordinaryWorkflow: true, leftChild: false, isRoot: true, awaiting: false, answered: false,
    paused: false, pauseHeld: false, pauseUnused: false, look: false, retro: false,
    roleStop: false, issueStop: false, checkQueued: false, waiting: false, imageRead: true,
    repositoryMoved: false, quiet: true, decline: "", declineStands: false,
    unpushedStands: false, keptVolume: false, sandbox: true, newestTurn: 0,
    roles: List(role(1), role(2)) }
  type Pod = { now: int, pod: int, roles: List[Role], paused: bool, pauseID: int,
    round: Round, stop: Stop, hang: Hang, services: Services, keys: Keys, capacity: Capacity,
    launch: LaunchView, decision: Decision, permit: Permit, stopped: int, replacements: int,
    lastEndedPod: int, lastEndedGeneration: int, lastEndedCause: str, logs: int,
    grace: int, drift: str, ownership: str, driftRead: str, boot: bool,
    limit: int, openSlots: int, minuteBudget: int, budgetAt: int, charged: int, explicitHold: bool, deciding: bool, decline: bool,
    disk: str, diskAt: int, allHeads: bool, allHeadsRead: bool, recordWritable: bool,
    runtimeResult: str, recordedAct: int, actTaken: bool, lastLaunch: str, launchReason: str,
    launchAsked: int, launchTold: bool, architect: int, launchCharge: int, deadline: bool,
    stale: bool, unknownField: bool, completion: int, refusal: str,
    idle: IdleView, idleDecision: IdleDecision }
  pure val initial: Pod = { now: 0, pod: 1, roles: List(role(1), role(2)), paused: false, pauseID: 0,
    round: emptyRound, stop: noStop, hang: noHang, services: noServices, keys: keys, capacity: capacity,
    launch: launchView, decision: hold("none", -1, ""), permit: NO_PERMIT,
    stopped: 0, replacements: 0, lastEndedPod: 0, lastEndedGeneration: 0, lastEndedCause: "", logs: 0,
    grace: 1800, drift: "none", ownership: "recorded", driftRead: "read", boot: false,
    limit: 2, openSlots: 2, minuteBudget: 2, budgetAt: -50, charged: 0, explicitHold: false, deciding: false, decline: false,
    disk: "clean", diskAt: -1, allHeads: false, allHeadsRead: true, recordWritable: true,
    runtimeResult: "ok", recordedAct: 0, actTaken: false, lastLaunch: "", launchReason: "",
    launchAsked: -1, launchTold: false, architect: 0, launchCharge: 1, deadline: false,
    stale: false, unknownField: false, completion: 0, refusal: "",
    idle: idleView, idleDecision: idleHold("none") }
  pure def replaceRole(p: Pod, i: int, r: Role): Pod = { ...p, roles: p.roles.replaceAt(i, r) }
  pure def room(p: Pod): bool = waitsForRoom({ ...p.capacity, now: p.now })
  pure def roomHolds(p: Pod): bool = room(p) and (p.round.heldFor < 10800 or FAULT == "room-forever")
  pure def bound(p: Pod): int = p.round.end + p.round.pause
  pure def past(p: Pod): bool = p.round.opened >= 0 and p.now >= bound(p)
  pure def view(p: Pod, kind: str): View = { roles: if (Set("pause", "leave", "look", "refresh").contains(kind)) List(p.roles.nth(0)) else p.roles,
    pod: p.pod, at: p.now, askedAt: if (kind == "launch") p.launchAsked else p.stop.asked,
    bound: bound(p), disk: p.disk, breaking: p.drift == "breaking", allHeads: p.allHeads,
    allHeadsRead: p.allHeadsRead, room: roomHolds(p), paused: p.paused,
    explicitHold: p.explicitHold, unanswered: p.roles.exists(r => r.live and r.round == p.round.id and not(r.answered)),
    launching: 0, secondTurnEnded: p.stop.next and not(p.roles.nth(0).turn) and p.roles.nth(0).turns > p.stop.turns,
    reportWait: p.roles.nth(0).endedAt >= p.stop.asked and p.roles.nth(0).endedAt >= 0
      and p.roles.nth(0).reportAt <= p.roles.nth(0).endedAt and p.now < p.roles.nth(0).endedAt + 10
      and p.now < p.stop.asked + 600,
    readyRemade: false }
  pure def recordDecision(p: Pod, d: Decision): Pod =
    { ...p, decision: d, logs: cap(p.logs + (if (FAULT == "unlogged-decision") 0 else 1), 4) }
  pure def permitted(p: Pod, kind: str): Pod =
    { ...p, permit: { kind: kind, target: p.pod, at: p.now } }
  // Runtime refusal and current target/generation fences remain distinct from the permit.
  pure def stopRole(p: Pod, kind: str): Pod = {
    val r = p.roles.nth(0)
    if (not(accepts(p.permit, p.pod)) or p.runtimeResult == "refused" or not(r.hasProcess)) p
    else replaceRole({ ...p, stopped: cap(p.stopped + 1, 4), lastEndedPod: p.pod,
      lastEndedGeneration: r.generation, lastEndedCause: kind }, 0,
      { ...r, live: false, state: "suspended", turn: false, hasProcess: false })
  }
  pure def clearRound(p: Pod, withdrew: bool): Pod = {
    val send = p.roles.filter(r => r.pending and not(r.turn) and r.live).length()
    { ...p, boot: false, openSlots: if (p.round.id != 0) cap(p.openSlots + 1, p.limit) else p.openSlots,
      round: { ...p.round, old: p.round.id, id: 0, opened: -1, end: -1,
        askEnd: -1, pause: 0, askPause: 0, queued: 0, published: 0,
        withdrawn: if (withdrew) p.round.id else p.round.withdrawn,
        tasksSent: cap(p.round.tasksSent + send, 4) },
      roles: p.roles.map(r => { ...r, round: 0, asked: false, answered: false, head: "", leftRound: 0,
        delivered: r.delivered or (r.pending and r.live and not(r.turn) and FAULT != "lose-held-task") }) }
  }
  pure def replacePod(p: Pod, kind: str): Pod = {
    if (not(accepts(p.permit, p.pod)) or (not(p.recordWritable) and FAULT != "ignore-record-refusal") or p.pod >= MAX_PODS) p
    else if (p.runtimeResult == "refused") { ...p, recordedAct: p.pod, actTaken: false }
    else if (p.runtimeResult == "after-suspend") { ...p, recordedAct: p.pod, actTaken: true, ownership: "none" }
    else { ...p, pod: p.pod + 1, lastEndedPod: p.pod, lastEndedGeneration: p.roles.nth(0).generation,
      lastEndedCause: kind, replacements: cap(p.replacements + 1, 3),
      recordedAct: p.pod, actTaken: true, ownership: "recorded",
      round: { ...p.round, ordinal: 0, heldAt: -1, heldFor: 0, boundLogged: false },
      services: { ...p.services, identity: p.pod + 1, lock: -1 },
      roles: p.roles.map(r => { ...r, live: false, hasProcess: false, turn: false, leftRound: r.round }) }
  }
  pure def openRound(p: Pod, legacy: bool): Pod = {
    val n = p.round.ordinal + 1
    val id = p.pod * 100 + (if (FAULT == "reuse-round-id") 1 else n)
    { ...p, round: { ...p.round, id: id, ordinal: n, pod: p.pod, opened: p.now,
        end: p.now + p.grace, fixed: not(legacy), pause: 0, askPause: 0, askEnd: -1, queued: id, published: 0 },
      boot: false, openSlots: p.openSlots - 1, minuteBudget: if (legacy) p.minuteBudget else p.minuteBudget - 1,
      budgetAt: if (legacy) p.budgetAt else p.now, charged: cap(p.charged + (if (legacy) 0 else 1), 3),
      roles: p.roles.map(r => { ...r, round: id, asked: false, answered: false, head: "", leftRound: 0 }) }
  }
  pure def noteRoom(p: Pod): Pod = {
    val first = p.round.heldAt < 0
    val expired = room(p) and p.round.heldFor >= 10800 and not(p.round.boundLogged)
    { ...p, round: { ...p.round, heldAt: if (first) p.now else p.round.heldAt,
        boundLogged: p.round.boundLogged or expired },
      logs: cap(p.logs + (if (FAULT == "unlogged-decision") 0 else 1 + (if (expired) 1 else 0)), 4) }
  }
  pure def endRound(p: Pod, atLaunch: bool): Pod = {
    if (p.round.pod != p.pod) p
    else {
      val v = view(p, "round")
      val d = disruption(v, "round")
      val due = past(p) or (not(v.unanswered or turns(v) or strictWork(v)))
      val observed = recordDecision(p, d)
      if (not(due)) observed
      else if (roomHolds(p) and FAULT != "ignore-room-end") clearRound(noteRoom(observed), true)
      else if (atLaunch and p.roles.nth(1).live and p.roles.nth(1).pod == p.round.pod) observed
      else if (d.answer != "allow" and FAULT != "ignore-room-end") observed
      else if (p.diskAt >= 0 and p.roles.exists(r => r.turnAt > p.diskAt) and FAULT != "ignore-new-turn") observed
      else if (not(p.recordWritable)) observed
      else {
        val taken = replacePod(permitted(observed, "round"), "round")
        if (taken.pod != p.pod) clearRound(taken, false) else taken
      }
    }
  }
  pure def sweep(input: Pod): Pod = {
    val p = if (room(input) and input.round.heldAt >= 0 and input.round.heldFor >= 10800
      and not(input.round.boundLogged)) noteRoom(input) else input
    if (Set("none", "split", "held").contains(p.ownership)) p
    else if (p.round.id != 0 and p.round.pod != p.pod) clearRound(p, false)
    else if (p.driftRead == "gone") if (p.round.id != 0) clearRound(p, false) else p
    else if (p.driftRead == "unread") {
      if (p.round.id != 0 and past(p)) { ...p, decision: hold("unread-pod", -1, "controller") } else p
    } else if (p.round.id != 0) {
      if (p.boot and Set("none", "draining").contains(p.drift)) { ...clearRound(p, false), boot: false }
      else endRound({ ...p, boot: false,
        round: if ((not(p.round.fixed) and FAULT != "freeze-legacy") or FAULT == "moving-round-end") { ...p.round, end: p.round.opened + p.grace } else p.round }, false)
    } else if (not(Set("breaking", "waiting").contains(p.drift)) or p.paused or p.explicitHold or p.deciding) p
    else if (roomHolds(p) and FAULT != "ignore-room-open") {
      val noted = noteRoom(p)
      if (FAULT == "charge-room-hold") { ...noted, charged: cap(p.charged + 1, 3),
        openSlots: p.openSlots - 1, minuteBudget: p.minuteBudget - 1 } else noted
    } else if (p.openSlots <= 0 or p.minuteBudget <= 0 or p.now < p.budgetAt + 50 or p.round.ordinal >= MAX_ROUNDS or (p.drift == "waiting" and p.decline)) p
    else openRound(p, false)
  }
  pure def askStop(p: Pod, kind: str): Pod =
    if (p.stop.active and p.stop.kind == kind) p
    else { ...p, stop: { ...noStop, active: true, kind: kind, asked: p.now,
      pause: if (kind == "pause") p.pauseID else 0, turns: p.roles.nth(0).turns } }
  pure def decideStop(p: Pod): Pod = {
    if (not(p.stop.active)) p
    else if (p.stop.kind == "pause" and not(p.paused)) { ...p, stop: { ...p.stop, active: false, end: "cancelled" } }
    else if (Set("failed", "retired").contains(p.roles.nth(0).state))
      { ...p, stop: { ...p.stop, active: false, end: "failed" } }
    else if (p.roles.nth(0).state == "suspended")
      { ...p, stop: { ...p.stop, active: false, end: "taken_over" } }
    else if (p.roles.nth(0).state == "queued" and not(p.roles.nth(0).hasProcess))
      { ...p, stop: { ...p.stop, active: false, end: "stopped" } }
    else {
      val r = p.roles.nth(0)
      val d = disruption(view(p, p.stop.kind), p.stop.kind)
      val observed = recordDecision(p, d)
      if (d.answer != "allow") {
        if (d.reason == "background") { ...observed, stop: { ...p.stop, next: true,
          turns: if (p.stop.next) p.stop.turns else r.turns, waitedKinds: p.stop.waitedKinds.union(r.kinds) } }
        else observed
      } else {
        val stopped = stopRole(permitted(observed, p.stop.kind), p.stop.kind)
        if (stopped.stopped == p.stopped) stopped
        else { ...stopped, stop: { ...p.stop, active: false, end: "stopped", bounded: d.bounded,
          owed: p.stop.kind == "pause" and d.bounded and FAULT != "lose-pause-launch",
          source: if (p.stop.kind == "pause") "released" else p.stop.kind,
          cause: if (p.stop.kind == "pause" and FAULT != "pause-cause") "pause" else "released" },
          architect: cap(p.architect + (if (p.stop.kind == "leave") 1 else 0), 3) }
      }
    }
  }
  pure def launch(p: Pod): Pod = {
    val d = launchDecision(p.launch)
    val started = if (p.launchAsked < 0) { ...p, launchAsked: p.now } else p
    if (d.answer != "replace") {
      val kept = if (d.answer == "keep") replaceRole(started, 0, { ...p.roles.nth(0), pod: p.pod }) else started
      { ...kept, lastLaunch: d.answer, launchReason: d.reason }
    }
    else {
      val gate = disruption(view(started, "launch"), "launch")
      val observed = recordDecision(started, gate)
      if (gate.answer != "allow") { ...observed, lastLaunch: "held", deadline: FAULT == "held-deadline",
        launchTold: p.launchTold or gate.recipient == "architect",
        architect: cap(p.architect + (if (gate.recipient == "architect" and (not(p.launchTold) or FAULT == "repeat-launch-notice")) 1 else 0), 3),
        launchCharge: if (FAULT == "charge-held-launch") p.launchCharge + 1 else p.launchCharge }
      else {
        val ended = replacePod(permitted(observed, "launch"), "launch")
        val located = if (ended.pod != p.pod) replaceRole(ended, 0, { ...ended.roles.nth(0), pod: ended.pod }) else ended
        { ...located, lastLaunch: if (ended.pod != p.pod) "replaced" else "refused", launchReason: d.reason,
          logs: cap(ended.logs + (if (ended.pod != p.pod) 1 else 0), 4) }
      }
    }
  }
  pure def diagnose(p: Pod): Pod = {
    val record = { ...p.hang.facts, pod: p.pod, lastAnswer: p.hang.lastAnswer, metrics: p.hang.metrics }
    { ...p, hang: { ...p.hang, diagnostics: if (FAULT == "missing-hang-record") { ...record, containers: List(), node: "" } else record } }
  }
  pure def replaceHung(p: Pod): Pod = {
    if (not(p.hang.detected) or p.hang.target != p.pod or p.hang.diagnostics.pod != p.pod) p
    else {
      val second = p.hang.lastHang >= 0 and p.now - p.hang.lastHang < 21600
      val taken = replacePod(permitted(recordDecision(p, disruption(view(p, "hung"), "hung")), "hung"), "hung")
      if (taken.pod == p.pod) { ...taken, refusal: "delete-refused" }
      else { ...taken, hang: { ...p.hang, lastHang: p.now, lastAnswer: p.now, detected: false, target: 0,
          diagnostics: NO_DIAGNOSTIC, noticeRecord: if (p.hang.comment) NO_DIAGNOSTIC else p.hang.diagnostics,
          deletes: p.hang.deletes + 1, grace: if (FAULT == "hung-delete-grace") 30 else 0,
          architect: p.hang.architect + 1, controller: p.hang.controller + 1,
          suspended: second and FAULT != "second-hang-relaunch",
          relaunches: p.hang.relaunches + (if (second and FAULT != "second-hang-relaunch") 0 else p.roles.length()) },
        roles: taken.roles.map(r => { ...r, session: if (FAULT == "hung-forgets-session") 0 else r.session,
          state: if (second and FAULT != "second-hang-relaunch") "suspended" else "launching" }) }
    }
  }
  pure def advance(p: Pod, seconds: int): Pod = {
    val at = cap(p.now + seconds, 64801)
    val dt = at - p.now
    val restartService = p.services.natsEnabled and not(p.services.nats) and p.services.downAt >= 0
      and at >= p.services.downAt + 10 and FAULT != "nats-no-restart"
    { ...p, now: at,
      minuteBudget: if (at >= p.budgetAt + 50) p.limit else p.minuteBudget,
      round: { ...p.round, pause: p.round.pause + (if (p.paused and p.round.id != 0) dt else 0),
        heldFor: cap(p.round.heldFor + (if (p.round.heldAt >= 0 and (not(p.paused) or FAULT == "count-paused-room")) dt else 0), 10800) },
      services: if (restartService) { ...p.services, nats: true } else p.services }
  }
  pure val EVENTS = Set("tick", "ten-seconds", "almost-five-minutes", "five-minutes", "ten-minutes", "half-hour", "three-hours", "six-hours",
    "turn", "end-turn", "peer-turn", "peer-end", "running", "background-job", "settled", "no-report", "stale-report", "old-launch-report", "peer-running", "peer-settled",
    "pause", "resume", "ask-pause", "ask-leave", "ask-look", "decide-stop", "refresh", "direct", "failure", "idle", "orphan", "zero-permit", "wrong-permit",
    "breaking-drift", "waiting-drift", "draining-drift", "no-drift", "sweep", "ask-round", "answer", "peer-answer", "foreign-answer", "left-answer", "late-answer", "late-ask", "late-end", "end-round", "held-task", "legacy-round",
    "room-on", "room-off", "missing-claim", "unbound-claim", "rwop-claim", "other-project", "short-grace", "long-grace", "restart",
    "dirty-disk", "clean-disk", "unread-disk", "read-disk", "unread-record", "read-record", "runtime-refused", "runtime-ok", "after-suspend", "finish-act", "hold-on", "hold-off", "split-pods", "one-pod", "pod-unread", "pod-read", "pod-gone", "no-owner", "limit-zero", "limits-free", "slots-full", "minute-empty",
    "remake-pod", "hello-rebind", "bad-binding", "binding-error", "disk-shape", "missing-slot", "bad-template", "launch", "role-replace",
    "heartbeat", "disconnect", "detect-hang", "diagnose", "replace-hung", "metrics-absent", "comment-refused", "not-running", "running-pod", "new-generation", "worker-hello",
    "services-on", "services-off", "nats-dies", "lock-first", "lock-second", "unlock", "change-key", "same-key", "no-digest", "digest-read-refused", "drift-sweep", "completion", "old-contract", "unknown-field")
  pure def enabled(p: Pod, e: str): bool =
    if (e == "turn") p.roles.nth(0).live and not(p.roles.nth(0).turn) and p.roles.nth(0).turns < 3
    else if (e == "end-turn") p.roles.nth(0).turn
    else if (e == "peer-turn") p.roles.nth(1).live and not(p.roles.nth(1).turn)
    else if (e == "peer-end") p.roles.nth(1).turn
    else if (e == "ask-pause") p.paused
    else if (Set("answer", "peer-answer", "left-answer", "ask-round", "end-round").contains(e)) p.round.id != 0
    else if (e == "legacy-round") p.round.id == 0 and p.round.ordinal < MAX_ROUNDS
    else if (e == "remake-pod") p.pod < MAX_PODS
    else if (e == "role-replace" or e == "new-generation") p.roles.nth(0).generation < 3
    else if (e == "nats-dies") p.services.nats
    else if (e == "replace-hung") p.hang.detected and p.pod < MAX_PODS
    else true
  pure def effect(p: Pod, e: str): Pod = {
    val r = p.roles.nth(0)
    val peer = p.roles.nth(1)
    if (e == "tick") advance(p, 1)
    else if (e == "almost-five-minutes") advance(p, 299)
    else if (e == "ten-seconds") advance(p, 10)
    else if (e == "five-minutes") advance(p, 300)
    else if (e == "ten-minutes") advance(p, 600)
    else if (e == "half-hour") advance(p, 1800)
    else if (e == "three-hours") advance(p, 10800)
    else if (e == "six-hours") advance(p, 21600)
    else if (e == "turn") replaceRole(p, 0, { ...r, turn: true, state: "working", turnAt: p.now, turns: r.turns + 1 })
    else if (e == "end-turn") replaceRole(p, 0, { ...r, turn: false, state: "idle", endedAt: p.now,
      delivered: r.delivered or (r.pending and r.round == 0) })
    else if (e == "peer-turn") replaceRole(p, 1, { ...peer, turn: true, state: "working", turnAt: p.now })
    else if (e == "peer-end") replaceRole(p, 1, { ...peer, turn: false, state: "idle", endedAt: p.now })
    else if (e == "old-launch-report" or e == "stale-report") p
    else if (Set("running", "background-job", "settled", "no-report").contains(e)) replaceRole(p, 0,
      { ...r, reportAt: if (e == "no-report") -1 else p.now, reportGeneration: r.generation,
        running: e == "running" or e == "background-job", kinds: if (e == "running") Set("subagent") else if (e == "background-job") Set("async-job") else Set() })
    else if (e == "peer-running" or e == "peer-settled") replaceRole(p, 1, { ...peer, reportAt: p.now, reportGeneration: peer.generation, running: e == "peer-running" })
    else if (e == "pause") { ...p, paused: true, pauseID: 3 }
    else if (e == "resume") { ...p, paused: false,
      stop: if (p.stop.active and p.stop.kind == "pause" and FAULT != "resume-keeps-stop") { ...p.stop, active: false, end: "cancelled" }
        else if (p.stop.owed) { ...p.stop, resumed: true } else p.stop,
      hang: { ...p.hang, relaunches: cap(p.hang.relaunches + (if (p.stop.owed and not(p.stop.resumed)) 1 else 0), 6) } }
    else if (e == "ask-pause") askStop(p, "pause")
    else if (e == "ask-leave") askStop(p, "leave")
    else if (e == "ask-look") askStop(p, "look")
    else if (e == "decide-stop") decideStop(p)
    else if (e == "retire-roles") { ...p, roles: p.roles.map(c => { ...c, live: false, hasProcess: false, turn: false, state: "retired" }) }
    else if (Set("idle", "unowned", "left-check").contains(e)) {
      val v = { ...p.idle, roles: p.roles, paused: p.paused,
        newestTurn: p.roles.foldl(0, (n, c) => if (c.turnAt > n) c.turnAt else n) }
      val idle = if (e == "idle") idleRelease(v) else if (e == "unowned") unownedRelease(v) else leftAfterCheck(v, p.diskAt)
      val d = disruption(view(p, "idle"), "idle")
      val observed = recordDecision({ ...p, idleDecision: idle }, d)
      if (idle.act == "keep" or d.answer != "allow") observed
      else replacePod(permitted(observed, "idle"), "idle")
    }
    else if (Set("refresh", "direct", "failure", "orphan").contains(e)) {
      val d = disruption(view(p, e), e)
      val observed = recordDecision(p, d)
      if (d.answer != "allow") observed
      else if (e == "orphan") replacePod(permitted(observed, e), e)
      else stopRole(permitted(observed, e), e)
    }
    else if (e == "zero-permit" or e == "wrong-permit")
      stopRole({ ...p, permit: if (e == "zero-permit") NO_PERMIT else { kind: "direct", target: p.pod + 1, at: p.now } }, "invalid")
    else if (e == "breaking-drift") { ...p, drift: "breaking" }
    else if (e == "waiting-drift") { ...p, drift: "waiting" }
    else if (e == "draining-drift") { ...p, drift: "draining" }
    else if (e == "no-drift") { ...p, drift: "none" }
    else if (e == "sweep") sweep(p)
    else if (e == "ask-round") { ...p, round: { ...p.round, queued: p.round.id, published: p.round.id,
      askEnd: bound(p) + (if (FAULT == "wrong-ask-end") 1 else 0), askPause: p.round.pause }, roles: p.roles.map(c => { ...c, asked: true }) }
    else if (e == "answer" or e == "peer-answer") {
      val i = if (e == "answer") 0 else 1
      val c = p.roles.nth(i)
      if (c.leftRound == c.round and c.round != 0) { ...p, refusal: "left-round" }
      else replaceRole(p, i, { ...c, answered: true, head: if (e == "answer") "head-a" else "head-b" })
    }
    else if (e == "foreign-answer" or e == "late-answer")
      if (e == "late-answer" and FAULT == "old-answer-counts") replaceRole(p, 0, { ...r, answered: true })
      else { ...p, refusal: "foreign-round" }
    else if (e == "left-answer") { ...p, refusal: "left-round" }
    else if (e == "late-ask") if (FAULT == "old-ask-publishes") { ...p, round: { ...p.round, published: p.round.old } } else p
    else if (e == "late-end") if (FAULT == "old-end-clears") clearRound(p, false) else p
    else if (e == "end-round") endRound(p, true)
    else if (e == "held-task") replaceRole(p, 0, { ...r, pending: true, delivered: false })
    else if (e == "legacy-round") openRound(p, true)
    else if (e == "room-on") { ...p, capacity: { ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", created: p.now - 121, transition: p.now - 121 } }
    else if (e == "room-off") { ...p, capacity: capacity }
    else if (e == "missing-claim") { ...p, capacity: { ...p.capacity, missingClaim: true } }
    else if (e == "unbound-claim") { ...p, capacity: { ...p.capacity, unbound: true } }
    else if (e == "rwop-claim") { ...p, capacity: { ...p.capacity, rwop: true } }
    else if (e == "other-project") { ...p, capacity: { ...p.capacity, ownProject: false } }
    else if (e == "short-grace") { ...p, grace: 600 }
    else if (e == "long-grace") { ...p, grace: 3600 }
    else if (e == "restart") { ...p, boot: p.round.id != 0, permit: NO_PERMIT,
      minuteBudget: p.limit, budgetAt: p.now - 50,
      round: if (FAULT == "restart-room-age") { ...p.round, heldAt: -1, heldFor: 0 } else p.round,
      stop: if (FAULT == "restart-stop-age" and p.stop.active) { ...p.stop, asked: p.now } else p.stop }
    else if (e == "dirty-disk") { ...p, disk: "dirty" }
    else if (e == "clean-disk") { ...p, disk: "clean" }
    else if (e == "unread-disk") { ...p, disk: "unread" }
    else if (e == "read-disk") { ...p, diskAt: p.now }
    else if (e == "unread-record") { ...p, recordWritable: false }
    else if (e == "read-record") { ...p, recordWritable: true }
    else if (e == "runtime-refused") { ...p, runtimeResult: "refused" }
    else if (e == "runtime-ok") { ...p, runtimeResult: "ok" }
    else if (e == "after-suspend") { ...p, runtimeResult: "after-suspend" }
    else if (e == "finish-act") {
      if (p.actTaken and p.pod < MAX_PODS and p.ownership == "none") clearRound({ ...p, pod: p.pod + 1,
        ownership: "recorded", replacements: cap(p.replacements + 1, 3) }, false) else p
    }
    else if (e == "hold-on" or e == "hold-off") { ...p, explicitHold: e == "hold-on" }
    else if (e == "split-pods") { ...p, ownership: "split" }
    else if (e == "one-pod") { ...p, ownership: "recorded" }
    else if (e == "pod-unread") { ...p, driftRead: "unread" }
    else if (e == "pod-read") { ...p, driftRead: "read" }
    else if (e == "pod-gone") { ...p, driftRead: "gone" }
    else if (e == "no-owner") { ...p, ownership: "none" }
    else if (e == "limit-zero") { ...p, limit: 0, openSlots: 0, minuteBudget: 0 }
    else if (e == "limits-free") { ...p, limit: 3, openSlots: 3, minuteBudget: 3, charged: 0 }
    else if (e == "slots-full") { ...p, openSlots: 0 }
    else if (e == "minute-empty") { ...p, minuteBudget: 0, budgetAt: p.now }
    else if (e == "remake-pod") { ...p, pod: p.pod + 1,
      round: { ...p.round, heldAt: -1, heldFor: 0, boundLogged: false, ordinal: 0 },
      hang: { ...p.hang, detected: false, target: 0, lastAnswer: p.now },
      launch: { ...p.launch, binding: "old", olderTargetGone: true } }
    else if (e == "hello-rebind") { ...p, launch: { ...p.launch, binding: "ok" } }
    else if (e == "bad-binding") { ...p, launch: { ...p.launch, binding: "foreign" } }
    else if (e == "binding-error") { ...p, launch: { ...p.launch, binding: "error" } }
    else if (e == "disk-shape") { ...p, launch: { ...p.launch, replacement: "volume" } }
    else if (e == "missing-slot") { ...p, launch: { ...p.launch, lacks: true } }
    else if (e == "bad-template") { ...p, launch: { ...p.launch, templateRead: false } }
    else if (e == "launch") launch(p)
    else if (e == "role-replace" or e == "new-generation") {
      val bumped = replaceRole(p, 0, { ...r, generation: r.generation + 1, pod: p.pod, reportAt: -1, live: true, hasProcess: true, state: "ready", turn: false })
      if (e == "role-replace" and FAULT == "service-owned-by-role") { ...bumped, services: { ...p.services, nats: false, pg: false } } else bumped
    }
    else if (e == "heartbeat") { ...p, hang: { ...p.hang, lastAnswer: p.now, connected: true, detected: false, target: 0 } }
    else if (e == "disconnect") { ...p, hang: { ...p.hang, connected: false } }
    else if (e == "detect-hang") {
      val hung = p.hang.running and p.now - p.hang.lastAnswer >= (if (FAULT == "hung-early") 299 else 300)
      { ...p, hang: { ...p.hang, detected: hung, target: if (hung) p.pod else 0 } }
    }
    else if (e == "diagnose") diagnose(p)
    else if (e == "replace-hung") replaceHung(p)
    else if (e == "metrics-absent") { ...p, hang: { ...p.hang, metrics: "metrics-404", facts: { ...p.hang.facts, cpu: -1, memory: -1 } } }
    else if (e == "comment-refused") { ...p, hang: { ...p.hang, comment: false } }
    else if (e == "not-running" or e == "running-pod") { ...p, hang: { ...p.hang, running: e == "running-pod" } }
    else if (e == "worker-hello") {
      if ((r.generation > p.hang.boundConnection and FAULT != "reject-new-hello") or FAULT == "same-hello-binds") { ...p, hang: { ...p.hang,
        oldConnection: p.hang.boundConnection, boundConnection: r.generation,
        streamEvents: if (FAULT == "hello-before-close") List("Hello", "Closed") else List("Closed", "Hello"), refusal: "" } }
      else { ...p, hang: { ...p.hang, refusal: "already-bound:peer:token:bound-generation:bound-peer" } }
    }
    else if (e == "services-on") { ...p, services: { ...p.services, natsEnabled: true, nats: true, envNATS: FAULT != "service-env" } }
    else if (e == "services-off") { ...p, services: { ...p.services, natsEnabled: false, nats: false, pgEnabled: false, pg: false, envPG: false, envNATS: false } }
    else if (e == "nats-dies") { ...p, services: { ...p.services, nats: false, downAt: p.now } }
    else if (e == "lock-first" or e == "lock-second") {
      val i = if (e == "lock-first") 0 else 1
      if (p.services.lock == -1 or p.services.lock == i or FAULT == "lock-clobber") { ...p, services: { ...p.services, lock: i } } else p
    }
    else if (e == "unlock") { ...p, services: { ...p.services, lock: -1 } }
    else if (e == "change-key") { ...p, keys: { ...p.keys, current: List(2, 2) } }
    else if (e == "same-key") { ...p, keys: { ...p.keys, current: p.keys.was } }
    else if (e == "no-digest") { ...p, keys: { ...p.keys, annotation: false } }
    else if (e == "digest-read-refused") { ...p, keys: { ...p.keys, readable: Set() } }
    else if (e == "drift-sweep") {
      val changed = Set(0, 1).filter(i => p.keys.readable.contains(i) and p.keys.was.nth(i) != p.keys.current.nth(i))
      val reasons = if ((p.keys.annotation or FAULT == "drift-no-annotation") and FAULT != "ignore-key") changed.map(i => if (i == 0) "ConfigMap/config:key" else "Secret/secret:key") else Set()
      { ...p, keys: { ...p.keys, reasons: reasons, reads: Set("config", "secret"), readCalls: if (FAULT == "digest-per-pod") 4 else 2 },
        drift: if (reasons != Set() and FAULT == "content-opens-round") "breaking" else p.drift }
    }
    else if (e == "old-contract") { ...p, stale: true }
    else if (e == "unknown-field") { ...p, unknownField: true }
    else if (e == "completion") { ...p, completion:
      if (p.stale and p.round.id == 0 and FAULT != "decode-stale-first") 409
      else if (p.unknownField) 400 else 200 }
    else if (IDLE_INPUTS.contains(e)) {
      val v = p.idle
      { ...p, idle: { ...v,
        found: if (e == "iv-found") not(v.found) else v.found,
        releasing: if (e == "iv-releasing") not(v.releasing) else v.releasing,
        workflow: if (e == "iv-workflow") not(v.workflow) else v.workflow,
        ordinaryWorkflow: if (e == "iv-ordinary") not(v.ordinaryWorkflow) else v.ordinaryWorkflow,
        leftChild: if (e == "iv-left") not(v.leftChild) else v.leftChild,
        isRoot: if (e == "iv-root") not(v.isRoot) else v.isRoot,
        awaiting: if (e == "iv-awaiting") not(v.awaiting) else v.awaiting,
        answered: if (e == "iv-answered") not(v.answered) else v.answered,
        pauseHeld: if (e == "iv-pause-held") not(v.pauseHeld) else v.pauseHeld,
        pauseUnused: if (e == "iv-pause-unused") not(v.pauseUnused) else v.pauseUnused,
        look: if (e == "iv-look") not(v.look) else v.look,
        retro: if (e == "iv-retro") not(v.retro) else v.retro,
        roleStop: if (e == "iv-role-stop") not(v.roleStop) else v.roleStop,
        issueStop: if (e == "iv-issue-stop") not(v.issueStop) else v.issueStop,
        checkQueued: if (e == "iv-check") not(v.checkQueued) else v.checkQueued,
        waiting: if (e == "iv-waiting") not(v.waiting) else v.waiting,
        imageRead: if (e == "iv-image") not(v.imageRead) else v.imageRead,
        repositoryMoved: if (e == "iv-repository") not(v.repositoryMoved) else v.repositoryMoved,
        quiet: if (e == "iv-quiet") not(v.quiet) else v.quiet,
        decline: if (e == "iv-decline") "unread" else v.decline,
        declineStands: if (e == "iv-decline") not(v.declineStands) else v.declineStands,
        unpushedStands: if (e == "iv-unpushed") not(v.unpushedStands) else v.unpushedStands,
        keptVolume: if (e == "iv-kept") not(v.keptVolume) else v.keptVolume,
        sandbox: if (e == "iv-sandbox") not(v.sandbox) else v.sandbox } }
    }
    else p
  }
  pure val IDLE_INPUTS = Set("iv-found", "iv-releasing", "iv-workflow", "iv-ordinary",
    "iv-left", "iv-root", "iv-awaiting", "iv-answered", "iv-pause-held", "iv-pause-unused",
    "iv-look", "iv-retro", "iv-role-stop", "iv-issue-stop", "iv-check", "iv-waiting",
    "iv-image", "iv-repository", "iv-quiet", "iv-decline", "iv-unpushed", "iv-kept", "iv-sandbox",
    "unowned", "left-check")
  var s: Pod
  var broken: Set[str]
  var last: str
  var scenario: int
  var pc: int
  action reset(which: int): bool = all { s' = initial, broken' = Set(), last' = "init", scenario' = which, pc' = 0 }
  action take(e: str): bool = {
    val after = effect(s, e)
    all { enabled(s, e), s' = after, broken' = broken.union(monitor(s, e, after)),
      last' = e, scenario' = scenario, pc' = cap(pc + 1, HORIZON) }
  }
  // Requirement monitors are defined below, independently of the decision implementations.
  pure def monitor(a: Pod, e: str, b: Pod): Set[str] = {
    val r = a.roles.nth(0)
    val ended = b.stopped > a.stopped
    val replaced = b.replacements > a.replacements
    val time = b.now > a.now
    val stopDecision = e == "decide-stop" and a.stop.active and r.live and r.hasProcess
      and (a.stop.kind != "pause" or a.paused)
    val bounded = a.stop.asked >= 0 and a.now >= a.stop.asked + 600
    val nextEnd = a.stop.next and not(r.turn) and r.turns > a.stop.turns
    val reportWait = r.endedAt >= a.stop.asked and r.endedAt >= 0
      and r.reportAt <= r.endedAt and a.now < r.endedAt + 10 and not(bounded)
    val running = r.reportAt >= 0 and r.reportGeneration == r.generation and r.running
    val turnHolds = r.turn and (a.stop.kind != "look" or not(bounded))
    val mustStop = stopDecision and r.live and not(turnHolds)
      and not(reportWait and a.stop.kind == "pause")
      and (bounded or nextEnd or not(running)) and a.runtimeResult != "refused"
    val due = a.round.id != 0 and (past(a) or
      not(a.roles.exists(c => c.live and c.round == a.round.id and not(c.answered))
        or a.roles.exists(c => c.live and c.turn)
        or a.roles.exists(c => c.live and c.pod == a.pod
          and (c.reportAt < 0 or c.reportGeneration != c.generation or c.reportAt < c.turnAt or c.running))))
    val sweptEnd = a.round.pod == a.pod and ((e == "sweep" and a.round.id != 0 and a.driftRead == "read"
      and not(Set("none", "split", "held").contains(a.ownership))
      and not(a.boot and Set("none", "draining").contains(a.drift))) or e == "end-round")
    val startedRound = a.round.id == 0 and b.round.id != 0
    val cleared = a.round.id != 0 and b.round.id == 0
    val newHello = e == "worker-hello" and r.generation > a.hang.boundConnection
    val hungDelete = e == "replace-hung" and replaced
    val secondHang = a.hang.lastHang >= 0 and a.now - a.hang.lastHang < 21600
    val diagnostic = { ...a.hang.facts, pod: a.pod, lastAnswer: a.hang.lastAnswer, metrics: a.hang.metrics }
    val gateCall = stopDecision or Set("refresh", "direct", "failure", "idle", "orphan", "unowned", "left-check").contains(e)
      or (e == "launch" and b.lastLaunch == "held") or hungDelete or (sweptEnd and due)
    val strict = a.roles.exists(c => c.live and (c.reportAt < 0 or c.reportGeneration != c.generation or c.reportAt < c.turnAt or c.running))
    val validStop = a.runtimeResult == "ok" and a.recordWritable and a.pod < MAX_PODS
    Set(
      { rule: "noVoluntaryStopWithoutThePermit", ok: not(ended or replaced) or e == "finish-act"
        or (b.permit.target == a.pod and b.permit.at == a.now and KINDS.contains(b.permit.kind)) },
      { rule: "eachStopFollowsItsRow", ok:
        (not(Set("direct", "failure").contains(e)) or b.decision.answer == "allow")
        and (e != "orphan" or a.disk == "clean" or not(replaced))
        and (e != "refresh" or not(r.turn or running) or not(ended))
        and (not(stopDecision) or not(turnHolds) or not(ended)) },
      { rule: "pauseStopHeldByRunningWork", ok: not(stopDecision and a.stop.kind == "pause"
          and not(bounded or nextEnd) and (r.turn or running or reportWait)) or not(ended) },
      { rule: "pauseStopAtItsBound", ok: not(mustStop) or (ended and not(b.stop.active)
          and b.stop.bounded == bounded and (a.stop.kind != "pause" or not(bounded) or b.stop.owed)) },
      { rule: "pauseCauseNamesItsPause", ok: not(ended and a.stop.kind == "pause" and stopDecision)
        or (b.stop.cause == "pause" and b.stop.pause == a.pauseID and b.stop.source == "released") },
      { rule: "aStopKeepsItsFirstAsk", ok: (e != "restart" or b.stop.asked == a.stop.asked)
        and (not(Set("ask-pause", "ask-leave", "ask-look").contains(e) and a.stop.active
          and a.stop.kind == b.stop.kind) or b.stop.asked == a.stop.asked) },
      { rule: "resumeCancelsAHeldPauseStop", ok: e != "resume" or not(a.stop.active and a.stop.kind == "pause")
        or (not(b.stop.active) and b.stop.end == "cancelled" and b.stopped == a.stopped) },
      { rule: "requestedStopsReadNoDisk", ok: not(stopDecision) or b.decision.answer != "read" },
      { rule: "noRoundOpensWhileAPodWaitsForRoom", ok: not(e == "sweep" and roomHolds(a)) or not(startedRound) },
      { rule: "aRoundAtItsEndIsWithdrawnWhileAPodWaits", ok: not(sweptEnd and due and roomHolds(a))
        or (cleared and b.pod == a.pod and b.round.withdrawn == a.round.id) },
      { rule: "theWaitForRoomEndsAtThreeHours", ok: not(e == "sweep" and a.round.id == 0 and room(a)
          and a.round.heldFor >= 10800 and a.drift == "breaking" and a.driftRead == "read"
          and a.ownership == "recorded" and not(a.paused or a.explicitHold or a.deciding)
          and a.openSlots > 0 and a.minuteBudget > 0 and a.now >= a.budgetAt + 50 and a.round.ordinal < MAX_ROUNDS) or startedRound },
      { rule: "roomHoldsAreDurableUnchargedAndExcludePause", ok:
        (not(e == "sweep" and a.round.id == 0 and roomHolds(a) and b.round.heldAt >= 0)
          or (b.charged == a.charged and b.openSlots == a.openSlots and b.minuteBudget == a.minuteBudget))
        and (e != "restart" or (b.round.heldAt == a.round.heldAt and b.round.heldFor == a.round.heldFor))
        and (not(time and a.paused and a.round.heldAt >= 0) or b.round.heldFor == a.round.heldFor)
        and (not(e == "sweep" and room(a) and a.round.heldAt >= 0 and a.round.heldFor >= 10800 and not(replaced))
          or b.round.boundLogged) },
      { rule: "aWithdrawnRoundCannotAffectTheNext", ok:
        (not(startedRound and a.round.old != 0 and a.round.pod == a.pod) or b.round.id != a.round.old)
        and (not(Set("late-answer", "late-ask", "late-end").contains(e)) or
          (b.round == a.round and b.roles == a.roles)) },
      { rule: "aRoundsEndSendsItsHeldTask", ok:
        (not(cleared) or a.roles.indices().forall(i =>
          not(a.roles.nth(i).pending and b.roles.nth(i).live and not(b.roles.nth(i).turn))
          or b.roles.nth(i).delivered))
        and (e != "end-turn" or not(r.pending and r.round == 0) or b.roles.nth(0).delivered) },
      { rule: "aRoundEndsAtTheEndItsAskNamed", ok:
        (not(a.round.fixed and a.round.id != 0 and a.round.id == b.round.id) or b.round.end == a.round.end)
        and (e != "ask-round" or b.round.askEnd == a.round.end + a.round.pause)
        and (not(a.round.fixed and a.round.id != 0 and a.round.askEnd >= 0 and a.round.id == b.round.id)
          or b.round.askEnd - b.round.askPause == b.round.end) },
      { rule: "legacyRoundsKeepTodaysGraceReading", ok: not(e == "sweep" and a.round.id != 0 and not(a.round.fixed)
          and b.round.id == a.round.id and a.driftRead == "read" and a.ownership == "recorded")
        or (not(b.round.fixed) and b.round.end == a.round.opened + a.grace) },
      { rule: "roundsReadWorkAndKeepDirtyDisks", ok:
        (not(sweptEnd and replaced) or (a.disk == "clean" or a.drift == "breaking")
          and not(a.explicitHold or a.paused))
        and (e != "idle" or not(strict or a.roles.exists(c => c.live and c.turn)) or not(replaced))
        and (not(sweptEnd and replaced and a.allHeads) or (a.disk == "clean" and a.allHeadsRead)) },
      { rule: "aNewTurnVoidsTheWorkspaceRead", ok: not(sweptEnd and a.diskAt >= 0
          and a.roles.exists(c => c.turnAt > a.diskAt)) or not(replaced) },
      { rule: "aReplacementIsRecordedBeforeItActs", ok: (not(replaced) or e == "finish-act"
          or (a.recordWritable and b.recordedAct == a.pod and b.actTaken))
        and (not(e == "finish-act" and replaced) or (a.actTaken and a.recordedAct == a.pod)) },
      { rule: "aLaunchKeepsTheReadyPodItsSandboxMade", ok: not(e == "launch" and a.launch.live and not(a.launch.stuck)
          and a.launch.ready and a.launch.owned and a.launch.olderTargetGone and a.launch.binding == "old"
          and a.launch.replacement == "" and not(a.launch.moved or a.launch.lacks))
        or (b.pod == a.pod and b.lastLaunch == "keep" and b.roles.nth(0).pod == a.pod) },
      { rule: "aLaunchWaitsUnchargedForItsSibling", ok: not(e == "launch"
          and a.roles.nth(1).live and a.roles.nth(1).pod == a.pod and (a.roles.nth(1).turn or
            (a.roles.nth(1).running and a.roles.nth(1).reportAt >= 0 and a.roles.nth(1).reportGeneration == a.roles.nth(1).generation))
          and b.lastLaunch != "keep" and b.lastLaunch != "wait" and b.lastLaunch != "error")
        or (b.pod == a.pod and b.launchCharge == a.launchCharge and not(b.deadline)) },
      { rule: "aHeldLaunchTellsOnceAtThirtyMinutes", ok: not(e == "launch" and b.lastLaunch == "held"
          and a.launchAsked >= 0 and a.now >= a.launchAsked + 1800)
        or (b.launchTold and b.architect == cap(a.architect + (if (a.launchTold) 0 else 1), 3)) },
      { rule: "aFailedBindingReadLeavesThePod", ok: not(e == "launch" and a.launch.binding == "error"
          and a.launch.live and a.launch.replacement == "" and not(a.launch.moved or a.launch.lacks))
        or (b.lastLaunch == "error" and b.pod == a.pod) },
      { rule: "aHungPodIsReplacedAfterFiveMinutes", ok:
        (e != "detect-hang" or (b.hang.detected == (a.hang.running and a.now - a.hang.lastAnswer >= 300)
          and b.hang.target == (if (a.hang.running and a.now - a.hang.lastAnswer >= 300) a.pod else 0)))
        and (not(e == "replace-hung" and a.hang.detected and a.hang.target == a.pod and a.hang.diagnostics.pod == a.pod and validStop)
          or replaced) },
      { rule: "aHangRecordsWhatItDestroys", ok: (e != "diagnose" or b.hang.diagnostics == diagnostic)
        and (not(hungDelete) or (b.hang.grace == 0 and b.hang.architect == a.hang.architect + 1
          and b.hang.controller == a.hang.controller + 1
          and b.hang.noticeRecord == (if (a.hang.comment) NO_DIAGNOSTIC else a.hang.diagnostics))) },
      { rule: "aSecondHangSuspends", ok: not(hungDelete) or (
        b.hang.suspended == secondHang and b.hang.relaunches == a.hang.relaunches + (if (secondHang) 0 else a.roles.length())
        and (not(secondHang) or b.roles.forall(c => c.state == "suspended"))) },
      { rule: "hungRecoveryKeepsEachSession", ok: not(hungDelete)
        or a.roles.indices().forall(i => b.roles.nth(i).session == a.roles.nth(i).session) },
      { rule: "aNewerHelloClosesBeforeItBinds", ok: not(newHello) or (
        b.hang.boundConnection == r.generation and b.hang.oldConnection == a.hang.boundConnection
        and b.hang.streamEvents == List("Closed", "Hello")) },
      { rule: "aSameGenerationHelloIsRefused", ok: not(e == "worker-hello" and not(newHello)) or (
        b.hang.boundConnection == a.hang.boundConnection and b.hang.streamEvents == a.hang.streamEvents
          and b.hang.refusal == "already-bound:peer:token:bound-generation:bound-peer") },
      { rule: "testServicesOutliveARolesReplacement", ok: e != "role-replace" or b.services == a.services },
      { rule: "testNATSRestartsWithinTenSeconds", ok: not(time and a.services.natsEnabled
          and not(a.services.nats) and a.services.downAt >= 0 and b.now >= a.services.downAt + 10) or b.services.nats },
      { rule: "testBinariesTakeTurnsOnOneServer", ok: not(Set("lock-first", "lock-second").contains(e)
          and a.services.lock >= 0) or b.services.lock == a.services.lock },
      { rule: "testServiceEnvironmentNamesItsLauncher", ok: b.services.envPG == b.services.pgEnabled
        and b.services.envNATS == b.services.natsEnabled },
      { rule: "aChangedKeyIsDrift", ok: e != "drift-sweep" or Set(0, 1).forall(i =>
        b.keys.reasons.contains(if (i == 0) "ConfigMap/config:key" else "Secret/secret:key")
          == (a.keys.annotation and a.keys.readable.contains(i) and a.keys.was.nth(i) != a.keys.current.nth(i))) },
      { rule: "contentDriftDrainsWithoutOpeningARound", ok: e != "drift-sweep"
        or (b.drift == a.drift and b.round == a.round and b.keys.readCalls == b.keys.reads.size() and b.keys.readCalls == 2) },
      { rule: "aStaleCompletionIsRefusedBeforeItsBody", ok: e != "completion" or b.completion ==
        (if (a.stale and a.round.id == 0) 409 else if (a.unknownField) 400 else 200) },
      { rule: "everyGateDecisionAndStopIsRecorded", ok: (not(gateCall) or b.logs >= cap(a.logs + 1, 4))
        and (not(ended) or (b.lastEndedPod == a.pod and b.lastEndedGeneration == r.generation)) },
      { rule: "idlePolicyKeepsItsRefusals", ok: e != "idle" or a.idle.found or not(replaced) }
    ).filter(x => not(x.ok)).map(x => x.rule)
  }
}
