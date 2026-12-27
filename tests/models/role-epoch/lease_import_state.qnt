// The state of a role's move off the old path: the notification stream with the old lanes and the
// role's fence subject F(R), the lease bucket's import records, the mailbox stream's copies, the run
// that moves or recovers the role, the old path's writer, and the history that the properties read.
module lease_import_state {
  // A frame of the old lanes, at its sequence in the notification stream. lane is "kept" (the role's
  // kept lane), "forward" (an agent subject, of the present holder 1 or a former one 2) or
  // "withdrawal" (a control frame that names the forward it withdraws, verified or a lookalike). key
  // is the sender's key, which two messages can share. age counts the deadlines that it passed: the
  // old path's keep window of three hours at 1, its own 72 hours at 2.
  type Frame = { message: int, key: int, lane: str, holder: int, names: int, verified: bool, age: int, present: bool }
  // A message of F(R) at its sequence: "turn", "release" (of the turn at of), "fence" or "commit"
  // (of the activation id).
  type Turn = { kind: str, id: int, of: int, seq: int }
  // A canonical copy in the mailbox stream under its publication id. anchor is the frame that its
  // wrapper names, 0 for mail that no import made, and whose age is the copy's deadline. stored counts
  // the copy's own deadlines; at and history are the notification stream's last sequence and identity
  // at the store; after is the sequence of the predecessor that the wrapper names.
  type ImportCopy = { message: int, anchor: int, stored: int, at: int, history: int, seq: int, after: int }
  // A SEND record in the lease bucket. staged is the activation that wrote it before its commit, 0
  // once completed; debt is the provisional report of a copy whose past nobody can tell; decision is
  // "", "handled", "refused", "expired" or "lost", and owed while its notice is not stored.
  type ImportRecord = { message: int, anchor: int, staged: int, debt: bool, decision: str, owed: bool }
  // An import group in the lease bucket: every frame that a scan found of the message.
  type ImportGroup = { of: Set[int], staged: int }
  // The lease bucket: the lease ("absent", "prepared" by a move, "guard" by a recovery or "active"),
  // the activation of its pending import, the records and groups by publication id, the frames whose
  // old transport was retired, and the sweep watermark.
  type ImportStore = { lease: str, pending: int, records: int -> ImportRecord, groups: int -> ImportGroup, retired: Set[int], watermark: int }
  // The canonical end notice of a publication, at its sequence in the notification stream, with the
  // frames that the ended message covered.
  type EndNotice = { kind: str, of: Set[int], seq: int }
  // The run of a "move" or a "recovery" under its activation id. prior marks a recovery that first
  // finishes the pending import that its lease carries, under an activation of its own. expired marks
  // a move past its deadline. A crash loses the rest: the sequence of its own fence, whether it read
  // F(R) and the lanes whole since, and the frames that the scan found and found eligible.
  type ImportRun = { kind: str, id: int, prior: bool, expired: bool, fence: int, log: bool, lanes: bool, seen: Set[int], eligible: Set[int] }
  // An attempt at a commit mark, which can wait at a full store: its activation and the sequence of
  // that activation's fence, which the write expects.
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
  // id took.
  type ImportState = {
    frames: int -> Frame, ends: int -> int, notices: int -> EndNotice, log: List[Turn], tail: int, history: int,
    vouched: bool, full: bool, live: bool, stopped: Set[int],
    bucket: ImportStore, snapshot: ImportStore, held: bool, copies: int -> ImportCopy, mail: int,
    job: ImportRun, next: int, mark: MarkAttempt, writer: OldWriter, losses: int,
    events: List[ImportEvent], granted: bool, forfeited: Set[int], carries: int -> Set[int],
  }

  pure val NO_IMPORT_STORE: ImportStore = { lease: "absent", pending: 0, records: Map(), groups: Map(), retired: Set(), watermark: 0 }
  pure val NO_IMPORT_RUN: ImportRun =
    { kind: "", id: 0, prior: false, expired: false, fence: 0, log: false, lanes: false, seen: Set(), eligible: Set() }
  pure val NO_MARK_ATTEMPT: MarkAttempt = { id: 0, fence: 0 }
  pure val NO_OLD_WRITER: OldWriter = { read: -1, turn: 0 }
  pure val NO_IMPORTS: ImportState = {
    frames: Map(), ends: Map(), notices: Map(), log: [], tail: 0, history: 1,
    vouched: true, full: false, live: false, stopped: Set(),
    bucket: NO_IMPORT_STORE, snapshot: NO_IMPORT_STORE, held: false, copies: Map(), mail: 0,
    job: NO_IMPORT_RUN, next: 1, mark: NO_MARK_ATTEMPT, writer: NO_OLD_WRITER, losses: 0,
    events: [], granted: false, forfeited: Set(), carries: Map(),
  }

  pure def keptFrame(message: int, age: int): Frame =
    { message: message, key: message, lane: "kept", holder: 0, names: 0, verified: false, age: age, present: true }
  pure def forwardFrame(message: int, holder: int, age: int): Frame = { ...keptFrame(message, age), lane: "forward", holder: holder }
  pure def withdrawalFrame(message: int, names: int, verified: bool): Frame =
    { ...keptFrame(message, 0), lane: "withdrawal", names: names, verified: verified }
  pure def fenceAt(id: int, seq: int): Turn = { kind: "fence", id: id, of: 0, seq: seq }
  pure def commitAt(id: int, seq: int): Turn = { kind: "commit", id: id, of: 0, seq: seq }
}
