// R4 stall protocol. Record, head, standing phase and owner are the conflict model's interface.
// Age regions preserve the exact comparisons; Go replays materialize 90, 883 and 1800 seconds.
module stall_notice_stalls {
  const DEEP: bool
  import stall_notice(
    ISSUES = Set("A"), LINE = List("implementing", "testing", "reviewing", "accepting", "retro", "merging"),
    SCENARIOS = Set(), MAX_HEAD = 2, MAX_INFLIGHT = 2, MAIN_RULES = false, ALL_ROWS = true
  ) as S from "../stall-notice/stall_notice"
  pure val causes = Set("checks-failed", "checks-missing", "mergeable-null", "merge-state-unread",
    "merge-evidence-incomplete", "behind", "draft", "review-requested", "dequeued", "closed-unmerged", "acquisition-unavailable")
  pure val phases = Set("admitted", "awaiting_children", "planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging")
  pure val actionable = causes.exclude(Set("closed-unmerged", "acquisition-unavailable"))
  pure val blockers = Set("behind", "draft", "review-requested")
  type Entry = { cause: str, detail: str, head: int, life: int, episode: int, role: str, phase: str, delivered: bool, sent: int, direct: bool }
  type Receipt = { cause: str, detail: str, head: int, life: int, episode: int, role: str, phase: str, launch: int }
  type State = {
    cause: str, origin: str, scope: str, region: int, observed: bool, published: bool, arrived: bool,
    complete: bool, approved: int, readCount: int, attempts: int, readOwed: bool,
    life: int, episode: int, ended: bool, repaired: bool, headMoved: bool, generationMoved: bool,
    moved: bool, restarted: bool, retired: bool, retiredRole: str, fallback: bool, paused: bool, resumed: bool, accepting: bool,
    entries: Set[Entry], rows: Set[Entry], receipts: Set[Receipt],
    seen: Set[str], bad: Set[str],
  }
  var rec: S::Record
  var live: bool
  var d: State

  pure def blank(p: str, held: bool, h: int): S::Record = {
    phase: p, held: held, baseMoved: -1, launches: S::ROLES.mapBy(r => 0),
    prState: "open", head: h, ci: "running", first: S::noFirst, conflicting: -1,
    ask: S::noAsk, reviewed: -1, deferred: -1, notice: S::noNotice, pending: Set(), mergeableAt: -1,
  }
  action initIn(c: str, p: str, held: bool, origin: str, scope: str, accepting: bool): bool = all {
    causes.contains(c), phases.contains(p), p != "awaiting_children" or not(held),
    rec' = blank(p, held, if (c == "acquisition-unavailable") -1 else 0), live' = false,
    d' = { cause: c, origin: origin, scope: scope, region: 0, observed: false, published: false, arrived: false,
      complete: true, approved: if (blockers.contains(c)) 0 else -1, readCount: 0, attempts: 0, readOwed: true,
      life: 0, episode: 0, ended: false, repaired: false, headMoved: false, generationMoved: false,
      moved: false, restarted: false, retired: false, retiredRole: "", fallback: false, paused: true, resumed: false, accepting: accepting,
      entries: Set(), rows: Set(), receipts: Set(), seen: Set(), bad: Set() },
  }
  action initWith(c: str, p: str, held: bool, origin: str): bool = initIn(c, p, held, origin, "free", true)
  // CI reaches each cause and the faults; deep keeps every phase and volatility budget.
  pure val ciScopes = Set("standing", "parent", "repair", "partial", "forward", "app")
  pure val deepScopes = Set("standing", "phase", "repair", "head", "generation", "restart",
    "partial", "approval", "forward", "app", "contexts", "recur", "hold")
  action scenarioInit(scopes: Set[str]): bool = {
    nondet scope = scopes.oneOf()
    nondet c = (if (Set("partial", "app").contains(scope)) Set("checks-missing")
      else if (not(DEEP) and Set("parent", "repair", "forward").contains(scope)) Set("checks-failed")
      else if (scope == "approval") blockers else causes).oneOf()
    nondet p = (if (DEEP and scope == "standing") phases
      else if (scope == "parent") Set("awaiting_children")
      else if (c == "dequeued") Set("merging") else Set("testing")).oneOf()
    nondet held = (if (DEEP and scope == "standing" and p != "awaiting_children") Set(false, true) else Set(false)).oneOf()
    nondet origin = (if (c == "acquisition-unavailable") Set("startup", "handoff") else Set("startup")).oneOf()
    initIn(c, p, held, origin, scope, scope != "forward")
  }
  action ciInit = scenarioInit(ciScopes)
  action deepInit = scenarioInit(deepScopes)
  action init = {
    nondet c = causes.oneOf()
    nondet p = phases.oneOf()
    nondet held = Set(false, true).oneOf()
    nondet origin = Set("startup", "handoff").oneOf()
    initWith(c, p, held, origin)
  }
  // Told checks the stable suffix named by its premise. Safety keeps prefix interleavings.
  action liveInit = {
    nondet c = causes.oneOf()
    nondet p = (if (DEEP) phases else if (c == "dequeued") Set("merging")
      else if (c == "checks-failed") Set("testing", "awaiting_children") else Set("testing")).oneOf()
    nondet held = (if (DEEP and p != "awaiting_children") Set(false, true) else Set(false)).oneOf()
    initIn(c, p, held, "startup", "free", false)
  }
  pure def historical(c: str): bool = Set("closed-unmerged", "acquisition-unavailable").contains(c)
  pure def key(e: Entry): (str, str, int, int, int) = (e.cause, e.detail, e.head, e.life, e.episode)
  pure def receiptKey(e: Receipt): (str, str, int, int, int) = (e.cause, e.detail, e.head, e.life, e.episode)
  def current(e: Entry): bool = historical(e.cause) or
    (not(d.ended) and e.head == rec.head and e.life == d.life and rec.prState == "open"
      and not(e.detail == "unit" and d.seen.contains("unitRepaired"))
      and S::inWorkflow(rec.phase) and (e.cause != "dequeued" or rec.phase == "merging"))
  pure def assigned(e: Entry, x: S::Record): Entry =
    if (e.delivered or historical(e.cause)) e
    else if (x.phase == "awaiting_children") { ...e, role: "", phase: "" }
    else { ...e, role: S::ownerOf(x.phase), phase: x.phase }
  def entry(detail: str): Entry = {
    cause: d.cause, detail: detail, head: rec.head, life: d.life, episode: d.episode,
    role: if (historical(d.cause)) "architect" else "", phase: if (historical(d.cause)) rec.phase else "",
    delivered: false, sent: 0, direct: d.cause == "dequeued",
  }
  def eligible: bool = not(d.ended) and d.observed and S::inWorkflow(rec.phase) and
    (rec.prState == "open" or d.cause == "closed-unmerged") and
    (if (d.cause == "checks-missing") d.region >= 2 and d.complete
     else if (d.cause == "mergeable-null") (d.readCount >= 2 and d.region >= 1) or d.region >= 3
     else if (Set("merge-state-unread", "merge-evidence-incomplete", "acquisition-unavailable").contains(d.cause)) d.region >= 3
     else if (blockers.contains(d.cause)) d.approved == rec.head and rec.head >= 0 and d.complete
     else if (d.cause == "dequeued") rec.phase == "merging" and not(d.readOwed)
     else true) and not(d.seen.contains("unitRepaired"))
  def owed: bool = eligible and not(d.entries.exists(e => key(e) == key(entry("unit"))))
    and not(d.receipts.exists(e => receiptKey(e) == key(entry("unit")) and
      (historical(d.cause) or d.cause == "dequeued")))
    and not(d.rows.exists(e => key(e) == key(entry("unit"))))
    and not(d.seen.contains(if (d.episode == 0) "produced0" else "produced1"))
  // Independent watcher of the producer's evidence and bound; faults change the producer, not this.
  val evidenceAtQueue = d.observed and not(d.ended) and
    (d.cause != "checks-missing" or (d.complete and d.region >= 2)) and
    (d.cause != "mergeable-null" or d.region >= 3 or (d.readCount >= 2 and d.region >= 1)) and
    (not(Set("merge-state-unread", "merge-evidence-incomplete", "acquisition-unavailable").contains(d.cause)) or d.region >= 3) and
    (not(blockers.contains(d.cause)) or (d.approved == rec.head and rec.head >= 0 and d.complete)) and
    (d.cause != "dequeued" or (rec.phase == "merging" and not(d.readOwed)))
  // workflow.tellStallOf/assignStall; close/acquisition use historical Notice, not a held role message.
  action tell: bool = all {
    owed,
    val e = assigned(entry("unit"), rec)
    d' = { ...d, entries: if (d.cause == "dequeued") d.entries else d.entries.union(Set(e)),
      rows: if (e.role == "") d.rows else d.rows.union(Set(e)),
      bad: d.bad.union(if (not(evidenceAtQueue)) Set("evidence") else Set()),
      seen: d.seen.union(Set("queued", if (d.episode == 0) "produced0" else "produced1")) },
    rec' = if (d.cause == "closed-unmerged") { ...rec, prState: "closed" } else rec, live' = live,
  }
  // Envoy's accepted projection is distinct from settlement: the other required check stays running.
  action publishProgress: bool = all {
    d.cause == "checks-failed", not(d.published), not(d.ended),
    d' = { ...d, published: true }, rec' = rec, live' = live,
  }
  action progressArrives: bool = all {
    d.published, not(d.arrived), not(d.ended),
    d' = { ...d, arrived: true, observed: true, readOwed: false,
      seen: d.seen.union(Set("failureBesideRunning")) }, rec' = rec, live' = live,
  }
  action siblingFailure: bool = all {
    DEEP, d.cause == "checks-failed", d.observed, not(d.ended),
    not(d.entries.exists(e => e.detail == "lint")),
    val e = assigned(entry("lint"), rec)
    d' = { ...d, entries: d.entries.union(Set(e)),
      rows: if (e.role == "") d.rows else d.rows.union(Set(e)) }, rec' = rec, live' = live,
  }
  action repairUnit: bool = all {
    DEEP, d.cause == "checks-failed", d.observed, not(d.ended), not(d.seen.contains("unitRepaired")),
    d' = { ...d, entries: d.entries.filter(e => e.detail != "unit"),
      seen: d.seen.union(Set("unitRepaired")) }, rec' = rec, live' = live,
  }
  action newUnitRun: bool = all {
    DEEP, d.cause == "checks-failed", d.seen.contains("unitRepaired"), d.episode == 0,
    d' = { ...d, episode: 1, published: false, arrived: false, observed: false,
      seen: d.seen.exclude(Set("unitRepaired")) }, rec' = rec, live' = live,
  }
  // An existing read or a webhook observes the close; an invisible close/reopen is not reconstructed.
  action observe: bool = all {
    not(d.ended), not(d.observed), d.cause != "checks-failed",
    d' = { ...d, observed: true, readCount: 1,
      readOwed: d.cause == "dequeued" or d.cause == "acquisition-unavailable",
      seen: d.seen.union(Set("observed", d.origin)) },
    rec' = rec,
    live' = live,
  }
  action readObservesClose: bool = all {
    d.cause == "closed-unmerged", not(d.ended), not(d.observed),
    d' = { ...d, observed: true, readCount: 1, readOwed: false,
      seen: d.seen.union(Set("readClose", d.origin)) }, rec' = rec, live' = live,
  }
  // Age regions: [0,90), [90,883), [883,1800), [1800,infinity). Durable across restart.
  action clock: bool = all {
    d.observed, d.region < 3, d' = { ...d, region: d.region + 1 }, rec' = rec, live' = live,
  }
  action secondNull: bool = all {
    d.cause == "mergeable-null", d.observed, d.readCount < 2, d.region >= 1,
    d' = { ...d, readCount: 2 }, rec' = rec, live' = live,
  }
  // Five read failures are not a two-minute delivery guarantee; clock and scheduler are separate.
  action queueRead: bool = all {
    d.cause == "dequeued", d.observed, d.readOwed,
    d' = { ...d, attempts: if (d.attempts < 5) d.attempts + 1 else 5,
      readOwed: d.attempts < 4 }, rec' = rec, live' = live,
  }
  action queueMerged: bool = all {
    d.cause == "dequeued", d.observed, d.readOwed,
    d' = { ...d, ended: true, readOwed: false, entries: Set() }, rec' = rec, live' = live,
  }
  action queueUnmerged: bool = all {
    d.cause == "dequeued", d.observed, d.readOwed,
    d' = { ...d, readOwed: false }, rec' = rec, live' = live,
  }
  // Bound work, including a no-head acquisition, remains owed over daemon restart.
  action restart: bool = all {
    not(d.restarted), d' = { ...d, restarted: true, seen: d.seen.union(Set("durableRestart")) }, rec' = rec, live' = live,
  }
  def mustReplay(role: str, launch: int): bool = d.entries.exists(e =>
    current(e) and e.role == role and e.phase == rec.phase and e.sent < launch and not(historical(e.cause)))
  action launch: bool = {
    val role = if (historical(d.cause)) "architect" else S::ownerOf(rec.phase)
    val x = { ...rec, launches: rec.launches.set(role, rec.launches.get(role) + 1) }
    val replay = d.entries.filter(e => current(e) and e.role == role and e.phase == rec.phase
      and e.sent < x.launches.get(role) and not(historical(e.cause)))
    all {
      not(live), rec.launches.get(role) < 2,
      d' = { ...d, rows: d.rows.union(replay),
        bad: d.bad.union(if (mustReplay(role, x.launches.get(role)) and replay.size() == 0) Set("launch") else Set()) }, rec' = x, live' = true,
    }
  }
  action retire: bool = all {
    live, not(d.retired), d' = { ...d, retired: true,
      retiredRole: if (historical(d.cause)) "architect" else S::ownerOf(rec.phase) }, rec' = rec, live' = false,
  }
  action ready: bool = {
    val role = if (historical(d.cause)) "architect" else S::ownerOf(rec.phase)
    val replay = d.entries.filter(e => current(e) and e.role == role and e.phase == rec.phase
      and e.sent < rec.launches.get(role) and not(historical(e.cause))).exclude(d.rows)
    all {
      live, replay.size() > 0,
      d' = { ...d, rows: d.rows.union(replay) }, rec' = rec, live' = live,
    }
  }
  // Running a row against a terminal claim differs from a temporarily absent listener.
  // Direct removals convert to a held stall; ordinary held-stall debt survives the row.
  // Historical warnings keep the same queued row until the architect can receive it.
  action endRetired: bool = {
    nondet e = d.rows.oneOf()
    val removal = e.cause == "dequeued" and e.direct and current(e)
    val converted = { ...e, direct: false }
    val keptRows = if (removal) d.rows.exclude(Set(e)).union(Set(converted)) else d.rows
    all {
      d.retired, not(live), not(d.paused), e.role == d.retiredRole,
      d' = { ...d, rows: if (removal or historical(e.cause)) keptRows else d.rows.exclude(Set(e)),
        entries: if (removal) d.entries.union(Set(converted)) else d.entries,
        fallback: d.fallback or removal, seen: d.seen.union(Set("terminalRow")) },
      rec' = rec, live' = live,
    }
  }
  action resume: bool = all {
    d.paused, d' = { ...d, paused: false, resumed: true }, rec' = rec, live' = live,
  }
  // Owner availability and forward acceptance are independent transport observations.
  action acceptForwards: bool = all {
    not(d.accepting), d' = { ...d, accepting: true }, rec' = rec, live' = live,
  }
  // Undelivered debt follows; an awaiting-children parent keeps it unassigned until return.
  action move: bool = all {
    not(d.moved),
    val p = if (rec.phase == "awaiting_children") "testing" else if (rec.phase == "testing") "reviewing" else rec.phase
    val x = { ...rec, phase: p, held: false }
    val keep = d.entries.filter(e => e.cause != "dequeued" or p == "merging")
    val reassigned = keep.map(e => assigned(e, x))
    all {
      d' = { ...d, moved: true, entries: reassigned,
        rows: d.rows.union(reassigned.filter(e => not(e.delivered) and e.role != "")),
        seen: d.seen.union(if (rec.phase == "awaiting_children" and keep.size() > 0) Set("parentReturns") else Set()) },
      rec' = x, live' = false,
    },
  }
  action hold: bool = all {
    DEEP, not(rec.held), rec.phase != "awaiting_children", not(d.headMoved),
    rec' = { ...rec, held: true }, d' = { ...d, headMoved: true }, live' = live,
  }
  // daemon.stallRoleMessage/StallNoticeAt + StallNoticeEnded, atomic receipt and row completion.
  action deliver(e: Entry): bool = all {
    d.rows.contains(e), not(d.paused),
    val found = d.entries.filter(n => key(n) == key(e) and n.role == e.role and n.phase == e.phase)
    val applies = current(e) and (found.size() > 0 or (e.cause == "dequeued" and e.direct)) and
      (historical(e.cause) or (e.phase == rec.phase and e.role != ""))
    val n = found.fold(e, (_, member) => member)
    val launch = rec.launches.get(e.role)
    val reached = applies and live and launch > 0 and d.accepting
    val receipt: Receipt = { cause: e.cause, detail: e.detail, head: e.head, life: e.life,
      episode: e.episode, role: e.role, phase: e.phase, launch: launch }
    all {
      not(applies) or live,
      d' = { ...d, rows: if (applies and not(reached)) d.rows else d.rows.exclude(Set(e)),
        entries: if (not(reached)) d.entries else if (e.cause == "dequeued" or historical(e.cause)) d.entries.exclude(found)
          else d.entries.exclude(found).union(Set({ ...n, delivered: true, sent: launch })),
        receipts: if (reached) d.receipts.union(Set(receipt)) else d.receipts,
        bad: d.bad
          .union(if (reached and d.receipts.contains(receipt)) Set("once") else Set())
          .union(if (reached and not(historical(e.cause)) and (not(current(e)) or e.role != S::ownerOf(e.phase))) Set("owner") else Set())
          .union(if ((applies and live and d.accepting and not(reached)) or
            (applies and (not(live) or d.paused)) or (reached and not(d.accepting))) Set("delivery") else Set()),
        seen: d.seen.union(if (reached) Set(e.cause, e.phase)
          else if (applies) Set("unconfirmedForward") else Set("staleCancelled"))
          .union(if (reached and launch == 2) Set("laterLaunch") else Set())
          .union(if (reached and e.cause == "dequeued" and rec.held) Set("heldDequeue") else Set())
          .union(if (reached and d.retired) Set("replacementOwner") else Set()),
      }, rec' = rec, live' = live,
    },
  }
  action deliverAny = nondet e = d.rows.oneOf() deliver(e)
  // Reliable repair cancels actionable entries; historical Notices remain queued history.
  action repair: bool = all {
    d.observed, not(d.ended), not(d.repaired),
    d' = { ...d, ended: true, repaired: true, entries: d.entries.filter(e => historical(e.cause)),
      seen: d.seen.union(Set("repair")) }, rec' = rec, live' = live,
  }
  action recur: bool = all {
    DEEP, d.ended, d.episode == 0,
    d' = { ...d, ended: false, episode: 1, region: 0, observed: false,
      published: false, arrived: false, readCount: 0, attempts: 0, readOwed: true, fallback: false },
    rec' = if (d.cause == "closed-unmerged") { ...rec, prState: "open" } else rec, live' = live,
  }
  action newHead: bool = all {
    rec.head == 0, not(d.ended),
    rec' = { ...rec, head: 1 }, d' = { ...d, ended: true, entries: d.entries.filter(e => historical(e.cause)) }, live' = live,
  }
  action partialRead: bool = all {
    d.cause == "checks-missing", not(d.observed), not(d.seen.contains("partialRead")),
    d' = { ...d, complete: false, seen: d.seen.union(Set("partialRead")) }, rec' = rec, live' = live,
  }
  action wholeRead: bool = all {
    not(d.complete), d' = { ...d, complete: true }, rec' = rec, live' = live,
  }
  // Another App's run keeps this context unresolved; each read owes a distinct successor.
  action appMismatch: bool = all {
    d.cause == "checks-missing", not(d.seen.contains("appPending")),
    d' = { ...d, observed: true, complete: false, readOwed: true,
      seen: d.seen.union(Set("appPending", "basis:unit:7")) }, rec' = rec, live' = live,
  }
  action appRecheck: bool = all {
    d.seen.contains("appPending"), not(d.seen.contains("appMatched")), d.readOwed, d.attempts < 2,
    d' = { ...d, attempts: d.attempts + 1, readOwed: true }, rec' = rec, live' = live,
  }
  action matchingApp: bool = all {
    d.seen.contains("appPending"), d.attempts == 2, not(d.ended),
    d' = { ...d, complete: true, ended: true, readOwed: false, entries: d.entries.filter(e => historical(e.cause)),
      seen: d.seen.union(Set("appMatched")) }, rec' = rec, live' = live,
  }
  action oldApproval: bool = all {
    blockers.contains(d.cause), not(d.observed), d.approved == rec.head,
    d' = { ...d, approved: 1 }, rec' = rec, live' = live,
  }
  action newGeneration: bool = all {
    not(d.generationMoved), d' = { ...d, generationMoved: true, life: d.life + 1, ended: true,
      entries: d.entries.filter(e => historical(e.cause)) }, rec' = rec, live' = live,
  }
  action step = any { publishProgress, progressArrives, observe, clock, secondNull, queueRead, tell,
    restart, launch, retire, ready, endRetired, resume, acceptForwards, move, hold, deliverAny, repair, recur, newHead,
    partialRead, wholeRead, oldApproval, newGeneration, queueMerged, queueUnmerged,
    siblingFailure, repairUnit, newUnitRun, readObservesClose, appMismatch, appRecheck, matchingApp, frame }
  action ciStep = any {
    publishProgress, progressArrives, observe, clock, secondNull, queueRead, tell,
    launch, retire, ready, endRetired, resume, acceptForwards, deliverAny, returnParent, frame,
    all { d.scope == "phase", move },
    all { d.scope == "repair", any { repair, queueMerged, queueUnmerged } },
    all { d.scope == "head", newHead },
    all { d.scope == "generation", newGeneration },
    all { d.scope == "restart", restart },
    all { d.scope == "partial", any { partialRead, wholeRead } },
    all { d.scope == "approval", oldApproval },
    all { d.scope == "contexts", any { siblingFailure, repairUnit, newUnitRun } },
    all { d.scope == "recur", any { repair, recur, queueUnmerged } },
    all { d.scope == "hold", hold },
    all { d.scope == "app", any { appMismatch, appRecheck, matchingApp } },
  }
  action returnParent = all { rec.phase == "awaiting_children", move }
  action liveStep = any {
    publishProgress, progressArrives, observe, clock, secondNull, queueRead, tell,
    launch, retire, endRetired, resume, acceptForwards, deliverAny, returnParent, frame,
    all { DEEP, any { move, restart } },
  }
  val liveFrozen = d.life == 0 and d.episode == 0 and not(d.ended) and d.complete and
    rec.head == (if (d.cause == "acquisition-unavailable") -1 else 0)
  val vars = (rec, live, d)
  action frame = all { rec' = rec, live' = live, d' = d }
  val r4Owner = not(d.bad.contains("owner")) and d.entries.forall(e =>
    e.delivered or historical(e.cause) or (rec.phase == "awaiting_children" and e.role == "")
      or (e.role == S::ownerOf(rec.phase) and e.phase == rec.phase))
  val r4Once = not(d.bad.contains("once")) and d.receipts.forall(a => d.receipts.forall(b =>
    receiptKey(a) == receiptKey(b) implies (a.role == b.role and a.phase == b.phase and
      (not(historical(a.cause) or a.cause == "dequeued") or a.launch == b.launch))))
  val r4Evidence = not(d.bad.contains("evidence")) and d.entries.forall(e => historical(e.cause) or
    (e.head == rec.head and e.life == d.life and not(d.ended)))
  val r4Delivery = not(d.bad.contains("delivery"))
  val r4ParentWait = rec.phase == "awaiting_children" implies d.entries.forall(e => historical(e.cause) or e.role == "")
  val r4PartialNotSettled = rec.ci == "running"
  val r4ReceiptNotQueue = d.receipts.size() == 0 or d.seen.contains(d.cause)
  val r4Ready = not(d.bad.contains("launch")) and (eligible and not(d.entries.exists(e => key(e) == key(entry("unit"))))
    and not(d.rows.exists(e => key(e) == key(entry("unit"))))
    and not(d.receipts.exists(e => receiptKey(e) == key(entry("unit")))) implies owed)
  val r4AppReadDebt = not(d.seen.contains("appPending")) or d.seen.contains("appMatched") or
    (d.readOwed and not(d.complete) and d.seen.contains("basis:unit:7"))
  val r4Safety = and { r4Owner, r4Once, r4Evidence, r4Delivery, r4ParentWait, r4PartialNotSettled, r4ReceiptNotQueue, r4Ready, r4AppReadDebt }
  def causeSafe(c: str): bool = d.cause != c or r4Safety
  def witnessed(c: str): bool = d.receipts.exists(r => r.cause == c)
  temporal fairPublish = weakFair(publishProgress, vars)
  temporal fairEvents = weakFair(progressArrives, vars) and weakFair(observe, vars)
  temporal fairReads = weakFair(queueRead, vars) and weakFair(wholeRead, vars)
  temporal fairClock = weakFair(clock, vars)
  temporal fairBounds = weakFair(tell, vars)
  temporal fairDelivery = weakFair(deliverAny, vars)
  temporal fairAcceptance = weakFair(acceptForwards, vars)
  temporal fairOwner = eventually(always(live))
  temporal fairResume = weakFair(resume, vars)
  temporal fairParent = weakFair(returnParent, vars)
  temporal fair = and { fairPublish, fairEvents, fairReads, fairClock, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairResume, fairParent }
  // Stable debt; a dequeued event is owed only while standing merging. Parent return is explicit.
  val stable = not(d.ended) and (d.cause != "dequeued" or rec.phase == "merging") and
    (not(blockers.contains(d.cause)) or d.approved == rec.head) and not(d.seen.contains("unitRepaired"))
  // Every cause and phase is enumerated; the head/open-life/episode key is fixed in this suffix.
  // The frozen-key conjunct makes a mistaken addition of a prefix action fail, not vacuously pass.
  temporal r4ToldWhileStalled = always(liveFrozen) and (stable implies eventually(witnessed(d.cause)))
  temporal r4Told = fair implies r4ToldWhileStalled
  val r4ChecksFailed = causeSafe("checks-failed")
  val r4WitnessChecksFailed = witnessed("checks-failed")
  val r4ChecksMissing = causeSafe("checks-missing")
  val r4WitnessChecksMissing = witnessed("checks-missing")
  val r4Null = causeSafe("mergeable-null")
  val r4WitnessNull = witnessed("mergeable-null")
  val r4Unread = causeSafe("merge-state-unread")
  val r4WitnessUnread = witnessed("merge-state-unread")
  val r4Incomplete = causeSafe("merge-evidence-incomplete")
  val r4WitnessIncomplete = witnessed("merge-evidence-incomplete")
  val r4Behind = causeSafe("behind")
  val r4WitnessBehind = witnessed("behind")
  val r4Draft = causeSafe("draft")
  val r4WitnessDraft = witnessed("draft")
  val r4ReviewRequested = causeSafe("review-requested")
  val r4WitnessReviewRequested = witnessed("review-requested")
  val r4Dequeued = causeSafe("dequeued")
  val r4WitnessDequeued = witnessed("dequeued")
  val r4Closed = causeSafe("closed-unmerged")
  val r4WitnessClosed = witnessed("closed-unmerged")
  val r4Acquisition = causeSafe("acquisition-unavailable")
  val r4WitnessAcquisition = witnessed("acquisition-unavailable")
  val r4WitnessRetriedForward = d.seen.contains("unconfirmedForward") and witnessed(d.cause)
  val r4WitnessAppRechecked = d.attempts == 2 and d.seen.contains("appMatched")
  temporal r4WithoutPublish = and { fairEvents, fairReads, fairClock, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutEvents = and { fairPublish, fairReads, fairClock, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutReads = and { fairPublish, fairEvents, fairClock, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutClock = and { fairPublish, fairEvents, fairReads, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutBounds = and { fairPublish, fairEvents, fairReads, fairClock, fairDelivery, fairAcceptance, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutDelivery = and { fairPublish, fairEvents, fairReads, fairClock, fairBounds, fairAcceptance, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutOwner = and { fairPublish, fairEvents, fairReads, fairClock, fairBounds, fairDelivery, fairAcceptance, fairResume, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutResume = and { fairPublish, fairEvents, fairReads, fairClock, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairParent } implies r4ToldWhileStalled
  temporal r4WithoutParent = and { fairPublish, fairEvents, fairReads, fairClock, fairBounds, fairDelivery, fairAcceptance, fairOwner, fairResume } implies r4ToldWhileStalled
  temporal r4WithoutAcceptance = and { fairPublish, fairEvents, fairReads, fairClock, fairBounds, fairDelivery, fairOwner, fairResume, fairParent } implies r4ToldWhileStalled
}
