// -*- mode: Bluespec; -*-
/// The mark protocol: mail of an agent that suspends, round 5a. The protocol is the mark contract's rows as round 4's
/// model drew them at contract version 88 (dispatch://INFRA-7053/artifact/mark-contract-md, content token
/// sha256:66dc856866823e3483abbfa80ba4b972b48b1e463ea5fe70f2e011e7cdb53682), with the role service's part from
/// INFRA-7055's mechanism version 13 (dispatch://INFRA-7055/artifact/role-service-mark-mechanism-md): the admission
/// record with its open key and its decision (M1), the "none waits" answer (M2), the record named for one session and
/// one mark with the copy's gate (M3, M3.6), the mark's protection in the role's lease (M4) and the move after every
/// recovery (M4.6). Row 15's recovery cases follow INFRA-7055's rulings on contract v89
/// (dispatch://INFRA-7053/comment/300f20a4-53f1-4bb3-910d-29f02c0a37ee and
/// dispatch://INFRA-7053/comment/e7fd5c19-ed9c-452f-8059-a3c1812b8e19): a repair of one store, a recovery that leaves a
/// store empty, a forced recovery after a lost quorum, and the whole-store restore as one cut. The model draws finding
/// F1's fix (a record that names no gate takes its gate's closed or stored marker in the move); README.md names the
/// actors, the invariants and what the model leaves out. The modules mark_protocol_c1 and mark_protocol_c2 at the end
/// fix the cap at 1 and 2.
module mark_protocol {
  // ===== Bounds =====
  /// Records (slots) across all partitions.
  const CAP: int
  pure val SESSIONS = Set("S", "T")
  pure val OWNERS = Set("oS", "oT")
  pure def ownerOf(s: str): str = if (s == "S") "oS" else "oT"
  pure def otherOwner(s: str): str = if (s == "S") "oT" else "oS"
  pure val ROLES = Set("r1", "r2")
  pure val PARTS = Set("p1", "p2")
  pure def partOf(s: str): str = if (s == "S") "p1" else "p2"
  pure def sessionOf(p: str): str = if (p == "p1") "S" else "T"
  /// Units of one session's mail: kept copies, counted markers and role charges.
  pure val LIMIT = 2
  /// Ticks of the stream's 72-hour age; also Nats-TTL 72h, the role keep, the admission record's 72 hours
  /// and the absence bound.
  pure val AGE = 2
  pure val MAX_N = 3
  pure val MAX_SRC = 8
  pure val MAX_RMSGS = 2
  /// Role-service replicas: two attempts on one record can run at once.
  pure val REPS = Set(1, 2)
  /// The projects of role messages; a mark names the projects that its session's token sees.
  pure val PROJECTS = Set("pa", "pb")
  /// The two project sets an owner's mark can carry.
  pure val PROJECT_SETS = Set(Set("pa"), Set("pa", "pb"))
  pure val MAX_FOREIGN = 1
  /// Disruptive environment events in one trace.
  pure val MAX_DISRUPT = 4
  pure val MAX_TIME = 8
  pure val INF = 1000
  /// The duplicate window of ENVOY_MAILBOXES (item 4): at least 73 hours; a tick is 36 hours.
  pure val W = 3

  pure def imax(a: int, b: int): int = if (a > b) a else b
  pure def imin(a: int, b: int): int = if (a < b) a else b

  // ===== Types =====
  /// mark.<sid>. `since` is the bucket revision at which the record took its N.
  type MarkRec = {
    has: bool, standing: bool, n: int, owner: str, p: int, floor: int, since: int, projects: Set[str], gen: int,
    endKind: str, endN: int, endBy: str, endOwner: str, endAt: int, deletesDone: bool, retired: bool, removing: bool,
    // R3-H2: the end whose first application stored the fence, and the fence: the stream identity and last
    // sequence of KV_envoy_context_records read at the leader then. A newer mark that takes the record keeps it.
    fenceOwner: str, fenceN: int, fenceCid: int, fenceSeq: int,
  }
  type Limit = { has: bool, units: int, charges: Set[int], rev: int }
  /// end.<owner>.<sid>; `at` is when it was written.
  type EndKey = { has: bool, n: int, kind: str, by: str, rev: int, at: int }
  type Taken = { has: bool, n: int }
  /// A partition's pending entry in the count key; a create names the mark's N, owner token, P, projects and binding
  /// generation (the owner token names the lane).
  type Pending = { has: bool, sid: str, op: str, n: int, owner: str, p: int, projects: Set[str], gen: int }
  /// Fan-out's read of the count key before its compare-and-set, held in memory.
  type CountRead = { has: bool, op: str, sid: str, n: int, owner: str, p: int, count: int, rev: int, j: int, projects: Set[str],
                     gen: int }
  /// `cseq` is the creation sequence of the context the copy was stored to.
  type Copy = { sid: str, seq: int, gap: bool, never: bool, counted: bool, at: int, cseq: int }
  /// A context's creation record in envoy_context_records: its `owner` ("-" for none), its creation sequence and
  /// the stream identity it is read under. A retired context's id can be registered again, with a new, higher
  /// sequence. `born` is the ghost's creation counter, which no restore turns back.
  type Ctx = { owner: str, seq: int, cid: int, live: bool, born: int }
  /// A source on ENVOY_NOTIFICATIONS: a mark (with the projects its session's token sees and its binding generation) or a
  /// message to a session.
  type Src = { kind: str, sid: str, n: int, at: int, owner: str, rewrite: bool, projects: Set[str], gen: int }
  /// A role message (a role copy, Nats-TTL never) of project `proj`. `under` is the session whose limit.<sid> holds its
  /// charge, or "". `seq` is its sequence on ENVOY_MAILBOXES.
  type RMsg = { id: int, role: str, proj: str, at: int, under: str, seq: int }
  /// The admission record of a send of project `proj` in envoy_role_leases, keyed by its publication id (M1, M3): its
  /// state (`accepting` until it settles to `stored`, `refused`, `ended`, `received`, `expired` or `gone`), its revision,
  /// its decision ("" for none, `today`, or `named` with the name (ns, nm): the session whose limit it charges and
  /// mark.<ns>'s sequence), the holder that its decision read (dh), its open key, the session whose key write it owes
  /// (M3.3), the gate's open sequence o that it names (0 for none) and its creation generation g (M3.6), whether it owes
  /// its gate's closed marker, the reason of a refusal or end (`limit`, `lost`), and the time of its answer.
  type Adm = { state: str, role: str, proj: str, created: int, rev: int, dec: str, ns: str, nm: int, dh: str, open: bool,
               owes: str, o: int, g: int, owesClose: bool, reason: str, at: int }
  /// A marker on a send's gate subject on ENVOY_MAILBOXES, keyed by its publication id (M3.6): `open` (published under
  /// the stable id role-gate:<digest>:<g>), `stored` (the first message of the gate batch, the copy after it) or `closed`
  /// (recording the outcome, `limit` or `lost`), with its sequence, the record's creation generation, its time, and the
  /// send's wrapper fields from which a record can be rebuilt.
  type Mk = { kind: str, id: int, seq: int, g: int, outcome: str, at: int, role: str, proj: str }
  /// The server's record of a message id on ENVOY_MAILBOXES, kept for the duplicate window W: an open marker's stable id
  /// (`gate`) or a copy's id (`copy`), with the sequence a duplicate answer names.
  type Dd = { key: str, id: int, g: int, seq: int, at: int }
  /// One purge pass of one replica on a settled record (M3.6, Delete): its phase, the sequences of the markers its read
  /// showed, and whether the gate's count taken after the read matched the read.
  type Pg = { rep: int, id: int, phase: str, read: Set[int], cert: bool }
  /// The mark's protection flag in a role's lease (M4.1): the mark it serves, named by the session, the mark's owner,
  /// binding generation and N, not by a stream sequence, with the projects that the session's token sees.
  type Flag = { has: bool, s: str, owner: str, gen: int, n: int, projects: Set[str] }
  /// The rest of a role's lease (its holder and epoch are `holder` and `epochs`): its revision, the flag and the wait
  /// anchor of each project, -1 for none (M4.2).
  type Lease = { rev: int, flag: Flag, anchor: str -> int }
  type Ans = { kind: str, n: int, clean: bool }
  /// The role service's row 2 answer; `order` is the revision of the read it answers from.
  type RAns = { has: bool, n: int, none: bool, order: int }
  /// Everything the store holds, so a restore returns all of it to the recovery point (row 15: the bucket is
  /// restored from the same backup as the streams).
  type Store = {
    recs: str -> MarkRec,
    prevRecs: str -> MarkRec,
    count: int,
    countRev: int,
    pending: str -> Pending,
    slots: str -> int,
    limits: str -> Limit,
    ends: (str, str) -> EndKey,
    prevEnds: (str, str) -> EndKey,
    taken: str -> Taken,
    rev: int,
    epoch: int,
    copies: Set[Copy],
    mseq: str -> int,
    pos: str -> int,
    ended: str -> bool,
    stream: List[Src],
    cursor: str -> int,
    ans: str -> Ans,
    holder: str -> str,
    epochs: str -> int,
    lease: str -> Lease,
    rmsgs: Set[RMsg],
    adm: int -> Adm,
    rans: str -> RAns,
    claimOrder: str -> int,
    wake: str -> bool,
    // The creation records of each session's contexts, and KV_envoy_context_records' stream identity and last sequence.
    ctxs: str -> List[Ctx],
    cid: int,
    cseq: int,
    endIntent: str -> int,
    appliedToRoles: Set[(str, int)],
    charged: Set[int],
    released: Set[int],
    // The last sequence of each mark.<sid> subject; 0 where the subject holds no message.
    markSeq: str -> int,
    // ENVOY_MAILBOXES' role side (M3.6, item 4): the gate markers, the copies that a receipt or an expiry handled (kept
    // until W after their store), the stream's last sequence, the server's id record, and whether the stream refuses
    // writes for want of room. The lease generation of envoy_role_leases.
    gates: Set[Mk], kept: Set[RMsg], mbSeq: int, dd: Set[Dd], mbFull: bool, lgen: int,
  }
  type View = { has: bool, standing: bool, n: int, kind: str, endN: int, endAt: int }
  /// One attempt of one role-service replica on a send's record, held in memory (M1, M3): its phase, the record
  /// revision it read or wrote, the lease revision, holder and flag it read, the flag of the mark it read standing and
  /// that mark's sequence m, limit.<sid> as it read it, and whether it holds a flag of that mark before it acts.
  type Work = { rep: int, id: int, phase: str, rrev: int, lrev: int, h: str, fl: Flag, m: int, lflag: Flag, seen: Limit,
                flagged: bool }
  /// The "none waits" reads for one session (M2), held in memory: the phase, the flag of the mark read standing, the
  /// order, the leases read (role, revision, flag), whether anything was found, and whether the flags are written.
  type NW = { phase: str, fl: Flag, order: int, roles: Set[(str, int, Flag)], found: bool, flagged: bool }
  /// `replay` holds the sessions whose end keys fan-out reads again after a restart.
  type FanOut = { up: str -> bool, epoch: str -> int, stoppedAt: str -> int, startedAt: str -> int, cread: str -> CountRead,
                  replay: Set[str] }
  /// `exp` holds the expiry decisions read and not yet committed: (publication id, lease revision read); `sweep` holds
  /// the minute pass's reads of a stale flag not yet written: (role, lease revision read, anchor time); `moveFor` names
  /// the recoveries since the last move (M4.6), which the next start runs before any replica serves; `pg` holds the purge
  /// passes under way.
  type RoleSvc = { up: bool, epoch: int, view: str -> View, applied: str -> int, work: Set[Work], nw: str -> NW,
                   exp: Set[(int, int)], sweep: Set[(str, int, int)], moveFor: Set[str], pg: Set[Pg] }
  type OpRead = { has: bool, standing: bool, n: int, owner: str, keyHas: bool, keyRev: int }
  type Owners = {
    n: str -> int, phase: str -> str, gone: str -> bool, seenEpoch: str -> int,
    present: str -> bool, lastSeen: str -> int, op: str -> OpRead, foreign: int, foreignMarks: int,
    // The projects that each session's token sees for the mark its owner holds, and the session's binding generation.
    projects: str -> Set[str], gen: str -> int,
  }
  type Ghost = {
    staleWrong: bool, olderEndToRole: bool, badAnswer: bool, markedRoleTaken: bool,
    chargeTwice: bool, releaseTwice: bool, earlyExpiry: bool, expiredWhileMarked: bool,
    // Each recovery's sends and sessions out of step (row 15): the sends whose record, copy, gate or charge a recovery
    // took back while another store stayed, the sends of a whole-store restore's lost hour, the sessions whose
    // limit.<sid>, record, end keys or copies a recovery took back, and the roles whose lease a recovery took back (T2).
    // The number of recoveries that took each send back; the sends whose recorded outcome a recovery lost with no closed
    // or stored marker and no copy left; for each session the time of the latest recovery that took it out of step; the
    // ids that a purge deleted since the last recovery, and every id ever purged.
    restores: int, oosIds: Set[int], lostIds: Set[int], oosSessions: Set[str], t2Roles: Set[str],
    recovered: int -> int, noEvidence: Set[int], oosAt: str -> int, purged: Set[int], purgedEver: Set[int],
    nextId: int, retry: Set[(int, str)],
    early: Set[(str, int)], roleless: Set[(str, int)], nextHolderGot: Set[str], returned: Set[str],
    freedA: bool, freedBAfterRoleMail: bool, opEndApplied: bool, restoredFreed: bool,
    refused: bool, retaken: bool, earlyEndApplied: bool, longStopEndApplied: bool,
    heldEndNoRecord: bool, freedWithoutRoles: bool, restoredMarkRetaken: bool,
    claimWhileMailWaits: bool, bEndWhileMailWaits: bool, restartBeforeTaken: bool, sendRaced: bool,
    unnamedFirstRecord: bool, badFreeze: bool, refusedNotOwner: bool, foreignRefused: bool,
    returnedMarked: bool, endedOlderMark: bool, wokeForMail: bool, wokeForRoleMail: bool,
    countConflict: bool, twoRecords: bool, lateAnswer: bool, strayReleased: bool, receiptReleased: bool,
    removeGuardCaught: bool, chargeBatchRefused: bool, storedAsToday: bool,
    newCtxTouched: bool, flipBackKept: bool, ctxBorn: int, endBorn: str -> int, absenceRetired: bool,
    // Row 10's check reads these, not the store's own computation: each id's first charge time, the times fan-out
    // applied an end to each session's record, and the times of each role's changes of holder.
    chargedAt: int -> int, endTimes: str -> Set[int], changeTimes: str -> Set[int],
    // The flagged protection of each role (protGhost): the projects it protects and the mark it serves; the time each
    // (role, project) protection last ended; the N of each session's "none waits" reads that found nothing; the
    // decisions each id's copy was stored under.
    protOn: str -> Set[str], protMark: str -> Flag, protEnd: (str, str) -> int, nwN: str -> int, storedUnder: int -> Set[str],
    nwViolated: bool, decidedTwice: bool, flagExpiry: bool, noFlagAct: bool, keyDropMarked: bool,
    flagWritten: bool, openKeyFound: bool, nameCleared: bool, underExistingCharge: bool, zeroCreated: bool,
    owedWritten: bool, nwRetried: bool, expiryBlocked: bool, refusedByFlag: bool, twoAttempts: bool,
    flagReplaced: bool, sameNRewrite: bool,
    // Mechanism v13 (M3.6, item 4): each id's copy landings, the answer the sender first heard for each id and when, each
    // later answer that differed (id, first, later), the ids whose first answer came from a record that named a gate,
    // whether a copy landed while its record did not wait for it, whether a duplicate answer could not be verified, the
    // paths a trace took (for the witnesses), the ids whose sender sent again after an answer, and the role, project and
    // time of each id's first send.
    stores: int -> int, ans: int -> str, ansAt: int -> int, flips: Set[(int, str, str)], gatedAns: Set[int],
    copyNotWaiting: bool, unverified: bool, paths: Set[str], resent: Set[int], sentAs: int -> (str, str),
    sentAt: int -> int,
  }
  type Act = { name: str, sid: str, n: int }

  pure val NOREC: MarkRec = {
    has: false, standing: false, n: 0, owner: "", p: 0, floor: 0, since: 0, projects: Set(), gen: 0,
    endKind: "", endN: 0, endBy: "", endOwner: "", endAt: 0, deletesDone: false, retired: false, removing: false,
    fenceOwner: "", fenceN: 0, fenceCid: -1, fenceSeq: -1,
  }
  pure val NOLIMIT: Limit = { has: false, units: 0, charges: Set(), rev: 0 }
  pure val NOEND: EndKey = { has: false, n: 0, kind: "", by: "", rev: 0, at: 0 }
  pure val NOTAKEN: Taken = { has: false, n: 0 }
  pure val NOPENDING: Pending = { has: false, sid: "", op: "", n: 0, owner: "", p: 0, projects: Set(), gen: 0 }
  pure val NOCREAD: CountRead = { has: false, op: "", sid: "", n: 0, owner: "", p: 0, count: 0, rev: 0, j: 0, projects: Set(), gen: 0 }
  pure val NOADM: Adm = { state: "none", role: "", proj: "", created: 0, rev: 0, dec: "", ns: "", nm: 0, dh: "", open: false,
                          owes: "", o: 0, g: 0, owesClose: false, reason: "", at: 0 }
  pure val NORMSG: RMsg = { id: 0, role: "", proj: "", at: 0, under: "", seq: 0 }
  pure val NOMK: Mk = { kind: "", id: 0, seq: 0, g: 0, outcome: "", at: 0, role: "", proj: "" }
  pure val NOPG: Pg = { rep: 0, id: 0, phase: "", read: Set(), cert: false }
  pure val NOFLAG: Flag = { has: false, s: "", owner: "", gen: 0, n: 0, projects: Set() }
  pure val NOLEASE: Lease = { rev: 0, flag: NOFLAG, anchor: PROJECTS.mapBy(p => -1) }
  pure val NW0: NW = { phase: "", fl: NOFLAG, order: 0, roles: Set(), found: false, flagged: false }
  pure val NOANS: Ans = { kind: "none", n: 0, clean: false }
  pure val NORANS: RAns = { has: false, n: 0, none: false, order: 0 }
  pure val NOVIEW: View = { has: false, standing: false, n: 0, kind: "", endN: 0, endAt: 0 }
  pure val NOOP: OpRead = { has: false, standing: false, n: 0, owner: "", keyHas: false, keyRev: 0 }
  pure val NOWORK: Work = { rep: 0, id: 0, phase: "", rrev: 0, lrev: 0, h: "", fl: NOFLAG, m: 0, lflag: NOFLAG, seen: NOLIMIT,
                            flagged: false }
  pure def A(name: str, sid: str, n: int): Act = { name: name, sid: sid, n: n }

  pure def initStore(tctx: List[str]): Store = {
    recs: SESSIONS.mapBy(s => NOREC),
    prevRecs: SESSIONS.mapBy(s => NOREC),
    count: 0,
    countRev: 0,
    pending: PARTS.mapBy(p => NOPENDING),
    slots: SESSIONS.mapBy(s => 0),
    limits: SESSIONS.mapBy(s => NOLIMIT),
    ends: tuples(OWNERS, SESSIONS).mapBy(k => NOEND),
    prevEnds: tuples(OWNERS, SESSIONS).mapBy(k => NOEND),
    taken: SESSIONS.mapBy(s => NOTAKEN),
    rev: 0,
    epoch: 0,
    copies: Set(),
    mseq: SESSIONS.mapBy(s => 0),
    pos: SESSIONS.mapBy(s => 0),
    ended: SESSIONS.mapBy(s => false),
    stream: List(),
    cursor: PARTS.mapBy(p => 0),
    ans: SESSIONS.mapBy(s => NOANS),
    holder: ROLES.mapBy(r => "S"),
    epochs: ROLES.mapBy(r => 0),
    lease: ROLES.mapBy(r => NOLEASE),
    rmsgs: Set(),
    adm: 1.to(MAX_RMSGS).mapBy(i => NOADM),
    rans: SESSIONS.mapBy(s => NORANS),
    claimOrder: SESSIONS.mapBy(s => 0),
    wake: SESSIONS.mapBy(s => false),
    ctxs: SESSIONS.mapBy(s => if (s == "S") List({ owner: "oS", seq: 1, cid: 0, live: true, born: 0 })
      else tctx.foldl(List(), (a, o) => a.append({ owner: o, seq: 2 + a.length(), cid: 0, live: true, born: 0 }))),
    cid: 0,
    cseq: 1 + tctx.length(),
    endIntent: SESSIONS.mapBy(s => 0),
    appliedToRoles: Set(),
    charged: Set(),
    released: Set(),
    markSeq: SESSIONS.mapBy(s => 0),
    gates: Set(), kept: Set(), mbSeq: 0, dd: Set(), mbFull: false, lgen: 0,
  }
  pure val INIT_GHOST: Ghost = {
    staleWrong: false, olderEndToRole: false, badAnswer: false, markedRoleTaken: false,
    chargeTwice: false, releaseTwice: false, earlyExpiry: false, expiredWhileMarked: false,
    restores: 0, oosIds: Set(), lostIds: Set(), oosSessions: Set(), t2Roles: Set(),
    recovered: 1.to(MAX_RMSGS).mapBy(i => 0), noEvidence: Set(), oosAt: SESSIONS.mapBy(s => -1), purged: Set(), purgedEver: Set(),
    nextId: 1, retry: Set(),
    early: Set(), roleless: Set(), nextHolderGot: Set(), returned: Set(),
    freedA: false, freedBAfterRoleMail: false, opEndApplied: false, restoredFreed: false,
    refused: false, retaken: false, earlyEndApplied: false, longStopEndApplied: false,
    heldEndNoRecord: false, freedWithoutRoles: false, restoredMarkRetaken: false,
    claimWhileMailWaits: false, bEndWhileMailWaits: false, restartBeforeTaken: false, sendRaced: false,
    unnamedFirstRecord: false, badFreeze: false, refusedNotOwner: false, foreignRefused: false,
    returnedMarked: false, endedOlderMark: false, wokeForMail: false, wokeForRoleMail: false,
    countConflict: false, twoRecords: false, lateAnswer: false, strayReleased: false, receiptReleased: false,
    removeGuardCaught: false, chargeBatchRefused: false, storedAsToday: false,
    newCtxTouched: false, flipBackKept: false, ctxBorn: 0, endBorn: SESSIONS.mapBy(s => 0), absenceRetired: false,
    chargedAt: 1.to(MAX_RMSGS).mapBy(i => INF), endTimes: SESSIONS.mapBy(s => Set()), changeTimes: ROLES.mapBy(r => Set()),
    protOn: ROLES.mapBy(r => Set()), protMark: ROLES.mapBy(r => NOFLAG), protEnd: tuples(ROLES, PROJECTS).mapBy(k => -1),
    nwN: SESSIONS.mapBy(s => 0), storedUnder: 1.to(MAX_RMSGS).mapBy(i => Set()),
    nwViolated: false, decidedTwice: false, flagExpiry: false, noFlagAct: false, keyDropMarked: false,
    flagWritten: false, openKeyFound: false, nameCleared: false, underExistingCharge: false, zeroCreated: false,
    owedWritten: false, nwRetried: false, expiryBlocked: false, refusedByFlag: false, twoAttempts: false,
    flagReplaced: false, sameNRewrite: false,
    stores: 1.to(MAX_RMSGS).mapBy(i => 0), ans: 1.to(MAX_RMSGS).mapBy(i => ""), ansAt: 1.to(MAX_RMSGS).mapBy(i => 0),
    flips: Set(), gatedAns: Set(), copyNotWaiting: false, unverified: false, paths: Set(), resent: Set(),
    sentAs: 1.to(MAX_RMSGS).mapBy(i => ("", "")), sentAt: 1.to(MAX_RMSGS).mapBy(i => 0),
  }

  // ===== State =====
  var st: Store
  var bk: Store
  var hasBk: bool
  /// A second, later point of the store, at which a surviving replica held the acknowledged writes (a forced recovery
  /// after a lost quorum takes each store back to its own point).
  var cp: Store
  var hasCp: bool
  var fo: FanOut
  var rs: RoleSvc
  var ow: Owners
  var gh: Ghost
  var now: int
  var act: Act
  /// Disruptive environment events taken so far: stops, restarts, lapses, claims, losses and restores.
  var budget: int

  /// S has one context whose creation record names oS; T's contexts are one of the cases of row 3's check.
  action initWith(tctx: List[str]): bool = all {
    st' = initStore(tctx),
    bk' = initStore(tctx),
    hasBk' = false,
    cp' = initStore(tctx),
    hasCp' = false,
    fo' = { up: PARTS.mapBy(p => true), epoch: PARTS.mapBy(p => 0), stoppedAt: PARTS.mapBy(p => -1),
            startedAt: PARTS.mapBy(p => -1), cread: PARTS.mapBy(p => NOCREAD), replay: Set() },
    rs' = rsIdle(0),
    ow' = {
      n: SESSIONS.mapBy(s => 0), phase: SESSIONS.mapBy(s => "run"), gone: SESSIONS.mapBy(s => false),
      seenEpoch: SESSIONS.mapBy(s => 0), present: SESSIONS.mapBy(s => true), lastSeen: SESSIONS.mapBy(s => 0),
      op: SESSIONS.mapBy(s => NOOP), foreign: 0, foreignMarks: 0, projects: SESSIONS.mapBy(s => Set("pa")),
      gen: SESSIONS.mapBy(s => 0),
    },
    gh' = INIT_GHOST,
    now' = 0,
    act' = A("init", "", 0),
    budget' = 0,
  }
  action init = {
    nondet k = 0.to(3).oneOf()
    initWith(if (k == 0) List() else if (k == 1) List("-") else List("oT"))
  }

  /// A role service with nothing in memory.
  pure def rsIdle(e: int): RoleSvc =
    { up: true, epoch: e, view: SESSIONS.mapBy(s => NOVIEW), applied: SESSIONS.mapBy(s => -1), work: Set(),
      nw: SESSIONS.mapBy(s => NW0), exp: Set(), sweep: Set(), moveFor: Set(), pg: Set() }
  /// A flag names its mark by session, owner, binding generation and N.
  pure def sameMark(f: Flag, g: Flag): bool = f.s == g.s and f.owner == g.owner and f.gen == g.gen and f.n == g.n
  /// The flag of the mark that record r of session s stands for.
  pure def markFlag(s: str, r: MarkRec): Flag = { has: true, s: s, owner: r.owner, gen: r.gen, n: r.n, projects: r.projects }
  /// The record stands for the flag's own mark, at any sequence.
  pure def standsFor(r: MarkRec, f: Flag): bool = r.standing and r.owner == f.owner and r.gen == f.gen and r.n == f.n
  /// The ghost's flagged protection of each role and project (row 12's deadline invariant, M4, with mechanism v12's
  /// window as INFRA-7055 states it): it starts when a flag of the holder's standing mark is written on the role's lease,
  /// for each project the flag names, and ends at the first of the end of that flag's own mark (an end applied to the
  /// record while it stood for that mark), the change of holder that ended it, and any other write that ended the flag
  /// on the lease (a flag of another mark put in its place, the minute pass, or M4.6 after a restore); protEnd is the
  /// time it ended.
  pure def protGhost(g: Ghost, x0: Store, x: Store, t: int): Ghost = {
    val wrote = ROLES.filter(r => {
      val f = x.lease.get(r).flag
      f.has and f != x0.lease.get(r).flag and x.holder.get(r) == f.s and standsFor(x.recs.get(f.s), f)
    })
    val keeps = ROLES.filter(r => {
      val pm = g.protMark.get(r)
      g.protOn.get(r) != Set() and x.holder.get(r) == pm.s and x.lease.get(r).flag.has and sameMark(x.lease.get(r).flag, pm)
        and not(standsFor(x0.recs.get(pm.s), pm) and x.recs.get(pm.s).has and not(x.recs.get(pm.s).standing))
    })
    { ...g,
      protOn: ROLES.mapBy(r => if (wrote.contains(r)) x.lease.get(r).flag.projects
        .union(if (keeps.contains(r) and sameMark(g.protMark.get(r), x.lease.get(r).flag)) g.protOn.get(r) else Set())
        else if (keeps.contains(r)) g.protOn.get(r) else Set()),
      protMark: ROLES.mapBy(r => if (wrote.contains(r)) x.lease.get(r).flag else g.protMark.get(r)),
      protEnd: tuples(ROLES, PROJECTS).mapBy(k => {
        val ends = g.protOn.get(k._1).contains(k._2) and not(keeps.contains(k._1))
          and not(wrote.contains(k._1) and sameMark(g.protMark.get(k._1), x.lease.get(k._1).flag))
        if (ends) t else g.protEnd.get(k)
      }) }
  }
  /// The answer that a sender, and a same-id retry, hears from an admission record: `acc` for a stored, received,
  /// expired or gone record, the reason of a refused or ended one, and none while it is `accepting` or absent.
  pure def ansClass(a: Adm): str =
    if (a.state == "stored" or a.state == "received" or a.state == "expired" or a.state == "gone") "acc"
    else if (a.state == "refused" or a.state == "ended") a.reason
    else ""
  /// The ghost's record of answers: a record whose answer changes to one is heard by its sender; the first is kept, and a
  /// later one that differs from it is a flip.
  pure def sendGhost(g: Ghost, x0: Store, x: Store, t: int): Ghost = {
    val newAns = 1.to(MAX_RMSGS).filter(id => ansClass(x.adm.get(id)) != "" and ansClass(x.adm.get(id)) != ansClass(x0.adm.get(id)))
    val first = newAns.filter(id => g.ans.get(id) == "")
    { ...g,
      ans: 1.to(MAX_RMSGS).mapBy(id => if (first.contains(id)) ansClass(x.adm.get(id)) else g.ans.get(id)),
      ansAt: 1.to(MAX_RMSGS).mapBy(id => if (first.contains(id)) t else g.ansAt.get(id)),
      gatedAns: g.gatedAns.union(first.filter(id => x.adm.get(id).o != 0)),
      flips: g.flips.union(newAns.filter(id => g.ans.get(id) != "" and g.ans.get(id) != ansClass(x.adm.get(id)))
        .map(id => (id, g.ans.get(id), ansClass(x.adm.get(id))))) }
  }
  pure def addPath(g: Ghost, p: str): Ghost = { ...g, paths: g.paths.union(Set(p)) }
  action emit(a: Act, st2: Store, fo2: FanOut, rs2: RoleSvc, ow2: Owners, gh2: Ghost): bool = all {
    st' = st2, fo' = fo2, rs' = rs2, ow' = ow2, gh' = protGhost(sendGhost(gh2, st, st2, now), st, st2, now),
    now' = now, bk' = bk, hasBk' = hasBk, cp' = cp, hasCp' = hasCp, act' = a, budget' = budget,
  }
  /// A disruptive event, within the trace's budget.
  action emitD(a: Act, st2: Store, fo2: FanOut, rs2: RoleSvc, ow2: Owners, gh2: Ghost): bool = all {
    budget < MAX_DISRUPT,
    st' = st2, fo' = fo2, rs' = rs2, ow' = ow2, gh' = protGhost(sendGhost(gh2, st, st2, now), st, st2, now),
    now' = now, bk' = bk, hasBk' = hasBk, cp' = cp, hasCp' = hasCp, act' = a, budget' = budget + 1,
  }

  // ===== Reads of the state =====
  def rec(s: str): MarkRec = st.recs.get(s)
  def lim(s: str): Limit = st.limits.get(s)
  pure def keyIn(m: (str, str) -> EndKey, o: str, s: str): EndKey = if (OWNERS.contains(o)) m.get((o, s)) else NOEND
  def endk(o: str, s: str): EndKey = keyIn(st.ends, o, s)
  def foOk(p: str): bool = fo.up.get(p) and fo.epoch.get(p) == st.epoch
  /// A partition does one thing at a time: a pending entry, a count read, or a record it is removing.
  def idle(p: str): bool = not(st.pending.get(p).has) and not(fo.cread.get(p).has) and not(rec(sessionOf(p)).removing)
  def alive(e: Src): bool = now - e.at < AGE
  def awake(s: str): bool = ow.phase.get(s) == "run" or ow.phase.get(s) == "suspending"
  def headIdx(p: str): int =
    st.stream.indices().filter(j => j >= st.cursor.get(p) and partOf(st.stream[j].sid) == p)
      .fold(-1, (b, j) => if (b == -1 or j < b) j else b)
  def realKept(s: str): int =
    st.copies.filter(c => c.sid == s and c.never).size() + st.rmsgs.filter(m => m.under == s).size()
  def copiesWait(s: str): bool = st.copies.exists(c => c.sid == s and c.never and c.seq > st.pos.get(s))
  def roleMailWaits(s: str): bool = st.rmsgs.exists(m => st.holder.get(m.role) == s)
  pure def viewOf(r: MarkRec): View =
    if (r.has) { has: true, standing: r.standing, n: r.n, kind: r.endKind, endN: r.endN, endAt: r.endAt } else NOVIEW
  /// Row 3's first-record check: every live context the session holds has a creation record that names o.
  def ownerNamed(s: str, o: str): bool = {
    val lc = st.ctxs.get(s).select(c => c.live)
    lc.length() > 0 and lc.foldl(true, (a, c) => a and c.owner == o)
  }

  /// Row 3: an end of N from the record's owner ends a record whose N is at or below N.
  def endTakes(o: str, s: str): bool = {
    val r = rec(s)
    val e = endk(o, s)
    e.has and r.has and o == r.owner and e.n >= r.n
  }
  /// A mark of the owner at or below N is counted, or read for its count, and its record not yet created.
  def createPending(s: str, n: int, o: str): bool = {
    val pe = st.pending.get(partOf(s))
    val cr = fo.cread.get(partOf(s))
    (pe.has and pe.op == "create" and pe.sid == s and pe.n <= n and pe.owner == o)
      or (cr.has and cr.op == "create" and cr.sid == s and cr.n <= n and cr.owner == o)
  }
  def markAheadAtOrBelow(s: str, n: int, o: str): bool =
    st.stream.indices().exists(j => j >= st.cursor.get(partOf(s)) and st.stream[j].kind == "mark"
      and st.stream[j].sid == s and st.stream[j].n <= n and st.stream[j].owner == o and alive(st.stream[j]))
  /// Row 3: an end seen before its mark is held, so the mark of its N or below takes no record.
  def endHeld(o: str, s: str): bool = {
    val e = endk(o, s)
    e.has and not(rec(s).has) and ownerNamed(s, o) and (markAheadAtOrBelow(s, e.n, o) or createPending(s, e.n, o))
  }
  /// The end key is one that a record takes, or will take when its mark applies.
  def endWillBeTaken(o: str, s: str): bool = endTakes(o, s) or endHeld(o, s)
  /// Row 3: an end key is deleted only once the stream's age has passed since it was written.
  def endDead(o: str, s: str): bool = {
    val e = endk(o, s)
    e.has and not(endTakes(o, s)) and not(createPending(s, e.n, o)) and now >= e.at + AGE
  }
  /// What a mark of N by owner o meets when it applies: an end of its owner at or above N.
  def heldEndFor(s: str, n: int, o: str): bool = endk(o, s).has and endk(o, s).n >= n

  // ===== Writes =====
  /// Puts end.<o>.<s>. The writer's guard read is a direct get that can lag; a stale revision is refused and
  /// read again, so the put that lands is the one at the current revision.
  def putEnd(o: str, s: str, n: int, kind: str, by: str, intent: bool): Store = {
    val r = st.rev + 1
    { ...st, rev: r,
      prevEnds: st.prevEnds.set((o, s), endk(o, s)),
      ends: st.ends.set((o, s), { has: true, n: n, kind: kind, by: by, rev: r, at: now }),
      endIntent: if (intent) st.endIntent.set(s, imax(st.endIntent.get(s), n)) else st.endIntent }
  }
  def earlyMarks(s: str, n: int): Set[(str, int)] =
    if (rec(s).has and rec(s).n == n) gh.early else gh.early.union(Set((s, n)))
  /// Each write of mark.<sid> is the stream's next message, so it moves the subject's last sequence.
  def setRec(s: str, r: MarkRec): Store =
    { ...st, rev: st.rev + 1, markSeq: st.markSeq.set(s, st.rev + 1), recs: st.recs.set(s, r), prevRecs: st.prevRecs.set(s, rec(s)) }
  pure def setRecOf(x: Store, s: str, r: MarkRec): Store =
    { ...x, rev: x.rev + 1, markSeq: x.markSeq.set(s, x.rev + 1), recs: x.recs.set(s, r), prevRecs: x.prevRecs.set(s, x.recs.get(s)) }
  pure def freeUnits(l: Limit, k: int, rev: int): Limit =
    if (l.has and k > 0) { ...l, units: imax(0, l.units - k), rev: rev } else l
  /// The context a copy is stored to: the session's first live context, or 0 where it holds none (no copy).
  pure def copyCtx(x: Store, s: str): int = x.ctxs.get(s).foldl(0, (a, c) => if (a == 0 and c.live) c.seq else a)
  /// A copy or a row 11 gap marker stored with Nats-TTL never and counted in limit.<s>.
  pure def keptCopy(x: Store, s: str, isGap: bool, t: int): Store = {
    val l = x.limits.get(s)
    val seq = x.mseq.get(s) + 1
    val cs = copyCtx(x, s)
    if (cs == 0) { ...x, mseq: x.mseq.set(s, seq) }
    else { ...x, rev: x.rev + 1, mseq: x.mseq.set(s, seq),
      copies: x.copies.union(Set({ sid: s, seq: seq, gap: isGap, never: true, counted: true, at: t, cseq: cs })),
      limits: x.limits.set(s, { has: true, units: l.units + 1, charges: l.charges, rev: x.rev + 1 }) }
  }
  /// A copy to a session with no standing mark keeps Nats-TTL 72h and takes no count.
  pure def ordinaryCopy(x: Store, s: str, t: int): Store = {
    val seq = x.mseq.get(s) + 1
    val cs = copyCtx(x, s)
    { ...x, mseq: x.mseq.set(s, seq),
      copies: if (cs == 0) x.copies else x.copies.union(Set({ sid: s, seq: seq, gap: false, never: false, counted: false, at: t, cseq: cs })) }
  }
  /// Row 6: the gap marker after the deletes of (b) or (c), or of an (a) retirement, keeps Nats-TTL 72h and takes no count.
  pure def withEndGap(x: Store, s: str, t: int, cs: int): Store = {
    val seq = x.mseq.get(s) + 1
    { ...x, mseq: x.mseq.set(s, seq),
      copies: x.copies.union(Set({ sid: s, seq: seq, gap: true, never: false, counted: false, at: t, cseq: cs })) }
  }
  /// Row 3 (v67) and R3-H2: the end's context cleanup touches a context only where its creation record names the
  /// end's owner and is under the identity, and at or below the sequence, that the end's first application stored.
  pure def fenced(c: Ctx, o: str, r: MarkRec): bool = c.owner == o and c.cid == r.fenceCid and c.seq <= r.fenceSeq
  pure def cleanupGone(x: Store, s: str, o: str, r: MarkRec): Set[Copy] = {
    val hit = x.ctxs.get(s).foldl(Set(), (a, c) => if (fenced(c, o, r)) a.union(Set(c.seq)) else a)
    x.copies.filter(c => c.sid == s and (c.never or not(c.gap)) and hit.contains(c.cseq))
  }
  /// The cleanup: deletes the fenced contexts' copies, freeing their count, requests their retirement, and, where
  /// `gap`, stores the gap marker on the first of them.
  pure def endCleanup(x: Store, s: str, o: str, r: MarkRec, t: int, gap: bool): Store = {
    val gone = cleanupGone(x, s, o, r)
    val k = gone.filter(c => c.counted).size()
    val first = x.ctxs.get(s).foldl(0, (a, c) => if (a == 0 and fenced(c, o, r)) c.seq else a)
    val x2 = { ...x, rev: x.rev + 1, copies: x.copies.exclude(gone), limits: x.limits.set(s, freeUnits(x.limits.get(s), k, x.rev + 1)),
      ctxs: x.ctxs.set(s, x.ctxs.get(s).foldl(List(), (a, c) => a.append(if (fenced(c, o, r)) { ...c, live: false } else c))) }
    if (gap and first != 0) withEndGap(x2, s, t, first) else x2
  }
  /// The ghost's check: a cleanup touches a context born after the end's first application.
  def touchesNew(s: str, o: str, r: MarkRec): bool =
    st.ctxs.get(s).foldl(false, (a, c) => a or (fenced(c, o, r) and c.born > gh.endBorn.get(s)
      and (c.live or st.copies.exists(cp => cp.sid == s and cp.cseq == c.seq and (cp.never or not(cp.gap))))))
  /// Takes the charge of publication id out of limit.<s> by compare-and-set.
  pure def releaseId(x: Store, s: str, id: int): Store =
    if (s == "") x
    else {
      val l = x.limits.get(s)
      if (l.has and l.charges.contains(id))
        { ...x, rev: x.rev + 1, released: x.released.union(Set(id)),
          limits: x.limits.set(s, { ...l, charges: l.charges.exclude(Set(id)), rev: x.rev + 1 }) }
      else x
    }

  // ===== The owner (rows 1, 2, 3, 6, 7, 15) =====
  /// The owner's mark names the projects that the session's token sees; two marks of one session can name different
  /// sets.
  action ownerSuspendWith(s: str, ps: Set[str]): bool = {
    val n = ow.n.get(s) + 1
    all {
      not(ow.gone.get(s)), ow.phase.get(s) == "run", n <= MAX_N, st.stream.length() < MAX_SRC, not(st.ended.get(s)),
      emit(A("ownerSuspend", s, n),
        { ...st, stream: st.stream.append({ kind: "mark", sid: s, n: n, at: now, owner: ownerOf(s), rewrite: false, projects: ps,
          gen: ow.gen.get(s) }) },
        fo, rs, { ...ow, n: ow.n.set(s, n), phase: ow.phase.set(s, "suspending"), projects: ow.projects.set(s, ps) }, gh),
    }
  }
  action ownerSuspend(s: str): bool = ownerSuspendWith(s, Set("pa", "pb"))
  /// A retry, or a restart that republishes the last intent: the same mark with the same N.
  action ownerRepublish(s: str): bool = all {
    not(ow.gone.get(s)), ow.phase.get(s) == "suspending" or ow.phase.get(s) == "suspended", st.stream.length() < MAX_SRC,
    emit(A("ownerRepublish", s, ow.n.get(s)),
      { ...st, stream: st.stream.append({ kind: "mark", sid: s, n: ow.n.get(s), at: now, owner: ownerOf(s), rewrite: false,
        projects: ow.projects.get(s), gen: ow.gen.get(s) }) },
      fo, rs, ow, gh),
  }
  /// Row 2 (v84): the owner freezes only after an applied answer with no unhandled copy below P and the role service's
  /// "none waits" answer naming its current N, whose order is not older than the session's last claim; never between
  /// fan-out's answer and the role service's.
  def gFanoutAnswered(s: str): bool =
    not(ow.gone.get(s)) and ow.phase.get(s) == "suspending" and not(st.ended.get(s))
      and st.ans.get(s) == { kind: "applied", n: ow.n.get(s), clean: true }
  def gFreeze(s: str): bool = {
    val a = st.rans.get(s)
    gFanoutAnswered(s) and a.has and a.n == ow.n.get(s) and a.none and a.order >= st.claimOrder.get(s)
  }
  /// Row 2: the owner never freezes an agent while a role message of a project the mark names waits for it uncounted.
  def freezeGhost(s: str): Ghost =
    { ...gh, badFreeze: gh.badFreeze or st.rmsgs.exists(m => st.holder.get(m.role) == s and m.under != s and rec(s).projects.contains(m.proj)) }
  def frozenOw(s: str): Owners =
    { ...ow, phase: ow.phase.set(s, "suspended"), present: ow.present.set(s, false), lastSeen: ow.lastSeen.set(s, now) }
  action ownerFreeze(s: str): bool = all {
    gFreeze(s),
    emit(A("ownerFreeze", s, ow.n.get(s)), st, fo, rs, frozenOw(s), freezeGhost(s)),
  }
  /// Not in the protocol's steps: the owner side of row 2 that INFRA-9380 has not agreed, freezing on fan-out's answer
  /// alone. Only the scripted observation of what the role service's answer protects drives it.
  action ownerFreezeOnFanoutAnswer(s: str): bool = all {
    gFanoutAnswered(s),
    emit(A("ownerFreezeOnFanoutAnswer", s, ow.n.get(s)), st, fo, rs, frozenOw(s), freezeGhost(s)),
  }
  def abandonSt(s: str): Store = putEnd(ownerOf(s), s, ow.n.get(s), "a", "owner", true)
  /// Rows 2 and 6: an abandoned suspend puts end (a) and leaves the agent running.
  action ownerAbandon(s: str): bool = all {
    not(ow.gone.get(s)), ow.phase.get(s) == "suspending",
    emit(A("ownerAbandon", s, ow.n.get(s)), abandonSt(s), fo, rs,
      { ...ow, phase: ow.phase.set(s, "run") }, { ...gh, early: earlyMarks(s, ow.n.get(s)) }),
  }
  /// Row 2: on "refused at the cap" the owner abandons the suspend and removes the mark. Fix R2-G2: it does
  /// the same on "refused, not the session's owner", so a copy of the mark that a later creation record lets
  /// through meets its end.
  def gOnRefusal(s: str): bool = {
    val a = st.ans.get(s)
    not(ow.gone.get(s)) and ow.phase.get(s) == "suspending" and a.n == ow.n.get(s) and (a.kind == "refused" or a.kind == "notOwner")
  }
  action ownerOnRefusal(s: str): bool = all {
    gOnRefusal(s),
    emit(A("ownerAbandonsOnRefusal", s, ow.n.get(s)), abandonSt(s), fo, rs,
      { ...ow, phase: ow.phase.set(s, "run") }, { ...gh, early: earlyMarks(s, ow.n.get(s)) }),
  }
  def resumeOw(s: str): Owners =
    { ...ow, phase: ow.phase.set(s, "run"), present: ow.present.set(s, true), lastSeen: ow.lastSeen.set(s, now) }
  action ownerResume(s: str): bool = all {
    not(ow.gone.get(s)), ow.phase.get(s) == "suspended",
    emit(A("ownerResume", s, ow.n.get(s)), putEnd(ownerOf(s), s, ow.n.get(s), "a", "owner", true), fo, rs,
      resumeOw(s), { ...gh, early: earlyMarks(s, ow.n.get(s)) }),
  }
  /// Row 7: the owner treats a wake for a marked session as a resume request and ignores one for a session it
  /// holds running.
  action ownerWoken(s: str): bool = all {
    not(ow.gone.get(s)), st.wake.get(s),
    if (ow.phase.get(s) == "suspended")
      emit(A("ownerWokenResumes", s, ow.n.get(s)),
        { ...putEnd(ownerOf(s), s, ow.n.get(s), "a", "owner", true), wake: st.wake.set(s, false) }, fo, rs, resumeOw(s),
        { ...gh, early: earlyMarks(s, ow.n.get(s)), wokeForMail: gh.wokeForMail or copiesWait(s),
          wokeForRoleMail: gh.wokeForRoleMail or roleMailWaits(s) })
    else
      emit(A("ownerIgnoresWake", s, 0), { ...st, wake: st.wake.set(s, false) }, fo, rs, ow, gh),
  }
  action ownerDelete(s: str): bool = {
    val ph = ow.phase.get(s)
    all {
      not(ow.gone.get(s)), ph == "run" or ph == "suspending" or ph == "suspended",
      emit(A("ownerDelete", s, ow.n.get(s)),
        if (ph == "run") st else putEnd(ownerOf(s), s, ow.n.get(s), "b", "owner", true),
        fo, rs, { ...ow, phase: ow.phase.set(s, "deleted"), present: ow.present.set(s, false) },
        if (ph == "run") gh else { ...gh, early: earlyMarks(s, ow.n.get(s)) }),
    }
  }
  /// The owner and its agent are gone with no end written: the operator's case.
  action ownerGone(s: str): bool = {
    val ph = ow.phase.get(s)
    all {
      not(ow.gone.get(s)), ph == "run" or ph == "suspending" or ph == "suspended",
      emitD(A("ownerGone", s, ow.n.get(s)), st, fo, rs,
        { ...ow, gone: ow.gone.set(s, true), phase: ow.phase.set(s, "deleted"), present: ow.present.set(s, false) }, gh),
    }
  }
  /// Row 15: when its wake lane shows the restored stream's new epoch, the owner writes again every mark it
  /// holds, with a higher suspend number.
  action ownerRewrite(s: str): bool = {
    val ph = ow.phase.get(s)
    val holds = ph == "suspending" or ph == "suspended"
    val n = ow.n.get(s) + 1
    all {
      not(ow.gone.get(s)), ow.seenEpoch.get(s) != st.epoch, not(holds) or st.stream.length() < MAX_SRC + 2,
      emit(A("ownerRewrite", s, if (holds) n else 0),
        if (holds) { ...st, stream: st.stream.append({ kind: "mark", sid: s, n: n, at: now, owner: ownerOf(s), rewrite: true,
          projects: ow.projects.get(s), gen: ow.gen.get(s) }) } else st,
        fo, rs,
        { ...ow, seenEpoch: ow.seenEpoch.set(s, st.epoch),
          n: if (holds) ow.n.set(s, n) else ow.n,
          phase: if (holds) ow.phase.set(s, "suspending") else ow.phase }, gh),
    }
  }
  /// Another owner writes an end under its own token for this session (its grant allows end.<its token>.*).
  action foreignEnd(s: str): bool = { nondet n = 1.to(MAX_N).oneOf() foreignEndWith(s, n) }
  action foreignEndWith(s: str, n: int): bool = all {
    ow.foreign < MAX_FOREIGN,
    emitD(A("foreignEnd", s, n), putEnd(otherOwner(s), s, n, "a", "owner", false), fo, rs,
      { ...ow, foreign: ow.foreign + 1 }, gh),
  }
  /// Another owner publishes a mark for a session it does not own, on its own subject.
  action foreignMark(s: str): bool = { nondet n = 1.to(MAX_N).oneOf() foreignMarkWith(s, n) }
  action foreignMarkWith(s: str, n: int): bool = all {
    ow.foreignMarks < MAX_FOREIGN, st.stream.length() < MAX_SRC,
    emitD(A("foreignMark", s, n),
      { ...st, stream: st.stream.append({ kind: "mark", sid: s, n: n, at: now, owner: otherOwner(s), rewrite: false, projects: Set("pa"),
        gen: 0 }) },
      fo, rs, { ...ow, foreignMarks: ow.foreignMarks + 1 }, gh),
  }

  // ===== The operator (row 3): reads mark.* and end.*.* by direct get, which can lag a write =====
  action operatorRead(s: str): bool = {
    nondet lagRec = Set(false, true).oneOf()
    nondet lagKey = Set(false, true).oneOf()
    operatorReadWith(s, lagRec, lagKey)
  }
  action operatorReadWith(s: str, lagRec: bool, lagKey: bool): bool = {
    val r = if (lagRec) st.prevRecs.get(s) else rec(s)
    val k = if (lagKey) keyIn(st.prevEnds, r.owner, s) else endk(r.owner, s)
    all {
      ow.gone.get(s), rec(s).has, rec(s).standing, not(endTakes(rec(s).owner, s)), not(ow.op.get(s).has),
      emit(A("operatorRead", s, r.n), st, fo, rs,
        { ...ow, op: ow.op.set(s, { has: true, standing: r.has and r.standing, n: r.n, owner: r.owner, keyHas: k.has, keyRev: k.rev }) }, gh),
    }
  }
  action operatorWrite(s: str): bool = {
    val o = ow.op.get(s)
    val cur = endk(o.owner, s)
    val fresh = cur.has == o.keyHas and (not(cur.has) or cur.rev == o.keyRev)
    all {
      o.has,
      if (o.standing and fresh)
        emit(A("operatorWrite", s, o.n), putEnd(o.owner, s, o.n, "b", "operator", true), fo, rs,
          { ...ow, op: ow.op.set(s, NOOP) }, gh)
      else
        emit(A("operatorReadAgain", s, o.n), st, fo, rs, { ...ow, op: ow.op.set(s, NOOP) }, gh),
    }
  }

  // ===== The session and its senders =====
  action handle(s: str): bool = all {
    awake(s), ow.present.get(s), st.pos.get(s) < st.mseq.get(s),
    emit(A("sessionHandles", s, st.pos.get(s) + 1), { ...st, pos: st.pos.set(s, st.pos.get(s) + 1) }, fo, rs, ow, gh),
  }
  action presenceLapse(s: str): bool = all {
    awake(s), ow.present.get(s),
    emitD(A("presenceLapses", s, 0), st, fo, rs,
      { ...ow, present: ow.present.set(s, false), lastSeen: ow.lastSeen.set(s, now) }, gh),
  }
  action presenceBack(s: str): bool = all {
    awake(s), not(ow.present.get(s)),
    emit(A("presenceBack", s, 0), st, fo, rs,
      { ...ow, present: ow.present.set(s, true), lastSeen: ow.lastSeen.set(s, now) }, gh),
  }
  action sendMsg(s: str): bool = all {
    st.stream.length() < MAX_SRC,
    emit(A("sendToSession", s, st.stream.length()),
      { ...st, stream: st.stream.append({ kind: "msg", sid: s, n: 0, at: now, owner: "", rewrite: false, projects: Set(), gen: 0 }) },
      fo, rs, ow, gh),
  }
  /// The session ends by its own stored retirement of its contexts, which only a running agent does: end (c).
  /// An owner between steps of a suspend sees the end and abandons the suspend.
  action sessionEnd(s: str): bool = {
    val ph = ow.phase.get(s)
    all {
      not(st.ended.get(s)), awake(s), not(ow.gone.get(s)),
      emitD(A("sessionEnds", s, 0), { ...st, ended: st.ended.set(s, true) }, fo, rs,
        { ...ow, phase: ow.phase.set(s, if (ph == "run") "ended" else ph), present: ow.present.set(s, false) }, gh),
    }
  }
  /// Row 6: a session comes back after (b) or (c); its owner marks it again with a higher suspend number. Row 3: one that
  /// had a (b) end returns as a new actor under a new binding generation.
  action sessionReturns(s: str): bool = {
    val ph = ow.phase.get(s)
    all {
      not(ow.gone.get(s)), (st.ended.get(s) and (ph == "run" or ph == "ended")) or ph == "deleted",
      emit(A("sessionReturns", s, 0), { ...st, ended: st.ended.set(s, false) }, fo, rs,
        { ...ow, phase: ow.phase.set(s, "run"), present: ow.present.set(s, true), lastSeen: ow.lastSeen.set(s, now),
          gen: if (ph == "deleted") ow.gen.set(s, ow.gen.get(s) + 1) else ow.gen },
        { ...gh, returned: gh.returned.union(Set(s)) }),
    }
  }
  /// Registration writes a context's creation record once; a second context can name another owner or none.
  action contextCreated(s: str): bool = {
    nondet o = (if (st.ctxs.get(s).length() == 0) Set(ownerOf(s), "-") else Set(ownerOf(s), otherOwner(s), "-")).oneOf()
    contextCreatedWith(s, o)
  }
  pure def newCtx(o: str, seq: int, cid: int, born: int): Ctx = { owner: o, seq: seq, cid: cid, live: true, born: born }
  action contextCreatedWith(s: str, o: str): bool = all {
    st.ctxs.get(s).length() < 2, st.ctxs.get(s).length() > 0 or o != otherOwner(s),
    emitD(A("contextCreated", s, st.cseq + 1),
      { ...st, cseq: st.cseq + 1, ctxs: st.ctxs.set(s, st.ctxs.get(s).append(newCtx(o, st.cseq + 1, st.cid, gh.ctxBorn + 1))) },
      fo, rs, ow, { ...gh, ctxBorn: gh.ctxBorn + 1 }),
  }
  /// R3-H2's flip-back: a retired context's id is registered again, as when an operator moves a daemon entry's
  /// project away and back; the new creation record has a new, higher sequence.
  action contextRecreated(s: str): bool = {
    nondet i = st.ctxs.get(s).indices().oneOf()
    nondet o = Set(ownerOf(s), otherOwner(s), "-").oneOf()
    contextRecreatedWith(s, i, o)
  }
  action contextRecreatedWith(s: str, i: int, o: str): bool = all {
    i >= 0, i < st.ctxs.get(s).length(), not(st.ctxs.get(s)[i].live),
    emitD(A("contextRecreated", s, st.cseq + 1),
      { ...st, cseq: st.cseq + 1, ctxs: st.ctxs.set(s, st.ctxs.get(s).replaceAt(i, newCtx(o, st.cseq + 1, st.cid, gh.ctxBorn + 1))) },
      fo, rs, ow, { ...gh, ctxBorn: gh.ctxBorn + 1 }),
  }

  // ===== Fan-out (rows 2 to 7, 11, 13, 15), one process for each partition =====
  def gRead(p: str): bool = foOk(p) and idle(p) and headIdx(p) >= 0
  action fanRead(p: str): bool = all { gRead(p), readEntry(p, headIdx(p), false) }
  /// Row 2 and row 3 differ on whether a same-N retry rewrites mark.<sid> (an open point of the mechanism): this read
  /// rewrites it, at a new sequence, with the same content.
  action fanReadRewriting(p: str): bool = all { gRead(p), readEntry(p, headIdx(p), true) }
  action readEntry(p: str, j: int, rewriteSameN: bool): bool = {
    val e = st.stream[j]
    val s = e.sid
    val r = rec(s)
    val l = lim(s)
    val adv = st.cursor.set(p, j + 1)
    val room = l.units + l.charges.size() + 1 <= LIMIT
    val seq = st.mseq.get(s) + 1
    val clean = st.pos.get(s) >= st.mseq.get(s)
    if (not(alive(e))) {
      if (e.kind == "msg" and r.standing and room)
        emit(A("fanGapMarker", s, seq), { ...keptCopy(st, s, true, now), cursor: adv }, fo, rs, ow, gh)
      else if (e.kind == "msg")
        emit(A("fanGapUnkept", s, seq), { ...st, cursor: adv, mseq: st.mseq.set(s, seq) }, fo, rs, ow, gh)
      else
        emit(A("fanMarkGone", s, e.n), { ...st, cursor: adv }, fo, rs, ow, gh)
    } else if (e.kind == "msg") {
      if (r.standing and room)
        // Row 7: a copy that reaches the marked session stores a wake.
        emit(A("fanCopyKept", s, seq), { ...keptCopy(st, s, false, now), cursor: adv, wake: st.wake.set(s, true) }, fo, rs, ow, gh)
      else if (r.standing)
        emit(A("fanCopyRefused", s, j), { ...st, cursor: adv }, fo, rs, ow, gh)
      else
        emit(A("fanCopy", s, seq), { ...ordinaryCopy(st, s, now), cursor: adv }, fo, rs, ow, gh)
    } else if (r.has and e.owner != r.owner) {
      // Row 3: where a record exists, a mark from any other writer changes nothing.
      emit(A("fanForeignMark", s, e.n), { ...st, cursor: adv }, fo, rs, ow, gh)
    } else if (not(r.has) and not(ownerNamed(s, e.owner))) {
      // Row 3: no first record unless every context's creation record names the mark's owner; refused,
      // "not the session's owner", on that owner's lane.
      emit(A("fanRefuseNotOwner", s, e.n),
        { ...st, cursor: adv, ans: if (e.owner == ownerOf(s)) st.ans.set(s, { kind: "notOwner", n: e.n, clean: false }) else st.ans },
        fo, rs, ow, { ...gh, refusedNotOwner: true, foreignRefused: gh.foreignRefused or e.owner != ownerOf(s) })
    } else if (r.has and not(r.standing) and e.n <= r.n) {
      // Row 3: a mark at or below the N of its owner's ended record does not take it again; answered ended.
      emit(A("fanMarkOfEndedRecord", s, e.n),
        { ...st, cursor: adv, ans: st.ans.set(s, { kind: "ended", n: e.n, clean: false }) },
        fo, rs, ow, { ...gh, endedOlderMark: true })
    } else if (heldEndFor(s, e.n, e.owner) and (not(r.has) or e.n > r.n)) {
      // Row 3: the mark of a held end takes no record and is answered ended.
      emit(A("fanMarkEndedAtOnce", s, e.n),
        { ...st, cursor: adv, ans: st.ans.set(s, { kind: "ended", n: e.n, clean: false }) },
        fo, rs, ow, { ...gh, heldEndNoRecord: true })
    } else if (r.has and e.n > r.n) {
      emit(A("fanRetake", s, e.n),
        { ...setRec(s, { ...r, standing: true, n: e.n, owner: e.owner, p: seq, floor: imax(r.floor, st.pos.get(s)), since: st.rev + 1,
            projects: e.projects, gen: e.gen,
            endKind: "", endN: 0, endBy: "", endOwner: "", endAt: 0, deletesDone: false, retired: false, removing: false }),
          rev: st.rev + 1, cursor: adv, ans: st.ans.set(s, { kind: "applied", n: e.n, clean: clean }),
          wake: if (clean) st.wake else st.wake.set(s, true) },
        fo, rs, ow,
        { ...gh, retaken: gh.retaken or not(r.standing), restoredMarkRetaken: gh.restoredMarkRetaken or (e.rewrite and gh.restores > 0),
          returnedMarked: gh.returnedMarked or gh.returned.contains(s) })
    } else if (r.has and e.n == r.n and rewriteSameN and r.standing) {
      emit(A("fanRewritesSameN", s, e.n),
        { ...setRec(s, r), cursor: adv, ans: st.ans.set(s, { kind: "applied", n: e.n, clean: st.pos.get(s) >= r.p - 1 }) }, fo, rs, ow,
        { ...gh, sameNRewrite: true })
    } else if (r.has and e.n == r.n) {
      emit(A("fanAnswerAgain", s, e.n),
        { ...st, cursor: adv, ans: st.ans.set(s, { kind: "applied", n: e.n, clean: st.pos.get(s) >= r.p - 1 }) }, fo, rs, ow, gh)
    } else if (r.has) {
      emit(A("fanIgnoreOlderMark", s, e.n), { ...st, cursor: adv }, fo, rs, ow, gh)
    } else if (st.count >= CAP) {
      emit(A("fanRefuseAtCap", s, e.n), { ...st, cursor: adv, ans: st.ans.set(s, { kind: "refused", n: e.n, clean: false }) },
        fo, rs, ow, { ...gh, refused: true })
    } else {
      // Row 3: the count changes by compare-and-set; fan-out reads the count key first.
      emit(A("fanCountRead", s, e.n), st,
        { ...fo, cread: fo.cread.set(p, { has: true, op: "create", sid: s, n: e.n, owner: e.owner, p: seq, count: st.count, rev: st.countRev, j: j,
          projects: e.projects, gen: e.gen }) },
        rs, ow, { ...gh, unnamedFirstRecord: gh.unnamedFirstRecord or not(ownerNamed(s, e.owner)) })
    }
  }
  /// The compare-and-set on the count key at the revision fan-out read; it also writes the pending entry. Another
  /// partition's write in between makes it fail, and fan-out reads again.
  def gCountWrite(p: str): bool = foOk(p) and fo.cread.get(p).has and not(st.pending.get(p).has)
  action fanCountWrite(p: str): bool = {
    val c = fo.cread.get(p)
    val s = c.sid
    val fo2 = { ...fo, cread: fo.cread.set(p, NOCREAD) }
    all {
      gCountWrite(p),
      if (c.rev != st.countRev)
        emit(A("fanCountConflict", s, c.n), st, fo2, rs, ow, { ...gh, countConflict: true })
      else if (c.op == "create")
        emit(A("fanCountCreate", s, c.n),
          { ...st, cursor: st.cursor.set(p, c.j + 1), count: st.count + 1, countRev: st.countRev + 1,
            slots: st.slots.set(s, st.slots.get(s) + 1),
            pending: st.pending.set(p, { has: true, sid: s, op: "create", n: c.n, owner: c.owner, p: c.p, projects: c.projects, gen: c.gen }) },
          fo2, rs, ow, { ...gh, twoRecords: gh.twoRecords or st.count + 1 >= 2 })
      else
        emit(A("fanCountDelete", s, c.n),
          { ...st, count: st.count - 1, countRev: st.countRev + 1, slots: st.slots.set(s, st.slots.get(s) - 1),
            pending: st.pending.set(p, { has: true, sid: s, op: "delete", n: c.n, owner: c.owner, p: 0, projects: Set(), gen: 0 }) },
          fo2, rs, ow, gh),
    }
  }
  /// Row 3: the pending create names the mark's N, owner token, P and lane, so a replay finishes it from the
  /// entry alone, also when the stream's age has removed the mark's source.
  def gCreate(p: str): bool = foOk(p) and st.pending.get(p).has and st.pending.get(p).op == "create"
  action fanCreate(p: str): bool = {
    val pe = st.pending.get(p)
    val s = pe.sid
    val clean = st.pos.get(s) >= pe.p - 1
    all {
      gCreate(p),
      emit(A("fanCreateRecord", s, pe.n),
        { ...setRec(s, { ...NOREC, has: true, standing: true, n: pe.n, owner: pe.owner, p: pe.p, floor: st.pos.get(s), since: st.rev + 1,
            projects: pe.projects, gen: pe.gen }),
          rev: st.rev + 1, countRev: st.countRev + 1, pending: st.pending.set(p, NOPENDING),
          ans: st.ans.set(s, { kind: "applied", n: pe.n, clean: clean }),
          wake: if (clean) st.wake else st.wake.set(s, true) },
        fo, rs, ow, { ...gh, returnedMarked: gh.returnedMarked or gh.returned.contains(s) }),
    }
  }
  def gApplyEnd(o: str, s: str): bool = foOk(partOf(s)) and idle(partOf(s)) and rec(s).standing and endTakes(o, s)
  /// Row 3: the end sets the record's N to its own N, so taken.<sid> and row 13's match hold.
  action fanApplyEnd(o: str, s: str): bool = {
    val e = endk(o, s)
    val r = rec(s)
    val p = partOf(s)
    all {
      gApplyEnd(o, s),
      emit(A("fanApplyEnd", s, e.n),
        { ...setRec(s, { ...r, standing: false, n: e.n, endKind: e.kind, endN: e.n, endBy: e.by, endOwner: o, endAt: now, deletesDone: false, retired: false,
            fenceOwner: o, fenceN: e.n, fenceCid: st.cid, fenceSeq: st.cseq }),
          ans: st.ans.set(s, { kind: "ended", n: e.n, clean: false }) },
        fo, rs, ow,
        { ...gh, earlyEndApplied: gh.earlyEndApplied or gh.early.contains((s, e.n)), endBorn: gh.endBorn.set(s, gh.ctxBorn),
          endTimes: gh.endTimes.set(s, gh.endTimes.get(s).union(Set(now))),
          longStopEndApplied: gh.longStopEndApplied or (fo.stoppedAt.get(p) >= 0 and fo.stoppedAt.get(p) <= e.at
            and fo.startedAt.get(p) > e.at and fo.startedAt.get(p) - e.at >= AGE),
          bEndWhileMailWaits: gh.bEndWhileMailWaits or (e.kind == "b" and st.rmsgs.exists(m => m.under == s)) }),
    }
  }
  def gDropEnd(o: str, s: str): bool = foOk(partOf(s)) and idle(partOf(s)) and endDead(o, s)
  action fanDropEnd(o: str, s: str): bool = all {
    gDropEnd(o, s),
    emit(A("fanDeleteEndKey", s, endk(o, s).n),
      { ...st, rev: st.rev + 1, prevEnds: st.prevEnds.set((o, s), endk(o, s)), ends: st.ends.set((o, s), NOEND) },
      fo, rs, ow, { ...gh, staleWrong: gh.staleWrong or endWillBeTaken(o, s) }),
  }
  def gEndC(s: str): bool = foOk(partOf(s)) and idle(partOf(s)) and st.ended.get(s) and rec(s).standing
  action fanEndC(s: str): bool = all {
    gEndC(s),
    emit(A("fanWritesEndC", s, rec(s).n),
      setRec(s, { ...rec(s), standing: false, endKind: "c", endN: rec(s).n, endBy: "fanout", endOwner: rec(s).owner, endAt: now, deletesDone: false,
        fenceOwner: rec(s).owner, fenceN: rec(s).n, fenceCid: st.cid, fenceSeq: st.cseq }),
      fo, rs, ow, { ...gh, endBorn: gh.endBorn.set(s, gh.ctxBorn), endTimes: gh.endTimes.set(s, gh.endTimes.get(s).union(Set(now))) }),
  }
  def gBC(s: str): bool = {
    val r = rec(s)
    foOk(partOf(s)) and idle(partOf(s)) and r.has and not(r.standing) and (r.endKind == "b" or r.endKind == "c") and not(r.deletesDone)
  }
  action fanBC(s: str): bool = all {
    gBC(s),
    emit(A("fanDeletesAfterBC", s, rec(s).n),
      setRecOf(endCleanup(st, s, rec(s).endOwner, rec(s), now, true), s, { ...rec(s), deletesDone: true }), fo, rs, ow,
      { ...gh, newCtxTouched: gh.newCtxTouched or touchesNew(s, rec(s).endOwner, rec(s)) }),
  }
  /// R3-H2: after a restart fan-out reads end.> again and replays each (b) end that the record took; the replay's
  /// cleanup is the first application's, fenced the same way, also where a newer mark has taken the record. With
  /// no record there is no stored fence, so the replay touches nothing.
  def gReplayEnd(o: str, s: str): bool = {
    val e = endk(o, s)
    val r = rec(s)
    foOk(partOf(s)) and idle(partOf(s)) and fo.replay.contains(s) and e.has and e.kind == "b"
      and (r.has implies (r.fenceOwner == o and e.n <= r.fenceN))
  }
  /// A context of the end's owner, born after the end's first application, holds copies at the replay.
  def newKeptAtReplay(s: str, o: str): bool =
    st.ctxs.get(s).foldl(false, (a, c) => a or (c.live and c.owner == o and c.born > gh.endBorn.get(s)
      and st.copies.exists(cp => cp.sid == s and cp.cseq == c.seq and not(cp.gap))))
  action fanReplayEnd(o: str, s: str): bool = {
    val r = rec(s)
    all {
      gReplayEnd(o, s),
      emit(A("fanReplaysEnd", s, endk(o, s).n), endCleanup(st, s, o, r, now, cleanupGone(st, s, o, r) != Set()),
        { ...fo, replay: fo.replay.exclude(Set(s)) }, rs, ow,
        { ...gh, newCtxTouched: gh.newCtxTouched or touchesNew(s, o, r), flipBackKept: gh.flipBackKept or newKeptAtReplay(s, o) }),
    }
  }
  def gFloor(s: str): bool = foOk(partOf(s)) and idle(partOf(s)) and rec(s).has and st.pos.get(s) > rec(s).floor
  action fanFloor(s: str): bool = {
    val r = rec(s)
    nondet v = (r.floor + 1).to(imax(r.floor + 1, st.pos.get(s))).oneOf()
    all { gFloor(s), emit(A("fanRaisesFloor", s, v), setRec(s, { ...r, floor: v }), fo, rs, ow, gh) }
  }
  def gDelHandled(s: str): bool =
    foOk(partOf(s)) and idle(partOf(s)) and rec(s).has and st.copies.exists(c => c.sid == s and c.never and c.seq <= rec(s).floor)
  action fanDelHandled(s: str): bool = {
    val gone = st.copies.filter(c => c.sid == s and c.never and c.seq <= rec(s).floor)
    val k = gone.filter(c => c.counted).size()
    all {
      gDelHandled(s),
      emit(A("fanDeletesHandled", s, k),
        { ...st, rev: st.rev + 1, copies: st.copies.exclude(gone), limits: st.limits.set(s, freeUnits(lim(s), k, st.rev + 1)) },
        fo, rs, ow, gh),
    }
  }
  /// Row 15: when a marked session's mailbox holds no counted record, fan-out sets the copy count to zero.
  def gZeroCopies(s: str): bool =
    foOk(partOf(s)) and idle(partOf(s)) and rec(s).has and lim(s).has and lim(s).units > 0
      and not(st.copies.exists(c => c.sid == s and c.counted))
  action fanZeroCopies(s: str): bool = all {
    gZeroCopies(s),
    emit(A("fanZeroesCopyCount", s, lim(s).units), { ...st, rev: st.rev + 1, limits: st.limits.set(s, { ...lim(s), units: 0, rev: st.rev + 1 }) },
      fo, rs, ow, gh),
  }
  /// M3.5 (rows 3, 5 and 6): fan-out deletes a zero limit.<sid> only after the mark has ended: it reads the key at the
  /// leader, then mark.<sid>, and deletes by the sequence it read only where that read shows the mark not standing.
  def gDropLimit(s: str): bool =
    foOk(partOf(s)) and idle(partOf(s)) and lim(s).has and lim(s).units == 0 and lim(s).charges == Set() and not(rec(s).standing)
  action fanDropLimit(s: str): bool = all {
    gDropLimit(s),
    emit(A("fanDeletesLimit", s, 0), { ...st, rev: st.rev + 1, limits: st.limits.set(s, NOLIMIT) }, fo, rs, ow,
      { ...gh, keyDropMarked: gh.keyDropMarked or rec(s).standing }),
  }
  def gRetire(s: str): bool = {
    val r = rec(s)
    foOk(partOf(s)) and idle(partOf(s)) and r.has and not(r.standing) and r.endKind == "a" and not(r.retired)
      and not(ow.present.get(s)) and now >= imax(r.endAt, ow.lastSeen.get(s)) + AGE
  }
  action fanRetire(s: str): bool = all {
    gRetire(s),
    emit(A("fanRetiresContext", s, rec(s).n),
      setRecOf(endCleanup(st, s, rec(s).endOwner, rec(s), now, true), s, { ...rec(s), retired: true }), fo, rs, ow,
      { ...gh, newCtxTouched: gh.newCtxTouched or touchesNew(s, rec(s).endOwner, rec(s)) }),
  }
  /// R3-H2: fan-out's 72-hour absence retirement also covers each live context of a session whose record ended by
  /// (b) or (c) that the end's fenced cleanup does not reach: a creation record under another identity, or above
  /// the fence's sequence. It counts from the later of the end's first application and the context's last
  /// presence (the session's, in the model), the end's fence does not apply to it, and as row 6's retirement it
  /// deletes the context's never records and requests its retirement.
  pure def outsideFence(c: Ctx, r: MarkRec): bool = not(c.cid == r.fenceCid and c.seq <= r.fenceSeq)
  /// Everything but the clock: some context waits for this retirement.
  def absenceDue(s: str): bool = {
    val r = rec(s)
    r.has and not(r.standing) and (r.endKind == "b" or r.endKind == "c") and not(ow.present.get(s))
      and st.ctxs.get(s).foldl(false, (a, c) => a or (c.live and outsideFence(c, r)))
  }
  /// The record waits only for the clock: a context awaiting that retirement holds a never record.
  def absenceKeeps(s: str): bool = absenceDue(s) and st.ctxs.get(s).foldl(false, (a, c) => a
    or (c.live and outsideFence(c, rec(s)) and st.copies.exists(cp => cp.sid == s and cp.never and cp.cseq == c.seq)))
  def gAbsenceRetire(s: str): bool =
    foOk(partOf(s)) and idle(partOf(s)) and absenceDue(s) and now >= imax(rec(s).endAt, ow.lastSeen.get(s)) + AGE
  pure def absenceRetire(x: Store, s: str, r: MarkRec): Store = {
    val hit = x.ctxs.get(s).foldl(Set(), (a, c) => if (c.live and outsideFence(c, r)) a.union(Set(c.seq)) else a)
    val gone = x.copies.filter(c => c.sid == s and c.never and hit.contains(c.cseq))
    val k = gone.filter(c => c.counted).size()
    { ...x, rev: x.rev + 1, copies: x.copies.exclude(gone), limits: x.limits.set(s, freeUnits(x.limits.get(s), k, x.rev + 1)),
      ctxs: x.ctxs.set(s, x.ctxs.get(s).foldl(List(), (a, c) => a.append(if (c.live and outsideFence(c, r)) { ...c, live: false } else c))) }
  }
  action fanAbsenceRetire(s: str): bool = all {
    gAbsenceRetire(s),
    emit(A("fanAbsenceRetiresContext", s, rec(s).n), absenceRetire(st, s, rec(s)), fo, rs, ow, { ...gh, absenceRetired: true }),
  }
  /// Row 7: fan-out stores the wake again while copies wait under a standing mark and the session is absent,
  /// as when its presence lapses.
  def gWakeAgain(s: str): bool =
    foOk(partOf(s)) and rec(s).standing and copiesWait(s) and not(ow.present.get(s)) and not(st.wake.get(s))
  action fanWakeAgain(s: str): bool = all {
    gWakeAgain(s),
    emit(A("fanStoresWake", s, 0), { ...st, wake: st.wake.set(s, true) }, fo, rs, ow, gh),
  }
  /// Row 3: the record goes only when nothing kept under it remains; fan-out reads the count key for the delete.
  /// Row 3 (v67): the removal batch moves mark.<sid> to removing. Message 1 expects the ended record's sequence,
  /// message 2 expects sequence 0 on limit.<sid> through -Subject, so the record moves only while limit.<sid> is
  /// absent; both commit or neither.
  def gRemoveReady(s: str): bool = {
    val r = rec(s)
    foOk(partOf(s)) and idle(partOf(s)) and r.has and not(r.standing)
      and st.taken.get(s).has and st.taken.get(s).n == r.n
      and (r.endKind == "a" implies (st.pos.get(s) >= r.floor or r.retired))
      and ((r.endKind == "b" or r.endKind == "c") implies r.deletesDone)
  }
  def gRemoveStart(s: str): bool = gRemoveReady(s) and not(lim(s).has)
  action fanRemoveStart(s: str): bool = all {
    gRemoveStart(s),
    emit(A("fanRemoveBatch", s, rec(s).n), setRec(s, { ...rec(s), removing: true }), fo, rs, ow, gh),
  }
  /// The section-9 fault: the leader's LoadLastSeq misreads limit.<sid>'s block, so the expectation of 0 passes
  /// although the key holds a value.
  action fanRemoveBatchFaulty(s: str): bool = all {
    gRemoveReady(s), lim(s).has,
    emitD(A("fanRemoveBatchReadFault", s, rec(s).n), setRec(s, { ...rec(s), removing: true }), fo, rs, ow, gh),
  }
  /// The second gate, after the batch and before the delete, is the section-9 guard on limit.<sid> (STREAM.INFO
  /// with subjects_filter, then the read): listed and readable puts the record back in its ended state to wait.
  /// Listed and unreadable deletes nothing; the model leaves that case out, as a step that is never taken.
  def gRemoveGuardBack(s: str): bool = foOk(partOf(s)) and rec(s).removing and lim(s).has
  action fanRemoveGuardBack(s: str): bool = all {
    gRemoveGuardBack(s),
    emit(A("fanRemoveGuardPutsBack", s, rec(s).n), setRec(s, { ...rec(s), removing: false }), fo, rs, ow,
      { ...gh, removeGuardCaught: true }),
  }
  /// Not listed: fan-out reads the count key for the delete.
  def gRemoveCount(s: str): bool =
    foOk(partOf(s)) and rec(s).removing and not(lim(s).has) and not(st.pending.get(partOf(s)).has) and not(fo.cread.get(partOf(s)).has)
  action fanRemoveCount(s: str): bool = all {
    gRemoveCount(s),
    emit(A("fanCountReadDelete", s, rec(s).n), st,
      { ...fo, cread: fo.cread.set(partOf(s), { has: true, op: "delete", sid: s, n: rec(s).n, owner: rec(s).owner, p: 0, count: st.count, rev: st.countRev, j: 0,
        projects: Set(), gen: 0 }) },
      rs, ow, gh),
  }
  def gRemoveFinish(p: str): bool = foOk(p) and st.pending.get(p).has and st.pending.get(p).op == "delete"
  /// Fan-out deletes taken.<sid> and then mark.<sid>, leaves end.<owner>.<sid> until the stream's age has
  /// passed since it was written, and clears the entry.
  action fanRemoveFinish(p: str): bool = {
    val s = st.pending.get(p).sid
    val r = rec(s)
    all {
      gRemoveFinish(p),
      emit(A("fanDeletesRecord", s, r.n),
        { ...setRec(s, NOREC), markSeq: st.markSeq.set(s, 0), countRev: st.countRev + 1,
          prevEnds: if (r.owner == "") st.prevEnds else st.prevEnds.set((r.owner, s), endk(r.owner, s)),
          ends: if (r.owner == "" or now < endk(r.owner, s).at + AGE) st.ends else st.ends.set((r.owner, s), NOEND),
          taken: st.taken.set(s, NOTAKEN), pending: st.pending.set(p, NOPENDING) },
        fo, rs, ow,
        { ...gh, freedA: gh.freedA or r.endKind == "a",
          freedBAfterRoleMail: gh.freedBAfterRoleMail or (r.endKind == "b" and gh.nextHolderGot.contains(s)),
          opEndApplied: gh.opEndApplied or (r.endKind == "b" and r.endBy == "operator"),
          restoredFreed: gh.restoredFreed or gh.oosSessions.contains(s),
          freedWithoutRoles: gh.freedWithoutRoles or gh.roleless.contains((s, r.n)) }),
    }
  }
  /// A stop loses fan-out's memory, its count read included.
  action fanStop(p: str): bool = all {
    fo.up.get(p),
    emitD(A("fanoutStops", sessionOf(p), 0), st,
      { ...fo, up: fo.up.set(p, false), stoppedAt: fo.stoppedAt.set(p, now), cread: fo.cread.set(p, NOCREAD) }, rs, ow, gh),
  }
  action fanStart(p: str): bool = all {
    not(fo.up.get(p)),
    emit(A("fanoutStarts", sessionOf(p), 0), st,
      { ...fo, up: fo.up.set(p, true), startedAt: fo.startedAt.set(p, now), replay: fo.replay.union(Set(sessionOf(p))) }, rs, ow, gh),
  }
  /// Row 15: on a change of the bucket's identity fan-out rebuilds the count from the records and clears the
  /// pending entries before it applies any mark.
  def gRebuild: bool = PARTS.exists(p => fo.up.get(p) and fo.epoch.get(p) != st.epoch)
  action fanRebuild: bool = all {
    gRebuild,
    emit(A("fanRebuildsCount", "", SESSIONS.filter(s => rec(s).has).size()),
      { ...st, rev: st.rev + 1, countRev: st.countRev + 1, count: SESSIONS.filter(s => rec(s).has).size(),
        slots: SESSIONS.mapBy(s => if (rec(s).has) 1 else 0), pending: PARTS.mapBy(p => NOPENDING) },
      { ...fo, epoch: PARTS.mapBy(p => st.epoch), cread: PARTS.mapBy(p => NOCREAD), replay: SESSIONS }, rs, ow, gh),
  }
  def fanCan(p: str): bool = {
    val s = sessionOf(p)
    gRead(p) or gCountWrite(p) or gCreate(p) or gRemoveFinish(p)
      or OWNERS.exists(o => gApplyEnd(o, s) or gDropEnd(o, s) or gReplayEnd(o, s))
      or gEndC(s) or gBC(s) or gFloor(s) or gDelHandled(s) or gZeroCopies(s) or gDropLimit(s) or gRetire(s)
      or gRemoveStart(s) or gRemoveGuardBack(s) or gRemoveCount(s) or gWakeAgain(s) or gAbsenceRetire(s)
  }

  // ===== The role service (rows 2, 7, 8, 10, 13, 15, 5ffcc79d and INFRA-7055's mechanism v10) =====
  /// Its watch of mark.> delivers writes only on the bucket's stream identity it last read. The watch only schedules
  /// work; every decision reads at the leader (M1.4).
  def gObserve(s: str): bool = rs.up and rs.epoch == st.epoch and rs.view.get(s) != viewOf(rec(s))
  action rsObserve(s: str): bool = all {
    gObserve(s),
    emit(A("rsReadsMark", s, rec(s).n), st, fo, { ...rs, view: rs.view.set(s, viewOf(rec(s))) }, ow, gh),
  }
  def admOf(id: int): Adm = st.adm.get(id)
  def copyIn(id: int): bool = st.rmsgs.exists(m => m.id == id)
  def rmsgOf(id: int): RMsg = st.rmsgs.filter(m => m.id == id).fold(NORMSG, (a, m) => m)
  // ----- M3.6: the copy's gate, and the copies kept until the sweep (item 4) -----
  pure def foundIn(x: Store, id: int): bool = x.rmsgs.exists(m => m.id == id) or x.kept.exists(m => m.id == id)
  pure def copyOf(x: Store, id: int): RMsg = x.rmsgs.union(x.kept).filter(m => m.id == id).fold(NORMSG, (a, m) => m)
  /// The copy found by its id (role-copy:<publication digest>), live or handled and kept.
  def foundCopy(id: int): bool = foundIn(st, id)
  pure def gateOf(x: Store, id: int): Set[Mk] = x.gates.filter(k => k.id == id)
  pure def hasMk(x: Store, id: int, kind: str): bool = x.gates.exists(k => k.id == id and k.kind == kind)
  pure def lastMk(x: Store, id: int, kind: str): Mk =
    x.gates.filter(k => k.id == id and k.kind == kind).fold(NOMK, (a, k) => if (k.seq > a.seq) k else a)
  pure def lastOpen(x: Store, id: int): int = lastMk(x, id, "open").seq
  /// The gate's last sequence: the expectation of a batch or a close.
  pure def gateLast(x: Store, id: int): int = gateOf(x, id).fold(0, (a, k) => imax(a, k.seq))
  /// A marker at the stream's next sequence; an open marker's stable id enters the server's id record.
  pure def putMk(x: Store, k: Mk): Store = {
    val q = x.mbSeq + 1
    { ...x, mbSeq: q, gates: x.gates.union(Set({ ...k, seq: q })),
      dd: if (k.kind == "open") x.dd.union(Set({ key: "gate", id: k.id, g: k.g, seq: q, at: k.at })) else x.dd }
  }
  pure def openMk(a: Adm, id: int, t: int): Mk = { kind: "open", id: id, seq: 0, g: a.g, outcome: "", at: t, role: a.role, proj: a.proj }
  pure def closedMk(a: Adm, id: int, outcome: str, t: int): Mk =
    { kind: "closed", id: id, seq: 0, g: a.g, outcome: outcome, at: t, role: a.role, proj: a.proj }
  pure def ddFind(x: Store, key: str, id: int, g: int, t: int): Set[Dd] =
    x.dd.filter(d => d.key == key and d.id == id and d.g == g and t < d.at + W)
  pure def ddKnows(x: Store, key: str, id: int, g: int, t: int): bool = ddFind(x, key, id, g, t) != Set()
  pure def ddSeq(x: Store, key: str, id: int, g: int, t: int): int = ddFind(x, key, id, g, t).fold(0, (a, d) => imax(a, d.seq))
  /// The server's record of ids rebuilt from the stored messages, after a recovery of the stream.
  pure def rebuiltDd(x: Store): Set[Dd] =
    x.gates.filter(k => k.kind == "open").map(k => { key: "gate", id: k.id, g: k.g, seq: k.seq, at: k.at })
      .union(x.rmsgs.union(x.kept).map(m => { key: "copy", id: m.id, g: 0, seq: m.seq, at: m.at }))
  /// The gate decides the send: a stored or closed marker, or the copy found by its id.
  def gateDecided(id: int): bool = hasMk(st, id, "stored") or hasMk(st, id, "closed") or foundCopy(id)
  pure def outcomeOf(a: Adm): str = if (a.state == "refused") "limit" else "lost"
  /// A settle to a recorded outcome, owing the key write where the record names a session (M3.3).
  pure def settledTo(a: Adm, outcome: str, t: int): Adm =
    { ...a, state: if (outcome == "limit") "refused" else "ended", reason: outcome, open: false,
      owes: if (a.dec == "named") a.ns else "", at: t }
  pure def settledLost(a: Adm, t: int): Adm = settledTo(a, "lost", t)
  /// M3.6, Store: the gate batch lands only while the stream has room and the gate's last sequence is the record's o:
  /// the stored marker, then the copy at the next sequence, with its id in the server's record.
  pure def batchLands(x: Store, id: int, o: int): bool = not(x.mbFull) and gateLast(x, id) == o
  pure def withBatch(x: Store, id: int, a: Adm, u: str, t: int): Store = {
    val x1 = putMk(x, { kind: "stored", id: id, seq: 0, g: a.g, outcome: "", at: t, role: a.role, proj: a.proj })
    val q = x1.mbSeq + 1
    { ...x1, mbSeq: q, rmsgs: x1.rmsgs.union(Set({ id: id, role: a.role, proj: a.proj, at: t, under: u, seq: q })),
      dd: x1.dd.union(Set({ key: "copy", id: id, g: 0, seq: q, at: t })) }
  }
  /// v70's store under the copy's id, for a send that no gate covers.
  pure def withPlainCopy(x: Store, id: int, a: Adm, u: str, t: int): Store = {
    val q = x.mbSeq + 1
    { ...x, mbSeq: q, rmsgs: x.rmsgs.union(Set({ id: id, role: a.role, proj: a.proj, at: t, under: u, seq: q })),
      dd: x.dd.union(Set({ key: "copy", id: id, g: 0, seq: q, at: t })) }
  }
  def lease(r: str): Lease = st.lease.get(r)
  /// The flag of the mark that session h's record stands for.
  def flagOf(h: str): Flag = markFlag(h, rec(h))
  pure def raiseAnchor(a: str -> int, ps: Set[str], t: int): str -> int =
    PROJECTS.mapBy(p => if (ps.contains(p)) imax(a.get(p), t) else a.get(p))
  /// M4.1 (v10's last change, `replaceFlag`): a write that puts the flag f where a flag of another mark stands first
  /// turns that old flag into an anchor at the write's own time t for each project the old flag names, in the same
  /// compare-and-set. Every flag write of the six paths goes through it.
  pure def replaceFlag(l: Lease, f: Flag, t: int, rev: int): Lease = {
    val a = if (l.flag.has and not(sameMark(l.flag, f))) raiseAnchor(l.anchor, l.flag.projects, t) else l.anchor
    { rev: rev, flag: f, anchor: a }
  }
  /// The store after a flag write on role r's lease.
  def putFlag(x: Store, r: str, f: Flag): Store =
    { ...x, rev: x.rev + 1, lease: x.lease.set(r, replaceFlag(x.lease.get(r), f, now, x.rev + 1)) }
  /// The ghost after a flag write: a flag of another mark was replaced.
  def flagGhost(g: Ghost, r: str, f: Flag): Ghost =
    { ...g, flagWritten: true, flagReplaced: g.flagReplaced or (lease(r).flag.has and not(sameMark(lease(r).flag, f))) }
  /// Every write of a record is a compare-and-set that moves its revision.
  pure def setAdm(x: Store, id: int, a: Adm): Store = { ...x, rev: x.rev + 1, adm: x.adm.set(id, { ...a, rev: x.rev + 1 }) }
  /// A charge stays while its record is `accepting` or `stored`, or while its settled record still owes the key write
  /// that releases it (M3.3).
  def chargeKept(s: str, id: int): bool = {
    val a = admOf(id)
    a.ns == s and (a.state == "accepting" or a.state == "stored" or a.owes == s)
  }
  /// Row 8 (R2-G1): the read of every mark after a restore sweeps limit.* once for charges that no record keeps.
  def strayCharge(s: str, id: int): bool = not(chargeKept(s, id))
  def sweptLimits: str -> Limit = SESSIONS.mapBy(s => {
    val l = lim(s)
    val keep = l.charges.filter(id => not(strayCharge(s, id)))
    if (keep == l.charges) l else { ...l, charges: keep, rev: st.rev + 1 }
  })
  def anyStray: bool = SESSIONS.exists(s => lim(s).charges.exists(id => strayCharge(s, id)))
  def sweptStore: Store = if (anyStray) { ...st, rev: st.rev + 1, limits: sweptLimits } else st
  /// M4.2: a flag whose mark does not stand: mark.S has ended, is missing, or stands for another mark.
  def staleFlag(r: str): bool = {
    val f = lease(r).flag
    f.has and not(standsFor(rec(f.s), f))
  }
  /// The flag becomes the anchor at time t for each project it names.
  pure def toAnchor(l: Lease, t: int, rev: int): Lease = { rev: rev, flag: NOFLAG, anchor: raiseAnchor(l.anchor, l.flag.projects, t) }
  /// M4.6: after a restore the role service reads every mark.* again and turns each flag whose mark is now missing, ended
  /// or another mark into an anchor at the time of its own write (mechanism v12, as INFRA-7055 states it; v10 said the
  /// restore's time); it runs before any end's apply step.
  def anchoredLeases(x: Store): Store =
    if (ROLES.exists(r => staleFlag(r)))
      { ...x, rev: x.rev + 1, lease: ROLES.mapBy(r => if (staleFlag(r)) toAnchor(lease(r), now, x.rev + 1) else lease(r)) }
    else x
  def rereadStore: Store = anchoredLeases(sweptStore)
  /// Row 15: on a change of the bucket's stream identity the role service reads every mark.* again.
  def gRsReread: bool = rs.up and rs.epoch != st.epoch
  action rsReread: bool = all {
    gRsReread,
    emit(A("rsReadsEveryMarkAgain", "", st.epoch), rereadStore, fo,
      { ...rs, epoch: st.epoch, view: SESSIONS.mapBy(s => viewOf(rec(s))), applied: SESSIONS.mapBy(s => -1) }, ow,
      { ...gh, strayReleased: gh.strayReleased or anyStray }),
  }
  /// Fix R2-G4: before it applies an end to the roles, the role service reads mark.<sid> by key and applies the
  /// end only while the record still holds it.
  def gRsApply(s: str): bool = {
    val v = rs.view.get(s)
    rs.up and rs.epoch == st.epoch and v.has and not(v.standing) and rs.applied.get(s) != v.n
      and rec(s).has and not(rec(s).standing) and rec(s).n == v.n
  }
  /// Fix R2-G3: taken.<sid> only when no record named for the session is `accepting`.
  def noAccepting(s: str): bool = not(1.to(MAX_RMSGS).exists(id => admOf(id).state == "accepting" and admOf(id).ns == s))
  /// M4.2 and row 13: the end's write on a lease of S, at the end of mark mk (with the projects it protected). Where the
  /// end releases the lease ((b) or (c)), the release and the end's anchor are one write: a standing flag becomes the
  /// anchor at the write's own time. Otherwise a flag of this mark becomes the anchor at the end's time, a lease with no
  /// flag gets the end's anchor, and a flag of another mark stays while the end only raises the anchor.
  pure def endLease(l: Lease, mk: Flag, endAt: int, releasing: bool, t: int, rev: int): Lease = {
    val a = raiseAnchor(l.anchor, mk.projects, endAt)
    if (releasing) { rev: rev, flag: NOFLAG, anchor: if (l.flag.has) raiseAnchor(a, l.flag.projects, t) else a }
    else if (l.flag.has and not(sameMark(l.flag, mk))) { rev: rev, flag: l.flag, anchor: a }
    else { rev: rev, flag: NOFLAG, anchor: a }
  }
  /// Action 6 and row 13: (a) leaves S the holder, (b) or (c) releases S's claim on each role; the end's anchors are
  /// written before taken.<sid>. For a session that holds no role, taken.<sid> follows in the same step.
  action rsApply(s: str): bool = {
    val v = rs.view.get(s)
    val releasing = v.kind == "b" or v.kind == "c"
    val held = ROLES.filter(r => st.holder.get(r) == s)
    val putNow = held == Set() and noAccepting(s)
    val r2 = st.rev + 1
    val mk = markFlag(s, rec(s))
    all {
      gRsApply(s),
      emit(A("rsAppliesEnd", s, v.n),
        { ...st, rev: r2,
          holder: if (releasing) ROLES.mapBy(r => if (st.holder.get(r) == s) "" else st.holder.get(r)) else st.holder,
          lease: ROLES.mapBy(r => if (st.holder.get(r) == s) endLease(lease(r), mk, v.endAt, releasing, now, r2) else lease(r)),
          appliedToRoles: st.appliedToRoles.union(Set((s, v.endN))),
          taken: if (putNow) st.taken.set(s, { has: true, n: v.endN }) else st.taken },
        fo, { ...rs, applied: rs.applied.set(s, v.n) }, ow,
        { ...gh, olderEndToRole: gh.olderEndToRole or (releasing and rec(s).has and rec(s).n > v.n),
          roleless: if (held == Set()) gh.roleless.union(Set((s, v.n))) else gh.roleless,
          paths: if (gh.oosSessions.contains(s)) gh.paths.union(Set("repairedEndApplied")) else gh.paths }),
    }
  }
  /// Row 3: after either, the role service puts taken.<sid> naming the N of the end it took.
  def gRsTaken(s: str): bool = {
    val v = rs.view.get(s)
    rs.up and rs.epoch == st.epoch and v.has and not(v.standing) and rs.applied.get(s) == v.n
      and not(st.taken.get(s).has and st.taken.get(s).n == v.endN) and noAccepting(s)
  }
  action rsTaken(s: str): bool = all {
    gRsTaken(s),
    emit(A("rsPutsTaken", s, rs.view.get(s).endN), { ...st, rev: st.rev + 1, taken: st.taken.set(s, { has: true, n: rs.view.get(s).endN }) },
      fo, rs, ow, gh),
  }

  // ----- M2: the "none waits" answer -----
  /// Something of a project the session's current mark names waits for s: a stored role message, or an unsettled
  /// record, of a role s holds. Only the watch's scheduling of the answer uses it.
  def mailWaitsNow(s: str): bool =
    st.rmsgs.exists(m => st.holder.get(m.role) == s and rec(s).projects.contains(m.proj))
      or 1.to(MAX_RMSGS).exists(id => admOf(id).open and st.holder.get(admOf(id).role) == s and rec(s).projects.contains(admOf(id).proj))
  def nwOf(s: str): NW = rs.nw.get(s)
  def setNw(s: str, w: NW): RoleSvc = { ...rs, nw: rs.nw.set(s, w) }
  def nwRoles(w: NW): Set[str] = w.roles.map(x => x._1)
  def gRsNwStart(s: str): bool = {
    val v = rs.view.get(s)
    val a = st.rans.get(s)
    rs.up and v.has and v.standing and nwOf(s).phase == ""
      and (not(a.has) or a.n != v.n or a.order < st.claimOrder.get(s) or a.none == mailWaitsNow(s))
  }
  /// M2.1 and M2.2: the role service reads mark.<sid> at the leader and goes on only if it stands, with that mark (its
  /// N); then it takes the order, the leases bucket's last sequence, before any lease read.
  action rsNwStart(s: str): bool = all {
    gRsNwStart(s),
    if (rec(s).standing)
      emit(A("rsNoneReadsMarkAndOrder", s, rec(s).n), st, fo, setNw(s, { ...NW0, phase: "leases", fl: flagOf(s), order: st.rev }), ow, gh)
    else
      emit(A("rsNoneFindsNoMark", s, 0), st, fo, { ...rs, view: rs.view.set(s, viewOf(rec(s))) }, ow, gh),
  }
  /// M2.3: it reads at the leader the leases whose holder is the session.
  action rsNwLeases(s: str): bool = all {
    rs.up, nwOf(s).phase == "leases",
    emit(A("rsNoneReadsLeases", s, nwOf(s).fl.n), st, fo,
      setNw(s, { ...nwOf(s), phase: "mark2", roles: ROLES.filter(r => st.holder.get(r) == s).map(r => (r, lease(r).rev, lease(r).flag)) }),
      ow, gh),
  }
  /// M2.3: a second leader read of mark.<sid>; where it no longer shows N standing, it stops and gives no answer for N.
  action rsNwMark2(s: str): bool = {
    val w = nwOf(s)
    all {
      rs.up, w.phase == "mark2",
      if (standsFor(rec(s), w.fl))
        emit(A("rsNoneReadsMarkAgain", s, w.fl.n), st, fo, setNw(s, { ...w, phase: "flags" }), ow, gh)
      else
        emit(A("rsNoneStopsMarkGone", s, w.fl.n), st, fo, setNw(s, NW0), ow, gh),
    }
  }
  /// M2.3 and M4.1: this mark's flag on each lease read that lacks a flag of this mark, by compare-and-set from the
  /// revision read (replaceFlag turns a flag of another mark into an anchor first); a stale revision reads the leases
  /// again.
  action rsNwFlags(s: str): bool = {
    val w = nwOf(s)
    val need = w.roles.filter(x => not(x._3.has and sameMark(x._3, w.fl)))
    all {
      rs.up, w.phase == "flags",
      if (need == Set())
        emit(A("rsNoneFindsFlags", s, w.fl.n), st, fo, setNw(s, { ...w, phase: "open", flagged: true }), ow, gh)
      else if (need.forall(x => lease(x._1).rev == x._2))
        emit(A("rsNoneWritesFlags", s, w.fl.n),
          { ...st, rev: st.rev + 1,
            lease: ROLES.mapBy(r => if (need.exists(x => x._1 == r)) replaceFlag(lease(r), w.fl, now, st.rev + 1) else lease(r)) },
          fo, setNw(s, { ...w, phase: "open", flagged: true }), ow,
          { ...gh, flagWritten: true, flagReplaced: gh.flagReplaced or need.exists(x => x._3.has) })
      else
        emit(A("rsNoneFlagStaleReadsAgain", s, w.fl.n), st, fo, setNw(s, { ...w, phase: "leases" }), ow, { ...gh, nwRetried: true }),
    }
  }
  /// M2.3 and M1.7: for each role read and each project the session's token sees, first its open keys, every one
  /// committed before the read starts ...
  action rsNwOpen(s: str): bool = {
    val w = nwOf(s)
    val found = 1.to(MAX_RMSGS).exists(id => admOf(id).open and nwRoles(w).contains(admOf(id).role) and w.fl.projects.contains(admOf(id).proj))
    all {
      rs.up, w.phase == "open",
      emit(A(if (found) "rsNoneFindsOpenKey" else "rsNoneFindsNoOpenKey", s, w.fl.n), st, fo, setNw(s, { ...w, phase: "stored", found: found }),
        ow, { ...gh, openKeyFound: gh.openKeyFound or found, noFlagAct: gh.noFlagAct or not(w.flagged) }),
    }
  }
  /// ... then its stored messages that the holder has not received.
  action rsNwStored(s: str): bool = {
    val w = nwOf(s)
    val found = w.found or st.rmsgs.exists(m => nwRoles(w).contains(m.role) and w.fl.projects.contains(m.proj))
    all {
      rs.up, w.phase == "stored",
      emit(A("rsNoneReadsStored", s, w.fl.n), st, fo, setNw(s, { ...w, phase: "answer", found: found }), ow,
        { ...gh, nwN: if (found) gh.nwN else gh.nwN.set(s, w.fl.n) }),
    }
  }
  /// M2.4: it answers "none waits" only when it found none of them; the answer names N and the order.
  action rsNwAnswer(s: str): bool = {
    val w = nwOf(s)
    val a = { has: true, n: w.fl.n, none: not(w.found), order: w.order }
    all {
      rs.up, w.phase == "answer",
      emit(A(if (a.none) "rsAnswersNoneWaits" else "rsAnswersMailWaits", s, w.fl.n), { ...st, rans: st.rans.set(s, a) }, fo,
        setNw(s, NW0), ow, { ...gh, lateAnswer: gh.lateAnswer or a.order < st.claimOrder.get(s) }),
    }
  }
  /// Row 7: the role service stores a wake for a marked holder while a role message waits for it.
  def gRsWake(s: str): bool = rs.up and rs.view.get(s).standing and roleMailWaits(s) and not(st.wake.get(s))
  action rsWake(s: str): bool = all {
    gRsWake(s),
    emit(A("rsStoresWake", s, 0), { ...st, wake: st.wake.set(s, true) }, fo, rs, ow, gh),
  }

  // ----- M1 and M3: a send's record, its decision and its charge -----
  def hasWork(rep: int, id: int): bool = rs.work.exists(w => w.rep == rep and w.id == id)
  def workOf(rep: int, id: int): Work = rs.work.filter(w => w.rep == rep and w.id == id).fold(NOWORK, (a, w) => w)
  def setWork(w: Work): Set[Work] = rs.work.filter(x => not(x.rep == w.rep and x.id == w.id)).union(Set(w))
  def dropWork(rep: int, id: int): Set[Work] = rs.work.filter(x => not(x.rep == rep and x.id == id))
  def wset(w: Work): RoleSvc = { ...rs, work: setWork(w) }
  def again(rep: int, id: int): RoleSvc = wset({ ...workOf(rep, id), phase: "rec" })
  /// An attempt runs within the record's 72 hours; at 73 hours the minute pass ends the record (row 8).
  def gW(rep: int, id: int, ph: str): bool =
    rs.up and hasWork(rep, id) and workOf(rep, id).phase == ph and now < admOf(id).created + AGE
  /// Row 8 and M1.1: a send to a role commits its admission record (`accepting`, with the message, its creation time and
  /// generation) and its open key in one atomic batch, before anything decides it; replica `rep` then decides it.
  action roleSendGh(r: str, p: str, id: int, fresh: bool, rep: int, g: Ghost): bool = all {
    rs.up, admOf(id).state == "none", not(foundCopy(id)), not(hasWork(rep, id)),
    emit(A("rsSendCommitsRecord", st.holder.get(r), id),
      setAdm(st, id, { ...NOADM, state: "accepting", role: r, proj: p, created: now, open: true, g: st.lgen }), fo,
      wset({ ...NOWORK, rep: rep, id: id, phase: "lease", rrev: st.rev + 1 }), ow,
      { ...g, nextId: if (fresh) g.nextId + 1 else g.nextId, retry: g.retry.exclude(Set((id, r))), purged: g.purged.exclude(Set(id)),
        sentAs: if (fresh) g.sentAs.set(id, (r, p)) else g.sentAs, sentAt: if (fresh) g.sentAt.set(id, now) else g.sentAt }),
  }
  action roleSendFrom(r: str, p: str, id: int, fresh: bool, rep: int): bool = roleSendGh(r, p, id, fresh, rep, gh)
  action roleSendOf(r: str, p: str, rep: int): bool = all { gh.nextId <= MAX_RMSGS, roleSendFrom(r, p, gh.nextId, true, rep) }
  action roleSendAt(r: str, rep: int): bool = roleSendOf(r, "pa", rep)
  action roleSend(r: str): bool = roleSendOf(r, "pa", 1)
  /// A sender whose send got no answer retries it with the same publication id, within 72 hours of its send; the record
  /// answers it, or the retry resumes an `accepting` record.
  action senderRetry(id: int, r: str, rep: int): bool = {
    val a = admOf(id)
    all {
      gh.retry.contains((id, r)),
      if (now >= gh.sentAt.get(id) + AGE)
        emit(A("senderStopsRetrying", "", id), st, fo, rs, ow, { ...gh, retry: gh.retry.exclude(Set((id, r))) })
      else if (a.state == "accepting")
        emit(A("senderRetryResumes", a.ns, id), st, fo,
          if (hasWork(rep, id)) rs else wset({ ...NOWORK, rep: rep, id: id, phase: "rec" }), ow,
          { ...gh, retry: gh.retry.exclude(Set((id, r))) })
      else if (a.state != "none")
        emit(A("senderRetryAnswered", "", id), st, fo, rs, ow, { ...gh, retry: gh.retry.exclude(Set((id, r))) })
      else roleSendFrom(r, gh.sentAs.get(id)._2, id, false, rep),
    }
  }
  /// Item 4: a sender whose answer was lost on the way sends again under the same publication id, within 72 hours of the
  /// answer. A record of the send answers it with the recorded answer; where the purge has deleted the record, the send
  /// is a new record (row 8), so the purge must not come before the duplicate window has passed.
  action senderResend(id: int, rep: int): bool = {
    val a = admOf(id)
    val sa = gh.sentAs.get(id)
    val g = { ...gh, resent: gh.resent.union(Set(id)) }
    all {
      gh.ans.get(id) != "", now < gh.ansAt.get(id) + AGE, not(gh.resent.contains(id)),
      if (a.state != "none")
        emit(A("senderResendAnswered", "", id), st, fo, rs, ow, addPath(g, "resendAnswered"))
      else roleSendGh(sa._1, sa._2, id, false, rep, addPath(g, "resendNewRecord")),
    }
  }
  /// M1.3 and M3.1 step a: an attempt reads the record. One with no decision is decided (M1.4); one with a decision is
  /// followed: `today` stores its copy, a name resumes (M3.2), and any decision whose copy is in the mailbox, found by
  /// its id, is finished from that copy. A settled record ends the attempt.
  action rsRecRead(rep: int, id: int): bool = {
    val a = admOf(id)
    val w = workOf(rep, id)
    val ph = if (foundCopy(id)) "finish" else if (a.dec == "") "lease" else if (a.dec == "today") "storeToday" else "resume"
    all {
      gW(rep, id, "rec"),
      if (a.state != "accepting")
        emit(A("rsAttemptFindsSettled", a.ns, id), st, fo, { ...rs, work: dropWork(rep, id) }, ow, gh)
      else
        emit(A("rsReadsRecord", a.ns, id), st, fo, wset({ ...w, phase: ph, rrev: a.rev, h: a.ns, m: a.nm, flagged: true }), ow, gh),
    }
  }
  /// M1.4: the deciding path reads at the leader, after the record committed, first the role's lease ...
  action rsLeaseRead(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val r = admOf(id).role
    all {
      gW(rep, id, "lease"),
      emit(A("rsDecisionReadsLease", st.holder.get(r), id), st, fo,
        wset({ ...w, phase: "mark", lrev: lease(r).rev, h: st.holder.get(r), lflag: lease(r).flag, flagged: false }), ow, gh),
    }
  }
  /// ... and then mark.<holder> of the holder that this lease read names. It admits under the mark when the mark stands
  /// and the send's project is one the holder's token sees, writing that mark's flag first where the lease lacks a flag
  /// of that mark (M4.5); otherwise it decides today's outcome.
  action rsMarkRead(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val h = w.h
    val admits = h != "" and rec(h).standing and rec(h).projects.contains(admOf(id).proj)
    val f = if (h != "" and rec(h).standing) flagOf(h) else NOFLAG
    val has = w.lflag.has and sameMark(w.lflag, f)
    all {
      gW(rep, id, "mark"),
      if (admits)
        emit(A("rsDecisionReadsMarkStanding", h, id), st, fo,
          wset({ ...w, phase: if (has) "limit" else "flag", fl: f, m: st.markSeq.get(h), flagged: has }), ow, gh)
      else
        emit(A("rsDecisionReadsNoMark", h, id), st, fo, wset({ ...w, phase: "today" }), ow, gh),
    }
  }
  /// M4.1: that mark's flag, by compare-and-set from the lease revision read (replaceFlag); a stale revision reads the
  /// lease again.
  action rsDecFlag(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val r = admOf(id).role
    all {
      gW(rep, id, "flag"),
      if (lease(r).rev == w.lrev)
        emit(A("rsDecisionWritesFlag", w.h, id), putFlag(st, r, w.fl), fo,
          wset({ ...w, phase: "limit", flagged: true }), ow, flagGhost(gh, r, w.fl))
      else
        emit(A("rsDecisionFlagStale", w.h, id), st, fo, wset({ ...w, phase: "lease" }), ow, gh),
    }
  }
  /// M3.1 step c: it reads limit.S at the leader; where it already holds this id's charge, the charge is taken.
  action rsLimitRead(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    all {
      gW(rep, id, "limit"),
      emit(A("rsAttemptReadsLimit", w.h, id), st, fo,
        wset({ ...w, phase: if (lim(w.h).charges.contains(id)) "store" else "name", seen: lim(w.h) }), ow, gh),
    }
  }
  /// M3.1 step d with M3.6's open: where the record names no gate's open sequence, the attempt reads the gate first; a
  /// closed or stored marker, or the copy found by its id, is followed (followGate); otherwise it publishes the open
  /// marker under the stable id role-gate:<digest>:<g>, whose duplicate answer names the first marker's sequence, which
  /// the leader read verifies. Then the record takes the name (S, m) with the open sequence o, by compare-and-set from
  /// the revision read, while it has no decision or names this attempt's (S, m); otherwise the attempt starts again from
  /// step a. The model draws the open and step d as one step.
  action rsName(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    val dup = ddKnows(st, "gate", id, a.g, now)
    val ds = ddSeq(st, "gate", id, a.g, now)
    val verified = st.gates.exists(k => k.id == id and k.kind == "open" and k.seq == ds)
    val o = if (a.o != 0) a.o else if (dup) ds else st.mbSeq + 1
    val x = if (a.o == 0 and not(dup)) putMk(st, openMk(a, id, now)) else st
    all {
      gW(rep, id, "name"),
      if (a.o == 0 and gateDecided(id)) followGate(rep, id, "rsOpenFindsGateDecided")
      else if (a.o == 0 and dup and not(verified))
        emit(A("rsOpenDuplicateUnverified", w.h, id), st, fo, again(rep, id), ow, { ...gh, unverified: true })
      else all {
        a.o != 0 or dup or not(st.mbFull),
        if (a.rev == w.rrev and a.state == "accepting" and (a.dec == "" or (a.dec == "named" and a.ns == w.h and a.nm == w.m)))
          emit(A(if (a.o != 0) "rsRecordTakesName" else if (dup) "rsOpenDuplicateTakesName" else "rsOpensGateTakesName", w.h, id),
            setAdm(x, id, { ...a, dec: "named", ns: w.h, nm: w.m, dh: w.h, o: o }), fo,
            wset({ ...w, phase: "charge", rrev: x.rev + 1 }), ow,
            addPath({ ...gh, noFlagAct: gh.noFlagAct or not(w.flagged) },
              if (a.o != 0) "nameKeepsO" else if (dup) "openDuplicate" else "openPublished"))
        else
          emit(A("rsNameStaleStartsAgain", w.h, id), st, fo, again(rep, id), ow, gh)
      },
    }
  }
  /// M3.6: a refused batch, or an open or close that finds the gate decided, reads the gate: a copy found finishes the
  /// record (M1.3); a stored marker with no copy settles it `lost`; a closed marker settles it to the outcome that it
  /// records; otherwise the attempt starts again.
  action followGate(rep: int, id: int, why: str): bool = {
    val a = admOf(id)
    val w = workOf(rep, id)
    if (a.state != "accepting")
      emit(A("rsAttemptFindsSettled", a.ns, id), st, fo, { ...rs, work: dropWork(rep, id) }, ow, gh)
    else if (foundCopy(id))
      emit(A("rsFollowsCopy", w.h, id), st, fo, wset({ ...w, phase: "finish", rrev: a.rev }), ow, addPath(gh, "followedCopy"))
    else if (hasMk(st, id, "stored"))
      emit(A("rsFollowsStoredLost", w.h, id), setAdm(st, id, settledLost(a, now)), fo, { ...rs, work: dropWork(rep, id) }, ow,
        addPath(gh, "followedStoredLost"))
    else if (hasMk(st, id, "closed"))
      emit(A("rsFollowsClosed", w.h, id), setAdm(st, id, settledTo(a, lastMk(st, id, "closed").outcome, now)), fo,
        { ...rs, work: dropWork(rep, id) }, ow, addPath(gh, "followedClosed"))
    else
      emit(A(why, w.h, id), st, fo, again(rep, id), ow, gh)
  }
  pure def sameLimit(cur: Limit, seen: Limit): bool = cur.has == seen.has and (not(cur.has) or cur.rev == seen.rev)
  pure def overLimit(seen: Limit): bool = seen.units + seen.charges.size() + 1 > LIMIT
  /// M3.1 step e: the charge batch, expecting limit.S at L and mark.S at m (row 3). Over the cap the record takes the
  /// refusal, a release that settles the record and owes its key write (M3.3). Any failed write starts again.
  action rsChargeBatch(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    val s = w.h
    all {
      gW(rep, id, "charge"),
      if (overLimit(w.seen))
        if (a.o != 0 and gateDecided(id)) followGate(rep, id, "rsRefusalFindsGateDecided")
        else if (a.o != 0 and st.mbFull)
          // M3.6, Close: while ENVOY_MAILBOXES refuses the closed marker, the refusal settles by its own compare-and-set
          // and owes the close.
          if (a.rev == w.rrev and a.state == "accepting")
            emit(A("rsSendRefusedCloseOwed", s, id),
              setAdm(st, id, { ...a, state: "refused", reason: "limit", open: false, owes: s, owesClose: true, at: now }), fo,
              { ...rs, work: dropWork(rep, id) }, ow, addPath(gh, "closeOwed"))
          else
            emit(A("rsRefusalStaleStartsAgain", s, id), st, fo, again(rep, id), ow, gh)
        else {
          // M3.6, Close: the closed marker first, expecting the gate's last open marker; it is the decision, so it lands
          // even where the record's compare-and-set then fails.
          val xc = if (a.o != 0) putMk(st, closedMk(a, id, "limit", now)) else st
          if (a.rev == w.rrev and a.state == "accepting")
            emit(A("rsSendRefusedAtLimit", s, id), setAdm(xc, id, { ...a, state: "refused", reason: "limit", open: false, owes: s, at: now }),
              fo, { ...rs, work: dropWork(rep, id) }, ow, if (a.o != 0) addPath(gh, "closePut") else gh)
          else
            emit(A("rsRefusalClosedStartsAgain", s, id), xc, fo, again(rep, id), ow, if (a.o != 0) addPath(gh, "closePutStale") else gh)
        }
      else if (sameLimit(lim(s), w.seen) and st.markSeq.get(s) == w.m)
        emit(A("rsSendChargesLimit", s, id),
          { ...st, rev: st.rev + 1, charged: st.charged.union(Set(id)),
            limits: st.limits.set(s, { has: true, units: w.seen.units, charges: w.seen.charges.union(Set(id)), rev: st.rev + 1 }) },
          fo, wset({ ...w, phase: "store" }), ow,
          { ...gh, chargeTwice: gh.chargeTwice or st.charged.contains(id), chargedAt: gh.chargedAt.set(id, imin(gh.chargedAt.get(id), now)) })
      else
        emit(A(if (sameLimit(lim(s), w.seen)) "rsChargeBatchRefusedByMark" else "rsSendRereadsLimit", s, id), st, fo, again(rep, id), ow,
          { ...gh, sendRaced: gh.sendRaced or not(sameLimit(lim(s), w.seen)),
            chargeBatchRefused: gh.chargeBatchRefused or sameLimit(lim(s), w.seen) }),
    }
  }
  /// M1.2 and M1.3: the decisions each id's copy is stored or found under; a store under a second decision, or one that
  /// finds the copy of another decision, is a send decided twice. M3.6: a copy lands only while its record waits for it.
  def storedGhost(id: int, u: str): Ghost = {
    val a = admOf(id)
    { ...gh, stores: gh.stores.set(id, gh.stores.get(id) + 1),
      copyNotWaiting: gh.copyNotWaiting or not(a.state == "accepting" and not(hasMk(st, id, "stored") or hasMk(st, id, "closed"))),
      storedUnder: gh.storedUnder.set(id, gh.storedUnder.get(id).union(Set(u))),
      decidedTwice: gh.decidedTwice or (gh.storedUnder.get(id) != Set() and not(gh.storedUnder.get(id).contains(u))) }
  }
  def foundGhost(id: int, u: str): Ghost = { ...gh, decidedTwice: gh.decidedTwice or copyOf(st, id).under != u }
  /// The store under S's charge, by M3.6's gate batch; then the record settles (rsSettle). A batch that the server
  /// refuses (the gate not at o) reads the gate before the attempt goes back to step a. While ENVOY_MAILBOXES is full the
  /// batch waits.
  action rsStoreCopy(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    all {
      gW(rep, id, "store"),
      if (a.o == 0)
        emit(A(if (foundCopy(id)) "rsChargedCopyFound" else "rsStoresUnderChargePlain", w.h, id),
          if (foundCopy(id)) st else withPlainCopy(st, id, a, w.h, now), fo, wset({ ...w, phase: "settle" }), ow,
          if (foundCopy(id)) foundGhost(id, w.h) else storedGhost(id, w.h))
      else if (batchLands(st, id, a.o))
        emit(A("rsStoresUnderCharge", w.h, id), withBatch(st, id, a, w.h, now), fo, wset({ ...w, phase: "settle" }), ow,
          addPath({ ...storedGhost(id, w.h), underExistingCharge: gh.underExistingCharge or not(rec(w.h).standing and st.markSeq.get(w.h) == w.m) },
            "batchLanded"))
      else all { not(st.mbFull), followGate(rep, id, "rsBatchRefusedStartsAgain") },
    }
  }
  /// M1.5 and M3.4: the record settles to `stored` and its open key goes, in one batch, by compare-and-set from the
  /// revision the attempt holds; after a store under a charge the role service reads the holder's mark at the leader
  /// once more and stores the wake where a mark stands (row 7). A stale revision starts again from step a.
  action rsSettle(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    val h = st.holder.get(a.role)
    val wakeIt = a.dec == "named" and h != "" and rec(h).standing
    all {
      gW(rep, id, "settle") or gW(rep, id, "finish"),
      if (a.rev == w.rrev and a.state == "accepting")
        emit(A("rsRecordSettlesStored", a.ns, id),
          { ...setAdm(st, id, { ...a, state: "stored", open: false, at: now }), wake: if (wakeIt) st.wake.set(h, true) else st.wake }, fo,
          { ...rs, work: dropWork(rep, id) }, ow, gh)
      else
        emit(A("rsSettleStaleStartsAgain", a.ns, id), st, fo, again(rep, id), ow, gh),
    }
  }
  /// M1.2: today's decision is written into the record by compare-and-set before the copy is stored.
  action rsToday(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    all {
      gW(rep, id, "today"),
      if (a.rev == w.rrev and a.state == "accepting" and a.dec == "")
        emit(A("rsRecordDecidesToday", w.h, id), setAdm(st, id, { ...a, dec: "today", dh: w.h }), fo,
          wset({ ...w, phase: "storeToday", rrev: st.rev + 1 }), ow, gh)
      else
        emit(A("rsTodayStaleStartsAgain", w.h, id), st, fo, again(rep, id), ow, gh),
    }
  }
  /// A message of project p waits under session h's standing mark that names p.
  def markedFor(h: str, p: str): bool = h != "" and rec(h).standing and rec(h).projects.contains(p)
  /// Today's store of the copy, with no charge; then the record settles (rsSettle).
  action rsStoreToday(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    val dh = a.dh
    val h = st.holder.get(a.role)
    val dupCopy = ddKnows(st, "copy", id, 0, now)
    // Row 15: after a recovery of envoy_session_marks, the owner's rewrite with a higher N and its row 2 answer repair
    // the mark once the owner sees the new epoch; until then markedHolderAnswers does not hold the owner's earlier suspend
    // against the role service. noneWaitsHolds counts from a "none waits" read of the record that stands (recover).
    val todayGhost = { ...storedGhost(id, ""), storedAsToday: gh.storedAsToday or dh != "",
      badAnswer: gh.badAnswer or (markedFor(h, a.proj) and ow.phase.get(h) == "suspended" and ow.seenEpoch.get(h) == st.epoch),
      nwViolated: gh.nwViolated or (markedFor(dh, a.proj) and gh.nwN.get(dh) == rec(dh).n) }
    all {
      gW(rep, id, "storeToday"),
      if (a.o != 0)
        if (batchLands(st, id, a.o))
          emit(A("rsStoresAsTodayByBatch", dh, id), withBatch(st, id, a, "", now), fo, wset({ ...w, phase: "settle" }), ow,
            addPath(todayGhost, "batchLandedToday"))
        else all { not(st.mbFull), followGate(rep, id, "rsTodayBatchRefusedStartsAgain") }
      else if (foundCopy(id))
        emit(A("rsTodayCopyFound", dh, id), st, fo, wset({ ...w, phase: "settle" }), ow, foundGhost(id, ""))
      else if (dupCopy)
        // v70: the duplicate answer names a sequence that the leader read cannot verify, so the attempt starts again.
        emit(A("rsTodayDuplicateUnverified", dh, id), st, fo, again(rep, id), ow, { ...gh, unverified: true })
      else all {
        not(st.mbFull),
        emit(A("rsStoresAsToday", dh, id), withPlainCopy(st, id, a, "", now), fo, wset({ ...w, phase: "settle" }), ow, todayGhost),
      },
    }
  }
  /// M3.2: a resume of a record named (S, m) with no stored copy reads mark.S at the leader first; at m it charges by
  /// the same steps, keeping S even if the role has changed holder.
  action rsResume(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val atM = rec(w.h).standing and st.markSeq.get(w.h) == w.m
    all {
      gW(rep, id, "resume"),
      emit(A(if (atM) "rsResumeFindsMarkAtM" else "rsResumeFindsMarkMoved", w.h, id), st, fo,
        wset({ ...w, phase: if (atM) "limit" else "resumeLimit" }), ow, gh),
    }
  }
  /// M3.2 (H1-B): at any other sequence it reads limit.S at the leader; where this id's charge is there it stores under
  /// that charge, whatever the mark now says, and otherwise it clears the name.
  action rsResumeLimit(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val has = lim(w.h).charges.contains(id)
    all {
      gW(rep, id, "resumeLimit"),
      emit(A(if (has) "rsResumeFindsCharge" else "rsResumeFindsNoCharge", w.h, id), st, fo,
        wset({ ...w, phase: if (has) "store" else "clear" }), ow, gh),
    }
  }
  /// M3.2: the clear, by compare-and-set from the revision whose name it read, only while the record still names that
  /// (S, m); then the attempt decides afresh (M1.4).
  action rsClear(rep: int, id: int): bool = {
    val w = workOf(rep, id)
    val a = admOf(id)
    all {
      gW(rep, id, "clear"),
      if (a.rev == w.rrev and a.state == "accepting" and a.dec == "named" and a.ns == w.h and a.nm == w.m)
        emit(A("rsRecordNameCleared", w.h, id), setAdm(st, id, { ...a, dec: "", ns: "", nm: 0 }), fo,
          wset({ ...w, phase: "lease", rrev: st.rev + 1 }), ow, { ...gh, nameCleared: true })
      else
        emit(A("rsClearStaleStartsAgain", w.h, id), st, fo, again(rep, id), ow, gh),
    }
  }
  def gRsDropWork(rep: int, id: int): bool = rs.up and hasWork(rep, id) and now >= admOf(id).created + AGE
  action rsDropWork(rep: int, id: int): bool = all {
    gRsDropWork(rep, id),
    emit(A("rsDropsWork", admOf(id).ns, id), st, fo, { ...rs, work: dropWork(rep, id) }, ow, gh),
  }
  /// Row 8: any replica's start or minute pass resumes an `accepting` record from step a.
  def gRsPass(rep: int, id: int): bool =
    rs.up and admOf(id).state == "accepting" and not(hasWork(rep, id)) and now < admOf(id).created + AGE
  action rsPass(rep: int, id: int): bool = all {
    gRsPass(rep, id),
    emit(A("rsPassResumesAccepting", admOf(id).ns, id), st, fo, wset({ ...NOWORK, rep: rep, id: id, phase: "rec" }), ow,
      { ...gh, twoAttempts: gh.twoAttempts or rs.work.exists(w => w.id == id and w.rep != rep) }),
  }
  /// Row 8 and M3.6, Close: at 73 hours the minute pass finishes an `accepting` record from its copy, or ends a record
  /// that never stored: one that names o first reads the gate and puts the closed marker that records `lost` (or follows
  /// a stored or closed marker there), or, while ENVOY_MAILBOXES is full, settles and owes the close; the end is a
  /// release that settles the record and owes its key write (M3.3).
  def gRsEndAccepting(id: int): bool = rs.up and admOf(id).state == "accepting" and now >= admOf(id).created + AGE
  action rsEndAccepting(id: int): bool = {
    val a = admOf(id)
    val rs2 = { ...rs, work: rs.work.filter(w => w.id != id) }
    all {
      gRsEndAccepting(id),
      if (foundCopy(id))
        emit(A("rsPassFinishesFromCopy", a.ns, id), setAdm(st, id, { ...a, state: "stored", open: false, at: now }), fo, rs2, ow, gh)
      else if (a.o != 0 and hasMk(st, id, "stored"))
        emit(A("rsPassFindsCopyGone", a.ns, id), setAdm(st, id, settledLost(a, now)), fo, rs2, ow, addPath(gh, "endFollowsStored"))
      else if (a.o != 0 and hasMk(st, id, "closed"))
        emit(A("rsPassFollowsClosedMarker", a.ns, id), setAdm(st, id, settledTo(a, lastMk(st, id, "closed").outcome, now)), fo, rs2, ow,
          addPath(gh, "endFollowsClosed"))
      else if (a.o != 0 and st.mbFull)
        emit(A("rsPassEndsCloseOwed", a.ns, id), setAdm(st, id, { ...settledLost(a, now), owes: a.ns, owesClose: true }), fo, rs2, ow,
          addPath(gh, "endCloseOwed"))
      else if (a.o != 0)
        emit(A("rsPassClosesAndEnds", a.ns, id), setAdm(putMk(st, closedMk(a, id, "lost", now)), id, { ...settledLost(a, now), owes: a.ns }),
          fo, rs2, ow, addPath(gh, "endClosePut"))
      else
        emit(A("rsPassEndsAccepting", a.ns, id), setAdm(st, id, { ...settledLost(a, now), owes: a.ns }), fo, rs2, ow, gh),
    }
  }
  /// Row 8: "the minute pass releases, by a read at the leader, the charge of a `stored` record whose message is gone".
  /// A copy is gone without a receipt or an expiry only where a whole-store restore rolled ENVOY_MAILBOXES back past
  /// its store. The release settles the record first and owes the key write to the named session (M3.3).
  def gRsPassGone(id: int): bool = rs.up and admOf(id).state == "stored" and not(copyIn(id))
  action rsPassGone(id: int): bool = {
    val a = admOf(id)
    all {
      gRsPassGone(id),
      emit(A("rsPassReleasesGoneCopy", a.ns, id),
        setAdm(st, id, { ...a, state: "gone", owes: if (a.dec == "named") a.ns else "" }), fo, rs, ow, gh),
    }
  }
  /// M3.6, Close: the start and minute passes put an owed closed marker once ENVOY_MAILBOXES has room, expecting the
  /// record's o; where the gate no longer stands at o the debt clears with nothing put, and the record keeps its own
  /// outcome.
  def gRsOwedClose(id: int): bool = rs.up and admOf(id).owesClose and not(st.mbFull)
  action rsOwedClose(id: int): bool = {
    val a = admOf(id)
    all {
      gRsOwedClose(id),
      if (gateLast(st, id) != a.o)
        emit(A("rsOwedCloseClears", a.ns, id), setAdm(st, id, { ...a, owesClose: false }), fo, rs, ow, addPath(gh, "owedCloseCleared"))
      else
        emit(A("rsPutsOwedClose", a.ns, id), setAdm(putMk(st, closedMk(a, id, outcomeOf(a), now)), id, { ...a, owesClose: false }), fo, rs,
          ow, addPath(gh, "owedClosePut")),
    }
  }
  /// Item 4: the sweep deletes a handled role copy W after its store.
  def gRsSweepCopy(id: int): bool = rs.up and st.kept.exists(m => m.id == id and now >= m.at + W)
  action rsSweepCopy(id: int): bool = all {
    gRsSweepCopy(id),
    emit(A("rsSweepDeletesCopy", "", id), { ...st, kept: st.kept.filter(m => not(m.id == id and now >= m.at + W)) }, fo, rs, ow,
      addPath(gh, "copySwept")),
  }
  /// M3.6, Delete, and item 4: a settled record that owes nothing and holds no charge is purged no sooner than W after
  /// its answer.
  def purgeable(id: int): bool = {
    val a = admOf(id)
    a.state != "none" and a.state != "accepting" and a.owes == "" and not(a.owesClose)
      and not(SESSIONS.exists(s => lim(s).charges.contains(id))) and now >= a.at + W
  }
  def pgOf(rep: int, id: int): Pg = rs.pg.filter(p => p.rep == rep and p.id == id).fold(NOPG, (a, p) => p)
  def hasPg(rep: int, id: int): bool = rs.pg.exists(p => p.rep == rep and p.id == id)
  def setPg(p: Pg): RoleSvc = { ...rs, pg: rs.pg.filter(x => not(x.rep == p.rep and x.id == p.id)).union(Set(p)) }
  def dropPg(rep: int, id: int): RoleSvc = { ...rs, pg: rs.pg.filter(x => not(x.rep == rep and x.id == id)) }
  def purgedGhost(id: int, p: str): Ghost = addPath({ ...gh, purged: gh.purged.union(Set(id)), purgedEver: gh.purgedEver.union(Set(id)) }, p)
  /// The purge first takes the gate's filtered count at the leader: 0 shows an empty gate, and the record goes at once.
  def gRsPurgeStart(rep: int, id: int): bool = rs.up and purgeable(id) and not(hasPg(rep, id))
  action rsPurgeStart(rep: int, id: int): bool = all {
    gRsPurgeStart(rep, id),
    if (gateOf(st, id) == Set())
      emit(A("rsPurgeFindsEmptyGate", "", id), setAdm(st, id, NOADM), fo, rs, ow, purgedGhost(id, "purgeEmptyGate"))
    else
      emit(A("rsPurgeCountsGate", "", id), st, fo, setPg({ ...NOPG, rep: rep, id: id, phase: "read" }), ow, gh),
  }
  /// It reads the gate: a filtered read, which can skip one marker (skip; 0 for none).
  action rsPurgeRead(rep: int, id: int, skip: int): bool = all {
    rs.up, hasPg(rep, id), pgOf(rep, id).phase == "read",
    skip == 0 or gateOf(st, id).exists(k => k.seq == skip),
    emit(A("rsPurgeReadsGate", "", id), st, fo,
      setPg({ ...pgOf(rep, id), phase: "count", read: gateOf(st, id).map(k => k.seq).exclude(Set(skip)) }), ow,
      if (skip != 0) addPath(gh, "purgeReadSkipped") else gh),
  }
  /// M3.6: the read is certified by the gate's count taken after it; a count above the read shows a skipped marker, and
  /// the purge reads again.
  action rsPurgeCountAfterRead(rep: int, id: int): bool = {
    val p = pgOf(rep, id)
    val n = gateOf(st, id).size()
    all {
      rs.up, hasPg(rep, id), p.phase == "count",
      if (n > p.read.size())
        emit(A("rsPurgeCountShowsSkip", "", id), st, fo, setPg({ ...p, phase: "read", read: Set() }), ow, gh)
      else
        emit(A("rsPurgeCountsAfterRead", "", id), st, fo, setPg({ ...p, phase: "del", cert: true }), ow, gh),
    }
  }
  /// It deletes by sequence each marker that its read showed, open markers first; a marker that a concurrent purge
  /// already deleted is gone, so its delete changes nothing.
  action rsPurgeDelete(rep: int, id: int): bool = {
    val p = pgOf(rep, id)
    val opens = p.read.filter(q => gateOf(st, id).exists(k => k.seq == q and k.kind == "open"))
    val q0 = (if (opens != Set()) opens else p.read).fold(INF, (a, q) => imin(a, q))
    all {
      rs.up, hasPg(rep, id), p.phase == "del", p.read != Set(),
      emit(A("rsPurgeDeletesMarker", "", id), { ...st, gates: st.gates.filter(k => not(k.id == id and k.seq == q0)) }, fo,
        setPg({ ...p, read: p.read.exclude(Set(q0)) }), ow, gh),
    }
  }
  /// After its last delete the purge takes the gate's count at the leader; the record goes only where that count is 0.
  action rsPurgeFinish(rep: int, id: int): bool = {
    val p = pgOf(rep, id)
    all {
      rs.up, hasPg(rep, id), p.phase == "del", p.read == Set(),
      if (gateOf(st, id) == Set() and purgeable(id))
        emit(A("rsPurgesRecord", "", id), setAdm(st, id, NOADM), fo, dropPg(rep, id), ow, purgedGhost(id, "purgeDone"))
      else
        emit(A("rsPurgeLeavesRecord", "", id), st, fo, dropPg(rep, id), ow, addPath(gh, "purgeLeft")),
    }
  }
  /// M3.3: the key write that a settled record owes, by compare-and-set on limit.S whether or not this id has an entry:
  /// it removes the entry where there is one and otherwise rewrites the value; where the key is absent and mark.S still
  /// stands at the record's m, it creates an explicit zero under the same mark check. Then the owed mark is cleared.
  pure def keyWrite(x: Store, s: str, id: int, m: int): Store = {
    val l = x.limits.get(s)
    if (l.has)
      { ...x, rev: x.rev + 1, released: if (l.charges.contains(id)) x.released.union(Set(id)) else x.released,
        limits: x.limits.set(s, { ...l, charges: l.charges.exclude(Set(id)), rev: x.rev + 1 }) }
    else if (x.recs.get(s).standing and x.markSeq.get(s) == m)
      { ...x, rev: x.rev + 1, limits: x.limits.set(s, { has: true, units: 0, charges: Set(), rev: x.rev + 1 }) }
    else x
  }
  def gRsOwed(id: int): bool = rs.up and admOf(id).owes != ""
  action rsOwed(id: int): bool = {
    val a = admOf(id)
    val s = a.owes
    val x = keyWrite(st, s, id, a.nm)
    all {
      gRsOwed(id),
      emit(A("rsWritesOwedKey", s, id), setAdm(x, id, { ...a, owes: "" }), fo, rs, ow,
        { ...gh, releaseTwice: gh.releaseTwice or (lim(s).charges.contains(id) and st.released.contains(id)),
          zeroCreated: gh.zeroCreated or (not(lim(s).has) and x.limits.get(s).has), owedWritten: true }),
    }
  }
  /// Action 2: receipt by any holder. It settles the record first, marking it received and owing the key write to the
  /// named session (M3.3).
  action rsReceive(id: int): bool = {
    val m = rmsgOf(id)
    val h = st.holder.get(m.role)
    val a = admOf(id)
    val x = { ...st, rmsgs: st.rmsgs.exclude(Set(m)), kept: st.kept.union(Set(m)) }
    all {
      rs.up, copyIn(id), h != "", awake(h), ow.present.get(h),
      emit(A("roleMessageReceived", h, id),
        if (a.state == "accepting" or a.state == "stored")
          setAdm(x, id, { ...a, state: "received", open: false, owes: if (a.dec == "named") a.ns else "" })
        else x,
        fo, rs, ow,
        { ...gh, nextHolderGot: if (m.under != "" and h != m.under) gh.nextHolderGot.union(Set(m.under)) else gh.nextHolderGot,
          receiptReleased: gh.receiptReleased or a.dec == "named" }),
    }
  }
  /// Row 10's bound for the check of a message stored under a charge, from the ghost's own record of events: the later
  /// of the stored time plus 72 hours and 72 hours after the earlier of the first end applied to the session and the
  /// role's first change of holder, each at or after the charge.
  pure def firstFrom(xs: Set[int], t: int): int = xs.fold(INF, (a, x) => if (x >= t and x < a) x else a)
  def expiryBound(m: RMsg): int =
    if (m.under == "") m.at + AGE
    else {
      val t0 = gh.chargedAt.get(m.id)
      val b = imin(firstFrom(gh.endTimes.get(m.under), t0), firstFrom(gh.changeTimes.get(m.role), t0))
      if (b >= INF) INF else imax(m.at, b) + AGE
    }
  /// M4.3: the expiry pass reads the role's lease. It expires nothing of project p while the lease's flag stands for p;
  /// where a standing mark of the holder has no flag of that mark it writes that mark's flag first (M4.1); otherwise the
  /// message is due at the later of its stored time plus 72 hours and the lease's anchor for p plus 72 hours, and the
  /// pass holds the lease revision it read.
  def gRsExpireRead(id: int): bool = {
    val m = rmsgOf(id)
    val l = lease(m.role)
    rs.up and copyIn(id) and not(rs.exp.exists(x => x._1 == id)) and not(l.flag.has and l.flag.projects.contains(m.proj))
      and now >= imax(m.at, l.anchor.get(m.proj)) + AGE
  }
  action rsExpireRead(id: int): bool = {
    val m = rmsgOf(id)
    val r = m.role
    val h = st.holder.get(r)
    all {
      gRsExpireRead(id),
      if (h != "" and rec(h).standing and not(lease(r).flag.has and sameMark(lease(r).flag, flagOf(h))))
        emit(A("rsExpiryWritesFlag", h, id), putFlag(st, r, flagOf(h)), fo, rs, ow,
          { ...flagGhost(gh, r, flagOf(h)), expiryBlocked: true })
      else
        emit(A("rsExpiryReadsLease", m.under, id), st, fo, { ...rs, exp: rs.exp.union(Set((id, lease(r).rev))) }, ow, gh),
    }
  }
  /// M4.3: the expiry commits by compare-and-set on the lease from the revision read; the copy goes and the record
  /// settles, owing the key write to the named session (M3.3). A moved lease drops the decision.
  action rsExpireCommit(id: int): bool = {
    val lr = rs.exp.filter(x => x._1 == id).fold(-1, (b, x) => x._2)
    val m = rmsgOf(id)
    val r = m.role
    val h = st.holder.get(r)
    val a = admOf(id)
    val rs2 = { ...rs, exp: rs.exp.filter(x => x._1 != id) }
    val x1 = { ...st, rev: st.rev + 1, lease: st.lease.set(r, { ...lease(r), rev: st.rev + 1 }), rmsgs: st.rmsgs.exclude(Set(m)),
               kept: st.kept.union(Set(m)) }
    // Row 10's bound counts from an applied end or a change of holder. For mail stored before a recovery that took its
    // session's record or limit.<sid> back, M4.6's anchor at the move's own time ends the protection instead, which
    // flaggedMailKept checks.
    val early = now < expiryBound(m) and not(gh.oosSessions.contains(m.under) and m.at <= gh.oosAt.get(m.under))
    val flagged = gh.protOn.get(r).contains(m.proj) or now < gh.protEnd.get((r, m.proj)) + AGE
    // A restore brings back mail as of the recovery point; until the owner sees the new epoch and writes its marks
    // again, row 15 accepts that loss, so the check starts once the owner has seen the restore.
    val marked = markedFor(h, m.proj) and ow.phase.get(h) == "suspended" and ow.seenEpoch.get(h) == st.epoch
    // T2 (dispatch://INFRA-7053/comment/e7fd5c19-ed9c-452f-8059-a3c1812b8e19), a known fault of v13 that version 15
    // fixes: v13's move writes no anchor for the retained mail of a role whose lease a recovery took back. The model
    // records such an expiry as T2 instead of failing, so the runs that T2 does not confound go on.
    val t2 = gh.t2Roles.contains(r)
    all {
      rs.up, rs.exp.exists(x => x._1 == id),
      if (copyIn(id) and lease(r).rev == lr)
        emit(A("roleMessageExpires", m.under, id),
          if (a.state == "accepting" or a.state == "stored")
            setAdm(x1, id, { ...a, state: "expired", open: false, owes: if (a.dec == "named") a.ns else "" })
          else x1,
          fo, rs2, ow,
          { ...gh, earlyExpiry: gh.earlyExpiry or (early and not(t2)), flagExpiry: gh.flagExpiry or (flagged and not(t2)),
            expiredWhileMarked: gh.expiredWhileMarked or (marked and not(t2)),
            paths: if (t2 and (early or flagged or marked)) gh.paths.union(Set("T2anchorLost")) else gh.paths })
      else
        emit(A("rsExpiryLeaseMoved", m.under, id), st, fo, rs2, ow, gh),
    }
  }
  /// M4.2: the minute pass reads the lease, then the mark at the leader, and turns into an anchor any flag whose mark does
  /// not stand (ended, missing, or another mark): at that mark's end time where the record names the flag's mark and has
  /// ended, otherwise at the pass's own time, which the model takes at the pass's write (row 12 counts from "any other
  /// write that ended it"; M4.6 anchors "at the time of its own write"). The write is a compare-and-set from the lease
  /// revision read, so a lease written in between makes it read again. A read holds -1 for "the pass's own time".
  def gRsFlagSweep(r: str): bool = rs.up and staleFlag(r) and not(rs.sweep.exists(x => x._1 == r))
  action rsFlagSweepRead(r: str): bool = {
    val f = lease(r).flag
    val x = rec(f.s)
    val t = if (x.has and not(x.standing) and x.owner == f.owner and x.gen == f.gen and x.n == f.n) x.endAt else -1
    all {
      gRsFlagSweep(r),
      emit(A("rsPassReadsStaleFlag", f.s, t), st, fo, { ...rs, sweep: rs.sweep.union(Set((r, lease(r).rev, t))) }, ow, gh),
    }
  }
  action rsFlagSweep(r: str): bool = {
    val lr = rs.sweep.filter(x => x._1 == r).fold(-1, (b, x) => x._2)
    val tr = rs.sweep.filter(x => x._1 == r).fold(-1, (b, x) => x._3)
    val t = if (tr >= 0) tr else now
    val rs2 = { ...rs, sweep: rs.sweep.filter(x => x._1 != r) }
    all {
      rs.up, rs.sweep.exists(x => x._1 == r),
      if (lease(r).rev == lr)
        emit(A("rsPassAnchorsFlag", lease(r).flag.s, t), { ...st, rev: st.rev + 1, lease: st.lease.set(r, toAnchor(lease(r), t, st.rev + 1)) },
          fo, rs2, ow, gh)
      else
        emit(A("rsPassFlagLeaseMoved", r, 0), st, fo, rs2, ow, gh),
    }
  }
  /// Action 7: a restart loses everything held in memory; a sender whose send got no answer retries it.
  // ----- M4.6: the move to a new lease generation after a recovery (mechanism v13) -----
  /// A record that v70 rebuilds from a copy, or that M4.6 rebuilds from a marker: it names no session.
  pure def rebuilt(state: str, reason: str, role: str, proj: str, created: int, g: int, t: int): Adm =
    { ...NOADM, state: state, role: role, proj: proj, created: created, g: g, reason: reason, at: t }
  /// The one rule that M4.6 applies to each gate and each unsettled record, after v70's reconcile of records with the
  /// retained copies (an `accepting` record whose copy is found finishes `stored`). Finding F1 (round 5a): v13 leaves an
  /// unsettled record that names no o as it is ("its open step adopts what its gate holds"), but a `today` decision takes
  /// no open step and stores by v70's store, so a recovery that took a refused record back to before its name turns the
  /// gate's closed marker into an acceptance, against item 5. The model draws the fix it proposes: such a record takes its
  /// gate's stored or closed marker in the move, as one that names o does (fault v13-no-o-record-ignores-gate restores
  /// v13's rule).
  pure def gateRuleOf(x: Store, id: int, t: int): str = {
    val a = x.adm.get(id)
    if (a.state == "accepting" and foundIn(x, id)) "moveFinishesFromCopy"
    else if (a.state == "accepting" and a.o != 0)
      if (hasMk(x, id, "stored")) "moveStoredNoCopyLost"
      else if (hasMk(x, id, "closed")) "moveSettlesToClosed"
      else if (gateOf(x, id) != Set()) (if (lastOpen(x, id) != a.o) "moveToLastOpen" else "moveOpenAtO")
      else if (ddKnows(x, "gate", id, a.g, t)) "moveOpenUnverified"
      else "movePublishesOpen"
    else if (a.state == "accepting" and hasMk(x, id, "stored")) "moveNoOStoredNoCopyLost"
    else if (a.state == "accepting" and hasMk(x, id, "closed")) "moveNoOSettlesToClosed"
    else if (a.state == "none")
      if (foundIn(x, id)) "moveRebuildsFromCopy"
      else if (hasMk(x, id, "stored")) "moveRebuildsLost"
      else if (hasMk(x, id, "closed")) "moveRebuildsClosed"
      else if (gateOf(x, id) != Set()) (if (t >= lastMk(x, id, "open").at + W) "moveDeletesOpenGate" else "moveKeepsOpenGate")
      else ""
    else ""
  }
  pure def gateRule(x: Store, id: int, t: int): Store = {
    val a = x.adm.get(id)
    val r = gateRuleOf(x, id, t)
    val c = copyOf(x, id)
    val ks = lastMk(x, id, "stored")
    val kc = lastMk(x, id, "closed")
    if (r == "moveFinishesFromCopy") setAdm(x, id, { ...a, state: "stored", open: false, at: t })
    else if (r == "moveStoredNoCopyLost" or r == "moveNoOStoredNoCopyLost") setAdm(x, id, settledLost(a, t))
    else if (r == "moveSettlesToClosed" or r == "moveNoOSettlesToClosed") setAdm(x, id, settledTo(a, kc.outcome, t))
    else if (r == "moveToLastOpen") setAdm(x, id, { ...a, o: lastOpen(x, id) })
    else if (r == "movePublishesOpen") setAdm(putMk(x, openMk(a, id, t)), id, { ...a, o: x.mbSeq + 1 })
    else if (r == "moveRebuildsFromCopy") setAdm(x, id, rebuilt("stored", "", c.role, c.proj, c.at, x.lgen, t))
    else if (r == "moveRebuildsLost") setAdm(x, id, rebuilt("ended", "lost", ks.role, ks.proj, ks.at, x.lgen, t))
    else if (r == "moveRebuildsClosed")
      setAdm(x, id, rebuilt(if (kc.outcome == "limit") "refused" else "ended", kc.outcome, kc.role, kc.proj, kc.at, x.lgen, t))
    else if (r == "moveDeletesOpenGate") { ...x, gates: x.gates.filter(k => k.id != id) }
    else x
  }
  /// Second: every owed key write (M3.3) and every owed close (M3.6).
  pure def finishOwedOf(x: Store, id: int, t: int): Store = {
    val a = x.adm.get(id)
    val x1 = if (a.owes != "") setAdm(keyWrite(x, a.owes, id, a.nm), id, { ...a, owes: "" }) else x
    val a1 = x1.adm.get(id)
    if (not(a1.owesClose)) x1
    else if (gateLast(x1, id) != a1.o) setAdm(x1, id, { ...a1, owesClose: false })
    else if (x1.mbFull) x1
    else setAdm(putMk(x1, closedMk(a1, id, outcomeOf(a1), t)), id, { ...a1, owesClose: false })
  }
  /// Third: row 8's sweep releases each charge whose record does not name that session and is not `accepting` or
  /// `stored` and owes no key write.
  pure def keptIn(x: Store, s: str, id: int): bool = {
    val a = x.adm.get(id)
    a.ns == s and (a.state == "accepting" or a.state == "stored" or a.owes == s)
  }
  pure def sweepOf(x: Store): Store =
    { ...x, rev: x.rev + 1, limits: SESSIONS.mapBy(s => {
      val l = x.limits.get(s)
      val keep = l.charges.filter(id => keptIn(x, s, id))
      if (keep == l.charges) l else { ...l, charges: keep, rev: x.rev + 1 }
    }) }
  /// Then M4.6's lease rules: the role service turns into an anchor, at the time of its own write, every flag whose mark
  /// is now missing, ended or another mark, and writes again the flag of every lease whose holder's mark stands.
  pure def flagRules(x: Store, t: int): Store = {
    val stale = ROLES.filter(r => x.lease.get(r).flag.has and not(standsFor(x.recs.get(x.lease.get(r).flag.s), x.lease.get(r).flag)))
    val x1 = if (stale == Set()) x
      else { ...x, rev: x.rev + 1, lease: ROLES.mapBy(r => if (stale.contains(r)) toAnchor(x.lease.get(r), t, x.rev + 1) else x.lease.get(r)) }
    val need = ROLES.filter(r => {
      val h = x1.holder.get(r)
      h != "" and x1.recs.get(h).standing and not(x1.lease.get(r).flag.has and sameMark(x1.lease.get(r).flag, markFlag(h, x1.recs.get(h))))
    })
    if (need == Set()) x1
    else { ...x1, rev: x1.rev + 1, lease: ROLES.mapBy(r => if (need.contains(r))
      replaceFlag(x1.lease.get(r), markFlag(x1.holder.get(r), x1.recs.get(x1.holder.get(r))), t, x1.rev + 1) else x1.lease.get(r)) }
  }
  /// M4.6 after a recovery: every replica stops, and the advance to a new lease generation runs its move with writers held
  /// before any replica serves: first v70's reconcile and the rule of each gate (`reconcile`), then the owed key writes and
  /// closes, then row 8's sweep of limit.<sid>; then the lease rules.
  pure def moveStore(x0: Store, t: int, reconcile: bool): Store = {
    val x1 = { ...x0, lgen: x0.lgen + 1 }
    val x2 = if (reconcile) 1.to(MAX_RMSGS).fold(x1, (x, id) => gateRule(x, id, t)) else x1
    flagRules(sweepOf(1.to(MAX_RMSGS).fold(x2, (x, id) => finishOwedOf(x, id, t))), t)
  }
  /// The move's rules taken, for the witnesses; T1 and T4 name two faults of v13 that INFRA-7055's version 15 fixes
  /// (e7fd5c19): a `stored` record whose copy a recovery dropped, and a gate whose record a purge deleted.
  def moveLabels(x: Store): Set[str] =
    1.to(MAX_RMSGS).map(id => gateRuleOf(x, id, now)).exclude(Set(""))
      .union(if (1.to(MAX_RMSGS).exists(id => x.adm.get(id).state == "stored" and not(foundIn(x, id)))) Set("T1storedCopyDropped") else Set())
      .union(if (gh.purgedEver.exists(id => x.adm.get(id).state == "none" and gateOf(x, id) != Set())) Set("T4gateOfPurgedSend") else Set())
  action rsCrash: bool = all {
    rs.up,
    emitD(A("roleServiceStops", "", 0), st, fo, { ...rsIdle(rs.epoch), up: false, moveFor: rs.moveFor }, ow,
      { ...gh, retry: gh.retry.union(rs.work.map(w => (w.id, admOf(w.id).role))),
        restartBeforeTaken: gh.restartBeforeTaken or SESSIONS.exists(s => rs.applied.get(s) >= 0 and rs.applied.get(s) == rs.view.get(s).n
          and not(st.taken.get(s).has and st.taken.get(s).n == rs.view.get(s).endN)) }),
  }
  /// It reads every mark.* at its start; a start after a change of the marks bucket's identity is the re-read, which
  /// also sweeps limit.* and turns stale flags into anchors. After a recovery the start runs M4.6's move first
  /// (moveStore), with ENVOY_MAILBOXES able to take the markers it writes.
  action rsStart: bool = {
    val x = moveStore(st, now, true)
    all {
      not(rs.up),
      if (rs.moveFor == Set())
        emit(A("roleServiceStarts", "", 0), if (rs.epoch != st.epoch) rereadStore else st, fo,
          { ...rsIdle(st.epoch), view: SESSIONS.mapBy(s => viewOf(rec(s))) }, ow,
          { ...gh, strayReleased: gh.strayReleased or (rs.epoch != st.epoch and anyStray) })
      else all {
        not(st.mbFull),
        emit(A("roleServiceMoves", "", x.lgen), x, fo, { ...rsIdle(st.epoch), view: SESSIONS.mapBy(s => viewOf(x.recs.get(s))) }, ow,
          { ...gh, strayReleased: gh.strayReleased or SESSIONS.exists(s => x.limits.get(s).charges.size() < lim(s).charges.size()),
            paths: gh.paths.union(moveLabels(st)) }),
      },
    }
  }
  def rsCan: bool = rs.up and (
    gRsReread
      or SESSIONS.exists(s => gObserve(s) or gRsApply(s) or gRsTaken(s) or gRsNwStart(s) or nwOf(s).phase != "" or gRsWake(s))
      or REPS.exists(rep => 1.to(MAX_RMSGS).exists(id => hasWork(rep, id) or gRsPass(rep, id) or gRsPurgeStart(rep, id) or hasPg(rep, id)))
      or 1.to(MAX_RMSGS).exists(id => gRsEndAccepting(id) or gRsPassGone(id) or gRsOwed(id) or gRsExpireRead(id) or rs.exp.exists(x => x._1 == id)
        or gRsOwedClose(id) or gRsSweepCopy(id))
      or ROLES.exists(r => gRsFlagSweep(r) or rs.sweep.exists(x => x._1 == r)))

  // ===== Changes of holder (row 10, M4.2, M4.4) =====
  /// M4.2: a lease write that changes or clears the holder turns a standing flag into a wait anchor at its own time, for
  /// each project the flag names.
  pure def leaseChange(l: Lease, t: int, rev: int): Lease =
    { rev: rev, flag: NOFLAG, anchor: if (l.flag.has) raiseAnchor(l.anchor, l.flag.projects, t) else l.anchor }
  /// Row 2: a claim of a role by the marked session withdraws the role service's "none waits" answer; the
  /// owner then freezes only on an answer whose order is not older than the claim.
  pure def changeHolder(x: Store, r: str, c: str, t: int, raise: bool): Store =
    { ...x, holder: x.holder.set(r, c), epochs: if (raise) x.epochs.set(r, x.epochs.get(r) + 1) else x.epochs,
      rev: x.rev + 1, lease: x.lease.set(r, leaseChange(x.lease.get(r), t, x.rev + 1)),
      rans: if (c == "") x.rans else x.rans.set(c, NORANS),
      claimOrder: if (c == "") x.claimOrder else x.claimOrder.set(c, x.rev + 1) }
  /// The holder's mark stands with no flag of that mark on the role's lease.
  def unflagged(r: str, h: str): bool = h != "" and rec(h).standing and not(lease(r).flag.has and sameMark(lease(r).flag, flagOf(h)))
  /// Action 5: a hard claim takes the role and raises its epoch; it releases no charge and writes no flag first (M4.2).
  action hardClaim(r: str, c: str): bool = all {
    rs.up, awake(c), ow.present.get(c), st.holder.get(r) != c,
    emitD(A("hardClaim", c, 0), changeHolder(st, r, c, now, true), fo, rs, ow,
      { ...gh, claimWhileMailWaits: gh.claimWhileMailWaits or st.rmsgs.exists(m => m.role == r and m.under != ""),
        changeTimes: gh.changeTimes.set(r, gh.changeTimes.get(r).union(Set(now))) }),
  }
  /// M4.4: the soft claim, reap and presence paths on a role whose holder has lapsed. One that reads the holder's mark at
  /// the leader standing with no flag of that mark writes that mark's flag first (M4.1) and refuses on it; while the
  /// lease's flag stands it refuses; otherwise it changes or clears the holder.
  action lapsedHolderPath(name: str, r: str, c: str): bool = {
    val h = st.holder.get(r)
    all {
      rs.up, h != "", h != c, not(ow.present.get(h)),
      if (unflagged(r, h))
        emitD(A(name, h, 1), putFlag(st, r, flagOf(h)), fo, rs, ow,
          { ...flagGhost(gh, r, flagOf(h)), refusedByFlag: true })
      else if (lease(r).flag.has)
        emitD(A(name, h, 2), st, fo, rs, ow, { ...gh, refusedByFlag: true })
      else
        emitD(A(name, h, 0), changeHolder(st, r, c, now, false), fo, rs, ow,
          { ...gh, markedRoleTaken: gh.markedRoleTaken or (ow.phase.get(h) == "suspended" and rec(h).standing),
            changeTimes: gh.changeTimes.set(r, gh.changeTimes.get(r).union(Set(now))) }),
    }
  }
  /// An other-session soft claim of a role; a role with no holder is claimed at once.
  action softClaim(r: str, c: str): bool = {
    val h = st.holder.get(r)
    all {
      awake(c), ow.present.get(c), h != c,
      if (h == "")
        all { rs.up, emitD(A("softClaim", c, 0), changeHolder(st, r, c, now, false), fo, rs, ow,
          { ...gh, changeTimes: gh.changeTimes.set(r, gh.changeTimes.get(r).union(Set(now))) }) }
      else lapsedHolderPath("softClaim", r, c),
    }
  }
  /// The hand-back reap, which waits for the role service's read of every mark after a restore (row 15).
  action reap(r: str): bool = all { rs.epoch == st.epoch, lapsedHolderPath("reap", r, "") }
  /// The presence path: on presence expiry the role service counts the holder gone, which in the model clears the
  /// holder as the reap does.
  action presenceCheck(r: str): bool = lapsedHolderPath("presenceCheck", r, "")

  // ===== Time and the store =====
  action tick: bool = all {
    now < MAX_TIME,
    st' = { ...st, copies: st.copies.filter(c => c.never or c.at + AGE > now + 1) },
    ow' = { ...ow, lastSeen: SESSIONS.mapBy(s => if (ow.present.get(s)) now + 1 else ow.lastSeen.get(s)) },
    now' = now + 1, fo' = fo, rs' = rs, gh' = gh, bk' = bk, hasBk' = hasBk, cp' = cp, hasCp' = hasCp, act' = A("tick", "", now + 1),
    budget' = budget,
  }
  action takeBackup: bool = all {
    st' = st, bk' = st, hasBk' = true, cp' = cp, hasCp' = hasCp, fo' = fo, rs' = rs, ow' = ow, gh' = gh, now' = now,
    act' = A("backup", "", st.rev), budget < MAX_DISRUPT, budget' = budget + 1,
  }
  /// A forced recovery's second point: a surviving replica of each store holds the acknowledged writes up to now.
  action quorumPoint: bool = all {
    hasBk, not(hasCp),
    st' = st, bk' = bk, hasBk' = hasBk, cp' = st, hasCp' = true, fo' = fo, rs' = rs, ow' = ow, gh' = gh, now' = now,
    act' = A("quorumPoint", "", st.rev), budget < MAX_DISRUPT, budget' = budget + 1,
  }
  // ----- Recoveries (row 15, INFRA-7052's R7, rulings 300f20a4 and e7fd5c19) -----
  /// The parts of the store that each of the role service's three stores holds. A new copy of envoy_session_marks has a
  /// new stream identity (epoch).
  pure def marksFrom(x: Store, y: Store): Store =
    { ...x, recs: y.recs, prevRecs: y.prevRecs, count: y.count, countRev: y.countRev, pending: y.pending, slots: y.slots,
      limits: y.limits, ends: y.ends, prevEnds: y.prevEnds, taken: y.taken, markSeq: y.markSeq, charged: y.charged,
      released: y.released, epoch: x.epoch + 1 }
  pure def mailboxesFrom(x: Store, y: Store): Store =
    { ...x, copies: y.copies, mseq: y.mseq, gates: y.gates, rmsgs: y.rmsgs, kept: y.kept, mbSeq: y.mbSeq }
  pure def leasesFrom(x: Store, y: Store): Store =
    { ...x, holder: y.holder, epochs: y.epochs, lease: y.lease, adm: y.adm, claimOrder: y.claimOrder, rans: y.rans, lgen: y.lgen }
  /// A store that a recovery leaves empty: no record, no copy, no lease, no holder, generation 0.
  pure val EMPTY: Store = { ...initStore(List()), holder: ROLES.mapBy(r => "") }
  /// The sends whose record, copy, gate or charge a recovery takes back.
  def changedIds(x: Store): Set[int] = 1.to(MAX_RMSGS).filter(id => x.adm.get(id) != admOf(id)
    or x.rmsgs.filter(m => m.id == id) != st.rmsgs.filter(m => m.id == id) or x.kept.filter(m => m.id == id) != st.kept.filter(m => m.id == id)
    or gateOf(x, id) != gateOf(st, id) or SESSIONS.exists(s => x.limits.get(s).charges.contains(id) != lim(s).charges.contains(id)))
  /// The sessions whose limit.<sid>, record, end keys or copies a recovery takes back.
  def changedSessions(x: Store): Set[str] = SESSIONS.filter(s => x.limits.get(s) != lim(s) or x.recs.get(s) != rec(s)
    or OWNERS.exists(o => keyIn(x.ends, o, s) != endk(o, s)) or x.copies.filter(c => c.sid == s) != st.copies.filter(c => c.sid == s))
  /// Row 15 and INFRA-7052's full stop: every recovery holds the writers and every hub server stops before the recovered
  /// store serves, so every connection ends: fan-out loses its memory, and the role service stops and runs M4.6's move at
  /// its next start (the condition of 300f20a4; v13 lacks the trigger for a new stream identity of envoy_session_marks,
  /// T3, which its version 15 adds, and the model draws it). A recovery of ENVOY_MAILBOXES rebuilds the server's record of
  /// ids from the stored messages. `whole` is the whole-store restore, one cut whose lost hour row 15 accepts; every other
  /// recovery is row 15's out-of-step case.
  action recover(st1: Store, label: str, whole: bool): bool = {
    val mbChanged = st1.gates != st.gates or st1.rmsgs != st.rmsgs or st1.kept != st.kept or st1.mbSeq != st.mbSeq
    val st2 = { ...st1, rev: st.rev + 1, mbFull: st.mbFull, dd: if (mbChanged) rebuiltDd(st1) else st.dd }
    // The sends whose recorded outcome this recovery lost with no closed or stored marker and no copy left: the record
    // is gone, or a settled record went back to `accepting`. Both the admission's outcome and its stored evidence are
    // lost, so v70's recovery exception lets each be decided afresh (retryHearsAnswer); item 5 keeps an outcome only
    // where its closed or stored marker survives.
    val noEv = 1.to(MAX_RMSGS).filter(id => not(hasMk(st2, id, "stored") or hasMk(st2, id, "closed")) and not(foundIn(st2, id))
      and ((st2.adm.get(id).state == "none" and (admOf(id).state != "none" or gateOf(st, id) != Set() or foundCopy(id)))
        or (st2.adm.get(id).state == "accepting"
          and Set("stored", "refused", "ended", "received", "expired", "gone").contains(admOf(id).state))))
    // The sends whose copy or gate this recovery removed, leaving no copy and no closed or stored marker: the move lets
    // each store once more (M4.6), so a later decision may store it, and its earlier decision no longer counts for
    // decidedOnce (a store under a third decision still fails).
    val noCopy = 1.to(MAX_RMSGS).filter(id => not(hasMk(st2, id, "stored") or hasMk(st2, id, "closed"))
      and not(foundIn(st2, id)) and (gateOf(st, id) != Set() or foundCopy(id)))
    all {
      gh.restores < 2,
      st' = st2, bk' = bk, hasBk' = hasBk, cp' = cp, hasCp' = hasCp,
      fo' = { ...fo, cread: PARTS.mapBy(p => NOCREAD) },
      rs' = { ...rsIdle(rs.epoch), up: false, moveFor: rs.moveFor.union(Set(label)) },
      ow' = { ...ow, op: SESSIONS.mapBy(x => NOOP) },
      gh' = protGhost(sendGhost({ ...gh, restores: gh.restores + 1, retry: gh.retry.union(rs.work.map(w => (w.id, admOf(w.id).role))),
              purged: Set(),
              oosIds: if (whole) gh.oosIds else gh.oosIds.union(changedIds(st2)),
              lostIds: if (whole) gh.lostIds.union(changedIds(st2)) else gh.lostIds,
              oosSessions: if (whole) gh.oosSessions else gh.oosSessions.union(changedSessions(st2)),
              t2Roles: gh.t2Roles.union(ROLES.filter(r => st2.lease.get(r) != lease(r) or st2.holder.get(r) != st.holder.get(r))),
              recovered: 1.to(MAX_RMSGS).mapBy(id => gh.recovered.get(id) + (if (changedIds(st2).contains(id)) 1 else 0)),
              noEvidence: gh.noEvidence.union(noEv),
              storedUnder: 1.to(MAX_RMSGS).mapBy(id => if (noEv.contains(id) or noCopy.contains(id)) Set() else gh.storedUnder.get(id)),
              oosAt: if (whole) gh.oosAt else SESSIONS.mapBy(s => if (changedSessions(st2).contains(s)) now else gh.oosAt.get(s)),
              // A "none waits" read of a record that the recovery took back no longer reads the record that stands.
              nwN: SESSIONS.mapBy(s => if (st2.recs.get(s) != rec(s)) 0 else gh.nwN.get(s)) }, st, st2, now), st, st2, now),
      now' = now, act' = A(label, "", 0), budget < MAX_DISRUPT, budget' = budget + 1,
    }
  }
  /// INFRA-7053's ruling on finding 2 (from INFRA-7052's v105): a loss of the whole store restores every marked store
  /// from one backup taken under one writer hold, with the streams (row 15). One cut: nothing is out of step; mail of
  /// the lost hour is lost with it. R3-H2: envoy_context_records comes back under a new stream identity.
  action restore: bool = all {
    hasBk,
    recover({ ...bk, epoch: st.epoch + 1, cid: st.cid + 1,
      ctxs: SESSIONS.mapBy(x => bk.ctxs.get(x).foldl(List(), (a, c) => a.append({ ...c, cid: st.cid + 1 }))) }, "restore", true),
  }
  /// 300f20a4: a repair of one damaged store from the newest marked backup while the others stay current.
  action repairMarks: bool = all { hasBk, recover(marksFrom(st, bk), "repairMarks", false) }
  action repairMailboxes: bool = all { hasBk, recover(mailboxesFrom(st, bk), "repairMailboxes", false) }
  action repairLeases: bool = all { hasBk, recover(leasesFrom(st, bk), "repairLeases", false) }
  /// e7fd5c19: a recovery that leaves one of the three stores empty.
  action emptyMarks: bool = recover(marksFrom(st, EMPTY), "emptyMarks", false)
  action emptyMailboxes: bool = recover(mailboxesFrom(st, EMPTY), "emptyMailboxes", false)
  action emptyLeases: bool = recover(leasesFrom(st, EMPTY), "emptyLeases", false)
  /// e7fd5c19: a forced recovery after a lost quorum takes each of the three stores back to its own point: the backup's
  /// (0), the quorum point's (1) or the present (2), one each, in each of the six orders o = (ENVOY_MAILBOXES,
  /// envoy_role_leases, envoy_session_marks).
  pure val ORDERS = Set((0, 1, 2), (0, 2, 1), (1, 0, 2), (1, 2, 0), (2, 0, 1), (2, 1, 0))
  pure def pointOf(i: int, a: Store, b: Store, c: Store): Store = if (i == 0) a else if (i == 1) b else c
  action forcedRecoveryIn(o: (int, int, int)): bool = {
    val x = marksFrom(leasesFrom(mailboxesFrom(st, pointOf(o._1, bk, cp, st)), pointOf(o._2, bk, cp, st)), pointOf(o._3, bk, cp, st))
    all { hasBk, hasCp, recover({ ...x, epoch: if (o._3 == 2) st.epoch else st.epoch + 1 }, "forcedRecovery", false) }
  }
  action forcedRecovery: bool = { nondet o = ORDERS.oneOf() forcedRecoveryIn(o) }
  /// ENVOY_MAILBOXES refuses writes for want of room (it refuses when full, without a drop), and later has room again.
  /// The model draws the refusal for the role service's writes: the gate markers and the role copies.
  action mailboxFills: bool = all { not(st.mbFull), emitD(A("mailboxFull", "", 0), { ...st, mbFull: true }, fo, rs, ow, gh) }
  action mailboxDrains: bool = all { st.mbFull, emit(A("mailboxHasRoom", "", 0), { ...st, mbFull: false }, fo, rs, ow, gh) }

  // ===== Steps =====
  // The step weights service progress twice and puts the disruptive events in one branch, so a trace of a
  // hundred steps reaches the protocol's later states; the budget bounds the disruptions in each trace.
  action ownerStep(s: str): bool = any {
    { nondet ps = PROJECT_SETS.oneOf() ownerSuspendWith(s, ps) },
    ownerRepublish(s), ownerFreeze(s), ownerAbandon(s), ownerOnRefusal(s), ownerResume(s), ownerWoken(s),
    ownerDelete(s), ownerRewrite(s), operatorRead(s), operatorWrite(s),
  }
  action sessionStep(s: str): bool = any { handle(s), presenceBack(s), sendMsg(s), sessionReturns(s) }
  action fanoutWork(p: str): bool = {
    val s = sessionOf(p)
    any {
      fanRead(p), fanReadRewriting(p), fanCountWrite(p), fanCreate(p), fanRemoveFinish(p), fanStart(p), fanRebuild,
      { nondet o = OWNERS.oneOf() any { fanApplyEnd(o, s), fanDropEnd(o, s), fanReplayEnd(o, s) } },
      fanEndC(s), fanBC(s), fanFloor(s), fanDelHandled(s), fanZeroCopies(s), fanDropLimit(s), fanRetire(s),
      fanRemoveStart(s), fanRemoveGuardBack(s), fanRemoveCount(s), fanWakeAgain(s), fanAbsenceRetire(s),
    }
  }
  action roleWork: bool = {
    nondet s = SESSIONS.oneOf()
    nondet r = ROLES.oneOf()
    nondet id = 1.to(MAX_RMSGS).oneOf()
    nondet rep = REPS.oneOf()
    any {
      rsObserve(s), rsReread, rsApply(s), rsTaken(s), rsWake(s),
      rsNwStart(s), rsNwLeases(s), rsNwMark2(s), rsNwFlags(s), rsNwOpen(s), rsNwStored(s), rsNwAnswer(s),
      rsRecRead(rep, id), rsLeaseRead(rep, id), rsMarkRead(rep, id), rsDecFlag(rep, id), rsLimitRead(rep, id), rsName(rep, id),
      rsChargeBatch(rep, id), rsStoreCopy(rep, id), rsSettle(rep, id), rsToday(rep, id), rsStoreToday(rep, id),
      rsResume(rep, id), rsResumeLimit(rep, id), rsClear(rep, id), rsDropWork(rep, id), rsPass(rep, id),
      rsEndAccepting(id), rsPassGone(id), rsOwed(id), rsReceive(id), rsExpireRead(id), rsExpireCommit(id), rsFlagSweepRead(r), rsFlagSweep(r),
      rsStart, senderRetry(id, r, rep), rsOwedClose(id), rsSweepCopy(id), senderResend(id, rep),
      rsPurgeStart(rep, id), rsPurgeCountAfterRead(rep, id), rsPurgeDelete(rep, id), rsPurgeFinish(rep, id),
      { nondet skip = 0.to(8).oneOf() rsPurgeRead(rep, id, skip) },
    }
  }
  /// The attempt steps of roleWork, drawn from the attempts that exist. Each of them is enabled only where rs.work holds
  /// an attempt (rep, id) (gW and gRsDropWork require hasWork), and every (rep, id) of rs.work is one roleWork can draw,
  /// so roleAttempt takes no transition that roleWork cannot take; it only draws the existing attempts more often.
  action roleAttempt: bool = {
    nondet w = rs.work.oneOf()
    any {
      rsRecRead(w.rep, w.id), rsLeaseRead(w.rep, w.id), rsMarkRead(w.rep, w.id), rsDecFlag(w.rep, w.id),
      rsLimitRead(w.rep, w.id), rsName(w.rep, w.id), rsChargeBatch(w.rep, w.id), rsStoreCopy(w.rep, w.id),
      rsSettle(w.rep, w.id), rsToday(w.rep, w.id), rsStoreToday(w.rep, w.id), rsResume(w.rep, w.id),
      rsResumeLimit(w.rep, w.id), rsClear(w.rep, w.id), rsDropWork(w.rep, w.id),
    }
  }
  action senders: bool = {
    nondet s = SESSIONS.oneOf()
    nondet r = ROLES.oneOf()
    nondet p = PROJECTS.oneOf()
    nondet rep = REPS.oneOf()
    any { roleSendOf(r, p, rep), sendMsg(s), mailboxDrains }
  }
  action disrupt: bool = {
    nondet s = SESSIONS.oneOf()
    nondet p = PARTS.oneOf()
    nondet r = ROLES.oneOf()
    nondet c = SESSIONS.oneOf()
    any {
      fanStop(p), rsCrash, presenceLapse(s), ownerGone(s), sessionEnd(s), foreignEnd(s), foreignMark(s), contextCreated(s), contextRecreated(s),
      hardClaim(r, c), softClaim(r, c), reap(r), presenceCheck(r), takeBackup, quorumPoint, restore, repairMarks, repairMailboxes,
      repairLeases, emptyMarks, emptyMailboxes, emptyLeases, forcedRecovery, mailboxFills, fanRemoveBatchFaulty(s),
    }
  }
  /// The step weights. Simulation weight only: an existing attempt has four more branches (roleAttempt, a subset of
  /// roleWork's transitions), which lowers every other branch's draw share, tick's from 1/9 to 1/13. Every old branch
  /// stays, unchanged, so the transitions, and so the reachable states, are the same as before.
  action step = any {
    { nondet s = SESSIONS.oneOf() ownerStep(s) },
    { nondet s = SESSIONS.oneOf() sessionStep(s) },
    { nondet p = PARTS.oneOf() fanoutWork(p) },
    { nondet p = PARTS.oneOf() fanoutWork(p) },
    roleWork,
    roleWork,
    roleAttempt,
    roleAttempt,
    roleAttempt,
    roleAttempt,
    senders,
    disrupt,
    tick,
  }

  // ===== Settled: no service has an internal step left and no owner is between steps =====
  def operatorCan(s: str): bool =
    ow.op.get(s).has or (ow.gone.get(s) and rec(s).standing and not(endTakes(rec(s).owner, s)))
  def settled: bool =
    PARTS.forall(p => fo.up.get(p) and fo.epoch.get(p) == st.epoch and not(fanCan(p)))
      and rs.up and not(rsCan) and gh.retry == Set()
      and SESSIONS.forall(s => not(operatorCan(s)) and ow.phase.get(s) != "suspending"
        and (ow.phase.get(s) == "suspended" implies ow.seenEpoch.get(s) == st.epoch)
        and not(st.wake.get(s) and not(ow.gone.get(s)) and ow.phase.get(s) != "deleted"))

  // ===== Invariants =====
  /// At most one record, and so one slot, for each session.
  val oneSlotPerSession = SESSIONS.forall(s => st.slots.get(s) <= 1)
  /// The count equals the number of records, the open pending entries accounted for.
  val countMatchesRecords = {
    val recsN = SESSIONS.filter(s => rec(s).has).size()
    val creating = PARTS.filter(p => st.pending.get(p).has and st.pending.get(p).op == "create" and not(rec(st.pending.get(p).sid).has)).size()
    val deleting = PARTS.filter(p => st.pending.get(p).has and st.pending.get(p).op == "delete" and rec(st.pending.get(p).sid).has).size()
    st.count == recsN + creating - deleting
  }
  val countWithinCap = st.count >= 0 and st.count <= CAP
  /// A record goes only when nothing kept under it remains; a recovery that takes a session's limit.<sid>, record or
  /// copies out of step with the others shifts only that session (row 15).
  def oosSession(s: str): bool = gh.oosSessions.contains(s)
  def oosSend(id: int): bool = gh.oosIds.contains(id)
  /// The live copies under s of sends that a recovery took out of step: each waits without its charge (row 15's harm
  /// clause) and no longer counts toward the session's slot.
  def oosUnder(s: str): int = gh.oosIds.filter(id => st.rmsgs.exists(m => m.id == id and m.under == s)).size()
  val recordKeepsItsMail = SESSIONS.forall(s => oosSession(s)
    or (not(rec(s).has) implies (realKept(s) - oosUnder(s) == 0 and not(lim(s).has))))
  /// No end is lost: a standing record whose owner or operator wrote an end at or above its N has an end that fan-out
  /// applies, or one held for a mark still on the stream. Row 15: an end that a recovery of envoy_session_marks took back
  /// is lost, and the mark stands as an abandoned one does until its owner or an operator ends it again
  /// (operatorEndsAbandonedMark checks that), so a session that a recovery took out of step is exempt.
  def endApplicable(s: str): bool = OWNERS.exists(o => endTakes(o, s) or endHeld(o, s))
  val noEndLost = SESSIONS.forall(s => oosSession(s) or
    ((rec(s).has and rec(s).standing and st.endIntent.get(s) >= rec(s).n) implies endApplicable(s)))
  /// No end that a record takes or will take is deleted or answered stale.
  val endNeverAnsweredStale = not(gh.staleWrong)
  /// A stale end never ends a newer mark: an ended record's N is its end's N.
  val staleEndNeverEndsNewer = SESSIONS.forall(s => (rec(s).has and not(rec(s).standing)) implies rec(s).endN >= rec(s).n)
  /// Row 3: only the mark's owner, or the operator under its token, ends it.
  val endFromMarkOwner = SESSIONS.forall(s => (rec(s).has and not(rec(s).standing)) implies rec(s).endOwner == rec(s).owner)
  /// Row 3: end keys cannot fill the bucket. Settled, the end keys number at most one for each record
  /// plus those written within the stream's age, so no key that no record takes outlives the stream's age.
  val endKeysBounded = settled implies
    tuples(OWNERS, SESSIONS).filter(k => st.ends.get(k).has).size()
      <= SESSIONS.filter(s => rec(s).has).size()
        + tuples(OWNERS, SESSIONS).filter(k => st.ends.get(k).has and not(endTakes(k._1, k._2)) and now < st.ends.get(k).at + AGE).size()
  val boundPerSession = SESSIONS.forall(s => oosSession(s) or realKept(s) <= LIMIT + oosUnder(s))
  val boundTotal = SESSIONS.filter(s => not(oosSession(s))).fold(0, (a, s) => a + realKept(s) - oosUnder(s)) <= CAP * LIMIT
  /// limit.<sid> counts exactly the kept copies and markers (the write race's property).
  val limitCountsCopies = SESSIONS.forall(s => oosSession(s) or lim(s).units == st.copies.filter(c => c.sid == s and c.counted).size())
  /// Each message stored under the mark holds its charge, also after a change of holder.
  def holdsCharge(m: RMsg): bool = m.under == "" or oosSend(m.id) or oosSession(m.under)
    or (lim(m.under).has and lim(m.under).charges.contains(m.id))
  val chargeHeld = st.rmsgs.forall(m => holdsCharge(m))
  /// Row 8 and INFRA-7055: each message stored under the mark holds exactly one charge, in the settled form.
  val settledStoredHoldsCharge = settled implies st.rmsgs.forall(m => holdsCharge(m))
  /// Row 8 and row 12: each charge has a record of its publication id that is `accepting` or `stored`, or a settled
  /// record that still owes the key write releasing it (M3.3 settles first and writes the key after).
  val chargeHasRecord = SESSIONS.forall(s => oosSession(s) or lim(s).charges.forall(id => oosSend(id) or chargeKept(s, id)))
  /// No charge exists without a stored message (5ffcc79d); false between the charge and the store.
  val noChargeWithoutMessage = SESSIONS.forall(s => lim(s).charges.forall(id => st.rmsgs.exists(m => m.id == id and m.under == s)))
  /// No charge for ever: settled, each charge belongs to a stored message.
  val settledNoOrphanCharge = settled implies
    SESSIONS.forall(s => oosSession(s) or lim(s).charges.forall(id => oosSend(id) or st.rmsgs.exists(m => m.id == id and m.under == s)))
  /// taken.<sid> names N only after end N was applied to every role.
  val takenAfterApplied = SESSIONS.forall(s => st.taken.get(s).has implies st.appliedToRoles.contains((s, st.taken.get(s).n)))
  /// Row 3 and row 13: settled, every ended record's end is taken with the record's N.
  val settledEndTaken = settled implies SESSIONS.forall(s =>
    (rec(s).has and not(rec(s).standing)) implies (st.taken.get(s).has and st.taken.get(s).n == rec(s).n))
  val olderEndNeverApplied = not(gh.olderEndToRole)
  val markedHolderAnswers = not(gh.badAnswer)
  val markedHolderKeepsRoles = not(gh.markedRoleTaken)
  val chargeOnce = not(gh.chargeTwice) and not(gh.releaseTwice)
  /// No role message expires before row 10's deadline, counted from the applied end's time.
  val roleExpiryAfterAppliedEnd = not(gh.earlyExpiry)
  val roleMailKeptWhileMarked = not(gh.expiredWhileMarked)
  /// Row 2: the owner never freezes an agent while a role message waits uncounted for a role it holds.
  val freezeLeavesNoUncountedRoleMail = not(gh.badFreeze)
  /// Row 3: a first record only from a mark whose owner every context's creation record names.
  val firstRecordFromNamedOwner = not(gh.unnamedFirstRecord)
  val recordOwnerIsSessionOwner = SESSIONS.forall(s => rec(s).has implies rec(s).owner == ownerOf(s))
  /// Settled, the count is exact and no pending entry is open.
  val settledCountExact = settled implies
    (st.count == SESSIONS.filter(s => rec(s).has).size() and PARTS.forall(p => not(st.pending.get(p).has)))
  /// "Then it goes": settled, no ended record remains with nothing kept under it.
  val thenItGoes = settled implies SESSIONS.forall(s => {
    val r = rec(s)
    not(r.has and not(r.standing) and realKept(s) == 0 and (r.endKind == "a" implies (st.pos.get(s) >= r.floor or r.retired)))
  })
  /// Settled, a deleted or ended session whose role mail is gone holds no record. A record
  /// that waits only for the clock to reach R3-H2's absence retirement of a context holding a never record is still
  /// freeing, and so is the record of a session in the run or suspending phase while copies wait for it to handle.
  val goneSessionFrees = settled implies SESSIONS.forall(s => {
    val r = rec(s)
    not(r.has and not(r.standing) and (r.endKind == "b" or r.endKind == "c") and st.rmsgs.forall(m => m.under != s)
      and not(absenceKeeps(s)) and not(awake(s) and copiesWait(s)))
  })
  /// Settled, a mark whose owner and agent are gone is ended by the operator.
  val operatorEndsAbandonedMark = settled implies SESSIONS.forall(s => ow.gone.get(s) implies not(rec(s).standing))
  /// Settled, a frozen agent's mark holds at the owner's suspend number (row 15's rewritten marks included).
  val settledOwnerMarkHolds = settled implies SESSIONS.forall(s =>
    ow.phase.get(s) == "suspended" implies (rec(s).standing and rec(s).n == ow.n.get(s)))
  /// Settled with no restore, a standing record belongs to a frozen agent: no mark stands for a running one.
  val settledNoStrayMark = (settled and gh.restores == 0) implies SESSIONS.forall(s =>
    rec(s).standing implies ow.phase.get(s) == "suspended")

  /// R3-H2: an end's context cleanup never touches a context created after the end's first application.
  val cleanupKeepsNewContexts = not(gh.newCtxTouched)

  /// Row 12's property (v84, M2), in its words: every role send of a project the session's token sees, on a role whose
  /// holder is the session when the send is decided, whose store completes after the role service read the session's
  /// mark N as standing for a "none waits" answer, while N still stands, and that the holder has not received before
  /// that answer, is admitted under the mark or refused (stored as today, it violates this).
  val noneWaitsHolds = not(gh.nwViolated)
  /// M1.2 and M1.3: a send is decided once; its copy is stored under one decision only.
  val decidedOnce = not(gh.decidedTwice)
  /// Row 12's deadline invariant (mechanism v12): no role message expires while a flag protects its role and project, or
  /// within 72 hours after the first of the end of that flag's own mark, the holder change that ended the flag, and any
  /// other write that ended it (a flag of another mark put in its place, the minute pass, M4.6 after a restore).
  val flaggedMailKept = not(gh.flagExpiry)
  /// Row 12: none of the six paths acts on a standing mark without a flag of that mark (checked where a send's decision
  /// names the record and where the "none waits" reads go on to the open keys; the other four paths write or find the
  /// flag in the step that acts).
  val noActWithoutFlag = not(gh.noFlagAct)
  /// M1.1 and M1.5: an unsettled record always has its open key, and a settled one never has.
  val openKeyIffUnsettled = 1.to(MAX_RMSGS).forall(id => (admOf(id).state == "accepting") == admOf(id).open)
  /// M3.3: settled, no record still owes its key write.
  val settledNoOwedWrite = settled implies 1.to(MAX_RMSGS).forall(id => admOf(id).owes == "")
  /// M3.5: limit.<sid> is never deleted while its mark stands.
  val keyKeptWhileMarked = not(gh.keyDropMarked)
  // ----- Mechanism v13: the copy's gate (M3.6), the duplicate window and the purge (item 4) -----
  /// Row 12 (v13): each send has at most one copy; a copy lands once for each publication id. Row 15 and M4.6 allow one
  /// more for each recovery that took the send back (a copy stored again for a restored `accepting` record, or a send of
  /// the lost hour sent again): the harm clause's bound of one for each send, at each recovery.
  val oneCopyPerSend = 1.to(MAX_RMSGS).forall(id => gh.stores.get(id) <= 1 + gh.recovered.get(id))
  /// M3.6: a copy is stored only while its record still waits for it: the record is `accepting` and its gate holds no
  /// stored or closed marker (only one of the closed marker and a batch lands on the gate).
  val copyOnlyWhileWaiting = not(gh.copyNotWaiting)
  /// M3.6 and item 1: a same-id retry hears the answer that the sender heard; a record's answer never changes. M4.6's
  /// harm clause lets a send whose writes a recovery took back end `lost`, its sender told; a send of a whole-store
  /// restore's lost hour is lost with that hour (row 15). A send whose record named no gate keeps v70's rule after a
  /// lossy recovery of its record, which v13 changes only for gated sends whose closed or stored marker survives
  /// (item 5). A send whose recorded outcome a recovery lost (its record gone, or settled and taken back to `accepting`)
  /// with no closed or stored marker and no copy left has lost both its admission's outcome and its stored evidence, so
  /// v70's recovery exception lets its next decision differ.
  val retryHearsAnswer = gh.flips.forall(f => gh.lostIds.contains(f._1) or gh.noEvidence.contains(f._1)
    or (oosSend(f._1) and ((f._2 == "acc" and f._3 == "lost") or not(gh.gatedAns.contains(f._1)))))
  /// M3.6, Delete: a purge leaves no marker of its send, so a same-id send after the purge finds an empty gate.
  val purgedGateEmpty = gh.purged.forall(id => gateOf(st, id) == Set())

  /// Every hold invariant. noChargeWithoutMessage is left out: the charge comes before the store, so it is
  /// false between them; the model checks it as an expected violation and holds settledNoOrphanCharge.
  val allInvariants = oneSlotPerSession and countMatchesRecords and countWithinCap and recordKeepsItsMail
    and noEndLost and endNeverAnsweredStale and staleEndNeverEndsNewer and endFromMarkOwner and endKeysBounded
    and boundPerSession and boundTotal and limitCountsCopies and chargeHeld and settledStoredHoldsCharge
    and chargeHasRecord and settledNoOrphanCharge and takenAfterApplied and settledEndTaken and olderEndNeverApplied
    and markedHolderAnswers and markedHolderKeepsRoles and chargeOnce and roleExpiryAfterAppliedEnd
    and roleMailKeptWhileMarked and freezeLeavesNoUncountedRoleMail and firstRecordFromNamedOwner
    and recordOwnerIsSessionOwner and settledCountExact and thenItGoes and goneSessionFrees
    and operatorEndsAbandonedMark and settledOwnerMarkHolds and settledNoStrayMark and cleanupKeepsNewContexts
    and noneWaitsHolds and decidedOnce and flaggedMailKept and noActWithoutFlag and openKeyIffUnsettled
    and settledNoOwedWrite and keyKeptWhileMarked and oneCopyPerSend and copyOnlyWhileWaiting and retryHearsAnswer
    and purgedGateEmpty

  // ===== Witnesses =====
  val freedAfterResume = gh.freedA
  val flipBackKept = gh.flipBackKept
  val absenceRetiredOutsideFence = gh.absenceRetired
  val deletedFreesAfterRoleMail = gh.freedBAfterRoleMail
  val operatorEndApplied = gh.opEndApplied
  val restoredRecordFreed = gh.restoredFreed
  val refusedAtCap = gh.refused
  val retakenRecord = gh.retaken
  val earlyEndApplied = gh.earlyEndApplied
  val longStopEndApplied = gh.longStopEndApplied
  val heldEndTakesNoRecord = gh.heldEndNoRecord
  val freedWithoutRoles = gh.freedWithoutRoles
  val restoredMarkRetaken = gh.restoredMarkRetaken
  val claimWhileMailWaits = gh.claimWhileMailWaits
  val bEndWhileMailWaits = gh.bEndWhileMailWaits
  val restartBeforeTaken = gh.restartBeforeTaken
  val sendRacedFanout = gh.sendRaced
  val refusedNotOwner = gh.refusedNotOwner
  val foreignMarkRefused = gh.foreignRefused
  val returnedSessionMarked = gh.returnedMarked
  val olderMarkAnsweredEnded = gh.endedOlderMark
  val wokenForMail = gh.wokeForMail
  val wokenForRoleMail = gh.wokeForRoleMail
  val countConflictRetried = gh.countConflict
  val twoRecordsAtOnce = gh.twoRecords
  val lateAnswerArrived = gh.lateAnswer
  val strayChargeReleased = gh.strayReleased
  val receiptThenRelease = gh.receiptReleased
  val removeGuardCaught = gh.removeGuardCaught
  val chargeBatchRefused = gh.chargeBatchRefused
  val storedAsToday = gh.storedAsToday
  val flagWritten = gh.flagWritten
  val openKeyFound = gh.openKeyFound
  val nameCleared = gh.nameCleared
  val storedUnderExistingCharge = gh.underExistingCharge
  val zeroKeyCreated = gh.zeroCreated
  val owedKeyWritten = gh.owedWritten
  val noneWaitsRetried = gh.nwRetried
  val expiryBlockedByMark = gh.expiryBlocked
  val claimRefusedByFlag = gh.refusedByFlag
  val twoAttemptsAtOnce = gh.twoAttempts
  val flagOfAnotherMarkReplaced = gh.flagReplaced
  val sameNRewriteApplied = gh.sameNRewrite
  // The gate's paths, the purge, the sender's resend and M4.6's move (mechanism v13).
  val openPublished = gh.paths.contains("openPublished")
  val openDuplicate = gh.paths.contains("openDuplicate")
  val batchLanded = gh.paths.contains("batchLanded")
  val batchLandedToday = gh.paths.contains("batchLandedToday")
  val followedCopy = gh.paths.contains("followedCopy")
  val followedClosed = gh.paths.contains("followedClosed")
  val followedStoredLost = gh.paths.contains("followedStoredLost")
  val closePut = gh.paths.contains("closePut")
  val closePutStale = gh.paths.contains("closePutStale")
  val closeOwed = gh.paths.contains("closeOwed")
  val owedClosePut = gh.paths.contains("owedClosePut")
  val owedCloseCleared = gh.paths.contains("owedCloseCleared")
  val endClosePut = gh.paths.contains("endClosePut")
  val endCloseOwed = gh.paths.contains("endCloseOwed")
  val copySwept = gh.paths.contains("copySwept")
  val purgeEmptyGate = gh.paths.contains("purgeEmptyGate")
  val purgeDone = gh.paths.contains("purgeDone")
  val purgeLeft = gh.paths.contains("purgeLeft")
  val purgeReadSkipped = gh.paths.contains("purgeReadSkipped")
  val resendAnswered = gh.paths.contains("resendAnswered")
  val resendNewRecord = gh.paths.contains("resendNewRecord")
  val moveFinishesFromCopy = gh.paths.contains("moveFinishesFromCopy")
  val moveStoredNoCopyLost = gh.paths.contains("moveStoredNoCopyLost")
  val moveSettlesToClosed = gh.paths.contains("moveSettlesToClosed")
  val moveToLastOpen = gh.paths.contains("moveToLastOpen")
  val movePublishesOpen = gh.paths.contains("movePublishesOpen")
  val moveRebuildsFromCopy = gh.paths.contains("moveRebuildsFromCopy")
  val moveRebuildsLost = gh.paths.contains("moveRebuildsLost")
  val moveRebuildsClosed = gh.paths.contains("moveRebuildsClosed")
  val moveDeletesOpenGate = gh.paths.contains("moveDeletesOpenGate")
  val moveNoOSettlesToClosed = gh.paths.contains("moveNoOSettlesToClosed")
  val knownT1StoredCopyDropped = gh.paths.contains("T1storedCopyDropped")
  val knownT4GateOfPurgedSend = gh.paths.contains("T4gateOfPurgedSend")
  val knownT2AnchorLost = gh.paths.contains("T2anchorLost")
  val repairedEndApplied = gh.paths.contains("repairedEndApplied")
  val settledReached = settled and SESSIONS.exists(s => ow.n.get(s) > 0)
}

/// The model at the cap of 1, the bound of every check but one.
module mark_protocol_c1 {
  import mark_protocol(CAP = 1).*
}

/// The model at the cap of 2: two records exist at once, and two partitions race on the count key.
module mark_protocol_c2 {
  import mark_protocol(CAP = 2).*
}
