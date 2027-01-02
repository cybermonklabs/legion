// -*- mode: Bluespec; -*-
// Two name rules. Session a was replaced by b, the holder of a's direct name Da; c replaces b. Rule 1: at a move back
// of a the read service first takes Da out of b's list and notes in b's record that it went back, then writes the end
// by the move; the tool hears `ended` only when both stand. Rule 2: while a list that counts names a holder, the
// holder's own list gives no names; the place in the log decides only between two lists that still name one session.
module wayANames {
  import waFault.* from "./way_a_fault"

  pure val ENDLIFE = 72  // hours: the end by a move leaves the log with its age.
  // ---- Rule 1 ----
  // `blist`, `clist`: the names that b's and c's lists give; `back`: b's record's note of names that went back;
  // `endAt`: when the end by the move was written (-1: none); `tool`: "awake" (a on the new path), "asking", "serving"
  // (the tool heard `ended`, and the old side serves a). `deliveries`: for each message to a, the paths that deliver it.
  type R1 = {
    now: int, blist: Set[str], clist: Set[str], cOn: bool, back: Set[str], endAt: int, tool: str,
    deliveries: List[Set[str]],
  }
  var r1s: R1
  def endStands: bool = r1s.endAt >= 0 and r1s.now < r1s.endAt + ENDLIFE
  def removed: bool = not(r1s.blist.contains("Da"))
  // Who gets a message to a on the new path: a while it is awake there; nobody while its end stands; after that the
  // holder whose list gives Da (c's once c has replaced b).
  def newPath: Set[str] =
    if (r1s.tool == "awake" or (r1s.tool == "asking" and r1s.endAt < 0)) Set("a")
    else if (endStands) Set()
    else if (r1s.cOn) (if (r1s.clist.contains("Da")) Set("c") else Set())
    else if (r1s.blist.contains("Da")) Set("b") else Set()
  def oldPath: Set[str] = if (r1s.tool == "serving") Set("a") else Set()

  action r1init: bool = r1s' = {
    now: 0, blist: Set("Db", "Da"), clist: Set(), cOn: false, back: Set(), endAt: -1, tool: "awake", deliveries: [],
  }
  action moveBack: bool = all { r1s.tool == "awake", r1s' = { ...r1s, tool: "asking" } }
  // The read service's two writes. Fault "no-note" leaves the note out of b's record.
  action takeName: bool = all {
    r1s.tool == "asking", not(removed),
    r1s' = { ...r1s, blist: r1s.blist.exclude(Set("Da")), back: if (FAULT == "no-note") r1s.back else r1s.back.union(Set("Da")) },
  }
  action writeEnd: bool = all { r1s.tool == "asking", r1s.endAt < 0, r1s' = { ...r1s, endAt: r1s.now } }
  // The tool asks again; the read service goes on with what is missing, in its order, and answers `ended` when both
  // stand. Fault "end-first" writes the end first and, asked again, answers `ended` once the end stands.
  action askAgain: bool = all {
    r1s.tool == "asking",
    if (FAULT == "end-first")
      if (r1s.endAt < 0) r1s' = { ...r1s, endAt: r1s.now } else r1s' = { ...r1s, tool: "serving" }
    else if (not(removed)) r1s' = { ...r1s, blist: r1s.blist.exclude(Set("Da")), back: r1s.back.union(Set("Da")) }
    else if (r1s.endAt < 0) r1s' = { ...r1s, endAt: r1s.now }
    else r1s' = { ...r1s, tool: "serving" },
  }
  // c replaces b and takes over b's names, less those that b's record notes as gone back.
  action replaceHolder: bool = all {
    not(r1s.cOn),
    r1s' = { ...r1s, cOn: true, clist: r1s.blist.union(Set("Da")).exclude(r1s.back).union(Set("Dc")) },
  }
  action hours(h: int): bool = all { h > 0, r1s' = { ...r1s, now: r1s.now + h } }
  action mailToA: bool = r1s' = { ...r1s, deliveries: r1s.deliveries.append(newPath.union(oldPath)) }
  // A message to a is delivered by one path, never by both.
  val OnePath: bool = r1s.deliveries.indices().forall(i => not(r1s.deliveries[i].contains("a") and r1s.deliveries[i].size() > 1))
  val DeliveredR1: bool = r1s.deliveries.indices().forall(i => r1s.deliveries[i] != Set())

  // ---- Rule 2 ----
  // The log's lists in order: (session, names it gives); `inFlight`: a list of b is in flight, and b has crashed;
  // `cReadUpTo`: the place up to which c read b's old mailbox; `copies`: for each message to a, its place and the
  // mailbox it went to.
  type R2 = { lists: List[(str, Set[str])], inFlight: bool, cReadUpTo: int, copies: List[(int, str)] }
  var r2s: R2
  // A session's list is named by a list that counts: the newest list of another session gives its direct name.
  pure val NAMEOF = Map("a" -> "Da", "b" -> "Db", "c" -> "Dc")
  def newestOf(x: str, q: int): int =
    0.to(q - 1).filter(p => p < r2s.lists.length() and r2s.lists[p]._1 == x).fold(-1, (a, p) => if (p > a) p else a)
  def namedByCounting(x: str, q: int): bool =
    0.to(q - 1).exists(p => p < r2s.lists.length() and r2s.lists[p]._1 != x and newestOf(r2s.lists[p]._1, q) == p
      and r2s.lists[p]._2.contains(NAMEOF.get(x)))
  // The owner of Da for a message at place q. Fault "late-list-names": the place alone decides.
  def ownerAt(q: int): str =
    val cands = 0.to(q - 1).filter(p => p < r2s.lists.length() and r2s.lists[p]._2.contains("Da") and
      (FAULT == "late-list-names" or not(namedByCounting(r2s.lists[p]._1, q))))
    if (cands == Set()) "a" else r2s.lists[cands.fold(-1, (a, p) => if (p > a) p else a)]._1
  action r2init: bool = r2s' = { lists: [("b", Set("Db", "Da"))], inFlight: true, cReadUpTo: 0, copies: [] }
  // b crashes with its own list in flight; c replaces it, takes its names and reads b's old mailbox up to its list.
  action cReplacesB: bool = all {
    r2s' = { ...r2s, lists: r2s.lists.append(("c", Set("Dc", "Db", "Da"))), cReadUpTo: r2s.lists.length() + 1 },
  }
  action lateList: bool = all { r2s.inFlight, r2s' = { ...r2s, lists: r2s.lists.append(("b", Set("Db", "Da"))), inFlight: false } }
  action mailToA2: bool =
    val q = r2s.lists.length() + r2s.copies.length()
    r2s' = { ...r2s, copies: r2s.copies.append((q, ownerAt(r2s.lists.length()))) }
  // Each message to a lands in a mailbox that somebody reads: c's own, or b's below the place up to which c read it.
  val InheritedMailRead: bool = r2s.copies.indices().forall(i =>
    r2s.copies[i]._2 == "c" or (r2s.copies[i]._2 == "b" and r2s.copies[i]._1 < r2s.cReadUpTo))
}
