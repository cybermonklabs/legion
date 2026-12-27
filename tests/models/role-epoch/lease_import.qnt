// The import of a role's mail from the old lanes, by a move or by a recovery that finds the role's
// lease, its import records or the newest part of the notification stream lost. A move prepares the
// role; a recovery pins the generation's moving stamp before all reads, carries that pin on every
// lease-bucket batch, finishes any pending import under that import's own activation id without
// restaging, stores its own fence on F(R), reads F(R) and the lanes whole, stages each eligible
// original, disposes what it does not take, commits, marks the commit on F(R), retires originals,
// completes the import, and writes the serving stamp only once every role is ready under the same
// pin. Up to two helpers of one recovery and the old path's writer run beside each other throughout.
module lease_import {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_import_state.* from "./lease_import_state"

  var imports: ImportState

  // The highest old-path message id and canonical mail sequence, which keep the state space finite.
  pure val MAX_MESSAGE = 3
  pure val MAX_MAIL = 6
  pure def framesOf(frames: List[ImportFrame]): ImportState =
    { ...NO_IMPORTS, frames: frames.indices().map(i => i + 1).mapBy(o => frames[o - 1]), tail: frames.length() }
  pure val ONE_KEPT: ImportState = framesOf([keptFrame(1, 0)])
  pure val TWO_KEPT: ImportState = framesOf([keptFrame(1, 0), keptFrame(2, 0)])
  // Mail that no import made, beside one kept message, while the role is served.
  pure val CANONICAL_MAIL: ImportState = {
    ...ONE_KEPT,
    copies: Map(9 -> { publication: 9, activation: 0, generation: 1, message: 9, anchor: 0, stored: 0, at: 0, history: 1, seq: 1, after: 0 }),
    mail: 1,
    takenIds: Set(900),
    granted: true,
    bucket: { ...NO_IMPORT_STORE, lease: "active", complete: 1, completeStream: 1, indexed: Set(1), records: Map(9 -> { message: 9, anchor: 0, seq: 1, staged: 0, debt: false, decision: "", owed: false }) },
  }

  pure def dropKeys(m, gone) = m.keys().exclude(gone).mapBy(k => m.get(k))
  pure def least(s: Set[int]): int = s.fold(0, (low, e) => if (low == 0 or e < low) e else low)

  pure def lastTurn(s: ImportState): Turn =
    if (s.log.length() == 0) { kind: "", id: 0, of: 0, seq: 0 } else s.log[s.log.length() - 1]
  // The sequence of activation id's message of kind on F(R), or 0.
  pure def fencedTurn(s: ImportState, kind: str, id: int): int =
    maxOf(s.log.indices().filter(i => s.log[i].kind == kind and s.log[i].id == id).map(i => s.log[i].seq))
  pure def withTurn(s: ImportState, turn: Turn): ImportState = { ...s, log: s.log.append({ ...turn, seq: s.tail + 1 }), tail: s.tail + 1 }

  // Every lease-bucket write of a recovery carries the helper's pin on the generation's moving stamp,
  // and moves only that helper's pin when acknowledged.
  pure def pinHolds(s: ImportState): bool =
    s.job.kind != "recovery" or (s.stamp.state == "moving" and s.job.pinRev == s.stamp.rev)
  pure def bumpPin(s: ImportState): ImportState =
    if (s.job.kind == "recovery") {
      ...s,
      stamp: { ...s.stamp, rev: s.stamp.rev + 1 },
      job: { ...s.job, pinRev: s.stamp.rev + 1 },
    } else s

  // Whether this recovery can have lost a record, decided once at its start. A bucket that is lost
  // while the generation moves makes it true again, never false.
  pure def canHaveLost(s: ImportState): bool = s.lossy
  // A recovery that starts in s lost no record only where the generation before it completed, the
  // lease bucket is still the one that its complete key names, and the mailbox has a new identity
  // with its recovery record.
  pure def recoveryMayHaveLost(s: ImportState, mailbox: int, recorded: bool): bool = any {
    s.bucket.complete != s.generation,
    s.bucket.completeStream != s.leaseStream,
    mailbox == s.mailStream,
    not(recorded),
  }
  pure def foreignImport(s: ImportState): bool =
    s.bucket.lease == "active" and s.bucket.pending > 0 and s.bucket.recovery != s.generation
  pure def recoveryRun(s: ImportState, id: int, revision: int): ImportRun = {
    ...NO_IMPORT_RUN, kind: "recovery", id: id, prior: foreignImport(s),
    pinTaken: revision, pinRev: revision,
  }

  // An index key of this generation above the helper's mailbox read shows an old mailbox read.
  pure def readBehind(s: ImportState): bool =
    s.job.mailRead >= 0 and s.bucket.indexed.exists(seq => seq > s.job.mailRead)

  // The deadlines that publication id passed: its anchor's, and for mail that no import made its own.
  pure def dueOf(s: ImportState, id: int, anchor: int): int =
    if (anchor > 0) s.frames.get(anchor).age else {
      val k = namedCopy(s, id)
      if (k != 0) s.copies.get(k).stored else 0
    }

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

  // The activation whose pending import this run is currently completing: a recovery finishing an
  // earlier pending import keeps that import's own activation id rather than restaging it.
  pure def activeImport(s: ImportState): int = if (s.job.prior) s.bucket.pending else s.job.id

  // The staged values of activation id have effect: the Active lease's pending import names it.
  pure def commitsStage(s: ImportState, id: int): bool = id > 0 and s.bucket.lease == "active" and s.bucket.pending == id
  pure def effectiveRecord(s: ImportState, id: int): bool = s.bucket.records.keys().contains(id) and {
    val r = s.bucket.records.get(id)
    r.decision != "" or (not(r.debt) and (r.staged == 0 or commitsStage(s, r.staged)))
  }
  pure def copiesOf(s: ImportState, publication: int): Set[int] =
    s.copies.keys().filter(k => s.copies.get(k).publication == publication)
  pure def namedCopy(s: ImportState, publication: int): int =
    if (s.bucket.records.keys().contains(publication)) {
      val seq = s.bucket.records.get(publication).seq
      least(copiesOf(s, publication).filter(k => s.copies.get(k).seq == seq))
    } else 0
  pure def sameMessage(s: ImportState, a: int, b: int): bool =
    s.copies.get(a).message == s.copies.get(b).message
  pure def unsettledCopy(s: ImportState, k: int): bool = {
    val seq = s.copies.get(k).seq
    s.bucket.pendingCopy == seq or
      (seq > s.bucket.handled and seq > s.bucket.expired and not(s.bucket.descriptor.contains(seq)))
  }
  // Message identity abstracts publication id, stated sender and original event, not the digest of
  // either transport's distinct origin subject.
  pure def authoritativeMessage(s: ImportState, k: int): bool =
    s.copies.keys().exists(q => q != k and sameMessage(s, k, q) and s.copies.get(q).anchor == 0)
      or s.bucket.records.keys().exists(p => s.bucket.records.get(p).message == s.copies.get(k).message and effectiveRecord(s, p))
  pure def reusableOriginalCopy(s: ImportState, k: int): bool = {
    val c = s.copies.get(k)
    c.activation == s.job.id or
      (s.bucket.records.keys().contains(c.publication) and s.bucket.records.get(c.publication).staged > 0
        and s.bucket.records.get(c.publication).seq == c.seq)
  }
  // Planning and orphan rebuild use the same choice. A live original permits only this activation's
  // copy or a staged record's exact target. Without an original, a lossy recovery may recover only
  // the highest unclaimed, unsettled copy that no canonical copy or effective record supersedes.
  pure def chooseCopy(s: ImportState, publication: int): int = {
    val named = namedCopy(s, publication)
    val candidates = copiesOf(s, publication).filter(k => {
      val c = s.copies.get(k)
      val original = s.job.eligible.exists(o => s.frames.get(o).message == c.message)
      unsettledCopy(s, k) and not(s.bucket.claimed.contains(c.seq)) and (
        if (c.anchor == 0) true
        else if (original) reusableOriginalCopy(s, k)
        else canHaveLost(s) and s.job.lanes and not(authoritativeMessage(s, k))
      )
    })
    if (effectiveRecord(s, publication)) named
    else candidates.fold(0, (best, k) =>
      if (best == 0 or s.copies.get(k).seq > s.copies.get(best).seq) k else best)
  }
  pure def liveTarget(s: ImportState, publication: int): bool = {
    val k = chooseCopy(s, publication)
    k != 0 and unsettledCopy(s, k)
  }
  pure def targetCopy(s: ImportState, publication: int): ImportCopy =
    s.copies.get(chooseCopy(s, publication))

  pure def targetsOf(s: ImportState, m: int): Set[int] =
    s.bucket.records.keys().filter(id => s.bucket.records.get(id).message == m)
      .union(s.copies.keys().filter(k => s.copies.get(k).message == m).map(k => s.copies.get(k).publication))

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
    val used = s.bucket.records.keys().union(s.copies.keys().map(k => s.copies.get(k).publication)).contains(key)
    val earlier = scannedMessages(s).exists(n => n != m and targetsOf(s, n) == Set() and s.frames.get(firstOriginal(s, n)).key == key and firstOriginal(s, n) < first)
    if (targetsOf(s, m) != Set()) least(targetsOf(s, m)) else if (used or earlier) 100 + first else key
  }
  pure def takenTarget(s: ImportState, id: int): bool = scannedMessages(s).exists(m => importID(s, m) == id)

  pure def importMade(s: ImportState): bool =
    if (s.job.kind == "recovery")
      (commitsStage(s, s.job.id) and s.bucket.recovery == s.generation) or s.bucket.completed == s.generation
    else commitsStage(s, s.job.id) or fencedTurn(s, "commit", s.job.id) > 0
  // Staged by an activation that neither is the run's nor was committed: the lease's pending import
  // does not name it, and the run read no mark of it on F(R).
  pure def markedStage(s: ImportState, staged: int): bool = staged > 0 and s.job.log and fencedTurn(s, "commit", staged) > 0
  pure def abortedStage(s: ImportState, staged: int): bool =
    staged > 0 and staged != s.job.id and not(commitsStage(s, staged)) and not(markedStage(s, staged))

  // Nobody can tell whether the stage of copy id was committed: its mark can have aged out or been
  // lost with the newest part of the stream, or no recovery record vouches for the stream.
  pure def unknownPast(s: ImportState, publication: int): bool = copiesOf(s, publication).exists(k => {
    val c = s.copies.get(k)
    c.stored >= 2 or c.history != s.history or not(s.vouched)
  })
  pure def reconciling(s: ImportState): bool =
    s.job.kind == "recovery" and s.job.lanes and s.bucket.lease != "absent" and not(importMade(s))
  pure def uncertainStageNeedsReport(s: ImportState, id: int): bool = unknownPast(s, id)
  pure def anotherPathAnswers(s: ImportState, publication: int): bool = {
    val r = s.bucket.records.get(publication)
    s.frames.keys().exists(o => s.frames.get(o).message == r.message and eligibleFrame(s, o) and not(s.stopped.contains(o)))
      or s.bucket.records.keys().exists(p => p != publication and s.bucket.records.get(p).message == r.message and effectiveRecord(s, p))
      or s.copies.keys().exists(k => s.copies.get(k).message == r.message and s.copies.get(k).seq != r.seq
        and chooseCopy(s, s.copies.get(k).publication) == k)
  }
  pure def toOwe(s: ImportState): Set[int] = if (reconciling(s))
    s.copies.keys().filter(k => s.copies.get(k).anchor > 0).map(k => s.copies.get(k).publication).filter(id =>
      uncertainStageNeedsReport(s, id) and (
        if (s.bucket.records.keys().contains(id)) {
          val r = s.bucket.records.get(id)
          abortedStage(s, r.staged) and not(r.debt) and r.decision == ""
        } else not(leaseProved(s))
      )
    )
  else Set()

  // The run may import: its scan is complete, its import is not committed yet, and a recovery has
  // proof of a lease and settled what the stages of earlier activations are.
  pure def mayImport(s: ImportState): bool = all {
    s.job.lanes,
    not(s.job.prior),
    not(importMade(s)),
    toOwe(s) == Set(),
    s.job.kind == "move" or (canHaveLost(s) and leaseProved(s)),
  }
  pure def planImports(s: ImportState): int -> ImportPlan =
    scannedMessages(s).mapBy(m => {
      val id = importID(s, m)
      { publication: id, target: chooseCopy(s, id) }
    })
  pure def plannedCopy(s: ImportState, m: int): int =
    if (s.job.plans.keys().contains(m)) s.job.plans.get(m).target else 0
  pure def toCopy(s: ImportState): Set[int] =
    if (mayImport(s) and s.job.planned) scannedMessages(s).filter(m => {
      val id = importID(s, m)
      plannedCopy(s, m) == 0 and not(effectiveRecord(s, id))
    }) else Set()
  pure def lastMail(s: ImportState): int = maxOf(s.copies.keys().map(k => s.copies.get(k).seq))
  pure def toStage(s: ImportState): Set[int] = if (mayImport(s) and s.job.planned) scannedMessages(s).filter(m => {
    val id = importID(s, m)
    val lost = s.bucket.records.keys().contains(id) and s.bucket.records.get(id).decision == "lost"
    val found = s.job.seen.filter(o => s.frames.get(o).message == m)
    val staged = s.bucket.groups.keys().contains(id) and s.bucket.groups.get(id).staged == s.job.id and found.subseteq(s.bucket.groups.get(id).of)
    val joined = effectiveRecord(s, id) and s.bucket.groups.keys().contains(id) and s.bucket.groups.get(id).staged == 0 and found.subseteq(s.bucket.groups.get(id).of)
    not(lost or staged or joined) and (plannedCopy(s, m) != 0 or effectiveRecord(s, id))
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
  // stage or was already passed below the handled bound: a missing record alone never removes it.
  pure def toDispose(s: ImportState): Set[int] = if (mayImport(s)) s.copies.keys().filter(k => {
    val c = s.copies.get(k)
    val target = s.job.plans.keys().exists(m => s.job.plans.get(m).target == k)
    val ownStage = s.bucket.records.keys().contains(c.publication) and s.bucket.records.get(c.publication).staged == s.job.id and s.bucket.records.get(c.publication).seq == c.seq
    val keptEffective = effectiveRecord(s, c.publication) and namedCopy(s, c.publication) == k
    not(target) and not(ownStage) and not(keptEffective) and (
      s.bucket.claimed.contains(c.seq) or (
        if (s.bucket.records.keys().contains(c.publication) and s.bucket.records.get(c.publication).seq == c.seq) {
          val r = s.bucket.records.get(c.publication)
          r.decision == "" and (r.debt or abortedStage(s, r.staged))
        } else c.anchor > 0 and (not(leaseProved(s)) or endedStage(s, k))
      )
    )
  }) else Set()
  // Their records and groups. A debt and a decision outlive the stage.
  pure def groupHasDebt(s: ImportState, id: int): bool =
    s.bucket.records.keys().contains(id) and s.bucket.records.get(id).debt and s.bucket.records.get(id).decision == ""
  pure def deadRecords(s: ImportState): Set[int] = s.bucket.records.keys().filter(id => {
    val r = s.bucket.records.get(id)
    abortedStage(s, r.staged) and not(takenTarget(s, id)) and not(r.debt) and r.decision == ""
  })
  pure def deadGroups(s: ImportState): Set[int] =
    s.bucket.groups.keys().filter(id => abortedStage(s, s.bucket.groups.get(id).staged) and not(takenTarget(s, id)) and not(groupHasDebt(s, id)))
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
    val attempts = group.union(if (s.bucket.records.keys().contains(id)) Set(s.bucket.records.get(id).anchor) else Set())
    val kept = attempts.filter(o => s.frames.keys().contains(o) and s.frames.get(o).lane == "kept")
    s.notices.keys().contains(id) or (kept != Set() and kept.forall(o => s.ends.keys().contains(o)))
  }

  // The committed import that this run is finishing is marked, so its originals may be retired and
  // its stages completed.
  pure def markedImport(s: ImportState): bool = commitsStage(s, activeImport(s)) and fencedTurn(s, "commit", activeImport(s)) > 0
  pure def pendingGroups(s: ImportState): Set[int] = s.bucket.groups.keys().filter(id => commitsStage(s, s.bucket.groups.get(id).staged))
  pure def activeGroups(s: ImportState): Set[int] = s.bucket.groups.keys().filter(id => s.bucket.groups.get(id).staged == 0 or commitsStage(s, s.bucket.groups.get(id).staged))
  pure def toRetire(s: ImportState): Set[int] =
    if (markedImport(s)) activeGroups(s).map(id => s.bucket.groups.get(id).of).flatten().filter(o => eligibleFrame(s, o) and not(s.bucket.retired.contains(o))) else Set()
  pure def toComplete(s: ImportState): Set[int] = if (markedImport(s) and toRetire(s) == Set())
    pendingGroups(s).union(s.bucket.records.keys().filter(id => commitsStage(s, s.bucket.records.get(id).staged))) else Set()

  // A recovery's import is over: an ordinary recovery needs no old-lane scan, and a lossy recovery
  // either stored its own mark with nothing pending or found nothing to import on an Active lease.
  pure def importOver(s: ImportState): bool = all {
    s.job.kind == "recovery",
    not(s.job.prior),
    s.bucket.lease == "active",
    s.bucket.pending == 0,
    not(canHaveLost(s)) or s.bucket.completed == s.generation or (mayImport(s) and s.job.planned and scannedMessages(s) == Set() and toDispose(s) == Set() and deadRecords(s) == Set() and deadGroups(s) == Set()),
  }
  // The copies without a record, and the undecided records whose stored notice names their decision.
  // An ordinary recovery lost no acknowledged write, so it creates no record for an uncommitted
  // imported copy (anchor > 0).
  pure def toAdopt(s: ImportState): Set[int] = if (importOver(s))
    s.copies.keys().map(k => s.copies.get(k).publication).exclude(s.bucket.records.keys())
      .filter(p => chooseCopy(s, p) != 0 and (canHaveLost(s) or targetCopy(s, p).anchor == 0))
  else Set()
  pure def toIdentify(s: ImportState): Set[int] =
    if (importOver(s)) s.bucket.records.keys().filter(id => s.bucket.records.get(id).decision == "" and s.notices.keys().contains(id)) else Set()
  // Role 1 is ready under this recovery helper's pin: either its Active lease finished reconciliation
  // or it decided for no lease after its fence.
  pure def roleReadyNow(s: ImportState): bool = any {
    importOver(s) and toAdopt(s) == Set() and toIdentify(s) == Set(),
    s.job.kind == "recovery" and s.bucket.lease == "guard" and s.bucket.recovery == s.generation and s.bucket.decided,
  }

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

  // The role's mail flows: the generation serves, the lease is Active and no import is pending.
  pure def servingRole(s: ImportState): bool =
    s.stamp.state == "serving" and s.bucket.lease == "active" and s.bucket.pending == 0 and s.job.kind != "move"
  pure def explainedCopy(s: ImportState, id: int): bool = {
    val k = namedCopy(s, id)
    val p = if (k != 0) s.copies.get(k).after else 0
    p == 0 or p <= s.bucket.watermark or s.copies.keys().exists(q => s.copies.get(q).seq == p)
  }
  pure def undecidedMail(s: ImportState): Set[int] = if (servingRole(s))
    s.bucket.records.keys().filter(id => effectiveRecord(s, id) and s.bucket.records.get(id).decision == ""
      and namedCopy(s, id) != 0 and explainedCopy(s, id) and unsettledCopy(s, namedCopy(s, id))) else Set()

  // An old-path writer whose turn is the last message of F(R), on which each of its writes depends.
  pure def turnHeld(s: ImportState): bool = s.writer.turn > 0 and lastTurn(s).seq == s.writer.turn and not(s.full)

  // An end notice counts for a message while a store still names the publication: once its copy and
  // its record are both lost, nothing associates them.
  pure def withoutLostNotices(s: ImportState): ImportState =
    { ...s, notices: dropKeys(s.notices, s.notices.keys().filter(id => copiesOf(s, id) == Set() and not(s.bucket.records.keys().contains(id)))) }
  // What a move copies into the next generation: an Active lease, effective records and debts
  // (whose stage clears), never an uncommitted non-debt stage or a disposal claim.
  pure def copiedBucket(b: ImportStore): ImportStore = {
    val active = b.lease == "active"
    val keptRecords = b.records.keys().filter(id => {
      val r = b.records.get(id)
      r.decision != "" or r.debt or (active and (r.staged == 0 or (b.pending > 0 and r.staged == b.pending)))
    })
    val keptGroups = b.groups.keys().filter(id =>
      keptRecords.contains(id) and (
        b.records.get(id).debt
        or (active and (b.groups.get(id).staged == 0 or (b.pending > 0 and b.groups.get(id).staged == b.pending)))
      )
    )
    {
      ...b,
      lease: if (active) "active" else "absent",
      recovery: if (active) b.recovery else 0,
      decided: false,
      records: keptRecords.mapBy(id => {
        val r = b.records.get(id)
        val eff = r.decision != "" or (not(r.debt) and active and (r.staged == 0 or (b.pending > 0 and r.staged == b.pending)))
        if (r.debt and not(eff)) { ...r, staged: 0 } else r
      }),
      groups: keptGroups.mapBy(id => b.groups.get(id)),
      claimed: Set(),
    }
  }
  // The state after a loss, which moves the generation stamp and starts a lossy recovery pinned to it.
  pure def afterLoss(s: ImportState, advance: bool): ImportState = {
    val n = withoutLostNotices(s)
    val rev = n.stamp.rev + 1
    val nextGen = advance or s.stamp.state == "serving"
    val moved = {
      ...n,
      stamp: { state: "moving", rev: rev },
      generation: if (nextGen) s.generation + 1 else s.generation,
      bucket: if (nextGen) copiedBucket(n.bucket) else n.bucket,
      lossy: true,
      losses: n.losses + 1,
      next: n.next + 1,
      other: NO_IMPORT_RUN,
      forfeited: n.forfeited.union(n.frames.keys().filter(o => not(n.frames.get(o).present) and targetsOf(n, n.frames.get(o).message) == Set())),
    }
    { ...moved, job: recoveryRun(moved, n.next, rev) }
  }

  // Frame o reached its holder or its end: the message was delivered once, or its end was told for o,
  // or the old path ended o unread.
  pure def reportedFrame(s: ImportState, o: int): bool = s.events.indices().exists(i => {
    val e = s.events[i]
    e.message == s.frames.get(o).message and (e.kind == "data" or (Set("notice", "aged").contains(e.kind) and e.of.contains(o)))
  })
  // A store still answers for message m: a recovery reads its copy, or its record is owed or live.
  pure def answeredFor(s: ImportState, m: int): bool = targetsOf(s, m).exists(id => any {
    s.job.kind == "recovery" and copiesOf(s, id) != Set() and (canHaveLost(s) or copiesOf(s, id).exists(k => s.copies.get(k).anchor == 0)),
    s.bucket.records.keys().contains(id) and {
      val r = s.bucket.records.get(id)
      r.debt or r.owed or (s.bucket.lease == "active" and effectiveRecord(s, id) and r.decision == "" and liveTarget(s, id) and explainedCopy(s, id))
    },
  })
  // A path still takes frame o: a lossy recovery's scan, until that recovery's own import is
  // committed, or the old path where the role has no lease, o's transport runs and, for a kept frame,
  // F(R) admits a turn.
  pure def servedFrame(s: ImportState, o: int): bool = eligibleFrame(s, o) and any {
    s.job.kind == "recovery" and canHaveLost(s) and (s.job.prior or not(importMade(s))),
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

  action imported(n: ImportState, name: str, result: str, id: int): bool = all {
    imports' = n,
    commit({ ...now, outcome: { ...outcomeOf(name, result, lease), pub: id, generation: imports.job.id } }),
  }

  // A mover prepares the role: Activating under a new activation, whose deadline ends the move.
  action importPrepare: bool = all {
    imports.stamp.state == "serving",
    imports.job.kind == "",
    imports.bucket.lease == "absent",
    imported({ ...imports, next: imports.next + 1, bucket: { ...imports.bucket, lease: "prepared" }, job: { ...NO_IMPORT_RUN, kind: "move", id: imports.next } }, "importPrepare", "prepared", 0),
  }

  action importStartRecovery(mailbox: int, recorded: bool): bool = {
    val rev = imports.stamp.rev + 1
    all {
      imports.job.kind != "move",
      imports.bucket.lease == "active",
      imports.bucket.pending == 0,
      imported({
        ...imports,
        stamp: { state: "moving", rev: rev },
        lossy: recoveryMayHaveLost(imports, mailbox, recorded),
        mailStream: mailbox,
        generation: imports.generation + 1,
        next: imports.next + 1,
        job: recoveryRun({ ...imports, generation: imports.generation + 1 }, imports.next, rev),
        other: NO_IMPORT_RUN,
      }, "importStartOrdinaryRecovery", "moving", 0),
    }
  }
  action importStartOrdinaryRecovery: bool = importStartRecovery(imports.mailStream + 1, true)
  action importStartUnprovedRecovery: bool = importStartRecovery(imports.mailStream, false)

  // A second helper joins the same recovery under the same activation id, pinned to the current moving
  // stamp.
  action importSpawnHelper: bool = all {
    imports.stamp.state == "moving",
    imports.job.kind == "recovery",
    imports.other.kind == "",
    imported({
      ...imports,
      other: recoveryRun(imports, imports.job.id, imports.stamp.rev),
    }, "importSpawnHelper", "spawned", 0),
  }

  // Switch between the two helpers of a recovery.
  action importSwitchHelper: bool = all {
    imports.other.kind == "recovery",
    imported({ ...imports, job: imports.other, other: imports.job }, "importSwitchHelper", "switched", 0),
  }

  // A recovery helper whose pin was broken by another write re-pins at the current moving stamp,
  // discarding its old scan and every role's ready mark.
  action importRepin: bool = all {
    imports.job.kind == "recovery",
    imports.stamp.state == "moving",
    imports.job.pinRev != imports.stamp.rev,
    imported({
      ...imports,
      job: recoveryRun(imports, imports.job.id, imports.stamp.rev),
    }, "importRepin", "pinned", 0),
  }

  // A late helper sees that the generation already serves and stops.
  action importStopLateHelper: bool = all {
    imports.job.kind == "recovery",
    imports.stamp.state == "serving",
    imported({ ...imports, job: NO_IMPORT_RUN }, "importStopLateHelper", "serving", 0),
  }

  // A resumed move sets a fresh moving stamp over a serving one: any paused helper from before still
  // holds an old pin revision.
  action importMoveResume: bool = all {
    imports.stamp.state == "serving",
    imports.job.kind != "move",
    imported({ ...imports, stamp: { state: "moving", rev: imports.stamp.rev + 1 } }, "importMoveResume", "moving", 0),
  }

  // A recovery helper reads the mailbox stream after its key listing, or holds a stale mailbox read
  // from before a later canonical send.
  action importReadMailbox(stale: bool): bool = all {
    imports.job.kind == "recovery",
    pinHolds(imports),
    imported({ ...imports, job: { ...imports.job, mailRead: if (stale and imports.mail > 0) imports.mail - 1 else imports.mail } }, "importReadMailbox", if (stale) "stale" else "read", 0),
  }

  // A recovery checks a canonical record whose copy appears missing to its mailbox read: an index key
  // above mailRead proves the mailbox read is behind (ErrReadBehind) and stores no loss.
  action importDecideLoss(id: int): bool = {
    val r = imports.bucket.records.get(id)
    val behind = readBehind(imports)
    val missing = r.seq > imports.job.mailRead or namedCopy(imports, id) == 0
    all {
      imports.job.kind == "recovery",
      pinHolds(imports),
      imports.job.mailRead >= 0,
      imports.bucket.lease == "active",
      imports.bucket.records.keys().contains(id),
      r.anchor == 0,
      r.decision == "",
      missing,
      if (behind)
        imported(imports, "importDecideLoss", "read_behind", id)
      else
        imported(bumpPin({ ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.setBy(id, x => { ...x, decision: "lost", owed: true }) } }), "importDecideLoss", "lost", id),
    }
  }
  // A recovery that finds no lease reads F(R) and stores its guard, which refuses each old-path turn.
  action importGuard: bool = all {
    imports.job.kind == "recovery",
    pinHolds(imports),
    imports.bucket.lease == "absent",
    imports.bucket.complete < imports.generation,
    imported(bumpPin({ ...imports, bucket: { ...imports.bucket, lease: "guard", recovery: imports.generation, decided: false } }), "importGuard", "guarded", 0),
  }

  // The run stores its own fence, or finds it after a crash. A move's is refused over a commit mark.
  action importFence: bool = {
    val own = fencedTurn(imports, "fence", imports.job.id)
    val refused = imports.job.kind == "move" and lastTurn(imports).kind == "commit"
    all {
      imports.job.kind != "",
      pinHolds(imports),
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
    pinHolds(imports),
    not(imports.job.log),
    not(imports.job.prior),
    not(importMade(imports)),
    imported({ ...imports, job: { ...imports.job, log: complete } }, "importReadLog", if (complete) "read" else "incomplete", 0),
  }

  // The complete scan of the kept lanes, of both agent-subject forms for every session and of the old
  // path's exact end notices. It reads no cursor and no list of earlier imports.
  action importReadLanes(complete: bool): bool = all {
    imports.job.log,
    pinHolds(imports),
    not(imports.job.lanes),
    if (complete) {
      val scanned = { ...imports, job: {
        ...imports.job,
        lanes: true,
        seen: imports.frames.keys().filter(o => imports.frames.get(o).present and genuineFrame(imports, o)),
        eligible: imports.frames.keys().filter(o => eligibleFrame(imports, o)),
      } }
      imported({ ...scanned, job: { ...scanned.job, plans: planImports(scanned), planned: true, predecessor: lastMail(scanned) } },
        "importReadLanes", "read", 0)
    } else imported(imports, "importReadLanes", "incomplete", 0),
  }

  pure def copyMessageID(publication: int, activation: int): int = publication * 100 + activation
  pure def storedCopyMessageID(c: ImportCopy): int = copyMessageID(c.publication, c.activation)

  action importReplan: bool = all {
    imports.job.lanes,
    pinHolds(imports),
    not(imports.job.planned),
    imported({ ...imports, job: { ...imports.job, plans: planImports(imports), planned: true, predecessor: lastMail(imports) } },
      "importReplan", "planned", 0),
  }

  // A publication carries the target and predecessor from one complete planning read. Refusal and
  // duplicate both discard the whole plan, not just its predecessor.
  action importStoreCopy(m: int): bool = {
    val id = imports.job.plans.get(m).publication
    val k = if (imports.copies.keys().contains(id)) 1000 + imports.mail + 1 else id
    val messageID = copyMessageID(id, imports.job.id)
    val duplicate = imports.takenIds.contains(messageID)
    val refused = imports.job.predecessor != lastMail(imports)
    val reset = { ...imports, job: { ...imports.job, planned: false, plans: Map() } }
    all {
      imports.job.planned,
      imports.job.plans.keys().contains(m),
      plannedCopy(imports, m) == 0,
      not(effectiveRecord(imports, id)),
      imports.mail < MAX_MAIL,
      copiesOf(imports, id).size() < 2,
      if (duplicate or refused)
        imported(reset, "importStoreCopy", if (duplicate) "duplicate" else "predecessor_refused", id)
      else imported({
        ...withOriginals(imports, id, m),
        mail: imports.mail + 1,
        takenIds: imports.takenIds.union(Set(messageID)),
        copies: imports.copies.put(k, {
          publication: id, activation: imports.job.id, generation: imports.generation,
          message: m, anchor: anchorOf(imports, m), stored: 0, at: imports.tail, history: imports.history,
          seq: imports.mail + 1, after: imports.job.predecessor,
        }),
        job: { ...imports.job, plans: imports.job.plans.setBy(m, p => { ...p, target: k }), predecessor: imports.mail + 1 },
      }, "importStoreCopy", "stored", id),
    }
  }

  // The staged batch, once the copy is read back: the group with every frame that the scan found, and
  // the record. It keeps a debt, which only the commit clears. Mail that the stores already hold as
  // canonical, a copy without a record under proof of a lease among it, is joined by its group alone.
  action importStage(m: int): bool = {
    val id = importID(imports, m)
    val known = imports.bucket.records.keys().contains(id)
    val joins = effectiveRecord(imports, id)
    val found = imports.job.seen.filter(o => imports.frames.get(o).message == m)
    val keepStage = joins and imports.bucket.groups.keys().contains(id) and imports.bucket.groups.get(id).staged == 0
    val group = { of: found.union(if (imports.bucket.groups.keys().contains(id)) imports.bucket.groups.get(id).of else Set()), staged: if (keepStage) 0 else imports.job.id }
    val k = plannedCopy(imports, m)
    val copySeq = if (k != 0) imports.copies.get(k).seq else 0
    val record = if (known) { ...imports.bucket.records.get(id), seq: copySeq, staged: imports.job.id }
      else { message: m, anchor: imports.copies.get(k).anchor, seq: copySeq, staged: imports.job.id, debt: false, decision: "", owed: false }
    all {
      toStage(imports).contains(m),
      pinHolds(imports),
      imported(bumpPin({ ...withOriginals(imports, id, m), bucket: {
        ...imports.bucket,
        groups: imports.bucket.groups.put(id, group),
        records: if (joins) imports.bucket.records else imports.bucket.records.put(id, record),
        indexed: if (copySeq > 0) imports.bucket.indexed.union(Set(copySeq)) else imports.bucket.indexed,
      } }), "importStage", if (joins) "joined" else "staged", id),
    }
  }

  action importClaimDisposal(k: int): bool = all {
    toDispose(imports).contains(k),
    pinHolds(imports),
    not(imports.bucket.claimed.contains(imports.copies.get(k).seq)),
    imported(bumpPin({
      ...imports, deletes: imports.deletes.union(Set(k)),
      bucket: { ...imports.bucket, claimed: imports.bucket.claimed.union(Set(imports.copies.get(k).seq)) },
    }), "importClaimDisposal", "claimed", k),
  }
  action importDeleteClaimed(k: int): bool = all {
    imports.deletes.contains(k),
    imported({ ...imports, copies: dropKeys(imports.copies, Set(k)), deletes: imports.deletes.exclude(Set(k)) },
      "importDeleteClaimed", "deleted", k),
  }
  action importDisposeCopy(k: int): bool = all {
    toDispose(imports).contains(k),
    pinHolds(imports),
    imported(bumpPin({ ...imports, copies: dropKeys(imports.copies, Set(k)) }), "importDisposeCopy", "deleted", k),
  }
  action importDisposeKeys: bool = {
    val records = deadRecords(imports)
    val groups = deadGroups(imports)
    all {
      mayImport(imports),
      pinHolds(imports),
      toDispose(imports) == Set(),
      records.union(groups) != Set(),
      imported(bumpPin({ ...imports, bucket: { ...imports.bucket, records: dropKeys(imports.bucket.records, records), groups: dropKeys(imports.bucket.groups, groups) } }), "importDisposeKeys", "deleted", 0),
    }
  }

  // The commit makes the lease Active with the import pending, over a complete stage read: every
  // original is staged and no aborted stage is left. The same batch clears the debt of each target
  // that it takes, so the commit and a loss decision have one winner.
  action importCommit: bool = {
    val s = imports
    val ready = all {
      mayImport(s),
      pinHolds(s),
      toCopy(s) == Set(),
      s.job.planned,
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
      imported(bumpPin({
        ...event,
        granted: true,
        bucket: {
          ...s.bucket,
          lease: "active",
          pending: s.job.id,
          recovery: if (s.job.kind == "recovery") s.generation else 0,
          completed: 0,
          decided: false,
          records: s.bucket.records.keys().mapBy(id => {
            val r = s.bucket.records.get(id)
            if (r.staged == s.job.id and r.decision == "") { ...r, debt: false } else r
          }),
          watermark: max2(s.bucket.watermark, maxOf(lackedPredecessors(s))),
        },
        mark: { id: s.job.id, fence: s.job.fence },
      }), "importCommit", "committed", 0),
    }
  }

  // The continuation after a crash — or a recovery finishing a prior pending import under that
  // import's own activation id — looks for the mark and tries it after its own fence.
  action importSeekMark: bool = {
    val target = activeImport(imports)
    val fence = fencedTurn(imports, "fence", imports.job.id)
    all {
      commitsStage(imports, target),
      pinHolds(imports),
      fence > 0,
      fencedTurn(imports, "commit", target) == 0,
      imports.mark != { id: target, fence: fence },
      imported({ ...imports, mark: { id: target, fence: fence } }, "importSeekMark", "missing", target),
    }
  }
  // The attempt lands only while its fence still stands and nothing other than commit marks follows
  // it on F(R). Any turn or newer fence after it means the lease was lost, and nothing is written.
  action importMark: bool = {
    val fencePresent = imports.log.indices().exists(i => imports.log[i].seq == imports.mark.fence and imports.log[i].kind == "fence")
    val lands = fencePresent and imports.log.indices().forall(i => imports.log[i].seq <= imports.mark.fence or imports.log[i].kind == "commit")
    all {
      imports.mark.id > 0,
      not(imports.full),
      imported({ ...(if (lands) withTurn(imports, commitAt(imports.mark.id, 0)) else imports), mark: NO_MARK_ATTEMPT }, "importMark", if (lands) "stored" else "refused", imports.mark.id),
    }
  }

  // A retirement stops the original's old transport. The original stays in the stream.
  action importRetire(o: int): bool = all {
    toRetire(imports).contains(o),
    pinHolds(imports),
    imported(bumpPin({ ...imports, stopped: imports.stopped.union(Set(o)), bucket: { ...imports.bucket, retired: imports.bucket.retired.union(Set(o)) } }), "importRetire", "retired", o),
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
      pinHolds(imports),
      imported(bumpPin({ ...imports, bucket: {
        ...b,
        records: if (known) b.records.setBy(id, r => { ...r, staged: 0, decision: if (overdue) "expired" else r.decision, owed: r.owed or overdue }) else b.records,
        groups: if (b.groups.keys().contains(id)) b.groups.setBy(id, g => { ...g, staged: 0 }) else b.groups,
      } }), "importComplete", if (overdue) "expired" else "completed", id),
    }
  }
  // The pending import clears last. A move is over then; a recovery that finished a prior pending
  // import goes on with its own scan under the same activation id, fence and pin.
  action importFinish: bool = all {
    markedImport(imports),
    pinHolds(imports),
    toRetire(imports) == Set(),
    toComplete(imports) == Set(),
    imported(bumpPin({
      ...imports,
      bucket: {
        ...imports.bucket, pending: 0, recovery: 0,
        completed: if (imports.job.kind == "recovery" and imports.bucket.recovery == imports.generation)
          imports.generation else imports.bucket.completed,
      },
      job: if (imports.job.prior) { ...imports.job, prior: false } else if (imports.job.kind == "move") NO_IMPORT_RUN else imports.job,
    }), "importFinish", "finished", 0),
  }

  // A recovery rebuilds the record of a copy that no record names, with the decision that a stored
  // notice tells, and gives an undecided record that decision.
  action importAdopt(id: int): bool = {
    val c = targetCopy(imports, id)
    val pending = imports.bucket.pendingCopy == c.seq
    val overdue = c.anchor > 0 and dueOf(imports, id, c.anchor) >= 2
    val decision = if (pending) "expired" else if (imports.notices.keys().contains(id)) imports.notices.get(id).kind else if (overdue) "expired" else ""
    val owed = pending or (not(imports.notices.keys().contains(id)) and overdue)
    all {
      toAdopt(imports).contains(id),
      pinHolds(imports),
      imported(bumpPin({ ...imports, bucket: {
        ...imports.bucket,
        records: imports.bucket.records.put(id, { message: c.message, anchor: c.anchor, seq: c.seq, staged: 0, debt: false, decision: decision, owed: owed }),
        indexed: imports.bucket.indexed.union(Set(c.seq)),
      } }), "importAdopt", "rebuilt", id),
    }
  }
  action importIdentify(id: int): bool = all {
    toIdentify(imports).contains(id),
    pinHolds(imports),
    imported(bumpPin({ ...imports, bucket: { ...imports.bucket, records: imports.bucket.records.setBy(id, r => { ...r, decision: imports.notices.get(id).kind }) } }), "importIdentify", "identified", id),
  }

  // Mark Role 1 ready under this helper's pin.
  action importRoleReady: bool = all {
    imports.job.kind == "recovery",
    pinHolds(imports),
    roleReadyNow(imports),
    not(imports.job.ready.contains(1)),
    imported({ ...imports, job: { ...imports.job, ready: imports.job.ready.union(Set(1)) } }, "importRoleReady", "ready", 1),
  }
  // Recover or check Role 2 (the peer role in the generation) under the same pin.
  action importPeerReady: bool = {
    val didWork = imports.peerWork
    val base = { ...imports, peerWork: false, job: { ...imports.job, ready: imports.job.ready.union(Set(2)) } }
    all {
      imports.job.kind == "recovery",
      pinHolds(imports),
      not(imports.job.ready.contains(2)),
      imported(if (didWork) bumpPin(base) else base, "importPeerReady", if (didWork) "recovered" else "ready", 2),
    }
  }
  // The complete key is written at the pin under which every role was found ready. The guard of each
  // role that was decided for no lease still stands then, so no old-path write came in between.
  action importCompleteGeneration: bool = all {
    imports.job.kind == "recovery",
    pinHolds(imports),
    imports.bucket.complete != imports.generation,
    imports.job.ready == Set(1, 2) or (roleReadyNow(imports) and not(imports.peerWork) and imports.other.kind == ""),
    imported(bumpPin({ ...imports, bucket: { ...imports.bucket, complete: imports.generation, completeStream: imports.leaseStream } }),
      "importCompleteGeneration", "complete", 0),
  }
  action importServe: bool = all {
    imports.job.kind == "recovery",
    pinHolds(imports),
    imports.bucket.complete == imports.generation,
    imports.bucket.lease != "guard",
    imported({
      ...imports,
      stamp: { state: "serving", rev: imports.stamp.rev + 1 },
      job: NO_IMPORT_RUN,
      bucket: { ...imports.bucket, watermark: max2(imports.bucket.watermark, maxOf(lackedPredecessors(imports))) },
    }, "importServe", "serving", 0),
  }

  // The report of each stage whose past nobody can tell is owed in its record. A stage that is known
  // to be of an aborted move ends in silence.
  action importOwe(id: int): bool = {
    val c = imports.copies.get(least(copiesOf(imports, id)))
    val records = imports.bucket.records
    val found = imports.job.seen.filter(o => imports.frames.get(o).message == c.message)
    val nextGroups = if (not(records.keys().contains(id)) and not(imports.bucket.groups.keys().contains(id)) and found != Set())
      imports.bucket.groups.put(id, { of: found, staged: c.activation })
      else imports.bucket.groups
    all {
      toOwe(imports).contains(id),
      pinHolds(imports),
      imported(bumpPin({ ...imports, bucket: { ...imports.bucket,
        records: if (records.keys().contains(id)) records.setBy(id, r => { ...r, debt: true })
          else records.put(id, { message: c.message, anchor: c.anchor, seq: c.seq, staged: 0, debt: true, decision: "", owed: false }),
        groups: nextGroups,
      } }), "importOwe", "owed", id),
    }
  }
  // The decision for no lease is written into the guard, which stays until the generation is complete.
  // An absent lease before that decides nothing: the guard was not made yet, or was lost.
  action importDecideNoLease: bool = all {
    imports.bucket.lease == "guard",
    imports.bucket.recovery == imports.generation,
    not(imports.bucket.decided),
    pinHolds(imports),
    imports.job.lanes,
    not(leaseProved(imports)),
    toOwe(imports) == Set(),
    imported(bumpPin({ ...imports, bucket: { ...imports.bucket, decided: true } }),
      "importDecideNoLease", "decided", 0),
  }
  action importUnguard: bool = all {
    imports.bucket.lease == "guard",
    imports.bucket.decided,
    imports.bucket.complete == imports.generation,
    pinHolds(imports),
    imported(bumpPin({ ...imports, bucket: { ...imports.bucket, lease: "absent", recovery: 0, decided: false } }),
      "importUnguard", "released", 0),
  }

  // At its original deadline a debt becomes a loss, which no later move revives. Its sender is told,
  // unless the search finds an exact end notice.
  action importLose(id: int): bool = {
    val r = imports.bucket.records.get(id)
    val ended = endStored(imports, id)
    val answered = not(ended) and anotherPathAnswers(imports, id)
    val nextRecords = if (answered) dropKeys(imports.bucket.records, Set(id))
      else imports.bucket.records.set(id, { ...r, debt: false, decision: "lost", owed: not(ended) })
    all {
      toLose(imports).contains(id),
      pinHolds(imports),
      imported(bumpPin({ ...imports, bucket: { ...imports.bucket, records: nextRecords } }),
        "importLose", if (answered or ended) "ended" else "lost", id),
    }
  }
  action importTell(id: int): bool = {
    val r = imports.bucket.records.get(id)
    val active = imports.bucket.lease == "active"
    val stored = imports.notices.keys().contains(id) and imports.notices.get(id).kind == r.decision
    val told = { ...imports, bucket: {
      ...imports.bucket,
      handled: if (active and r.decision == "refused") max2(imports.bucket.handled, r.seq) else imports.bucket.handled,
      expired: if (active and r.decision == "expired") max2(imports.bucket.expired, r.seq) else imports.bucket.expired,
      pendingCopy: if (imports.bucket.pendingCopy == r.seq) 0 else imports.bucket.pendingCopy,
      records: imports.bucket.records.set(id, { ...r, owed: false }),
    } }
    val covered = carriedFrames(imports, id)
    all {
      r.owed,
      pinHolds(imports),
      not(imports.full),
      imported(bumpPin(if (stored) told else { ...withEvent(told, "notice", "canonical", r.message, covered), tail: imports.tail + 1, notices: imports.notices.put(id, { kind: r.decision, of: covered, seq: imports.tail + 1 }) }),
        "importTell", if (stored) "found" else "stored", id),
    }
  }

  // Canonical admission while the role serves: stores a canonical copy and its index key.
  action importSendCanonical: bool = {
    val seq = imports.mail + 1
    val id = 200 + seq
    all {
      servingRole(imports),
      imports.mail < MAX_MAIL,
      imported({
        ...imports,
        mail: seq,
        takenIds: imports.takenIds.union(Set(copyMessageID(id, 0))),
        copies: imports.copies.put(id, { publication: id, activation: 0, generation: imports.generation,
          message: id, anchor: 0, stored: 0, at: imports.tail, history: imports.history, seq: seq, after: lastMail(imports) }),
        bucket: {
          ...imports.bucket,
          records: imports.bucket.records.put(id, { message: id, anchor: 0, seq: seq, staged: 0, debt: false, decision: "", owed: false }),
          indexed: imports.bucket.indexed.union(Set(seq)),
        },
      }, "importSendCanonical", "stored", id),
    }
  }

  // Canonical mail reaches the holder, who settles or refuses it, or passes its deadline. A receipt
  // passes any earlier uncommitted imported copy without counting that copy as handled.
  action importDeliver(id: int): bool = all {
    undecidedMail(imports).contains(id),
    dueOf(imports, id, imports.bucket.records.get(id).anchor) < 2,
    imported(withEvent(imports, "data", "canonical", imports.bucket.records.get(id).message, carriedFrames(imports, id)), "importDeliver", "data", id),
  }
  action importDecide(id: int, decision: str): bool = {
    val seq = imports.bucket.records.get(id).seq
    val skipped = imports.copies.keys().filter(u =>
      imports.copies.get(u).anchor > 0 and imports.copies.get(u).seq < seq
        and namedCopy(imports, imports.copies.get(u).publication) != u)
    all {
      undecidedMail(imports).contains(id),
      (decision == "expired") == (dueOf(imports, id, imports.bucket.records.get(id).anchor) >= 2),
      decision != "handled" or (imports.events.indices().exists(i => imports.events[i].kind == "data" and imports.events[i].message == imports.bucket.records.get(id).message)
        and undecidedMail(imports).forall(u => imports.bucket.records.get(u).seq >= seq)),
      imported({
        ...imports,
        passed: if (decision == "handled") imports.passed.union(skipped) else imports.passed,
        bucket: {
          ...imports.bucket,
          handled: if (decision == "handled") max2(imports.bucket.handled, seq) else imports.bucket.handled,
          expired: if (decision == "expired") max2(imports.bucket.expired, seq) else imports.bucket.expired,
          records: imports.bucket.records.setBy(id, r => { ...r, decision: decision, owed: decision != "handled" }),
        },
      }, "importDecide", decision, id),
    }
  }
  action importSweep(id: int): bool = {
    val r = imports.bucket.records.get(id)
    all {
      servingRole(imports),
      namedCopy(imports, id) != 0,
      r.decision != "",
      not(r.owed),
      imported({ ...imports, copies: dropKeys(imports.copies, Set(namedCopy(imports, id))), bucket: {
        ...imports.bucket, watermark: max2(imports.bucket.watermark, imports.bucket.records.get(id).seq),
      } }, "importSweep", "swept", id),
    }
  }
  // A mailbox server restart forgets the message ids of copies that were deleted.
  action importMailboxRestart: bool = all {
    imports.takenIds != imports.copies.keys().map(k => storedCopyMessageID(imports.copies.get(k))),
    imported({ ...imports, takenIds: imports.copies.keys().map(k => storedCopyMessageID(imports.copies.get(k))) }, "importMailboxRestart", "restarted", 0),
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
      job: { ...imports.job, fence: 0, log: false, lanes: false, seen: Set(), eligible: Set(), ready: Set(), mailRead: -1,
        plans: Map(), planned: false, predecessor: 0 },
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
    imported(afterLoss({ ...imports, bucket: NO_IMPORT_STORE, leaseStream: imports.leaseStream + 1 }, false), "importLoseBucket", "lost", 0),
  }
  action importRestoreBucket: bool = all {
    imports.losses < 2,
    imports.held,
    imported(afterLoss({ ...imports, leaseStream: imports.leaseStream + 1, bucket: if (imports.snapshot.lease == "active") imports.snapshot else { ...imports.snapshot, lease: "absent", recovery: 0, decided: false } }, true), "importRestoreBucket", "restored", 0),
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
        bucket: if (s.bucket.lease == "active") s.bucket else { ...s.bucket, lease: "absent", recovery: 0, decided: false },
        mark: NO_MARK_ATTEMPT,
        writer: NO_OLD_WRITER,
      }, true), "importLoseStream", "lost", t),
    }
  }

  // The state of the other modules while a role is imported: no lease and today's claims.
  pure def importNow(s: ImportState): Now = {
    val n = servingNow(ABSENT_LEASE, EMPTY_MAILBOX, Map(), 0)
    { ...n, world: { ...n.world, listener: "open" }, ledger: { ...n.ledger, pairs: [] } }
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
    targetsOf(s, s.frames.get(o).message).filter(id => liveTarget(s, id) or effectiveRecord(s, id)).size() <= 1)
  // A recovery gives a lease only to a role that had one, or whose imported copy is the only one left
  // of its message.
  pure def leaseHadProof(s: ImportState): bool = s.events.indices().forall(i => {
    val e = s.events[i]
    e.kind != "lease" or e.path == "move" or e.granted or e.of != Set()
  })
  // A generation never writes the serving stamp while an Active role still has a pending import that
  // no move is running.
  pure def servingHasNoPendingImport(s: ImportState): bool =
    s.stamp.state != "serving" or s.bucket.pending == 0 or s.job.kind == "move"
  // A recovery with an old mailbox read never marks a live canonical copy as lost.
  pure def liveCopyNeverMarkedLost(s: ImportState): bool =
    s.bucket.records.keys().forall(id => not(namedCopy(s, id) != 0 and s.copies.get(namedCopy(s, id)).anchor == 0 and s.bucket.records.get(id).decision == "lost"))

  action importRunStep = any {
    any { importPrepare, importStartOrdinaryRecovery, importStartUnprovedRecovery, importSpawnHelper, importSwitchHelper, importRepin, importReplan, importStopLateHelper, importMoveResume },
    any { importGuard, importFence, importReadLog(true), importReadLanes(true), importReadMailbox(false), importReadMailbox(true), importDisposeKeys, importCommit },
    any { importSeekMark, importMark, importFinish, importRoleReady, importPeerReady, importCompleteGeneration, importServe, importDecideNoLease, importUnguard },
    nondet m = toCopy(imports).oneOf()
    importStoreCopy(m),
    nondet m = toStage(imports).oneOf()
    importStage(m),
    nondet id = toDispose(imports).oneOf()
    importDisposeCopy(id),
    nondet k = toDispose(imports).oneOf()
    importClaimDisposal(k),
    nondet k = imports.deletes.oneOf()
    importDeleteClaimed(k),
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
    nondet id = imports.bucket.records.keys().oneOf()
    importDecideLoss(id),
  }
  action importOldStep = any {
    all { imports.writer == NO_OLD_WRITER, outcome.name != "importOldRead", importOldRead },
    any { importOldTurn, importOldRelease, importOldKeep },
    nondet o = imports.frames.keys().oneOf()
    any { importOldForward(o), importOldEnd(o), importOldDeliver(o) },
  }
  action importMailStep = any {
    any { importSendCanonical, importMailboxRestart },
    nondet id = toLose(imports).oneOf()
    importLose(id),
    nondet id = imports.bucket.records.keys().filter(id => imports.bucket.records.get(id).owed).oneOf()
    importTell(id),
    nondet id = undecidedMail(imports).oneOf()
    any { importDeliver(id), importDecide(id, "handled"), importDecide(id, "refused"), importDecide(id, "expired") },
    nondet id = imports.bucket.records.keys().oneOf()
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
  pure def importCopyAt(p: int, a: int, m: int, o: int, seq: int): ImportCopy = {
    publication: p, activation: a, generation: 1, message: m, anchor: o,
    stored: 0, at: 0, history: 1, seq: seq, after: seq - 1,
  }
  pure def importRecordAt(m: int, o: int, seq: int): ImportRecord =
    { message: m, anchor: o, seq: seq, staged: 0, debt: false, decision: "", owed: false }
  pure def orphanRecovery(copies: int -> ImportCopy): ImportState = {
    ...NO_IMPORTS,
    frames: Map(1 -> { ...keptFrame(1, 0), present: false }),
    copies: copies, mail: copies.keys().map(k => copies.get(k).seq).fold(0, (a, b) => max2(a, b)),
    takenIds: copies.keys().map(k => storedCopyMessageID(copies.get(k))),
    granted: true, lossy: true, generation: 2, next: 4,
    stamp: { state: "moving", rev: 2 },
    bucket: { ...NO_IMPORT_STORE, lease: "active", complete: 1, completeStream: 1 },
    job: { ...NO_IMPORT_RUN, kind: "recovery", id: 3, pinTaken: 2, pinRev: 2 },
    log: [commitAt(1, 2)], tail: 2,
  }

  pure val IMPORT_STARTS = Set(
    ONE_KEPT, TWO_KEPT,
    afterLoss({ ...CANONICAL_MAIL, bucket: NO_IMPORT_STORE }, false),
    orphanRecovery(Map(1 -> importCopyAt(1, 1, 1, 1, 1))),
    orphanRecovery(Map(1 -> importCopyAt(1, 1, 1, 1, 1), 1002 -> importCopyAt(1, 2, 1, 1, 2)))
  )
  action initImportState(start: ImportState): bool = all {
    init,
    apply(importNow(start)),
    imports' = start,
  }
  action keepImports: bool = imports' = imports
  val importedMessagesAccounted = allAccounted(imports)
  val importedEndIsFinal = endIsFinal(imports)
  val importedOnePublication = onePublication(imports)
  val importedLeaseHadProof = leaseHadProof(imports)
  val recoveryServesCompletedImports = servingHasNoPendingImport(imports)
  val recoveryReadKeepsLiveCopies = liveCopyNeverMarkedLost(imports)
  val importSafety = all {
    importedMessagesAccounted, importedEndIsFinal, importedOnePublication, importedLeaseHadProof,
    recoveryServesCompletedImports, recoveryReadKeepsLiveCopies,
  }
}

module lease_import_sample {
  import lease_import.*
  action init = { nondet start = IMPORT_STARTS.oneOf() initImportState(start) }
  action step = importStep
}
