// The pure decisions that the pod protocol consumes. Times are seconds; -1 is no time.
module pod_policy {
  pure val FAULT = ""
  pure val KINDS = Set("idle", "round", "pause", "leave", "look", "refresh", "launch", "orphan", "hung", "direct", "failure")
  type Role = { live: bool, state: str, generation: int, pod: int, turn: bool,
    turnAt: int, endedAt: int, turns: int, reportAt: int, reportGeneration: int,
    running: bool, kinds: Set[str], session: int, pending: bool, delivered: bool,
    round: int, asked: bool, answered: bool, head: str, leftRound: int,
    hasProcess: bool, suspension: bool, reminder: bool, phaseOpen: bool, phaseOwed: bool }
  pure def role(n: int): Role = { live: true, state: "idle", generation: 1, pod: 1,
    turn: false, turnAt: 0, endedAt: -1, turns: 0, reportAt: 0, reportGeneration: 1,
    running: false, kinds: Set(), session: n, pending: false, delivered: false,
    round: 0, asked: false, answered: false, head: "", leftRound: 0,
    hasProcess: true, suspension: false, reminder: false, phaseOpen: true, phaseOwed: true }
  pure def reported(r: Role): bool = r.reportAt >= 0 and r.reportGeneration == r.generation
  pure def work(r: Role): str =
    if (not(reported(r)) or r.reportAt < r.turnAt) "unknown"
    else if (r.running) "running" else "settled"
  pure def newestRunning(r: Role): bool = reported(r) and r.running
  type View = { roles: List[Role], pod: int, at: int, askedAt: int, bound: int,
    disk: str, breaking: bool, allHeads: bool, allHeadsRead: bool, room: bool,
    paused: bool, explicitHold: bool, unanswered: bool, launching: int,
    secondTurnEnded: bool, reportWait: bool, readyRemade: bool }
  type Decision = { answer: str, reason: str, until: int, recipient: str, bounded: bool }
  pure def allow(why: str, bounded: bool, told: str): Decision =
    { answer: "allow", reason: why, until: -1, recipient: told, bounded: bounded }
  pure def hold(why: str, until: int, told: str): Decision =
    { answer: "hold", reason: why, until: until, recipient: told, bounded: false }
  pure def readDisk(): Decision = { answer: "read", reason: "workspace", until: -1, recipient: "", bounded: false }
  pure def turns(v: View): bool = v.roles.exists(r => r.live and r.turn)
  pure def strictWork(v: View): bool = v.roles.exists(r => r.live and r.pod == v.pod and work(r) != "settled")
  pure def currentWork(v: View): bool = v.roles.exists(r => r.live and newestRunning(r))
  pure def diskDecision(v: View, breaks: bool): Decision =
    if (v.disk == "not-read") readDisk()
    else if (v.allHeads and (not(v.allHeadsRead) or v.disk != "clean")) hold("all-heads", -1, "controller")
    else if (v.disk != "clean" and not(breaks) and FAULT != "ignore-dirty-disk") hold("workspace", -1, "controller")
    else allow("workspace-read", false, "")
  // Spec v11 R6: the kind, never the identity of the caller, selects this row.
  pure def disruption(v: View, kind: str): Decision = {
    val bounded = v.askedAt >= 0 and v.at >= v.askedAt + 600
    if (kind == "idle") {
      if (turns(v)) hold("turn", -1, "")
      else if (strictWork(v) and FAULT != "idle-silence") hold("session-work", -1, "")
      else diskDecision(v, false)
    } else if (kind == "round") {
      if (v.explicitHold or v.paused) hold("pause-or-owner", -1, "controller")
      else if (v.room) hold("room", 10800, "")
      else if (v.at < v.bound and (v.unanswered or turns(v) or strictWork(v))) hold("round-work", v.bound, "")
      else diskDecision(v, v.breaking)
    } else if (kind == "pause" or kind == "leave" or kind == "look") {
      if (turns(v) and (kind != "look" or not(bounded)) and FAULT != "cut-turn") hold("turn", -1, "")
      else if (v.reportWait and kind == "pause") hold("settle-report", v.at + 10, "")
      else if (not(bounded or v.secondTurnEnded) and currentWork(v) and FAULT != "ignore-background")
        hold("background", v.askedAt + 600, "")
      else if (FAULT == "stop-reads-disk") readDisk()
      else allow("requested-stop", bounded, if (kind == "leave") "architect" else "")
    } else if (kind == "refresh") {
      if ((turns(v) or currentWork(v)) and FAULT != "refresh-background") hold("session-work", -1, "")
      else allow("stale-plugin", false, "")
    } else if (kind == "launch") {
      val other = v.roles.indices().exists(i => i != v.launching and v.roles.nth(i).live
        and v.roles.nth(i).pod == v.pod and (v.roles.nth(i).turn or newestRunning(v.roles.nth(i))))
      if (v.readyRemade) hold("keep-ready-pod", -1, "")
      else if (other and FAULT != "launch-over-sibling")
        hold("sibling-work", -1, if (v.at >= v.askedAt + 1800) "architect" else "")
      else allow("launch-replacement", false, "")
    } else if (kind == "orphan") diskDecision(v, false)
    else if (Set("hung", "direct", "failure").contains(kind))
      if (FAULT == "hold-direct-stop") hold("work", -1, "") else allow(kind, false, "")
    else hold("unknown-kind", -1, "")
  }
  type Permit = { kind: str, target: int, at: int }
  pure val NO_PERMIT: Permit = { kind: "", target: 0, at: -1 }
  pure def accepts(p: Permit, target: int): bool =
    (p.kind != "" and p.target == target and p.at >= 0) or FAULT == "permit-bypass"

  // workflow.IdleRelease, LeftPodClose, LeftPodCloseAfterCheck, NoRoleDiskHold and
  // UnownedPodRelease. Standing/phase predicate inputs are owned by workflow/m-claim.
  type IdleView = { found: bool, releasing: bool, workflow: bool, ordinaryWorkflow: bool,
    leftChild: bool, isRoot: bool, awaiting: bool, answered: bool, paused: bool,
    pauseHeld: bool, pauseUnused: bool, look: bool, retro: bool, roleStop: bool,
    issueStop: bool, checkQueued: bool, waiting: bool, imageRead: bool, repositoryMoved: bool,
    quiet: bool, decline: str, declineStands: bool, unpushedStands: bool, keptVolume: bool,
    sandbox: bool, newestTurn: int, roles: List[Role] }
  type IdleDecision = { act: str, read: bool, reason: str, roles: List[int] }
  pure def idleHold(why: str): IdleDecision = { act: "keep", read: false, reason: why, roles: List() }
  pure def liveRoles(v: IdleView): List[int] = v.roles.filter(r => r.live).map(r => r.session)
  pure def noRoleDiskHold(v: IdleView): str =
    if (v.unpushedStands) "unowned-work"
    else if (not(v.keptVolume) and v.decline == "unread" and v.declineStands) "unowned-unread"
    else ""
  pure def leftStops(v: IdleView): IdleDecision = {
    val live = liveRoles(v)
    if (not(v.found)) idleHold("no-pod")
    else if (v.releasing) idleHold("releasing")
    else if (v.isRoot or not(v.leftChild) or v.roleStop or v.look or v.retro or (live.length() == 0 and v.issueStop)) idleHold("tree")
    else if (v.paused) idleHold("paused")
    else if (v.pauseHeld) idleHold("pause-held")
    else if (v.roles.exists(r => r.live and not(Set("ready", "idle").contains(r.state)))) idleHold("turn")
    else if (v.roles.exists(r => not(r.live) and r.hasProcess)) idleHold("process")
    else if (v.roles.exists(r => r.suspension)) idleHold("suspension")
    else if (v.waiting) idleHold("delivery")
    else if (v.roles.exists(r => r.live and work(r) != "settled")) idleHold("session-work")
    else { act: "close", read: false, reason: "", roles: live }
  }
  pure def leftClose(v: IdleView): IdleDecision = {
    val d = leftStops(v)
    if (v.found and v.checkQueued) idleHold("releasing")
    else if (d.act != "close") d
    else if (not(v.quiet)) idleHold("not-idle")
    else if (d.roles.length() > 0)
      if (v.declineStands) idleHold(if (v.decline == "unread") "unread" else "work") else d
    else if (noRoleDiskHold(v) != "") idleHold(noRoleDiskHold(v))
    else { ...d, read: true }
  }
  pure def leftAfterCheck(v: IdleView, turn: int): IdleDecision = {
    val d = leftStops(v)
    if (d.act != "close") d
    else if (v.newestTurn > turn) idleHold("not-idle") else d
  }
  pure def idleRelease(v: IdleView): IdleDecision = {
    val live = liveRoles(v)
    if (not(v.found) and FAULT != "idle-no-pod") idleHold("no-pod")
    else if (v.releasing) idleHold("releasing")
    else if (not(v.workflow) or (v.look and not(v.ordinaryWorkflow))) leftClose(v)
    else if (v.paused) idleHold("paused")
    else if (v.pauseHeld) idleHold("pause-held")
    else if (v.isRoot and v.awaiting and not(v.answered)) idleHold("person")
    else if (live.length() == 0) idleHold("no-live-claim")
    else if (not(v.imageRead)) idleHold("image")
    else if (v.repositoryMoved) idleHold("repository")
    else if (v.roles.exists(r => r.live and r.round != 0)) idleHold("round")
    else if (v.roles.exists(r => r.live and not(Set("ready", "idle").contains(r.state)))) idleHold("turn")
    else if (v.waiting) idleHold("delivery")
    else if (v.roles.exists(r => r.live and work(r) != "settled") and FAULT != "idle-silence") idleHold("session-work")
    else if (v.roles.exists(r => r.live and r.phaseOpen and r.phaseOwed and r.reminder)) idleHold("reminder")
    else if (not(v.quiet)) idleHold("not-idle")
    else if (v.declineStands) idleHold(if (v.decline == "unread") "unread" else "work")
    else { act: "release", read: false, reason: "", roles: live }
  }
  pure def unownedRelease(v: IdleView): IdleDecision =
    if (not(v.found) or v.roles.length() == 0) idleHold("no-claim")
    else if (v.roles.exists(r => r.live)) idleHold("claim-live")
    else if (v.releasing) idleHold("releasing")
    else if (not(v.workflow)) idleHold("tree")
    else if (not(v.sandbox)) idleHold("sandbox-gone")
    else if (v.roles.exists(r => r.hasProcess)) idleHold("process")
    else if (v.pauseHeld and (not(v.pauseUnused) or v.roles.exists(r => r.round != 0))) idleHold("pause-held")
    else if (v.roles.exists(r => r.suspension)) idleHold("suspension")
    else if (v.waiting) idleHold("delivery")
    else if (not(v.quiet)) idleHold("not-idle")
    else if (noRoleDiskHold(v) != "") idleHold(noRoleDiskHold(v))
    else if (v.paused) idleHold("paused")
    else { act: "release", read: not(v.keptVolume), reason: "", roles: List() }

  // The capacity part of sandbox.stuck, not observe.verdict's broader PodScheduled=False.
  type Capacity = { ownProject: bool, phase: str, scheduled: str, reason: str,
    transition: int, created: int, now: int, timeout: int, missingClaim: bool,
    unbound: bool, mountsClaim: bool, rwop: bool }
  pure def waitsForRoom(c: Capacity): bool = {
    val since = if (c.transition < 0) c.created else c.transition
    c.ownProject and c.phase == "Pending" and c.scheduled == "False"
      and c.reason == "Unschedulable" and c.now - since > c.timeout
      and not(c.missingClaim or (c.unbound and c.mountsClaim) or c.rwop)
  }

  // relaunch's pod decision, before credential/session/process mechanics. Every replacement
  // origin and each refusal that can leave the pod intact is represented, in source order.
  type LaunchView = { live: bool, stuck: bool, replacement: str, shapeDrift: bool,
    moved: bool, covered: bool, account: bool, installing: bool, leak: bool, image: bool,
    lacks: bool, binding: str, ready: bool, owned: bool, olderTargetGone: bool,
    roundEnds: bool, templateRead: bool, reviewerFloor: bool, storeMoved: bool,
    credential: bool, resumeValid: bool }
  type LaunchDecision = { answer: str, reason: str, round: bool }
  pure def launchDecision(v: LaunchView): LaunchDecision = {
    val live = v.live and v.owned and not(v.stuck)
    val forced = if (not(live)) "not-live"
      else if (v.replacement != "" and not(v.shapeDrift)) "disk-shape"
      else if (v.moved) "fixed-facet" else ""
    val initialReplace = forced != "" or (not(v.covered) and
      (v.account or (not(v.installing) and (v.shapeDrift or v.leak)) or (v.installing and v.image)))
    val adopt = live and v.ready and v.owned and v.olderTargetGone and v.binding == "old"
      and FAULT != "replace-remade"
    val binding = if (adopt) "ok" else v.binding
    val readBinding = not(initialReplace or v.lacks)
    val unbound = readBinding and not(Set("ok", "error").contains(binding))
    val round = not(initialReplace or unbound) and v.covered and v.roundEnds
    val replace = initialReplace or unbound or round or (not(v.lacks) and not(v.templateRead))
    if (readBinding and binding == "error") { answer: if (FAULT == "binding-error-is-success") "keep" else "error", reason: "binding-read", round: false }
    else if (not(initialReplace or unbound or round) and v.lacks) { answer: "wait", reason: "missing-role-or-slot", round: false }
    else if (not(replace) and not(v.reviewerFloor)) { answer: "wait", reason: "reviewer-floor", round: false }
    else if (not(replace) and v.covered and v.storeMoved) { answer: "wait", reason: "session-store", round: false }
    else if (not(v.credential)) { answer: "wait", reason: "credential", round: false }
    else if (not(v.resumeValid)) { answer: "error", reason: "resume", round: false }
    else if (replace) { answer: "replace", reason: if (forced != "") forced else if (unbound) "binding" else if (round) "round" else if (not(v.templateRead)) "template" else "uncovered-drift", round: round }
    else { answer: "keep", reason: if (adopt) "adopt-remade" else "bound", round: false }
  }
}
