// The schedules of the suspend-mark and mark-read corpora: each scenario is a fixed run of steps,
// after which only the minute pass, the soft claim's retry, catch-up and repair go on.
module lease_mark_schedules {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_mark_log.* from "./lease_mark_log"
  import lease_marks.* from "./lease_marks"
  import lease_expiry.* from "./lease_expiry"

  // A scenario starts with no claim of today's and a lease that s1 holds. It assigns every variable
  // itself, for TLA+: Quint refuses an action that a start shares with a step, and role_epoch's init
  // would clash with the init of the module that TLC starts from.
  action initMarkCase(corpus: str, scenario: int): bool = {
    val first = servingNow(activeLease("s1", FIRST_PAIR), EMPTY_MAILBOX, Map(), 0)
    all {
      store' = ROLES.mapBy(_ => NOTHING),
      backup' = ROLES.mapBy(_ => NOTHING),
      clock' = 0,
      phase' = SERVING,
      given' = ROLES.mapBy(_ => List()),
      raises' = ROLES.mapBy(_ => Set()),
      answered' = ROLES.mapBy(_ => Set()),
      stored' = DESTINATIONS.mapBy(_ => ROLES.mapBy(_ => NO_PAIR)),
      inflight' = DESTINATIONS.mapBy(_ => ROLES.mapBy(_ => Set())),
      committed' = DESTINATIONS.mapBy(_ => ROLES.mapBy(_ => Set())),
      routeCommits' = ROLES.mapBy(_ => Set()),
      lastCommit' = NO_ATTEMPT,
      lease' = first.lease,
      bucket' = first.bucket,
      mailbox' = first.mailbox,
      world' = first.world,
      ledger' = first.ledger,
      outcome' = first.outcome,
      replicas' = { ...first.replicas, marks: initialMarks(corpus, scenario) },
      forward' = first.forward,
    }
  }
  action initMarkCorpus(corpus: str): bool = {
    nondet scenario = (if (corpus == "suspend") 0.to(9) else 0.to(17)).oneOf()
    initMarkCase(corpus, scenario)
  }

  action learnMark(r: int): bool = {
    val e = readMarks(marks, r, "withhold")
    val read = afterMarkRead(marks, r, e)
    val learned = if (e.state == "standing") wakeWaiting(read, lease, e.record) else read
    markOnly({ ...learned, last: markEvent("markLearn", e.state, r, e) }, "markLearn", e.state)
  }
  action expireMarkMail(pub: int): bool = {
    val mail = marks.mail.get(pub)
    val seq = mail.seq
    val nonce = bucket.nonce + 1
    val nextLease = expiredAt(lease, bucket, mailbox, mail.project, seq, nonce)
    markCommit({ ...marks, excused: marks.excused.union(marks.obligations.filter(o => o.pub == pub)), last: { ...markEvent("markExpire", "expired", 0, NO_MARK_READ), pub: pub, project: mail.project } }, {
      ...now, lease: nextLease,
      mailbox: { ...mailbox, entries: mailbox.entries.setBy(seq, e => { ...e, age: 1 }) },
      bucket: recordDecided({ ...bucket, nonce: nonce }, pub, "expired"),
      ledger: decide(ledger, pub, mail.project, "expired", nextLease.projects.get(mail.project).slot.readState, nonce),
      outcome: { ...outcomeOf("markExpire", "expired", lease), pub: pub, project: mail.project, seq: seq },
    }, false)
  }
  action markIdle: bool = markOnly({ ...marks, last: markEvent("markIdle", "idle", 0, NO_MARK_READ) }, "markIdle", "idle")

  // A scheduled step: the action, with the arguments it takes. needs names the holder that the role
  // must have for it ("held" for any, "" where it does not matter); the step idles without that one.
  type MarkAct = { act: str, needs: str, who: str, process: str, mode: str, what: str, r: int, pub: int, binding: int, n: int, projects: Set[str] }
  pure val IDLE_ACT: MarkAct = { act: "idle", needs: "", who: "", process: "", mode: "", what: "", r: 0, pub: 0, binding: 0, n: 0, projects: Set() }
  pure def plainAct(act: str, what: str): MarkAct = { ...IDLE_ACT, act: act, what: what }
  pure def replicaAct(act: str, r: int, what: str): MarkAct = { ...IDLE_ACT, act: act, r: r, what: what }
  pure def mailAct(act: str, pub: int): MarkAct = { ...IDLE_ACT, act: act, pub: pub }
  pure def suspendMarkAct(act: str, binding: int, n: int, projects: Set[str]): MarkAct = { ...IDLE_ACT, act: act, binding: binding, n: n, projects: projects }
  pure def claimAct(who: str, process: str, mode: str, r: int): MarkAct = { ...IDLE_ACT, act: "claim", who: who, process: process, mode: mode, r: r }

  // Step p of scenario s of the suspend-mark corpus.
  pure def suspendAct(s: int, p: int): MarkAct =
    if (p == 0) suspendMarkAct("apply", 1, 1, Set("a"))
    else if (p == 1) claimAct("s2", "p1", "soft", 0)
    else if (p == 2) replicaAct("reap", 0, "")
    else if (p == 3) replicaAct("gone", 0, "")
    else if (p == 4) claimAct("s1", if (s == 9) "p2" else "p1", "soft", 0)
    else if (p == 5) (if (s == 0) claimAct("s2", "p1", "hard", 0) else if (s == 1) plainAct("release", "") else if (s == 2) plainAct("handBack", "") else plainAct("admit", "a"))
    else if (p <= 19 and s <= 2) IDLE_ACT
    else if (p == 6) mailAct("copy", 1)
    else if (p == 7) mailAct("index", 1)
    else if (p == 8) mailAct("store", 1)
    else if (p == 9) plainAct("admit", "b")
    else if (p == 10) mailAct("copy", 2)
    else if (p == 11) mailAct("index", 2)
    else if (p == 12) mailAct("store", 2)
    else if (p == 13) suspendMarkAct("end", 1, 1, Set())
    else if (p == 14) (if (s == 8) suspendMarkAct("apply", 2, 1, Set("b")) else suspendMarkAct("apply", 1, 2, Set("b")))
    else if (p == 15) replicaAct("learn", 0, "")
    else if (p == 16) plainAct("rewrite", "")
    else if (p == 17) replicaAct("learn", 0, "")
    else if (p == 18) (if (s == 8) suspendMarkAct("end", 1, 1, Set()) else suspendMarkAct("end", 1, 2, Set()))
    else if (p == 19) (if (s == 3) plainAct("remove", "") else if (s == 4) plainAct("presence", "299") else if (s == 5) plainAct("presence", "300") else if (s == 6) plainAct("presence", "301") else IDLE_ACT)
    else if (p == 20) { ...claimAct("s2", "p1", "soft", 0), needs: if (s == 8) "" else "held" }
    else if (p == 21) (if (s == 2) suspendMarkAct("end", 1, 1, Set()) else { ...replicaAct("reap", 0, ""), needs: "s1" })
    else if (p == 22) (if (s == 2) replicaAct("reap", 0, "") else { ...replicaAct("gone", 0, ""), needs: "s1" })
    else IDLE_ACT

  // Step p of scenario s of the mark-read corpus: 0 to 3 read the lease through a view of each kind,
  // 5 to 12 store a message while the marks cannot be read, and 15 and 16 meet a full bucket.
  pure def markReadAct(s: int, p: int): MarkAct = {
    val views = s <= 3
    val fills = s == 15 or s == 16
    if (p == 0) (if (views or s == 13) { ...replicaAct("read", 1, ""), mode: "cached" } else if (fills) { ...replicaAct("read", 0, ""), mode: "cached" } else plainAct("admit", "a"))
    else if (p == 1) (if (views or s == 13) replicaAct("view", 1, if (s == 2) "snapshot" else if (s == 3) "deposed" else "lagging") else if (fills) plainAct("full", "") else mailAct("copy", 1))
    else if (p == 2) (if (views) plainAct("admit", "a") else if (fills) claimAct("s2", "p1", "soft", if (s == 16) 1 else 0) else if (s == 4) mailAct("index", 1) else suspendMarkAct("apply", 1, 1, Set("a")))
    else if (p == 3) (if (views) mailAct("copy", 1) else if (s == 13) plainAct("cause", "unreadable") else if (fills) IDLE_ACT else if (s == 4) mailAct("store", 1) else mailAct("index", 1))
    else if (p == 4) (
      if (views) mailAct("index", 1)
      else if (s == 4) suspendMarkAct("apply", 1, 1, Set("a"))
      else if (s == 5) plainAct("cause", "missing")
      else if (s == 6) plainAct("cause", "barrier")
      else if (s == 7) plainAct("cause", "held")
      else if (s == 8) plainAct("cause", "reconcile")
      else if (s == 9) plainAct("cause", "undecodable")
      else if (s == 10) plainAct("cause", "unreadable")
      else if (s == 11) replicaAct("view", 0, "lagging")
      else if (s == 12) plainAct("repairDelete", "")
      else if (s == 13) claimAct("s2", "p1", "soft", 0)
      else IDLE_ACT
    )
    else if (p == 5) (if (s == 4) suspendMarkAct("end", 1, 1, Set()) else if (s == 12) plainAct("repairRestore", "") else if (s == 13) replicaAct("reap", 0, "") else if (fills) IDLE_ACT else mailAct("store", 1))
    else if (p == 6) (if (views) suspendMarkAct("apply", 1, 1, Set("a")) else if (s == 4) { ...replicaAct("read", 1, ""), mode: "cached" } else if (s == 12) mailAct("store", 1) else if (s == 13) replicaAct("gone", 0, "") else if (fills) IDLE_ACT else replicaAct("noneWaits", 0, ""))
    else if (p == 7) (if (views) replicaAct("noneWaits", 1, "") else if (s == 4) replicaAct("view", 1, "lagging") else if (s == 17) mailAct("handle", 1) else IDLE_ACT)
    else if (p == 8) (if (views) replicaAct("noneWaits", 0, "") else if (s == 4) suspendMarkAct("apply", 1, 2, Set("a")) else if (s == 14) mailAct("expire", 1) else IDLE_ACT)
    else if (p == 9) (if (s == 4) claimAct("s2", "p1", "soft", 1) else if (s == 5 or s == 13) claimAct("s2", "p1", "soft", 0) else if (s == 10) suspendMarkAct("end", 1, 1, Set()) else IDLE_ACT)
    else if (p == 10) (if (s == 4) replicaAct("reap", 1, "") else if (s == 5 or s == 13) replicaAct("gone", 0, "") else IDLE_ACT)
    else if (p == 11 and s == 4) replicaAct("gone", 1, "")
    else IDLE_ACT
  }

  // The step that the schedule names. A name that is no action here enables nothing, so the schedule
  // stops at it. From step 24 on it enables nothing either, so fairness on it asks for nothing then.
  action markPrefix = {
    val a = if (marks.corpus == "suspend") suspendAct(marks.scenario, marks.phase) else markReadAct(marks.scenario, marks.phase)
    if (a.needs == "" or a.needs == lease.holder or (a.needs == "held" and lease.holder != "")) any {
      all { a.act == "idle" and marks.phase < 24, markIdle },
      all { a.act == "apply", applySuspend(a.binding, a.n, a.projects) },
      all { a.act == "rewrite", rewriteSuspend },
      all { a.act == "end", endSuspend(a.binding, a.n) },
      all { a.act == "remove", removeSuspend },
      all { a.act == "presence", markPresence(a.what) },
      all { a.act == "view", freezeMarkView(a.r, a.what) },
      all { a.act == "read", readSuspend(a.r, a.mode) },
      all { a.act == "learn", learnMark(a.r) },
      all { a.act == "admit", markAdmit(a.what) },
      all { a.act == "copy", markCopy(a.pub) },
      all { a.act == "index", markIndex(a.pub) },
      all { a.act == "store", markStored(a.pub, a.r) },
      all { a.act == "noneWaits", noneWaits(a.r) },
      all { a.act == "claim", markClaim(a.who, a.process, a.mode, a.r) },
      all { a.act == "reap", markReap(a.r) },
      all { a.act == "gone", markGone(a.r) },
      all { a.act == "release", markRelease },
      all { a.act == "handBack", markHandBack },
      all { a.act == "handle", markHandle(a.pub) },
      all { a.act == "expire", expireMarkMail(a.pub) },
      all { a.act == "full", markFull(true) },
      all { a.act == "cause", markCause(a.what) },
      all { a.act == "repairDelete", markRepairDelete },
      all { a.act == "repairRestore", markRepairRestore },
    } else markIdle
  }
  action markProgress = any {
    nondet r = MARK_REPLICAS.oneOf()
    any { minutePass(r), catchUpMarkView(r), retrySoftClaim(r) },
    any { endMarkUnreadability, ownerWriteback, markRepairRestore, markIdle },
  }
  action markCorpusStep = if (marks.phase < 24) markPrefix else markProgress

  val markVars = (lease, bucket, mailbox, world, ledger, outcome, replicas, forward, answered, lastCommit)
  temporal markFair = and {
    MARK_REPLICAS.forall(r => weakFair(minutePass(r), markVars)),
    MARK_REPLICAS.forall(r => weakFair(catchUpMarkView(r), markVars)),
    MARK_REPLICAS.forall(r => weakFair(retrySoftClaim(r), markVars)),
    weakFair(endMarkUnreadability, markVars), weakFair(ownerWriteback, markVars), weakFair(markRepairRestore, markVars),
    weakFair(markPrefix, markVars),
  }

  // Each waiting message in the scope of a standing mark is woken for, unless the mark ends, the
  // message is handled or expires, or a hard claim takes the role.
  temporal P1bWhenFair = markFair implies 1.to(2).forall(pub => 1.to(2).forall(binding => 1.to(2).forall(n => {
    val owes = { pub: pub, binding: binding, n: n }
    always(marks.obligations.contains(owes) implies eventually(woke(marks, owes) or marks.excused.contains(owes)))
  })))

  // Each wake or "none waits" answer that an unread mark withheld is later given or dropped.
  temporal P3WhenFair = markFair implies Set("wake", "answer").forall(kind => 0.to(2).forall(pub => 0.to(2).forall(binding => 0.to(2).forall(n => {
    val waits = { kind: kind, pub: pub, binding: binding, n: n }
    always(marks.withheld.contains(waits) implies eventually(marks.settled.contains(waits)))
  }))))

  // Once the marks can be read and written, a soft claim on a lapsed holder with no standing mark
  // is granted.
  temporal P5WhenFair = markFair implies and {
    always(marks.softReady implies eventually(marks.softDone)),
    eventually(always(markReadable(marks.log) and not(marks.log.full) and markClear(marks.log.owner))) implies
      always(marks.pendingSoft implies eventually(marks.softDone or not(markClear(marks.log.owner)))),
  }
}

