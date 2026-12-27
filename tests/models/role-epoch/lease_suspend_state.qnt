// The suspend records of the lease's two sessions, the marks and the presence that they answer for, the
// takes and the makings under way, and their safety properties, each a pure definition over the state s
// that its caller passes and, where it reads the lease, the lease state at. It imports only the modules of
// the state, so a model that composes other steps can take both without this one's steps.
module lease_suspend_state {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // Which suspend a mark and a record name: the mark's owner, its binding generation and its N.
  type MarkId = { owner: str, binding: int, n: int }
  // A session's suspend mark as its leader answers: "standing" or "ended" for the mark id, or "absent".
  // visible is false while the mark's visibility is unknown.
  type SuspendMark = { state: str, id: MarkId, visible: bool }
  // What a record keeps of a role: the pair of its lease, and whether a take marked it as leaving.
  type SuspendEntry = { pair: Pair, leaving: bool }
  // One making of a record: the mark it answers for and the session's roles.
  type SuspendForm = { id: MarkId, roles: str -> SuspendEntry }
  // The record of a session: "incomplete", "complete" or "lost" ("" when the key is absent), its latest
  // making, the last complete one while it is made again (NO_FORM when none), the roles that a recovery
  // freed for a lost one, the day on which a pass noted that its mark reads absent (0 for none), and the
  // key's revision.
  type SuspendRecord = { state: str, form: SuspendForm, last: SuspendForm, freed: Set[str], noted: int, rev: int }
  // The lease as a take or a making read it, in the generation that its replica serves.
  type LeaseSeen = { generation: int, state: str, holder: str, pair: Pair, rev: int }
  // A take of the role: "none", "read" with the lease it read, or "marked" once the holder's record shows
  // it or was read absent.
  type SuspendTake = { state: str, seen: LeaseSeen }
  // The making of a session's record: "none", "read", "stored" with the record's revision, or "rewritten"
  // once the leases that the record names are written again.
  type SuspendMaking = { state: str, seen: LeaseSeen, record: int }
  // What a recovery decided from the records and the lease that came back: "none" before, else "record",
  // "lease", "vacant" or "absent" by what gives the role's lease; the holder, the sessions whose records say
  // lost, and whether the holder's record had been complete.
  type SuspendGiven = { source: str, holder: str, lost: Set[str], proven: bool }
  // The last step with its session or taker and its answer. Of a pass: whether the session was owed a wake,
  // whether its record matched its mark, whether the pass woke it, and whether its mark had been read
  // absent for more than 72 hours. Of a recovery: the holder that it gave, the holder before the loss, and
  // whether the first had a record that was complete, the second had stopped on the answer that none
  // waits, and a take of the generation that served had marked the second's role.
  type SuspendEvent = {
    name: str, who: str, answer: str, owed: bool, matched: bool, woke: bool, late: bool,
    given: str, held: str, proven: bool, relied: bool, taken: bool,
  }
  // The marks, and the last one that each owner set; the sessions whose agent runs, those whose presence is
  // live, which outlasts the agent, and the generation that served when each presence was last stored; the
  // records, the standing answers that none waits, the sessions whose lease records no scope, the takes by
  // session or reaper, the makings, the running recovery's decision, the day, one for each 72 hours, and the
  // last revision of the records' bucket.
  // Beside them is what the properties read: the sessions that stopped on an answer that none waits; those
  // whose role a recovery gave to nobody while such an answer stood, until the role has a holder again;
  // those whose record was lost since it was last complete; those that a pass woke since they stopped, and
  // those owed a wake that no pass gave yet; the day on which a pass first read a mark absent that none has
  // read since (0 for none); the holder and the generation at the last loss of the leases; and the
  // generation of the take that last marked each session's role as leaving (0 for none).
  type SuspendState = {
    marks: str -> SuspendMark, issued: str -> MarkId, running: Set[str], live: Set[str], beats: str -> int,
    records: str -> SuspendRecord, answers: str -> MarkId, unscoped: Set[str],
    takes: str -> SuspendTake, makings: str -> SuspendMaking, recovery: SuspendGiven, day: int, revs: int,
    relies: Set[str], bereft: Set[str], unkept: Set[str], woken: Set[str], owed: Set[str], gone: str -> int,
    held: str, served: int, taking: str -> int, event: SuspendEvent,
  }

  var suspends: SuspendState

  pure val REAPER = "reaper"
  pure val TAKERS = LEASE_SESSIONS.union(Set(REAPER))
  pure val NO_MARK_ID: MarkId = { owner: "", binding: 0, n: 0 }
  pure val NO_MARK: SuspendMark = { state: "absent", id: NO_MARK_ID, visible: true }
  pure val NO_FORM: SuspendForm = { id: NO_MARK_ID, roles: Map() }
  pure val NO_RECORD: SuspendRecord = { state: "", form: NO_FORM, last: NO_FORM, freed: Set(), noted: 0, rev: 0 }
  pure val NOT_SEEN: LeaseSeen = { generation: 0, state: "", holder: "", pair: NO_PAIR, rev: 0 }
  pure val NO_TAKE: SuspendTake = { state: "none", seen: NOT_SEEN }
  pure val NO_MAKING: SuspendMaking = { state: "none", seen: NOT_SEEN, record: 0 }
  pure val NOT_GIVEN: SuspendGiven = { source: "none", holder: "", lost: Set(), proven: false }
  pure val NO_SUSPEND_EVENT: SuspendEvent = {
    name: "", who: "", answer: "", owed: false, matched: false, woke: false, late: false,
    given: "", held: "", proven: false, relied: false, taken: false,
  }
  pure val NO_SUSPENDS: SuspendState = {
    marks: LEASE_SESSIONS.mapBy(_ => NO_MARK), issued: LEASE_SESSIONS.mapBy(_ => NO_MARK_ID),
    running: LEASE_SESSIONS, live: LEASE_SESSIONS, beats: LEASE_SESSIONS.mapBy(_ => 1), records: LEASE_SESSIONS.mapBy(_ => NO_RECORD),
    answers: LEASE_SESSIONS.mapBy(_ => NO_MARK_ID), unscoped: Set(), takes: TAKERS.mapBy(_ => NO_TAKE),
    makings: LEASE_SESSIONS.mapBy(_ => NO_MAKING), recovery: NOT_GIVEN, day: 1, revs: 0,
    relies: Set(), bereft: Set(), unkept: Set(), woken: Set(), owed: Set(), gone: LEASE_SESSIONS.mapBy(_ => 0), held: "", served: 0,
    taking: LEASE_SESSIONS.mapBy(_ => 0), event: NO_SUSPEND_EVENT,
  }

  pure def names(f: SuspendForm): bool = f.roles.keys().contains(LEASE_ROLE)
  pure def entryOf(f: SuspendForm): SuspendEntry = if (names(f)) f.roles.get(LEASE_ROLE) else { pair: NO_PAIR, leaving: false }
  // The last form of a record that was complete, the only one that proves a lease of its roles. A lost
  // record that keeps no earlier form was complete when it was lost.
  pure def lastComplete(r: SuspendRecord): SuspendForm = if (r.last != NO_FORM or r.state == "incomplete") r.last else r.form
  pure def wasComplete(r: SuspendRecord): bool = lastComplete(r) != NO_FORM
  // The record says that its session keeps the role.
  pure def keepsRole(r: SuspendRecord): bool = names(lastComplete(r)) and not(entryOf(lastComplete(r)).leaving)

  // A complete record of x names the owner, the binding generation and the N of x's standing mark, whose
  // visibility, scope and projects are all known. While a record is made again for the same mark, its last
  // complete form counts, unless the record says lost.
  pure def suspendMatchesAt(s: SuspendState, x: str, projectsRead: bool): bool = {
    val m = s.marks.get(x)
    val r = s.records.get(x)
    all {
      m.state == "standing",
      m.visible,
      not(s.unscoped.contains(x)),
      projectsRead,
      r.state != "lost",
      wasComplete(r),
      lastComplete(r).id == m.id,
    }
  }

  // The mark m ended for the suspend id or for a later one of the same owner.
  pure def endedFor(m: SuspendMark, id: MarkId): bool =
    m.state == "ended" and m.id.owner == id.owner and m.id.binding >= id.binding and m.id.n >= id.n
  // No read of the mark m shows an end of the suspend id: it is absent, or it is an earlier one that ended.
  pure def absentFor(m: SuspendMark, id: MarkId): bool = m.state == "absent" or (m.state == "ended" and not(endedFor(m, id)))
  pure def markGone(s: SuspendState, x: str): bool = absentFor(s.marks.get(x), s.records.get(x).form.id)
  pure def goneForGood(s: SuspendState, x: str): bool = markGone(s, x) and s.gone.get(x) > 0 and s.day > s.gone.get(x)

  // The presence of x has expired, and its mark stands and matches no record, or its mark reads absent
  // beside a record that was complete, for 72 hours after a pass first read it so.
  pure def suspendUnmatchedAt(s: SuspendState, x: str): bool = not(s.live.contains(x)) and or {
    s.marks.get(x).state == "standing" and not(suspendMatchesAt(s, x, true)),
    markGone(s, x) and wasComplete(s.records.get(x)) and not(goneForGood(s, x)),
  }

  // No two sessions hold the role: while a replica serves, the holder that the lease names and each
  // session whose record says that it keeps the role are one session.
  pure def suspendRoleHasOneHolderAt(s: SuspendState, at: Now): bool = at.replicas.serving implies {
    val keepers = LEASE_SESSIONS.filter(x => keepsRole(s.records.get(x)))
    keepers.union(if (at.lease.holder == "") Set() else Set(at.lease.holder)).size() <= 1
  }

  // After a loss of the leases alone, no recovery gives a session whose record was complete a role that a
  // committed take took from it, and a session that stopped on the answer that none waits loses no role but
  // one that a claim of the generation that served was taking.
  pure def suspendRecoveryKeepsHoldersAt(s: SuspendState): bool = s.event.name == "recoverLease" implies all {
    s.event.given == "" or not(s.event.proven) or s.event.given == s.event.held,
    not(s.event.relied) or s.event.given == s.event.held or s.event.taken,
  }

  // A pass wakes each suspended session that it finds owed a wake once its presence expired: one that
  // stopped on the answer that none waits and lost a role with no other holder known, or one whose mark
  // matched no record at any time since its presence expired.
  pure def suspendUnmatchedIsWokenAt(s: SuspendState): bool = (s.event.name == "pass" and s.event.owed) implies s.event.woke

  // A pass gives no such wake to a session whose complete record matches its mark.
  pure def suspendMatchedIsNotWokenAt(s: SuspendState): bool = (s.event.name == "pass" and s.event.matched) implies not(s.event.woke)

  // The wakes for a mark that is gone for good end 72 hours after a pass first read it absent.
  pure def suspendGoneMarkWakesEndAt(s: SuspendState): bool = (s.event.name == "pass" and s.event.late) implies not(s.event.woke)
}
