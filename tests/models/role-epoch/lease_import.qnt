// The import of a role's mail from the old lanes, by a move or by a recovery that finds the role's
// lease, its import records or the newest part of the notification stream lost. A run takes its lease
// value (a move's preparation or a recovery's guard), stores its own fence on F(R), and only then
// reads F(R) and the lanes whole. It copies and stages each eligible original, removes the stages that
// it does not take, commits the lease with the import pending, marks the commit on F(R), and only then
// retires the originals and completes the import. The old path's writer runs beside it throughout.
module lease_import {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_import_state.* from "./lease_import_state"

  // The highest message id, which keeps the state space finite.
  pure val MAX_MESSAGE = 3

  pure def dropKeys(m, gone) = m.keys().exclude(gone).mapBy(k => m.get(k))
  pure def least(s: Set[int]): int = s.fold(0, (low, e) => if (low == 0 or e < low) e else low)

  pure def lastTurn(s: ImportState): Turn =
    if (s.log.length() == 0) { kind: "", id: 0, of: 0, seq: 0 } else s.log[s.log.length() - 1]
  // The sequence of activation id's message of kind on F(R), or 0.
  pure def fencedTurn(s: ImportState, kind: str, id: int): int =
    maxOf(s.log.indices().filter(i => s.log[i].kind == kind and s.log[i].id == id).map(i => s.log[i].seq))
  pure def withTurn(s: ImportState, turn: Turn): ImportState = { ...s, log: s.log.append({ ...turn, seq: s.tail + 1 }), tail: s.tail + 1 }

  // The deadlines that publication id passed: its anchor's, and for mail that no import made its own.
  pure def dueOf(s: ImportState, id: int, anchor: int): int =
    if (anchor > 0) s.frames.get(anchor).age else if (s.copies.keys().contains(id)) s.copies.get(id).stored else 0

  pure def genuineFrame(s: ImportState, o: int): bool = s.frames.get(o).lane != "withdrawal"
  // A verified control frame withdraws exactly the forward that it names.
  pure def withdrawnFrame(s: ImportState, o: int): bool = s.frames.keys().exists(c => {
    val f = s.frames.get(c)
    f.present and f.lane == "withdrawal" and f.verified and f.names == o
  })
  // An original of the scan: a genuine frame that no control frame withdraws and whose exact old-path
  // end notice is not stored, whatever its age.
  pure def eligibleFrame(s: ImportState, o: int): bool =
    s.frames.get(o).present and genuineFrame(s, o) and not(withdrawnFrame(s, o)) and not(s.ends.keys().contains(o))

  // The staged values of activation id have effect: the Active lease's pending import names it.
  pure def commitsStage(s: ImportState, id: int): bool = id > 0 and s.bucket.lease == "active" and s.bucket.pending == id
  pure def effectiveRecord(s: ImportState, id: int): bool = s.bucket.records.keys().contains(id) and {
    val r = s.bucket.records.get(id)
    r.decision != "" or (not(r.debt) and (r.staged == 0 or commitsStage(s, r.staged)))
  }
  // The publication ids under which the stores hold message m.
  pure def targetsOf(s: ImportState, m: int): Set[int] =
    s.bucket.records.keys().filter(id => s.bucket.records.get(id).message == m).union(s.copies.keys().filter(id => s.copies.get(id).message == m))

  // The anchors of the copies whose original is gone before its deadline.
  pure def goneAnchors(s: ImportState): Set[int] =
    s.copies.keys().map(id => s.copies.get(id).anchor).filter(o => o > 0 and s.frames.get(o).age < 2 and not(s.frames.get(o).present))
  // What proves an earlier lease: an Active lease, a commit mark anywhere on F(R), a record or a copy
  // that only a leased role makes, or an original that the scan finds gone before its deadline. A
  // stage alone proves nothing, and neither does the loss of a stage whose past nobody could tell.
  pure def leaseProved(s: ImportState): bool = any {
    s.bucket.lease == "active",
    s.job.log and s.log.indices().exists(i => s.log[i].kind == "commit"),
    s.bucket.records.keys().exists(id => effectiveRecord(s, id) and s.bucket.records.get(id).decision != "lost"),
    s.copies.keys().exists(id => s.copies.get(id).anchor == 0),
    s.job.lanes and goneAnchors(s) != Set(),
  }

  // The messages that the run's scan imports, and the first eligible frame of message m in it.
  pure def scannedMessages(s: ImportState): Set[int] = s.job.eligible.map(o => s.frames.get(o).message)
  pure def firstOriginal(s: ImportState, m: int): int = least(s.job.eligible.filter(o => s.frames.get(o).message == m))
  // The earliest genuine frame of m that the scan found, also one that it leaves out: its stored time
  // sets the 72 hours.
  pure def anchorOf(s: ImportState, m: int): int = least(s.job.seen.filter(o => s.frames.get(o).message == m))
  // The publication id of m's import. A target that the stores hold keeps its own; else the earliest
  // message of a sender's key takes the key, and a later one its source position.
  pure def importID(s: ImportState, m: int): int = {
    val first = firstOriginal(s, m)
    val key = s.frames.get(first).key
    val used = s.bucket.records.keys().union(s.copies.keys()).contains(key)
    val earlier = scannedMessages(s).exists(n => n != m and targetsOf(s, n) == Set() and s.frames.get(firstOriginal(s, n)).key == key and firstOriginal(s, n) < first)
    if (targetsOf(s, m) != Set()) least(targetsOf(s, m)) else if (used or earlier) 100 + first else key
  }
  pure def takenTarget(s: ImportState, id: int): bool = scannedMessages(s).exists(m => importID(s, m) == id)

  pure def importMade(s: ImportState): bool = commitsStage(s, s.job.id) or fencedTurn(s, "commit", s.job.id) > 0
  // Staged by an activation that neither is the run's nor was committed: the lease's pending import
  // does not name it, and the run read no mark of it on F(R).
  pure def markedStage(s: ImportState, staged: int): bool = staged > 0 and s.job.log and fencedTurn(s, "commit", staged) > 0
  pure def abortedStage(s: ImportState, staged: int): bool =
    staged > 0 and staged != s.job.id and not(commitsStage(s, staged)) and not(markedStage(s, staged))

  // Nobody can tell whether the stage of copy id was committed: its mark can have aged out or been
  // lost with the newest part of the stream, or no recovery record vouches for the stream.
  pure def unknownPast(s: ImportState, id: int): bool = {
    val c = s.copies.get(id)
    c.stored >= 2 or c.history != s.history or not(s.vouched)
  }
  // The recovery's scan is complete and its import is still to be made or decided against.
  pure def reconciling(s: ImportState): bool = s.job.kind == "recovery" and s.job.lanes and s.bucket.lease != "absent" and not(importMade(s))
  // The stages that a mark shows committed, though the bucket came back from before the commit.
  pure def toRestage(s: ImportState): Set[int] = if (reconciling(s))
    s.bucket.records.keys().filter(id => s.bucket.records.get(id).staged != s.job.id and markedStage(s, s.bucket.records.get(id).staged))
      .union(s.bucket.groups.keys().filter(id => s.bucket.groups.get(id).staged != s.job.id and markedStage(s, s.bucket.groups.get(id).staged))) else Set()
  // The stages of unknown past whose report the recovery owes before it removes a stage or releases
  // its guard. With proof of a lease a copy that no record names is canonical mail and no stage.
  pure def toOwe(s: ImportState): Set[int] = if (reconciling(s)) s.copies.keys().filter(id =>
    s.copies.get(id).anchor > 0 and unknownPast(s, id) and (
      if (s.bucket.records.keys().contains(id)) {
        val r = s.bucket.records.get(id)
        abortedStage(s, r.staged) and not(r.debt) and r.decision == ""
      } else not(leaseProved(s))
    )
  ) else Set()

  // The run may import: its scan is complete, its import is not committed yet, and a recovery has
  // proof of a lease and settled what the stages of earlier activations are.
  pure def mayImport(s: ImportState): bool = all {
    s.job.lanes,
    not(importMade(s)),
    toRestage(s) == Set(),
    toOwe(s) == Set(),
    s.job.kind == "move" or leaseProved(s),
  }
  pure def toCopy(s: ImportState): Set[int] =
    if (mayImport(s)) scannedMessages(s).filter(m => not(s.copies.keys().contains(importID(s, m))) and not(effectiveRecord(s, importID(s, m)))) else Set()
  // A message whose loss is decided joins that decision and stages nothing.
  pure def toStage(s: ImportState): Set[int] = if (mayImport(s)) scannedMessages(s).filter(m => {
    val id = importID(s, m)
    val lost = s.bucket.records.keys().contains(id) and s.bucket.records.get(id).decision == "lost"
    val found = s.job.seen.filter(o => s.frames.get(o).message == m)
    val staged = s.bucket.groups.keys().contains(id) and s.bucket.groups.get(id).staged == s.job.id and found.subseteq(s.bucket.groups.get(id).of)
    not(lost or staged) and (s.copies.keys().contains(id) or effectiveRecord(s, id))
  }) else Set()

  // The old path ended the anchor of copy id after every commit: the scan finds no original of its
  // message, the anchor's exact end notice is stored, and no commit mark follows that notice. A commit
  // removes such a copy first, so a mark after the notice proves that a committed import kept it.
  pure def endedStage(s: ImportState, id: int): bool = {
    val c = s.copies.get(id)
    not(scannedMessages(s).contains(c.message)) and s.ends.keys().contains(c.anchor)
      and not(s.log.indices().exists(i => s.log[i].kind == "commit" and s.log[i].seq > s.ends.get(c.anchor)))
  }
  // The copies that the run does not take: those of aborted stages and of debts, and an imported copy
  // that no record names. With proof of a lease such a copy is canonical mail, unless it is an ended
  // stage: a missing record alone never removes it.
  pure def toDispose(s: ImportState): Set[int] = if (mayImport(s)) s.copies.keys().filter(id => not(takenTarget(s, id)) and (
    if (s.bucket.records.keys().contains(id)) {
      val r = s.bucket.records.get(id)
      r.decision == "" and (r.debt or abortedStage(s, r.staged))
    } else s.copies.get(id).anchor > 0 and (not(leaseProved(s)) or endedStage(s, id))
  )) else Set()
  // Their records and groups. A debt and a decision outlive the stage.
  pure def deadRecords(s: ImportState): Set[int] = s.bucket.records.keys().filter(id => {
    val r = s.bucket.records.get(id)
    abortedStage(s, r.staged) and not(takenTarget(s, id)) and not(r.debt) and r.decision == ""
  })
  pure def deadGroups(s: ImportState): Set[int] =
    s.bucket.groups.keys().filter(id => abortedStage(s, s.bucket.groups.get(id).staged) and not(takenTarget(s, id)))
  // The predecessors that a kept copy names and the stream lacks.
  pure def lackedPredecessors(s: ImportState): Set[int] =
    s.copies.keys().map(id => s.copies.get(id).after).filter(p => p > 0 and not(s.copies.keys().exists(id => s.copies.get(id).seq == p)))

  // The debts whose original deadline passed.
  pure def toLose(s: ImportState): Set[int] = s.bucket.records.keys().filter(id => {
    val r = s.bucket.records.get(id)
    r.debt and r.decision == "" and dueOf(s, id, r.anchor) >= 2
  })
  // An exact end notice of publication id is stored: its own, or the old path's for a frame of its
  // group, and without a group for its anchor.
  pure def endStored(s: ImportState, id: int): bool = {
    val group = if (s.bucket.groups.keys().contains(id)) s.bucket.groups.get(id).of else Set()
    s.notices.keys().contains(id) or group.union(Set(s.bucket.records.get(id).anchor)).exists(o => s.ends.keys().contains(o))
  }

  // The committed import of the run is marked, so its originals may be retired and it may complete.
  pure def markedImport(s: ImportState): bool = commitsStage(s, s.job.id) and fencedTurn(s, "commit", s.job.id) > 0
  pure def pendingGroups(s: ImportState): Set[int] = s.bucket.groups.keys().filter(id => commitsStage(s, s.bucket.groups.get(id).staged))
  pure def toRetire(s: ImportState): Set[int] =
    if (markedImport(s)) pendingGroups(s).map(id => s.bucket.groups.get(id).of).flatten().filter(o => eligibleFrame(s, o) and not(s.bucket.retired.contains(o))) else Set()
  pure def toComplete(s: ImportState): Set[int] = if (markedImport(s) and toRetire(s) == Set())
    pendingGroups(s).union(s.bucket.records.keys().filter(id => commitsStage(s, s.bucket.records.get(id).staged))) else Set()

  // A recovery's import is over: its own mark is stored and nothing is pending, or an Active lease had
  // nothing to import.
  pure def importOver(s: ImportState): bool = all {
    s.job.kind == "recovery",
    not(s.job.prior),
    s.bucket.lease == "active",
    s.bucket.pending == 0,
    fencedTurn(s, "commit", s.job.id) > 0 or (mayImport(s) and scannedMessages(s) == Set() and toDispose(s) == Set() and deadRecords(s) == Set() and deadGroups(s) == Set()),
  }
  // The copies without a record, and the undecided records whose stored notice names their decision.
  pure def toAdopt(s: ImportState): Set[int] = if (importOver(s)) s.copies.keys().exclude(s.bucket.records.keys()) else Set()
  pure def toIdentify(s: ImportState): Set[int] =
    if (importOver(s)) s.bucket.records.keys().filter(id => s.bucket.records.get(id).decision == "" and s.notices.keys().contains(id)) else Set()

  // The originals that publication id carries. Mail that no import made has none, and stands under its
  // negative id.
  pure def carriedFrames(s: ImportState, id: int): Set[int] = if (s.carries.keys().contains(id)) s.carries.get(id) else Set(0 - id)
  pure def withOriginals(s: ImportState, id: int, m: int): ImportState = {
    val taken = s.job.eligible.filter(o => s.frames.get(o).message == m)
    { ...s, carries: s.carries.put(id, taken.union(if (s.carries.keys().contains(id)) s.carries.get(id) else Set())) }
  }
  // The frames whose end a stored notice tells.
  pure def toldFrames(s: ImportState): Set[int] = s.ends.keys().union(s.notices.keys().map(id => s.notices.get(id).of).flatten())
  pure def withEvent(s: ImportState, kind: str, path: str, m: int, covered: Set[int]): ImportState =
    { ...s, events: s.events.append({ kind: kind, path: path, message: m, of: covered, told: toldFrames(s), granted: s.granted }) }

  // The role's mail flows: the lease is Active and no run holds it.
  pure def servingRole(s: ImportState): bool = s.bucket.lease == "active" and s.bucket.pending == 0 and s.job.kind == ""
  pure def explainedCopy(s: ImportState, id: int): bool = {
    val p = s.copies.get(id).after
    p == 0 or p <= s.bucket.watermark or s.copies.keys().exists(q => s.copies.get(q).seq == p)
  }
  pure def undecidedMail(s: ImportState): Set[int] = if (servingRole(s))
    s.copies.keys().filter(id => effectiveRecord(s, id) and s.bucket.records.get(id).decision == "" and explainedCopy(s, id)) else Set()

  // An old-path writer whose turn is the last message of F(R), on which each of its writes depends.
  pure def turnHeld(s: ImportState): bool = s.writer.turn > 0 and lastTurn(s).seq == s.writer.turn and not(s.full)

  // An end notice counts for a message while a store still names the publication: once its copy and
  // its record are both lost, nothing associates them.
  pure def withoutLostNotices(s: ImportState): ImportState =
    { ...s, notices: dropKeys(s.notices, s.notices.keys().filter(id => not(s.copies.keys().contains(id) or s.bucket.records.keys().contains(id)))) }
  // The state after a loss, which starts a recovery under a new activation.
  pure def afterLoss(s: ImportState): ImportState = {
    val n = withoutLostNotices(s)
    {
      ...n,
      losses: n.losses + 1,
      next: n.next + 1,
      job: { ...NO_IMPORT_RUN, kind: "recovery", id: n.next, prior: n.bucket.lease == "active" and n.bucket.pending > 0 },
      forfeited: n.forfeited.union(n.frames.keys().filter(o => not(n.frames.get(o).present) and targetsOf(n, n.frames.get(o).message) == Set())),
    }
  }

  // Frame o reached its holder or its end: the message was delivered once, or its end was told for o,
  // or the old path ended o unread.
  pure def reportedFrame(s: ImportState, o: int): bool = s.events.indices().exists(i => {
    val e = s.events[i]
    e.message == s.frames.get(o).message and (e.kind == "data" or (Set("notice", "aged").contains(e.kind) and e.of.contains(o)))
  })
  // A store still answers for message m: a recovery reads its copy, or its record is owed or live.
  pure def answeredFor(s: ImportState, m: int): bool = targetsOf(s, m).exists(id => any {
    s.job.kind == "recovery" and s.copies.keys().contains(id),
    s.bucket.records.keys().contains(id) and {
      val r = s.bucket.records.get(id)
      r.debt or r.owed or (s.bucket.lease == "active" and effectiveRecord(s, id) and r.decision == "" and s.copies.keys().contains(id) and explainedCopy(s, id))
    },
  })
  // A path still takes frame o: a recovery's scan, until that recovery's own import is committed, or
  // the old path where the role has no lease, o's transport runs and, for a kept frame, F(R) admits a
  // turn.
  pure def servedFrame(s: ImportState, o: int): bool = eligibleFrame(s, o) and any {
    s.job.kind == "recovery" and (s.job.prior or not(importMade(s))),
    s.bucket.lease != "active" and not(s.stopped.contains(o)) and not(s.frames.get(o).lane == "kept" and lastTurn(s).kind == "commit"),
  }
  // Frame o is gone, and the loss of its message owed no notice, since the search found an exact one of
  // another attempt.
  pure def endedBefore(s: ImportState, o: int): bool = {
    val m = s.frames.get(o).message
    not(s.frames.get(o).present) and s.events.indices().exists(i => s.events[i].message == m and s.events[i].kind == "notice")
      and targetsOf(s, m).exists(id => s.bucket.records.keys().contains(id) and s.bucket.records.get(id).decision == "lost" and not(s.bucket.records.get(id).owed))
  }
  pure def accountedFrame(s: ImportState, o: int): bool = any {
    withdrawnFrame(s, o), s.forfeited.contains(o), reportedFrame(s, o), endedBefore(s, o), answeredFor(s, s.frames.get(o).message), servedFrame(s, o),
  }

  action imported(n: ImportState, name: str, result: str, id: int): bool =
    commit({ ...now, imports: n, outcome: { ...outcomeOf(name, result, lease), pub: id, generation: imports.job.id } })

  // A mover prepares the role: Activating under a new activation, whose deadline ends the move.
  action importPrepare: bool = all {
    imports.job.kind == "",
    imports.bucket.lease == "absent",
    imported({ ...imports, next: imports.next + 1, bucket: { ...imports.bucket, lease: "prepared" }, job: { ...NO_IMPORT_RUN, kind: "move", id: imports.next } }, "importPrepare", "prepared", 0),
  }

  // A recovery that finds no lease reads F(R) and stores its guard, which refuses each old-path turn.
  action importGuard: bool = all {
    imports.job.kind == "recovery",
    imports.bucket.lease == "absent",
    fencedTurn(imports, "fence", imports.job.id) == 0,
    imported({ ...imports, bucket: { ...imports.bucket, lease: "guard" } }, "importGuard", "guarded", 0),
  }

  // The run stores its own fence, or finds it after a crash. A move's is refused over a commit mark.
  action importFence: bool = {
    val own = fencedTurn(imports, "fence", imports.job.id)
    val refused = imports.job.kind == "move" and lastTurn(imports).kind == "commit"
    all {
      imports.job.kind != "",
      not(importMade(imports)),
      imports.job.fence == 0,
      imports.bucket.lease != "absent",
      own > 0 or not(imports.full),
      if (own > 0) imported({ ...imports, job: { ...imports.job, fence: own } }, "importFence", "found", 0)
      else if (refused) imported(imports, "importFence", "refused", 0)
      else imported({ ...withTurn(imports, fenceAt(imports.job.id, 0)), live: false, job: { ...imports.job, fence: imports.tail + 1 } }, "importFence", "stored", 0),
    }
  }

  // The complete leader read of F(R) after the run's fence. A read that is cut off proves nothing.
  action importReadLog(complete: bool): bool = all {
    imports.job.fence > 0,
    not(imports.job.log),
    not(imports.job.prior),
    not(importMade(imports)),
    imported({ ...imports, job: { ...imports.job, log: complete } }, "importReadLog", if (complete) "read" else "incomplete", 0),
  }

  // The complete scan of the kept lanes, of both agent-subject forms for every session and of the old
  // path's exact end notices. It reads no cursor and no list of earlier imports.
  action importReadLanes(complete: bool): bool = all {
    imports.job.log,
    not(imports.job.lanes),
    imported(if (complete) { ...imports, job: {
      ...imports.job,
      lanes: true,
      seen: imports.frames.keys().filter(o => imports.frames.get(o).present and genuineFrame(imports, o)),
      eligible: imports.frames.keys().filter(o => eligibleFrame(imports, o)),
    } } else imports, "importReadLanes", if (complete) "read" else "incomplete", 0),
  }

  // The canonical copy of message m, whose deadline is its earliest original's. An overdue original is
  // imported too.
  action importStoreCopy(m: int): bool = {
    val id = importID(imports, m)
    all {
      toCopy(imports).contains(m),
      imported({
        ...withOriginals(imports, id, m),
        mail: imports.mail + 1,
        copies: imports.copies.put(id, { message: m, anchor: anchorOf(imports, m), stored: 0, at: imports.tail, history: imports.history, seq: imports.mail + 1, after: imports.mail }),
      }, "importStoreCopy", "stored", id),
    }
  }

  // The staged batch, once the copy is read back: the group with every frame that the scan found, and
  // the record. It keeps a debt, which only the commit clears. Mail that the stores already hold as
  // canonical, a copy without a record under proof of a lease among it, is joined by its group alone.
  action importStage(m: int): bool = {
    val id = importID(imports, m)
    val known = imports.bucket.records.keys().contains(id)
    val joins = effectiveRecord(imports, id) or (not(known) and leaseProved(imports))
    val found = imports.job.seen.filter(o => imports.frames.get(o).message == m)
    val group = { of: found.union(if (imports.bucket.groups.keys().contains(id)) imports.bucket.groups.get(id).of else Set()), staged: imports.job.id }
    val record = if (known) { ...imports.bucket.records.get(id), staged: imports.job.id }
      else { message: m, anchor: imports.copies.get(id).anchor, staged: imports.job.id, debt: false, decision: "", owed: false }
    all {
      toStage(imports).contains(m),
      imported({ ...withOriginals(imports, id, m), bucket: {
        ...imports.bucket,
        groups: imports.bucket.groups.put(id, group),
        records: if (joins) imports.bucket.records else imports.bucket.records.put(id, record),
      } }, "importStage", if (joins) "joined" else "staged", id),
    }
  }

  // The copy of a stage that the run does not take is deleted first, then its records and groups in
  // one batch, before the commit. A crash between them leaves the rest to the next pass.
  action importDisposeCopy(id: int): bool = all {
    toDispose(imports).contains(id),
    imported({ ...imports, copies: dropKeys(imports.copies, Set(id)) }, "importDisposeCopy", "deleted", id),
  }
  action importDisposeKeys: bool = {
    val records = deadRecords(imports)
    val groups = deadGroups(imports)
    all {
      mayImport(imports),
      toDispose(imports) == Set(),
      records.union(groups) != Set(),
      imported({ ...imports, bucket: { ...imports.bucket, records: dropKeys(imports.bucket.records, records), groups: dropKeys(imports.bucket.groups, groups) } }, "importDisposeKeys", "deleted", 0),
    }
  }

  // The commit makes the lease Active with the import pending, over a complete stage read: every
  // original is staged and no aborted stage is left. The same batch clears the debt of each target
  // that it takes, so the commit and a loss decision have one winner.
  action importCommit: bool = {
    val s = imports
    val ready = all {
      mayImport(s),
      toCopy(s) == Set(),
      toStage(s) == Set(),
      toDispose(s) == Set(),
      deadRecords(s) == Set(),
      deadGroups(s) == Set(),
      if (s.job.kind == "move") s.bucket.lease == "prepared" and not(s.job.expired)
        else s.bucket.lease == "guard" or (s.bucket.lease == "active" and s.bucket.pending == 0 and scannedMessages(s) != Set()),
    }
    val event = if (s.bucket.lease == "active") s else withEvent(s, "lease", s.job.kind, 0, goneAnchors(s))
    all {
      ready,
      imported({
        ...event,
        granted: true,
        bucket: {
          ...s.bucket,
          lease: "active",
          pending: s.job.id,
          records: s.bucket.records.keys().mapBy(id => {
            val r = s.bucket.records.get(id)
            if (r.staged == s.job.id and r.decision == "") { ...r, debt: false } else r
          }),
          watermark: max2(s.bucket.watermark, maxOf(lackedPredecessors(s))),
        },
        mark: { id: s.job.id, fence: s.job.fence },
      }, "importCommit", "committed", 0),
    }
  }

  // A recovery takes a committed import over under its own activation, whose own fence and mark come
  // before the retirements: under its prior activation the one that an Active lease still carries,
  // and under its own each stage that a mark shows committed.
  action importRestage: bool = {
    val s = imports
    val takesPending = s.job.prior and s.job.fence > 0 and s.bucket.lease == "active" and s.bucket.pending != s.job.id
    def taken(staged: int): bool = if (takesPending) commitsStage(s, staged) else markedStage(s, staged)
    all {
      takesPending or toRestage(s) != Set(),
      imported({
        ...s,
        bucket: {
          ...s.bucket,
          pending: if (takesPending) s.job.id else s.bucket.pending,
          records: s.bucket.records.keys().mapBy(id => {
            val r = s.bucket.records.get(id)
            if (taken(r.staged)) { ...r, staged: s.job.id, debt: false } else r
          }),
          groups: s.bucket.groups.keys().mapBy(id => {
            val g = s.bucket.groups.get(id)
            if (taken(g.staged)) { ...g, staged: s.job.id } else g
          }),
        },
        mark: if (takesPending) { id: s.job.id, fence: s.job.fence } else s.mark,
      }, "importRestage", if (takesPending) "pending" else "marked", 0),
    }
  }

  // The continuation after a crash looks for the mark, and tries it again at its own fence.
  action importSeekMark: bool = all {
    commitsStage(imports, imports.job.id),
    fencedTurn(imports, "commit", imports.job.id) == 0,
    imports.mark.id != imports.job.id,
    imported({ ...imports, mark: { id: imports.job.id, fence: fencedTurn(imports, "fence", imports.job.id) } }, "importSeekMark", "missing", 0),
  }
  // The attempt lands only while its own fence is the last message of F(R). Anything after it means
  // that the lease was lost, and nothing is written, however long the attempt waited.
  action importMark: bool = {
    val lands = lastTurn(imports).seq == imports.mark.fence
    all {
      imports.mark.id > 0,
      not(imports.full),
      imported({ ...(if (lands) withTurn(imports, commitAt(imports.mark.id, 0)) else imports), mark: NO_MARK_ATTEMPT }, "importMark", if (lands) "stored" else "refused", imports.mark.id),
    }
  }

  // A retirement stops the original's old transport. The original stays in the stream.
  action importRetire(o: int): bool = all {
    toRetire(imports).contains(o),
    imported({ ...imports, stopped: imports.stopped.union(Set(o)), bucket: { ...imports.bucket, retired: imports.bucket.retired.union(Set(o)) } }, "importRetire", "retired", o),
  }
  // Each stage is completed in one write, which also decides the expiry of an overdue import, so that
  // it is never mail.
  action importComplete(id: int): bool = {
    val b = imports.bucket
    val known = b.records.keys().contains(id)
    val overdue = known and {
      val r = b.records.get(id)
      r.decision == "" and dueOf(imports, id, r.anchor) >= 2
    }
    all {
      toComplete(imports).contains(id),
      imported({ ...imports, bucket: {
        ...b,
        records: if (known) b.records.setBy(id, r => { ...r, staged: 0, decision: if (overdue) "expired" else r.decision, owed: r.owed or overdue }) else b.records,
        groups: if (b.groups.keys().contains(id)) b.groups.setBy(id, g => { ...g, staged: 0 }) else b.groups,
      } }, "importComplete", if (overdue) "expired" else "completed", id),
    }
  }
  // The pending import clears last. A move is over then, a prior import gives way to the recovery's
  // own, and a recovery goes on with the ordinary steps.
  action importFinish: bool = all {
    markedImport(imports),
    toRetire(imports) == Set(),
    toComplete(imports) == Set(),
    imported({
      ...imports,
      bucket: { ...imports.bucket, pending: 0 },
      next: if (imports.job.prior) imports.next + 1 else imports.next,
      job: if (imports.job.prior) { ...NO_IMPORT_RUN, kind: "recovery", id: imports.next } else if (imports.job.kind == "move") NO_IMPORT_RUN else imports.job,
    }, "importFinish", "finished", 0),
  }

  // A recovery rebuilds the record of a copy that no record names, with the decision that a stored
  // notice tells, and gives an undecided record that decision.
  action importAdopt(id: int): bool = {
    val c = imports.copies.get(id)
    val decision = if (imports.notices.keys().contains(id)) imports.notices.get(id).kind else ""
    all {
      toAdopt(imports).contains(id),
      imported({ ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.put(id, { message: c.message, anchor: c.anchor, staged: 0, debt: false, decision: decision, owed: false }) } }, "importAdopt", "rebuilt", id),
    }
  }
  action importIdentify(id: int): bool = all {
    toIdentify(imports).contains(id),
    imported({ ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.setBy(id, r => { ...r, decision: imports.notices.get(id).kind }) } }, "importIdentify", "identified", id),
  }
  action importServe: bool = all {
    importOver(imports),
    toAdopt(imports) == Set(),
    toIdentify(imports) == Set(),
    imported({ ...imports, job: NO_IMPORT_RUN, bucket: { ...imports.bucket, watermark: max2(imports.bucket.watermark, maxOf(lackedPredecessors(imports))) } }, "importServe", "serving", 0),
  }

  // The report of each stage whose past nobody can tell is owed in its record. A stage that is known
  // to be of an aborted move ends in silence.
  action importOwe(id: int): bool = {
    val c = imports.copies.get(id)
    val records = imports.bucket.records
    all {
      toOwe(imports).contains(id),
      imported({ ...imports, bucket: { ...imports.bucket, records:
        if (records.keys().contains(id)) records.setBy(id, r => { ...r, debt: true })
        else records.put(id, { message: c.message, anchor: c.anchor, staged: imports.job.id, debt: true, decision: "", owed: false })
      } }, "importOwe", "owed", id),
    }
  }
  action importUnguard: bool = all {
    imports.bucket.lease == "guard",
    imports.job.lanes,
    not(leaseProved(imports)),
    toOwe(imports) == Set(),
    imported({ ...imports, bucket: { ...imports.bucket, lease: "absent" } }, "importUnguard", "released", 0),
  }
  // The recovery's own fence with no lease shows that it decided for none.
  action importResume: bool = all {
    imports.job.kind == "recovery",
    imports.bucket.lease == "absent",
    fencedTurn(imports, "fence", imports.job.id) > 0,
    imported({ ...imports, job: NO_IMPORT_RUN }, "importResume", "no lease", 0),
  }

  // At its original deadline a debt becomes a loss, which no later move revives. Its sender is told,
  // unless the search finds an exact end notice.
  action importLose(id: int): bool = {
    val r = imports.bucket.records.get(id)
    val told = endStored(imports, id)
    all {
      toLose(imports).contains(id),
      imported({ ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.set(id, { ...r, debt: false, staged: 0, decision: "lost", owed: not(told) }) } }, "importLose", if (told) "ended" else "lost", id),
    }
  }
  action importTell(id: int): bool = {
    val r = imports.bucket.records.get(id)
    val stored = imports.notices.keys().contains(id) and imports.notices.get(id).kind == r.decision
    val told = { ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.set(id, { ...r, owed: false }) } }
    val covered = carriedFrames(imports, id)
    all {
      r.owed,
      not(imports.full),
      imported(if (stored) told else { ...withEvent(told, "notice", "canonical", r.message, covered), tail: imports.tail + 1, notices: imports.notices.put(id, { kind: r.decision, of: covered, seq: imports.tail + 1 }) },
        "importTell", if (stored) "found" else "stored", id),
    }
  }

  // Canonical mail reaches the holder, who settles or refuses it, or passes its deadline.
  action importDeliver(id: int): bool = all {
    undecidedMail(imports).contains(id),
    dueOf(imports, id, imports.copies.get(id).anchor) < 2,
    imported(withEvent(imports, "data", "canonical", imports.copies.get(id).message, carriedFrames(imports, id)), "importDeliver", "data", id),
  }
  action importDecide(id: int, decision: str): bool = all {
    undecidedMail(imports).contains(id),
    (decision == "expired") == (dueOf(imports, id, imports.copies.get(id).anchor) >= 2),
    decision != "handled" or imports.events.indices().exists(i => imports.events[i].kind == "data" and imports.events[i].message == imports.copies.get(id).message),
    imported({ ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.setBy(id, r => { ...r, decision: decision, owed: decision != "handled" }) } }, "importDecide", decision, id),
  }
  action importSweep(id: int): bool = {
    val r = imports.bucket.records.get(id)
    all {
      servingRole(imports),
      imports.copies.keys().contains(id),
      r.decision != "",
      not(r.owed),
      imported({ ...imports, copies: dropKeys(imports.copies, Set(id)), bucket: { ...imports.bucket, watermark: max2(imports.bucket.watermark, imports.copies.get(id).seq) } }, "importSweep", "swept", id),
    }
  }

  // An old-path writer reads F(R), then the lease, and asks for a turn. A mark, a live turn, a guard, a
  // preparation or an Active lease refuses it.
  action importOldRead: bool = {
    val last = lastTurn(imports)
    val admitted = imports.bucket.lease == "absent" and last.kind != "commit" and not(last.kind == "turn" and imports.live)
    imported({ ...imports, writer: { ...imports.writer, read: if (admitted) last.seq else -1 } }, "importOldRead", if (admitted) "admitted" else "refused", 0)
  }
  // Its turn lands only where F(R) still ends at the message that it read.
  action importOldTurn: bool = {
    val lands = lastTurn(imports).seq == imports.writer.read
    all {
      imports.writer.read >= 0,
      not(imports.full),
      imported(if (lands) { ...withTurn(imports, { kind: "turn", id: 0, of: 0, seq: 0 }), live: true, writer: { read: -1, turn: imports.tail + 1 } }
        else { ...imports, writer: { ...imports.writer, read: -1 } }, "importOldTurn", if (lands) "stored" else "refused", 0),
    }
  }
  // A release names its own turn and depends on it, so none follows a fence or a mark.
  action importOldRelease: bool = all {
    imports.writer.turn > 0,
    imported(if (turnHeld(imports)) { ...withTurn(imports, { kind: "release", id: 0, of: imports.writer.turn, seq: 0 }), live: false, writer: NO_OLD_WRITER }
      else { ...imports, writer: { ...imports.writer, turn: 0 } }, "importOldRelease", if (turnHeld(imports)) "stored" else "refused", 0),
  }
  // Under its turn the writer keeps new mail, forwards a kept frame to the holder inside the keep
  // window, or stores the exact end notice of a kept frame past it.
  action importOldKeep: bool = {
    val m = maxOf(imports.frames.keys().map(o => imports.frames.get(o).message)) + 1
    all {
      imports.writer.turn > 0,
      m <= MAX_MESSAGE,
      imported(if (turnHeld(imports)) { ...imports, tail: imports.tail + 1, frames: imports.frames.put(imports.tail + 1, keptFrame(m, 0)) } else imports,
        "importOldKeep", if (turnHeld(imports)) "stored" else "refused", m),
    }
  }
  action importOldForward(o: int): bool = {
    val f = imports.frames.get(o)
    all {
      turnHeld(imports),
      f.lane == "kept",
      f.age == 0,
      eligibleFrame(imports, o),
      not(imports.stopped.contains(o)),
      imported({ ...imports, tail: imports.tail + 1, frames: imports.frames.put(imports.tail + 1, { ...forwardFrame(f.message, 1, 0), key: f.key }) }, "importOldForward", "stored", o),
    }
  }
  action importOldEnd(o: int): bool = {
    val f = imports.frames.get(o)
    all {
      turnHeld(imports),
      f.lane == "kept",
      f.age >= 1,
      eligibleFrame(imports, o),
      not(imports.stopped.contains(o)),
      imported({ ...withEvent(imports, "notice", "old", f.message, Set(o)), tail: imports.tail + 1, ends: imports.ends.put(o, imports.tail + 1) }, "importOldEnd", "stored", o),
    }
  }
  // A session reads a forward on its agent subject, which takes no turn, until its transport stops or
  // the frame is 72 hours old. The read is no acknowledgement that a scan can see.
  action importOldDeliver(o: int): bool = {
    val f = imports.frames.get(o)
    all {
      f.lane == "forward",
      f.age < 2,
      eligibleFrame(imports, o),
      not(imports.stopped.contains(o)),
      imported(withEvent(imports, "data", "old", f.message, Set(o)), "importOldDeliver", "data", o),
    }
  }

  // The next deadline of one frame or of one copy passes, once everything stored before it passed the
  // same one.
  action importAge(o: int): bool = {
    val age = imports.frames.get(o).age
    all {
      age < 3,
      imports.frames.keys().forall(q => q >= o or imports.frames.get(q).age > age),
      imports.copies.keys().forall(id => imports.copies.get(id).at >= o or imports.copies.get(id).stored > age),
      imported({ ...imports, frames: imports.frames.setBy(o, f => { ...f, age: age + 1 }) }, "importAge", "aged", o),
    }
  }
  action importAgeCopy(id: int): bool = {
    val c = imports.copies.get(id)
    all {
      c.stored < 3,
      imports.frames.keys().forall(q => q > c.at or imports.frames.get(q).age > c.stored),
      imports.copies.keys().forall(q => imports.copies.get(q).seq >= c.seq or imports.copies.get(q).stored > c.stored),
      imported({ ...imports, copies: imports.copies.setBy(id, x => { ...x, stored: x.stored + 1 }) }, "importAgeCopy", "aged", id),
    }
  }
  // The deadline of a live turn or of a move passes.
  action importLapse: bool = {
    val moves = imports.job.kind == "move" and not(imports.job.expired)
    all {
      imports.live or moves,
      imported({ ...imports, live: false, job: { ...imports.job, expired: imports.job.kind == "move" } }, "importLapse", if (moves) "move" else "turn", 0),
    }
  }
  // The stream drops a frame at 72 hours. A role with no lease has today's old path, which ends a
  // forward that nobody read then and there. The model drops another frame only where something else
  // accounts for it: one that ages out before any complete scan is an open limit of the spec.
  action importDrop(o: int): bool = {
    val f = imports.frames.get(o)
    val dropped = { ...imports, frames: imports.frames.setBy(o, x => { ...x, present: false }) }
    val ended = f.lane == "forward" and servedFrame(imports, o) and imports.job.kind != "recovery"
    all {
      f.present,
      f.age >= 2,
      genuineFrame(imports, o),
      ended or accountedFrame(dropped, o),
      imported(if (ended) withEvent(dropped, "aged", "old", f.message, Set(o)) else dropped, "importDrop", if (ended) "ended" else "dropped", o),
    }
  }
  // A commit mark is dropped at 72 hours like any message of F(R).
  action importDropMark: bool = all {
    imports.job.kind == "",
    lastTurn(imports).kind == "commit",
    imports.copies.keys().exists(id => imports.copies.get(id).stored >= 2),
    imported({ ...imports, log: [] }, "importDropMark", "dropped", 0),
  }
  // The process that runs the move or the recovery crashes and starts again under the same activation.
  // A mark attempt that it sent can still land, or is lost with it.
  action importCrash(sent: bool): bool = all {
    imports.job.fence > 0 or (not(sent) and imports.mark.id > 0),
    imported({
      ...imports,
      job: { ...imports.job, fence: 0, log: false, lanes: false, seen: Set(), eligible: Set() },
      mark: if (sent) imports.mark else NO_MARK_ATTEMPT,
    }, "importCrash", if (sent) "sent" else "lost", 0),
  }
  // An abort past the deadline deletes the preparation. It keeps the stages for the next move.
  action importAbort: bool = all {
    imports.bucket.lease == "prepared",
    imports.job.expired,
    imported({ ...imports, bucket: { ...imports.bucket, lease: "absent" }, job: NO_IMPORT_RUN }, "importAbort", "aborted", 0),
  }
  action importFill(full: bool): bool = all {
    imports.full != full,
    imported({ ...imports, full: full }, "importFill", if (full) "full" else "free", 0),
  }

  action importSnapshot: bool = all {
    imports.bucket != NO_IMPORT_STORE,
    imported({ ...imports, snapshot: imports.bucket, held: true }, "importSnapshot", "copied", 0),
  }
  // The lease bucket is lost, or comes back from its older copy, whose unfinished Activating the
  // recovery drops. The old path's writer and a mark attempt outlive it.
  action importLoseBucket: bool = all {
    imports.losses < 2,
    imports.bucket != NO_IMPORT_STORE,
    imported(afterLoss({ ...imports, bucket: NO_IMPORT_STORE }), "importLoseBucket", "lost", 0),
  }
  action importRestoreBucket: bool = all {
    imports.losses < 2,
    imports.held,
    imported(afterLoss({ ...imports, bucket: if (imports.snapshot.lease == "active") imports.snapshot else { ...imports.snapshot, lease: "absent" } }), "importRestoreBucket", "restored", 0),
  }
  // The notification stream comes back without what it stored after sequence t, under a new identity.
  // Its recovery ends every older writer and attempt, and an unfinished Activating with them.
  action importLoseStream(t: int): bool = {
    val s = imports
    all {
      s.losses < 2,
      t < s.tail,
      imported(afterLoss({
        ...s,
        frames: s.frames.keys().mapBy(o => { ...s.frames.get(o), present: s.frames.get(o).present and o <= t }),
        ends: dropKeys(s.ends, s.ends.keys().filter(o => s.ends.get(o) > t)),
        notices: dropKeys(s.notices, s.notices.keys().filter(id => s.notices.get(id).seq > t)),
        log: s.log.select(turn => turn.seq <= t),
        history: s.history + 1,
        full: false,
        live: false,
        bucket: if (s.bucket.lease == "active") s.bucket else { ...s.bucket, lease: "absent" },
        mark: NO_MARK_ATTEMPT,
        writer: NO_OLD_WRITER,
      }), "importLoseStream", "lost", t),
    }
  }

  // The state of the other modules while a role is imported: no lease and today's claims.
  pure def importNow(s: ImportState): Now = {
    val n = servingNow(ABSENT_LEASE, EMPTY_MAILBOX, Map(), 0)
    { ...n, world: { ...n.world, listener: "open" }, ledger: { ...n.ledger, pairs: [] }, imports: s }
  }

  // No message disappears without its required report: a store or a path answers for every frame that
  // reached neither its holder nor its end, and for mail that no import made. A forward that nobody
  // reads while the role has no lease ends by today's rules. A frame that no store names after a loss
  // of acknowledged writes is that loss's.
  pure def allAccounted(s: ImportState): bool = all {
    s.frames.keys().forall(o => not(genuineFrame(s, o)) or accountedFrame(s, o)),
    s.copies.keys().forall(id => {
      val c = s.copies.get(id)
      c.anchor > 0 or answeredFor(s, c.message) or s.events.indices().exists(i => s.events[i].message == c.message)
    }),
  }
  // No message is delivered after its end notice, or ended a second time. An original that was only
  // read on the old path may be delivered again, since no notice ended it, and so may a message whose
  // copy and record are both lost, while they are: withoutLostNotices drops the notice there.
  pure def endIsFinal(s: ImportState): bool = s.events.indices().forall(i => {
    val e = s.events[i]
    not(Set("data", "notice").contains(e.kind)) or not(e.of.subseteq(e.told))
  })
  // No second delivery is created while a canonical copy or an effective record of the message
  // survives: an Active lease has one publication for each message. A message that was only read on
  // the old path, or whose copy and record are both lost, has none and may get one.
  pure def onePublication(s: ImportState): bool = s.bucket.lease == "active" implies s.frames.keys().forall(o =>
    targetsOf(s, s.frames.get(o).message).filter(id => s.copies.keys().contains(id) or effectiveRecord(s, id)).size() <= 1)
  // A recovery gives a lease only to a role that had one, or whose imported copy is the only one left
  // of its message.
  pure def leaseHadProof(s: ImportState): bool = s.events.indices().forall(i => {
    val e = s.events[i]
    e.kind != "lease" or e.path == "move" or e.granted or e.of != Set()
  })

  action importRunStep = any {
    any { importPrepare, importGuard, importFence, importReadLog(true), importReadLanes(true), importDisposeKeys, importCommit, importRestage },
    any { importSeekMark, importMark, importFinish, importServe, importUnguard, importResume },
    nondet m = toCopy(imports).oneOf()
    importStoreCopy(m),
    nondet m = toStage(imports).oneOf()
    importStage(m),
    nondet id = toDispose(imports).oneOf()
    importDisposeCopy(id),
    nondet o = toRetire(imports).oneOf()
    importRetire(o),
    nondet id = toComplete(imports).oneOf()
    importComplete(id),
    nondet id = toAdopt(imports).oneOf()
    importAdopt(id),
    nondet id = toIdentify(imports).oneOf()
    importIdentify(id),
    nondet id = toOwe(imports).oneOf()
    importOwe(id),
  }
  action importOldStep = any {
    all { imports.writer == NO_OLD_WRITER, outcome.name != "importOldRead", importOldRead },
    any { importOldTurn, importOldRelease, importOldKeep },
    nondet o = imports.frames.keys().oneOf()
    any { importOldForward(o), importOldEnd(o), importOldDeliver(o) },
  }
  action importMailStep = any {
    nondet id = toLose(imports).oneOf()
    importLose(id),
    nondet id = imports.bucket.records.keys().filter(id => imports.bucket.records.get(id).owed).oneOf()
    importTell(id),
    nondet id = undecidedMail(imports).oneOf()
    any { importDeliver(id), importDecide(id, "handled"), importDecide(id, "refused"), importDecide(id, "expired") },
    nondet id = imports.copies.keys().intersect(imports.bucket.records.keys()).oneOf()
    importSweep(id),
  }
  action importLossStep = any {
    any { importLapse, importCrash(true), importCrash(false), importAbort, importSnapshot, importDropMark },
    any { importLoseBucket, importRestoreBucket, importReadLog(false), importReadLanes(false) },
    any { importFill(not(imports.full)), importLoseStream(maxOf(imports.frames.keys()) - 1) },
    nondet t = 0.to(imports.tail).oneOf()
    importLoseStream(t),
    nondet o = imports.frames.keys().oneOf()
    any { importAge(o), importDrop(o) },
    nondet id = imports.copies.keys().oneOf()
    importAgeCopy(id),
  }
  // The run's own steps come most often, so that a trace reaches the end of an import.
  action importStep = any { importRunStep, importRunStep, importRunStep, importRunStep, importOldStep, importOldStep, importMailStep, importLossStep }
}
