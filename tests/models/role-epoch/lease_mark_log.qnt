// The state of the suspend mark of a role's holder: the marks log, what each replica sees of it and
// of the lease log, the role messages on their way to stored, and the owner's wakes.
module lease_mark_log {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"

  pure val MARK_REPLICAS = Set(0, 1)
  // A mark of binding's nth suspend, its state "standing", "ended" or "absent", the projects that
  // its session's token sees, and the step that applied it (binding 0 when none).
  type SuspendMark = { binding: int, n: int, state: str, projects: Set[str], applied: int }
  // The marks log: the record that the stream holds and the one that the owner wrote last, which a
  // restore parts until the owner's writeback; what stops a read of it (cause: an undecodable or
  // unreadable record), whether it is full, and how far a repair has come.
  type MarksLog = { identity: int, seq: int, record: SuspendMark, owner: SuspendMark, present: bool, barrier: bool, reconciled: bool, held: bool, full: bool, cause: str, repair: int }
  // What a replica's reads see: kind "leader", "lagging", "deposed" or "snapshot", the marks log at
  // seq and the lease log's indexed messages at leaseSeq.
  type MarkView = { kind: str, identity: int, seq: int, record: SuspendMark, leaseSeq: int, indexed: Set[int] }
  // A read of the mark: its mode "fresh", "cached" or "withhold", its fence and whether that read's
  // own put landed, the sequence that the answer reflects, and the state it accepted or "unknown".
  type MarkRead = { taken: bool, mode: str, fence: int, landed: bool, upTo: int, state: str, record: SuspendMark }
  // A role message: its stage "admitted", "copied", "indexed" or "stored", the mark at its admission
  // and the step that stored it. ignored: a planted fault keeps the minute pass from it.
  type MarkMail = { project: str, stage: str, seq: int, admitted: SuspendMark, storedAt: int, wakePending: bool, answerEnded: bool, ignored: bool }
  // A wake that the owner of a mark is owed for a message.
  type MarkObligation = { pub: int, binding: int, n: int }
  // A wake that was given. revision tells apart two wakes that a planted fault gives for one mark.
  type MarkWake = { pub: int, binding: int, n: int, project: str, revision: int }
  // A wake for a message, or a "none waits" answer (kind "answer", pub 0), for a mark.
  type MarkWork = { kind: str, pub: int, binding: int, n: int }
  type PassWitness = {
    step: str, project: str, pub: int,
    lease: Lease, bucket: Bucket, mailbox: Mailbox, world: World, ledger: Ledger, outcome: Outcome, forward: Forward,
    serving: bool, recovering: bool, scanTarget: int,
    wakes: Set[MarkWake],
  }
  // The last step, with the lease and the owner's mark as they were before it.
  type MarkEvent = {
    kind: str, result: str, replica: int, read: MarkRead, owner: SuspendMark,
    holder: str, process: str, pair: Pair, revision: int, who: str, requestedProcess: str,
    mode: str, presence: str, project: str, pub: int, fence: int, upTo: int, fresh: bool,
    preMark: Set[int], storeMark: SuspendMark,
  }
  // phase counts the schedule's steps. softReady: an unmarked holder's soft claim had its own landed
  // fence and an accepted read, and softDone: it was granted.
  type Marks = {
    corpus: str, scenario: int, phase: int, log: MarksLog, previous: SuspendMark,
    views: int -> MarkView, fences: int -> int, fenceIDs: int -> int,
    mail: int -> MarkMail, wakes: Set[MarkWake], obligations: Set[MarkObligation], excused: Set[MarkObligation],
    withheld: Set[MarkWork], settled: Set[MarkWork], presence: str,
    pendingSoft: bool, failedSoft: bool, retriedSoft: bool, softReady: bool, softDone: bool, last: MarkEvent,
    witness: List[PassWitness],
  }
  pure val NO_SUSPEND: SuspendMark = { binding: 0, n: 0, state: "absent", projects: Set(), applied: 0 }
  pure val NO_MARK_READ: MarkRead = { taken: false, mode: "none", fence: 0, landed: false, upTo: 0, state: "unknown", record: NO_SUSPEND }
  pure val NO_MARK_EVENT: MarkEvent = {
    kind: "", result: "", replica: 0, read: NO_MARK_READ, owner: NO_SUSPEND,
    holder: "", process: "", pair: NO_PAIR, revision: 0, who: "", requestedProcess: "", mode: "", presence: "missing",
    project: "", pub: 0, fence: 0, upTo: 0, fresh: false, preMark: Set(), storeMark: NO_SUSPEND,
  }
  pure val FIRST_MARK_VIEW: MarkView = { kind: "leader", identity: 1, seq: 1, record: NO_SUSPEND, leaseSeq: 0, indexed: Set() }
  pure def initialMarks(corpus: str, scenario: int): Marks = {
    corpus: corpus, scenario: scenario, phase: 0,
    log: { identity: 1, seq: 1, record: NO_SUSPEND, owner: NO_SUSPEND, present: true, barrier: false, reconciled: true, held: false, full: false, cause: "", repair: 0 },
    previous: NO_SUSPEND, views: MARK_REPLICAS.mapBy(_ => FIRST_MARK_VIEW), fences: MARK_REPLICAS.mapBy(_ => 0), fenceIDs: MARK_REPLICAS.mapBy(_ => 0),
    mail: Map(), wakes: Set(), obligations: Set(), excused: Set(), withheld: Set(), settled: Set(), presence: "missing",
    pendingSoft: false, failedSoft: false, retriedSoft: false, softReady: false, softDone: false, last: NO_MARK_EVENT,
    witness: [],
  }
}
