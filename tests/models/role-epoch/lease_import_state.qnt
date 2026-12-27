// The state of a role's move off the old path: the notification stream with the old lanes and the
// role's fence subject F(R), the lease bucket's import records, the mailbox stream's copies, the
// generation's moving/serving stamp, the runs of up to two helpers of a recovery, a minimal second
// role for whole-generation readiness, the old path's writer, and the history that the properties read.
module lease_import_state {
  // A frame of the old lanes, at its sequence in the notification stream. lane is "kept" (the role's
  // kept lane), "forward" (an agent subject, of the present holder 1 or a former one 2) or
  // "withdrawal" (a control frame that names the forward it withdraws, verified or a lookalike). key
  // is the sender's key, which two messages can share. age counts the deadlines that it passed: the
  // old path's keep window of three hours at 1, its own 72 hours at 2.
  type ImportFrame = { message: int, key: int, lane: str, holder: int, names: int, verified: bool, age: int, present: bool }
  // A message of F(R) at its sequence: "turn", "release" (of the turn at of), "fence" or "commit"
  // (of the activation id).
  type Turn = { kind: str, id: int, of: int, seq: int }
  // The generation's stamp key in the lease bucket: "moving" during a recovery or resumed move,
  // "serving" once every role was found ready under the serving helper's pin.
  type ImportStamp = { state: str, rev: int }
  // A canonical copy in the mailbox stream under its publication id. anchor is the frame that its
  // wrapper names, 0 for mail that no import made, and whose age is the copy's deadline. stored counts
  // the copy's own deadlines; at and history are the notification stream's last sequence and identity
  // at the store; after is the sequence of the predecessor that the wrapper names.
  type ImportCopy = {
    publication: int, activation: int, generation: int,
    message: int, anchor: int, stored: int, at: int, history: int, seq: int, after: int,
  }
  // A SEND record in the lease bucket. staged is the activation that wrote it before its commit, 0
  // once completed; debt is the provisional report of a copy whose past nobody can tell; decision is
  // "", "handled", "refused", "expired" or "lost", and owed while its notice is not stored. seq is
  // the canonical copy's sequence (0 when none), so recovery checks its mailbox read against it.
  type ImportRecord = { message: int, anchor: int, seq: int, staged: int, debt: bool, decision: str, owed: bool }
  // An import group in the lease bucket: every frame that a scan found of the message.
  type ImportGroup = { of: Set[int], staged: int }
  // The lease bucket: the lease ("absent", "prepared" by a move, "guard" by a recovery or "active"),
  // the activation of its pending import, the records and groups by publication id, the frames whose
  // old transport was retired, the index keys of this generation by copy sequence (checked against a
  // recovery helper's mailbox read), the handled sequence bound, and the sweep watermark. recovery is
  // the generation whose recovery the guard or the pending import belongs to, 0 for a first move's
  // import. completed is the generation whose recovery the lease names as completed, complete the last
  // generation whose complete key is stored, completeStream the bucket identity that this key names,
  // and decided whether the guard holds the decision for no lease. A generation has one recovery, so
  // its number names that recovery.
  type ImportStore = {
    lease: str, pending: int, records: int -> ImportRecord, groups: int -> ImportGroup,
    recovery: int, completed: int, complete: int, completeStream: int, decided: bool,
    retired: Set[int], indexed: Set[int], handled: int, expired: int, descriptor: Set[int],
    pendingCopy: int, claimed: Set[int], watermark: int,
  }
  // The canonical end notice of a publication, at its sequence in the notification stream, with the
  // frames that the ended message covered.
  type EndNotice = { kind: str, of: Set[int], seq: int }
  // The run of a "move" or a "recovery" helper under its activation id. prior marks a recovery that
  // first finishes the pending import that its lease carries, under that pending import's own id.
  // expired marks a move past its deadline. pinTaken is the stamp revision read before all reads of
  // this recovery helper and pinRev its current revision after its own acknowledged batches; ready is
  // the set of roles (1 for this role, 2 for the peer role) found ready under pinTaken; mailRead is
  // the mailbox sequence read after the listing (-1 when unread). A plan belongs to a complete mailbox
  // read; only an acknowledged store advances its predecessor.
  type ImportPlan = { publication: int, target: int }
  type ImportRun = {
    kind: str, id: int, prior: bool, expired: bool, fence: int, log: bool, lanes: bool,
    seen: Set[int], eligible: Set[int], pinTaken: int, pinRev: int, ready: Set[int], mailRead: int,
    plans: int -> ImportPlan, planned: bool, predecessor: int,
  }
  // An attempt at a commit mark, which can wait at a full store: its activation and the sequence of
  // the fence that the write follows.
  type MarkAttempt = { id: int, fence: int }
  // An old-path writer: the last sequence of F(R) that it read when it was admitted, -1 for none, and
  // the sequence of its own turn, 0 for none.
  type OldWriter = { read: int, turn: int }
  // What reached a holder ("data"), a sender ("notice") or the role ("lease"), in order: the frames
  // it carried, those whose end was told before it, and for a lease whether the role had one before.
  type ImportEvent = { kind: str, path: str, message: int, of: Set[int], told: Set[int], granted: bool }
  // tail and history are the notification stream's last sequence and identity, vouched whether its
  // recovery record can be read, full whether it refuses writes, live whether the last turn still
  // runs. ends holds the old path's exact end notices, by frame, at their sequences. stopped are the
  // frames whose old transport was stopped, which no loss undoes. forfeited are the frames that no
  // store names any more after a loss, and carries the originals that the import of each publication
  // id took. takenIds are publication ids kept in the mailbox duplicate window (kept across delete,
  // forgotten on restart); passed are uncommitted imported copies passed by a receipt or expiry;
  // lossy is whether the held recovery can have lost a record; leaseStream and mailStream are the
  // stream identities of the lease bucket and of the mailbox; peerWork records whether the second role
  // in the generation still needs a recovery write.
  type ImportState = {
    frames: int -> ImportFrame, ends: int -> int, notices: int -> EndNotice, log: List[Turn], tail: int, history: int,
    vouched: bool, full: bool, live: bool, stopped: Set[int],
    stamp: ImportStamp, lossy: bool, generation: int, peerWork: bool, leaseStream: int, mailStream: int,
    bucket: ImportStore, snapshot: ImportStore, held: bool, copies: int -> ImportCopy, mail: int,
    takenIds: Set[int], passed: Set[int], deletes: Set[int],
    job: ImportRun, other: ImportRun, next: int, mark: MarkAttempt, writer: OldWriter, losses: int,
    events: List[ImportEvent], granted: bool, forfeited: Set[int], carries: int -> Set[int],
  }

  pure val SERVING_STAMP: ImportStamp = { state: "serving", rev: 1 }
  pure val NO_IMPORT_STORE: ImportStore = {
    lease: "absent", pending: 0, records: Map(), groups: Map(), retired: Set(), indexed: Set(),
    recovery: 0, completed: 0, complete: 0, completeStream: 0, decided: false,
    handled: 0, expired: 0, descriptor: Set(), pendingCopy: 0, claimed: Set(), watermark: 0,
  }
  pure val NO_IMPORT_RUN: ImportRun = {
    kind: "", id: 0, prior: false, expired: false, fence: 0, log: false, lanes: false,
    seen: Set(), eligible: Set(), pinTaken: 0, pinRev: 0, ready: Set(), mailRead: -1,
    plans: Map(), planned: false, predecessor: 0,
  }
  pure val NO_MARK_ATTEMPT: MarkAttempt = { id: 0, fence: 0 }
  pure val NO_OLD_WRITER: OldWriter = { read: -1, turn: 0 }
  pure val NO_IMPORTS: ImportState = {
    frames: Map(), ends: Map(), notices: Map(), log: [], tail: 0, history: 1,
    vouched: true, full: false, live: false, stopped: Set(),
    stamp: SERVING_STAMP, lossy: false, generation: 1, peerWork: false, leaseStream: 1, mailStream: 1,
    bucket: { ...NO_IMPORT_STORE, complete: 1, completeStream: 1 }, snapshot: NO_IMPORT_STORE, held: false, copies: Map(), mail: 0,
    takenIds: Set(), passed: Set(), deletes: Set(),
    job: NO_IMPORT_RUN, other: NO_IMPORT_RUN, next: 1, mark: NO_MARK_ATTEMPT, writer: NO_OLD_WRITER, losses: 0,
    events: [], granted: false, forfeited: Set(), carries: Map(),
  }

  pure def keptFrame(message: int, age: int): ImportFrame =
    { message: message, key: message, lane: "kept", holder: 0, names: 0, verified: false, age: age, present: true }
  pure def forwardFrame(message: int, holder: int, age: int): ImportFrame = { ...keptFrame(message, age), lane: "forward", holder: holder }
  pure def withdrawalFrame(message: int, names: int, verified: bool): ImportFrame =
    { ...keptFrame(message, 0), lane: "withdrawal", names: names, verified: verified }
  pure def fenceAt(id: int, seq: int): Turn = { kind: "fence", id: id, of: 0, seq: seq }
  pure def commitAt(id: int, seq: int): Turn = { kind: "commit", id: id, of: 0, seq: seq }
}
