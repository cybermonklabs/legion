// -*- mode: Bluespec; -*-
// A session goes back to the listener and moves onto the new path again. Rules: the stored list (`from` after a move,
// `ended: move`, `came_with`); and each copy's list number (each copy carries the number of the list that made it;
// after a move onto the new path a copy made by a list older than the one the session came with does not count, for
// fan-out, the read service and the library). One session and one slice. The old side is the listener's consumer: it
// delivers the log in order from its place, each delivery confirmed at once. The new side is fan-out's copies in the
// session's mailbox and the read service. The host shows each message once (its record of ids), and must show them in
// the log's order. A former owner appears only as copies that it made without writing the slice's place, and as one
// late copy. The start place at a move:
// - The read service decides, and the list says it: (1) the last entry on the list subject names the move: a later
//   list, which keeps `from` (the start place with the log's identity); (2) the record names the move with the word
//   "the first list does not stand yet": still the first, the place not set again; (3) the record names it without
//   the word, or the newest copy names it, or the library's saved word (`path_change_saved`) names it while the log
//   has the identity that the word names: away long, no `from`, a gap; (4) else the first: the place, the move and the
//   word in one record write, then the list with `from`. The first record write after the list stands takes the word
//   out. The old side's topics go into a list only until the host has saved a word of this move.
// - Fan-out follows `from`: the behind mark at the start place, then the row's note "start place of move N taken",
//   then the first copy. It takes the start place unless the row's note names the move, and passes over what the
//   newest copy of the move covers. Under another log identity it begins at `from`'s number or at the restored log's
//   end, whichever is lower. It reads the record of moves only for its answer to the tool after a move back.
// Topics A and B; time in hours; a message, an end and a list that is not written again end after 72 hours. Left out:
// the mailboxes' identity (no loss of the mailboxes here); a word of an earlier move; copies ending by age; a loss of
// the session records alone; renewals as entries of their own (a present session's list is written again in place).
module wayAMoves {
  import waFault.* from "./way_a_fault"

  pure val AGE = 72
  // A log entry: a message of topic `tp`, a list of the session, or the end of a list by a move. A list or an end
  // names `cw`, the move by which the session came (`came_by`); a list has its topics and `from`, the start place (-1:
  // none, the list's own place), with `flid`, the log's identity beside it. `gone`: a newer entry of the session
  // replaced it on the list subject. `el`: the log's identity when it was written, which a restore keeps; `t`: the
  // hour it was stored; `lt` (a message): the hour of the session's newest list before it (-1: none in this stay).
  // The ghost `gb` (a message): it came before the first list of the stay that owes it was written. The ghost `r3` (a
  // list): it has no `from` because line (3) of the rule below was right about it, with no fault.
  type VEnt = {
    kind: str, cw: int, tp: str, tps: Set[str], from: int, flid: int, gone: bool, el: int, t: int, lt: int, gb: bool,
    r3: bool,
  }
  // A copy: its message's number in the log, the message's identity, the move that the list which made it names
  // (the header `Envoy-Change`), and the log identity under which fan-out copied it.
  type VCopy = { m: int, id: int, cw: int, lid: int }
  // A list as fan-out keeps it in the row and the mark: its number in the log, its move and its topics.
  type VList = { num: int, cw: int, tps: Set[str] }
  // Fan-out's row for the session: its place; whether it is behind (its mark stands at `pos`); the list by which it
  // copies; `from`, no copy at or below it; the end's place (-1: none); `stay`, the move of the list by which it wrote
  // that place or mark; `note`, the move whose start place it has taken (0: none), and `noteAt`, the own number of the
  // list whose start that was.
  type VFan = { pos: int, behind: bool, lst: VList, from: int, endAt: int, stay: int, note: int, noteAt: int }
  // The tool's move back: its step, the reads still to make in their order, what they gave, and the place it stored.
  type VTool = { step: str, todo: List[str], f: int, n: int, rp: int, fin: int, start: int }
  // A move's start place: the move, a number in the log and the log's identity then.
  type VPlace = { mv: int, num: int, lid: int }
  // A gap told to the session: the numbers above `lo` up to `hi`, under log identity `lid`, and why.
  type VGap = { lid: int, lo: int, hi: int, why: str }
  // The session's record in the read service: copies finished, the number in the log of the last message finished,
  // the move that it names (`came_with`), the word "the first list does not stand yet", the start place, the gaps
  // noted that the next write after the list takes out, and the log's identity at its last write (0: none). The ghost
  // `wopen`: the word as the rules keep it with no fault.
  type VRec = {
    place: int, fin: int, cw: int, open: bool, sp: int, slid: int, gap: Set[VGap], rlid: int, wopen: bool,
  }
  type V = {
    log: int -> VEnt, last: int,
    lfirst: int,  // the log's first number: every message below it has ended by age
    lid: int,     // the log's identity
    rend: int,    // the log's last number when it was last restored
    now: int,
    slice: int,   // the slice's place in the log
    fan: VFan,
    // Fan-out's owner: whether one runs, and the steps of a start place still to do, for list `tk` from `start`.
    own: { on: bool, todo: List[str], tk: VList, start: int },
    mbox: List[VCopy],
    rec: VRec,
    // The read service's list in hand, between its decision and the list's write, with the ghost `r3` for it.
    rq: { on: bool, from: int, flid: int, tps: Set[str], away: bool, r3: bool },
    path: str,      // the sign-in's stored path
    newConn: bool,  // a connection of the session on the new path is alive
    cons: { on: bool, pos: int },  // the listener's consumer and the place up to which it delivered
    tool: VTool,
    late: List[VCopy],  // a paused former owner's copy in flight
    shown: List[int],   // what the host showed as new, in order (message identities)
    movedAt: int,       // the mailbox's number of copies at the last move onto the new path
    mv: int,            // the session's newest move onto the new path
    pc: VPlace,         // that move's start as the library has it (`path_change`)
    mvAt: VPlace,       // the record of moves
    present: bool,      // the agent runs (its list is written again)
    want: Set[str],     // the host's topics
    oldTps: Set[str],   // the old side's topics at the move
    req: { on: bool, tps: Set[str] },                     // the library's list, until it is answered
    ans: { on: bool, mv: int, lid: int, tps: Set[str] },  // the answer `stored`, with its word and added topics
    saved: { mv: int, lid: int },                         // the word that the host saved (move 0: none)
    told: Set[VGap],
    bk: { on: bool, log: int -> VEnt, last: int, rec: VRec, mvAt: VPlace },  // a backup of the log and the records
    // Ghosts: the moves whose start place fan-out took since its bucket last came back empty; whether the last take
    // was a second one; a copy of mail from before its topic's follow made after a second take; a list that brought
    // back a topic that the host had ended; a list of the present stay has been written.
    gtook: Set[int], gre: bool, gearly: bool, gtopic: bool, gfl: bool,
  }
  var v: V

  pure val NOTOOL = { step: "none", todo: [], f: 0, n: 0, rp: 0, fin: 0, start: 0 }
  pure val NOLIST: VList = { num: 0, cw: 0, tps: Set() }
  pure val NOREC: VRec = { place: 0, fin: 0, cw: 0, open: false, sp: 0, slid: 0, gap: Set(), rlid: 0, wopen: false }
  pure val NORQ = { on: false, from: -1, flid: 0, tps: Set(), away: false, r3: false }
  pure val NOPLACE: VPlace = { mv: 0, num: 0, lid: 1 }
  pure val NOOWN = { on: false, todo: [], tk: NOLIST, start: 0 }
  pure def vmin(a: int, b: int): int = if (a < b) a else b
  pure def vmax(a: int, b: int): int = if (a > b) a else b
  pure def firstOf(s: Set[int]): int = s.fold(0, (a, p) => if (a == 0 or p < a) p else a)
  pure def newestOf(s: Set[int]): int = s.fold(0, (a, p) => if (p > a) p else a)
  // Fault "note-first" writes the row's note before the mark.
  pure val ORDER: List[str] = if (FAULT == "note-first") ["note", "mark"] else ["mark", "note"]

  // On the old path, never moved, with the host's topics `w`.
  action vinitWith(w: Set[str]): bool = v' = {
    log: Map(), last: 0, lfirst: 1, lid: 1, rend: 0, now: 0, slice: 0,
    fan: { pos: 0, behind: false, lst: NOLIST, from: 0, endAt: -1, stay: 0, note: 0, noteAt: 0 },
    own: { ...NOOWN, on: true }, mbox: [], rec: NOREC, rq: NORQ, path: "old", newConn: false,
    cons: { on: true, pos: 0 }, tool: NOTOOL, late: [], shown: [], movedAt: 0, mv: 0, pc: NOPLACE, mvAt: NOPLACE,
    present: true, want: w, oldTps: Set(), req: { on: false, tps: Set() }, ans: { on: false, mv: 0, lid: 0, tps: Set() },
    saved: { mv: 0, lid: 0 }, told: Set(), bk: { on: false, log: Map(), last: 0, rec: NOREC, mvAt: NOPLACE },
    gtook: Set(), gre: false, gearly: false, gtopic: false, gfl: false,
  }
  action vinit: bool = vinitWith(Set("A"))

  def ent(q: int): VEnt = v.log.get(q)
  // A message's identity: its number under the log's first identity, and apart from those under a later one.
  def idOf(q: int): int = (ent(q).el - 1) * 1000 + q
  def vlistOf(q: int): VList = { num: q, cw: ent(q).cw, tps: ent(q).tps }
  // A surviving behind mark keeps the list that counted there until the pass reaches a newer list's own place.
  // Fault "takeover-by-newest-list" replaces it with the newest list before that place is reached.
  def listForStart(l: VList): VList =
    if (FAULT != "takeover-by-newest-list" and v.fan.behind and v.fan.stay == l.cw and v.fan.lst.num <= l.num)
      v.fan.lst
    else l
  // An entry of the list subject that the log still holds: not replaced, and not ended by age.
  def onSubject(q: int): bool =
    (ent(q).kind == "list" or ent(q).kind == "end") and not(ent(q).gone) and v.now < ent(q).t + AGE
  def lastOnSubject: int = 1.to(v.last).fold(0, (a, q) => if (onSubject(q)) q else a)
  def newestList: int =
    val p = lastOnSubject
    if (p > 0 and ent(p).kind == "list") p else 0
  // The lists of the present stay, replaced or not.
  def stayLists: Set[int] = 1.to(v.last).filter(p => ent(p).kind == "list" and ent(p).cw == v.mv)
  // A new entry of the session on the list subject replaces the ones before it.
  def replaced(lg: int -> VEnt): int -> VEnt =
    lg.keys().mapBy(q => if (lg.get(q).kind == "list" or lg.get(q).kind == "end") { ...lg.get(q), gone: true } else lg.get(q))
  // A present agent writes its list again: the one that stands is as young as hour t.
  def renewed(lg: int -> VEnt, t: int): int -> VEnt =
    lg.keys().mapBy(q =>
      if (lg.get(q).kind == "list" and not(lg.get(q).gone) and v.now < lg.get(q).t + AGE) { ...lg.get(q), t: t }
      else lg.get(q))

  // A copy counts as made only if its list is the one the session came with or a later one: each copy names the change,
  // and the row takes the change from the copy it confirms. Fault "came-with-ignored" counts every copy, everywhere;
  // fault "library-takes-late" only in the read service and the library, while fan-out keeps the rule; fault
  // "row-of-earlier-stay" (RS1) only in fan-out's skip, as a row that does not name the change by which the session
  // came; fault "row-present-change" (RS3) in fan-out's skip for a copy that lands after the move, as a row that takes
  // the session's present change instead of the copy's.
  def countedFan(c: VCopy): bool = FAULT == "came-with-ignored" or FAULT == "row-of-earlier-stay" or c.cw >= v.fan.lst.cw
  def countedLib(c: VCopy): bool = FAULT == "came-with-ignored" or FAULT == "library-takes-late" or c.cw >= v.rec.cw
  // Point 3's skip: a message at or below the session's newest copy that counts is there already. A copy counts for
  // it only while the log holds the same message at its number, and only if fan-out made it under the present log
  // identity: "another log identity give[s] no floor from that entry", and after a restore "old-value numbers no
  // longer count as known" (design lines 118 and 160). Fan-out then copies again what an older copy holds, and the
  // host hides the repeat by the message's identity. Fault "old-log-copy-counts" counts a copy of an earlier identity;
  // fault "own-log-copy-ignored" counts no copy of the present one.
  def sameEntry(c: VCopy): bool = c.m <= v.last and ent(c.m).kind == "msg" and idOf(c.m) == c.id
  def newestCounted(mb: List[VCopy]): int = mb.indices().fold(0, (a, i) =>
    if ((countedFan(mb[i]) or (FAULT == "row-present-change" and i >= v.movedAt)) and sameEntry(mb[i]) and mb[i].m > a
        and (if (FAULT == "own-log-copy-ignored") mb[i].lid != v.lid
          else mb[i].lid == v.lid or FAULT == "old-log-copy-counts"))
      mb[i].m
    else a)
  // The list by which fan-out copies covers message q: its topic, and the list stood when q came. A list counts from
  // its start place up to its own place, and after it while it is written again within 72 hours.
  def covered(q: int): bool =
    v.fan.lst.num > 0 and v.fan.lst.tps.contains(ent(q).tp) and
    (q < v.fan.lst.num or (ent(q).lt >= 0 and ent(q).t < ent(q).lt + AGE))
  // Fan-out handles entry q for the session: a message gets a copy, by the list in force, unless the log no longer
  // holds it, it lies at or below `from`, is there already, or lies at or after the end's place. Fault
  // "copies-past-end" goes on copying after the end (as for a session's own end).
  def copyFor(q: int): List[VCopy] =
    if (ent(q).kind == "msg" and q >= v.lfirst and q > v.fan.from and covered(q) and q > newestCounted(v.mbox) and
        (v.fan.endAt < 0 or q < v.fan.endAt or FAULT == "copies-past-end"))
      v.mbox.append({ m: q, id: idOf(q), cw: v.fan.lst.cw, lid: v.lid })
    else v.mbox
  // A copy of a message from before its topic's follow: the first list of the stay that names the topic is not the
  // stay's first list, and lies above the message.
  def early(q: int): bool =
    val named = stayLists.filter(p => ent(p).tps.contains(ent(q).tp))
    named != Set() and firstOf(named) != firstOf(stayLists) and q < firstOf(named)
  def withCopy(q: int): V =
    val mb = copyFor(q)
    { ...v, mbox: mb, gearly: v.gearly or (mb.length() > v.mbox.length() and v.gre and early(q)) }
  def show(id: int): List[int] = if (v.shown.indices().exists(i => v.shown[i] == id)) v.shown else v.shown.append(id)
  // A message that has ended by age before fan-out read it: the session gets a gap entry, if a list is in force.
  def ageGap(q: int): Set[VGap] = if (v.fan.lst.num > 0) Set({ lid: v.lid, lo: q - 1, hi: q, why: "age" }) else Set()

  // ---- Fan-out ----
  // The row's note names the move: the start place was taken. Fault "row-lacks-note" has no note; fault
  // "newest-copy-decides" also takes the newest copy's move for the note.
  def taken(l: VEnt): bool =
    FAULT != "row-lacks-note" and
    (v.fan.note == l.cw or (FAULT == "newest-copy-decides" and v.mbox != [] and v.mbox[v.mbox.length() - 1].cw == l.cw))
  // The start place that list q makes fan-out take (-1: none). Under another log identity than `from` names, the lower
  // of `from`'s number and the restored log's end (fault "from-number-raw" takes the number). Fault
  // "start-from-record" takes the start from the record of moves instead of the list.
  def startOf(q: int): int =
    val l = ent(q)
    val byRecord = FAULT == "start-from-record"
    val f = if (not(byRecord)) l.from else if (v.mvAt.mv == l.cw) v.mvAt.num else -1
    val fl = if (byRecord) v.mvAt.lid else l.flid
    if (f < 0 or taken(l)) -1 else if (fl == v.lid or FAULT == "from-number-raw") f else vmin(f, v.rend)
  // Fan-out meets list q with no start place to take: it copies by that list from here; a list of another stay
  // begins at its own place.
  def meet(q: int): VFan =
    if (ent(q).cw == v.fan.stay) { ...v.fan, lst: vlistOf(q), pos: q }
    else { ...v.fan, lst: vlistOf(q), pos: q, stay: ent(q).cw, from: q, endAt: -1 }

  action vpublishOn(tp: str): bool =
    val n = v.last + 1
    val sl = newestOf(stayLists)
    val lt = if (sl == 0) -1 else if (v.present) v.now else ent(sl).t
    v' = { ...v, last: n,
      log: v.log.put(n, { kind: "msg", cw: 0, tp: tp, tps: Set(), from: -1, flid: 0, gone: false, el: v.lid, t: v.now,
        lt: lt, gb: not(v.gfl), r3: false }) }
  action vpublish: bool = vpublishOn("A")
  // The live path: the slice passes the next entry. A list whose start place fan-out is to take holds it until the
  // steps of the start place are done; another list becomes the one by which it copies, unless the session is behind; a
  // session that is not behind gets its copy, or a gap entry for a message that has ended by age. When the slice passes
  // the end by a move, a standing mark ends (reason "moved"). The row names a list before the place passes it (one step
  // here); fault "place-before-list-row" passes it first and writes the row in a step of its own after. A list counts
  // for its 72 hours, also once a newer list has replaced it on the list subject (text: "An older list stays beside a
  // newer one for its 72 hours").
  action vsliceStep: bool = all {
    v.own.on, v.own.todo == [], v.slice < v.last,
    val q = v.slice + 1
    val isList = ent(q).kind == "list" and v.now < ent(q).t + AGE
    val st = if (isList) startOf(q) else -1
    val markEnds = v.fan.behind and v.fan.endAt >= 0 and q >= v.fan.endAt
    v' =
      if (st >= 0) { ...v, slice: q, own: { ...v.own, todo: ORDER, tk: vlistOf(q), start: st } }
      else if (isList and FAULT == "place-before-list-row" and not(v.fan.behind))
        { ...v, slice: q, own: { ...v.own, todo: ["row"], tk: vlistOf(q), start: q } }
      else if (isList) { ...v, slice: q, fan: if (v.fan.behind) v.fan else meet(q) }
      else if (v.fan.behind and not(markEnds)) { ...v, slice: q }
      else if (ent(q).kind == "msg" and q < v.lfirst)
        { ...v, slice: q, fan: { ...v.fan, behind: false, pos: vmax(q, v.fan.pos) }, told: v.told.union(ageGap(q)) }
      else
        { ...withCopy(q), slice: q,
          fan: { ...v.fan, behind: false, pos: if (not(v.fan.behind) and q > v.fan.pos) q else v.fan.pos } },
  }
  // The steps of a start place, in their order: the behind mark at the start place, which carries the list (fault
  // "mark-of-earlier-stay", RS2, keeps a standing mark instead), and the row's note. Under "place-before-list-row" the
  // row's write of a list that the place has passed is such a step too.
  action vfollowStep: bool = all {
    v.own.on, v.own.todo != [],
    val tk = v.own.tk
    val keep = FAULT == "mark-of-earlier-stay" and v.fan.behind
    val rest = { ...v.own, todo: v.own.todo.tail() }
    v' =
      if (v.own.todo.head() == "row") { ...v, own: rest, fan: meet(v.own.start) }
      else if (v.own.todo.head() == "mark")
        { ...v, own: rest, gtook: v.gtook.union(Set(tk.cw)), gre: v.gtook.contains(tk.cw),
          fan: { ...v.fan, pos: if (keep) v.fan.pos else v.own.start, behind: keep or v.own.start < v.slice,
            lst: listForStart(tk),
            from: if (keep) v.fan.from else v.own.start, stay: tk.cw, endAt: -1 } }
      else { ...v, own: rest, fan: { ...v.fan, note: tk.cw, noteAt: tk.num } },
  }
  // The read-back uses the mark's list below a newer list's own place, then the newer list from there, even if its
  // list-subject entry has since been replaced. A message that has ended by age gets a gap entry.
  action vbackStep: bool = all {
    v.own.on, v.own.todo == [], v.fan.behind, v.fan.pos < v.slice,
    val q = v.fan.pos + 1
    val nf = { ...v.fan, pos: q, behind: q < v.slice }
    v' =
      if (ent(q).kind == "list" and q >= v.fan.lst.num) { ...v, fan: { ...meet(q), behind: q < v.slice } }
      else if (ent(q).kind == "msg" and q < v.lfirst) { ...v, fan: nf, told: v.told.union(ageGap(q)) }
      else { ...withCopy(q), fan: nf },
  }
  // Fan-out's owner marks the session behind from its place.
  action vsuspend: bool = all { v.path == "new", not(v.fan.behind), v' = { ...v, fan: { ...v.fan, behind: true } } }
  // A former owner copies entry q and stops before it writes the slice's place; or keeps the copy in flight.
  action vownerCopies(q: int): bool = all { q <= v.last, v' = { ...v, mbox: copyFor(q) } }
  action vlateMake(q: int): bool =
    all { q <= v.last, v' = { ...v, late: [{ m: q, id: idOf(q), cw: v.fan.lst.cw, lid: v.lid }] } }
  // The late copy lands as the mailbox's next copy: its condition (the newest copy) still holds.
  action vlateLand: bool = all { v.late != [], v' = { ...v, mbox: v.mbox.concat(v.late), late: [] } }
  // Fan-out's owner stops: what it held in memory goes; the row, the mark and the slice's place stay.
  action vstop: bool = all { v.own.on, v' = { ...v, own: NOOWN } }
  // A new owner reads the session's row and, where its list subject holds a list, the lists of the present stay that
  // stand: each stays for its 72 hours, also once a newer one has replaced it. It takes the newest of them at or below
  // the slice's place n, else the first above it. Where that list has a start place, the owner starts there, also when
  // the list lies above n; with the row lost, it tells a gap entry from n up to the number before the list beside it.
  // Else, with the row lost, one look: a list written above n counts from its own place, with the same gap entry.
  action vtakeover: bool = all {
    not(v.own.on),
    val stands = stayLists.filter(q => v.now < ent(q).t + AGE)
    val at = stands.filter(q => q <= v.slice)
    val p = if (newestList == 0) 0 else if (at != Set()) newestOf(at) else firstOf(stands)
    val st = if (p > 0) startOf(p) else -1
    val n = v.slice
    val lost = v.fan.lst.num == 0
    val gap = if (lost and p > n + 1) Set({ lid: v.lid, lo: n, hi: p - 1, why: "bucket" }) else Set()
    v' =
      if (st >= 0) { ...v, own: { on: true, todo: ORDER, tk: vlistOf(p), start: st }, told: v.told.union(gap) }
      else if (lost and p > 0)
        { ...v, own: { ...NOOWN, on: true }, told: v.told.union(gap),
          fan: { ...v.fan, lst: vlistOf(p), stay: ent(p).cw, pos: n, from: vmax(n, p), endAt: -1 } }
      else { ...v, own: { ...NOOWN, on: true } },
  }
  // Fan-out's bucket comes back empty: the rows, the marks, the slice's place and the owner are gone; the slice starts
  // again just below the log's first number.
  action vbucketLost: bool = v' = { ...v, slice: v.lfirst - 1,
    fan: { pos: v.lfirst - 1, behind: false, lst: NOLIST, from: v.lfirst - 1, endAt: -1, stay: 0, note: 0, noteAt: 0 },
    own: NOOWN, gtook: Set() }

  // ---- The read service and the library ----
  def newestCopyCw: int = if (v.mbox == []) 0 else v.mbox[v.mbox.length() - 1].cw
  // Fault "word-any-identity" lets the saved word count whatever the log's identity.
  def wordCounts: bool = v.saved.mv == v.mv and (v.saved.lid == v.lid or FAULT == "word-any-identity")
  // The rule, lines (1) to (4). Fault "no-line-two" leaves line (2) out.
  def vrule: int =
    val ls = lastOnSubject
    if (ls > 0 and ent(ls).cw == v.mv) 1
    else if (v.rec.cw == v.mv and v.rec.open and FAULT != "no-line-two") 2
    else if (v.rec.cw == v.mv or newestCopyCw == v.mv or wordCounts) 3
    else 4
  // The same rule with no fault, on the word as the rules keep it (`wopen`): where it gives line (3) too, line (3) was
  // right (the ghost `r3`).
  def vruleFree: int =
    val ls = lastOnSubject
    if (ls > 0 and ent(ls).cw == v.mv) 1
    else if (v.rec.cw == v.mv and v.rec.wopen) 2
    else if (v.rec.cw == v.mv or newestCopyCw == v.mv or (v.saved.mv == v.mv and v.saved.lid == v.lid)) 3
    else 4
  // What was owed from start place f and lies below the log's first number has ended unread: a gap.
  def gapBelow(f: int, fl: int): Set[VGap] =
    val s = if (fl == v.lid) f else vmin(f, v.rend)
    if (s < v.lfirst - 1) Set({ lid: v.lid, lo: s, hi: v.lfirst - 1, why: "first" }) else Set()
  // Fault "old-topics-always" adds them whatever the word.
  def listTps: Set[str] =
    if (v.saved.mv == v.mv and FAULT != "old-topics-always") v.req.tps else v.req.tps.union(v.oldTps)
  // The read service decides on the library's list. Line (2) notes a gap that it finds in a record write of its own,
  // which keeps the word (fault "word-next-write" takes the word out there); fault "later-list-no-from" leaves `from`
  // out of a later list. A list of line (1) carries `r3` only with the `from` -1 that it takes from a list of the stay
  // that has `r3` itself; it never gets `r3` newly.
  action vrsDecide: bool = all {
    v.req.on, not(v.rq.on), v.path == "new",
    val r = vrule
    val ls = lastOnSubject
    val g2 = gapBelow(v.rec.sp, v.rec.slid)
    val d =
      if (r == 1)
        { ...v, rq: { on: true, from: if (FAULT == "later-list-no-from") -1 else ent(ls).from, flid: ent(ls).flid,
          tps: listTps, away: false, r3: ent(ls).r3 and ent(ls).from == -1 } }
      else if (r == 2)
        { ...v, rq: { on: true, from: v.rec.sp, flid: v.rec.slid, tps: listTps, away: false, r3: false },
          rec: if (g2.subseteq(v.rec.gap)) v.rec else { ...v.rec, gap: v.rec.gap.union(g2), open: FAULT != "word-next-write" } }
      else if (r == 3) { ...v, rq: { on: true, from: -1, flid: 0, tps: listTps, away: true, r3: vruleFree == 3 } }
      else
        { ...v, rq: { on: true, from: v.pc.num, flid: v.pc.lid, tps: listTps, away: false, r3: false },
          rec: { place: v.mbox.length(), fin: v.pc.num, cw: v.mv, open: true, sp: v.pc.num, slid: v.pc.lid,
            gap: gapBelow(v.pc.num, v.pc.lid), rlid: v.lid, wopen: true } }
    v' = { ...d, gtopic: v.gtopic or (v.saved.mv == v.mv and not(listTps.subseteq(v.req.tps))) },
  }
  // Then the list: it replaces the session's entry before it on the list subject, and its answer `stored` carries the
  // word and the topics added; the gaps noted in the record, and the gap of a session away long, are told with it.
  // Where the record was last written under another identity of the log, a restore came between: the gap reaches from
  // the restored end up to the list (text: "the gap reaches up to that list"). The record's write of the gap and the
  // list are one step here, so a stop between them hides nothing.
  action vrsList: bool = all {
    v.rq.on,
    val n = v.last + 1
    val l = { kind: "list", cw: v.mv, tp: "", tps: v.rq.tps, from: v.rq.from, flid: v.rq.flid, gone: false, el: v.lid,
      t: v.now, lt: -1, gb: false, r3: v.rq.r3 }
    val rg = if (v.rec.rlid != 0 and v.rec.rlid != v.lid) Set({ lid: v.lid, lo: v.rend, hi: n, why: "restore" })
      else Set()
    v' = { ...v, log: replaced(v.log).put(n, l), last: n, rq: NORQ, req: { ...v.req, on: false },
      ans: { on: true, mv: v.mv, lid: v.lid, tps: v.rq.tps.exclude(v.req.tps) }, rec: { ...v.rec, rlid: v.lid },
      told: v.told.union(v.rec.gap).union(rg)
        .union(if (v.rq.away) Set({ lid: v.lid, lo: 0, hi: n, why: "away" }) else Set()),
      gfl: true },
  }
  // The read service stops between its record write and its list write; the library asks again.
  action vrsStop: bool = all { v.rq.on, v' = { ...v, rq: NORQ } }
  // The first record write after the list stands takes the word out.
  action vrsClose: bool = all {
    v.rec.cw == v.mv, v.rec.open, lastOnSubject > 0, ent(lastOnSubject).kind == "list", ent(lastOnSubject).cw == v.mv,
    v' = { ...v, rec: { ...v.rec, open: false, gap: Set(), wopen: false } },
  }
  // The host saves the answer: the word, and the topics added.
  action vsave: bool = all {
    v.ans.on,
    v' = { ...v, saved: { mv: v.ans.mv, lid: v.ans.lid }, want: v.want.union(v.ans.tps), ans: { ...v.ans, on: false } },
  }
  // The library states its list anew: a topic followed or ended, or a renewal.
  action vstate(t: Set[str]): bool = all {
    v.present, v.path == "new", not(v.req.on), v' = { ...v, want: t, req: { on: true, tps: t } },
  }
  action vleave: bool = all { v.present, v' = { ...v, present: false, log: renewed(v.log, v.now) } }
  action vreturn: bool = all {
    not(v.present), v' = { ...v, present: true, req: if (v.path == "new") { on: true, tps: v.want } else v.req },
  }
  // h hours pass: a present agent's list is written again; messages 72 hours old end.
  action vhours(h: int): bool = all {
    h > 0,
    val t = v.now + h
    val lg = if (v.present) renewed(v.log, t) else v.log
    val aged = 1.to(v.last).filter(q => lg.get(q).kind == "msg" and lg.get(q).t + AGE <= t)
    v' = { ...v, now: t, log: lg, lfirst: vmax(v.lfirst, newestOf(aged) + 1) },
  }
  // A backup of the log and the session records (the read service's and the record of moves).
  action vbackup: bool = all {
    not(v.bk.on), v' = { ...v, bk: { on: true, log: v.log, last: v.last, rec: v.rec, mvAt: v.mvAt } },
  }
  // The log and the session records come back from the backup, the log under a new identity; the mailboxes and fan-out's
  // bucket stay. Each owner's work ends, as in module wayA. A place above the restored log's end comes down to it, as
  // for a slice under another identity. A row's list above that end gives way to the list of its stay that the
  // restored log holds at the row's place (else the first above it). The row's note counts only while the list whose
  // start it took has its own number at or below that end; else it is void, and so is the row's stay, as where no list
  // of the stay is left: fan-out begins again at the next list's `from`, or at the restored end if that is lower.
  action vrestore: bool = all {
    v.bk.on,
    val e = v.bk.last
    val lg = v.bk.log
    val kept = 1.to(e).filter(q =>
      lg.get(q).kind == "list" and lg.get(q).cw == v.fan.stay and v.now < lg.get(q).t + AGE)
    val at = kept.filter(q => q <= vmin(v.fan.pos, e))
    val p = if (at != Set()) newestOf(at) else firstOf(kept)
    val nl = if (v.fan.lst.num <= e) v.fan.lst else if (p == 0) NOLIST
      else { num: p, cw: lg.get(p).cw, tps: lg.get(p).tps }
    val void = (v.fan.note != 0 and v.fan.noteAt > e) or (v.fan.lst.num > e and p == 0)
    v' = { ...v, log: lg, last: e, lid: v.lid + 1, rend: e, rec: v.bk.rec, mvAt: v.bk.mvAt, rq: NORQ, own: NOOWN,
      lfirst: vmin(v.lfirst, e + 1), slice: vmin(v.slice, e), cons: { ...v.cons, pos: vmin(v.cons.pos, e) },
      fan: { ...v.fan, pos: vmin(v.fan.pos, e), from: vmin(v.fan.from, e),
        endAt: if (v.fan.endAt > e) -1 else v.fan.endAt, lst: nl, note: if (void) 0 else v.fan.note,
        noteAt: if (void) 0 else v.fan.noteAt, stay: if (void) 0 else v.fan.stay },
      gfl: lg.keys().exists(q => lg.get(q).kind == "list" and lg.get(q).cw == v.mv),
      bk: { ...v.bk, on: false } },
  }

  // ---- The session, the old side and the tool ----
  // The session on the new path finishes its next copy, once the read service has set its place for this move; the
  // read service passes over one that does not count.
  action vread: bool = all {
    v.newConn, v.present, v.rec.cw == v.mv, v.rec.place < v.mbox.length(),
    val c = v.mbox[v.rec.place]
    v' = { ...v, shown: if (countedLib(c)) show(c.id) else v.shown,
      rec: { ...v.rec, place: v.rec.place + 1, fin: if (countedLib(c)) c.m else v.rec.fin } },
  }
  // The listener delivers the next entry, once the old side serves and the last new connection has ended.
  action vdeliverOld: bool = all {
    v.path == "old", v.cons.on, not(v.newConn), v.cons.pos < v.last,
    val q = v.cons.pos + 1
    v' = { ...v, cons: { ...v.cons, pos: q }, shown: if (ent(q).kind == "msg" and q >= v.lfirst) show(idOf(q)) else v.shown },
  }
  // The listener delivers the rest of the log.
  action vdrainOld: bool = all {
    v.path == "old", v.cons.on, not(v.newConn),
    v' = { ...v, cons: { ...v.cons, pos: v.last },
      shown: range(v.cons.pos + 1, v.last + 1).foldl(v.shown, (l, q) =>
        if (ent(q).kind == "msg" and q >= v.lfirst and not(l.indices().exists(i => l[i] == idOf(q)))) l.append(idOf(q))
        else l) },
  }
  // Point 12, after the last old connection has ended: the place that the old side has had confirmed is the move's
  // start, in the record of moves and in the library's `path_change`; the old consumer goes; a running agent states
  // its list, with the old side's topics.
  action vmove: bool = all {
    v.path == "old", v.cons.on, not(v.newConn), v.tool.step == "none",
    val p = { mv: v.mv + 1, num: v.cons.pos, lid: v.lid }
    v' = { ...v, path: "new", newConn: true, cons: { ...v.cons, on: false }, mv: p.mv, pc: p, mvAt: p, oldTps: v.want,
      req: { on: v.present, tps: v.want }, movedAt: v.mbox.length() },
  }
  // The move with the read service's first list, no step of another program in between.
  action vtoNew: bool = vmove.then(vrsDecide).then(vrsList)
  // Point 13. First the path; the session goes on on the new path until its last connection there ends.
  action vbackPath: bool = all {
    v.path == "new", v.tool.step == "none",
    v' = { ...v, path: "old", gfl: false,
      tool: { ...NOTOOL, step: "reads", todo: if (FAULT == "record-first") ["R", "N", "F"] else ["F", "N", "R"] } },
  }
  action vnewEnd: bool = all { v.newConn, v.path == "old", v' = { ...v, newConn: false } }
  // Then the tool reads, at the leaders: F, the place that fan-out has reached for the session (its mark while it is
  // behind; fault "slice-place" takes the slice's place); for a place or mark of an earlier stay fan-out answers with
  // the move's start from the record of moves (fault RS2 takes the mark); N, the number of its newest copy; R, its
  // record.
  def markBase: int = if (v.fan.stay != v.mv and FAULT != "mark-of-earlier-stay") v.mvAt.num else v.fan.pos
  def readOne(t: VTool, r: str): VTool =
    if (r == "F") { ...t, f: if (FAULT == "slice-place") v.slice else markBase }
    else if (r == "N") { ...t, n: v.mbox.length() }
    else { ...t, rp: v.rec.place, fin: v.rec.fin }
  action vtoolRead: bool = all {
    v.tool.step == "reads", v.tool.todo != [],
    v' = { ...v, tool: { ...readOne(v.tool, v.tool.todo.head()), todo: v.tool.todo.tail() } },
  }
  // The place is right after the last message that the session has finished; with nothing unfinished, right after the
  // place that fan-out has reached for it. Fault "fanout-place" always takes fan-out's place.
  def vstart: int = if (FAULT == "fanout-place" or v.tool.n == v.tool.rp) v.tool.f + 1 else v.tool.fin + 1
  // Then the list ends: the end has a place, and fan-out copies nothing for the session after it (`ended: move`). Fault
  // "own-place" stops at the place fan-out has reached; fault "mark-ends-at-once" ends a standing mark now, not when
  // the slice has passed the end.
  action vend: bool = all {
    v.tool.step == "reads", v.tool.todo == [],
    val n = v.last + 1
    v' = { ...v, last: n,
      log: replaced(v.log).put(n, { kind: "end", cw: v.mv, tp: "", tps: Set(), from: -1, flid: 0, gone: false, el: v.lid,
        t: v.now, lt: -1, gb: false, r3: false }),
      fan: { ...v.fan, endAt: if (FAULT == "own-place") v.fan.pos + 1 else n,
        behind: v.fan.behind and FAULT != "mark-ends-at-once" },
      tool: { ...v.tool, step: "ended", start: vstart } },
  }
  // Then the old side serves: the listener makes its consumer at the stored place.
  action vserves: bool = all {
    v.tool.step == "ended", not(v.newConn),
    v' = { ...v, cons: { on: true, pos: v.tool.start - 1 }, tool: NOTOOL },
  }
  // The whole move back, with no step of another program in between.
  action vback: bool =
    vbackPath.then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vend).then(vnewEnd).then(vserves)

  // ---- Properties ----
  // Each message in the log has been shown; the host showed them in the log's order.
  def shownSet: Set[int] = v.shown.foldl(Set(), (s, q) => s.union(Set(q)))
  val VAllShown: bool = 1.to(v.last).forall(q => ent(q).kind != "msg" or shownSet.contains(idOf(q)))
  val VOrder: bool = v.shown.indices().forall(i => i == 0 or v.shown[i - 1] < v.shown[i])
  def copyPastEnd: bool = v.fan.endAt >= 0 and v.mbox.indices().exists(i => v.mbox[i].m > v.fan.endAt)

  // What the present stay owes the session: a message after the move's start and before the stay's end, of a topic
  // that the list in force at it names and the stay's newest list still names, and that came while a list stood, or
  // before the stay's first list was written (that list counts from the start place).
  def afterStart(q: int): bool = ent(q).el > v.pc.lid or (ent(q).el == v.pc.lid and q > v.pc.num)
  def stayEnd: int = firstOf(1.to(v.last).filter(p => ent(p).kind == "end" and ent(p).cw == v.mv))
  def inForce(q: int): int =
    val below = stayLists.filter(p => p < q)
    if (below == Set()) firstOf(stayLists) else newestOf(below)
  def owed(q: int): bool =
    ent(q).kind == "msg" and stayLists != Set() and afterStart(q) and (stayEnd == 0 or q < stayEnd) and
    ent(inForce(q)).tps.contains(ent(q).tp) and ent(newestOf(stayLists)).tps.contains(ent(q).tp) and
    ((ent(q).gb and q < firstOf(stayLists)) or (ent(q).lt >= 0 and ent(q).t < ent(q).lt + AGE))
  // Fan-out has handled q for the present stay: its row is of this stay, and its mark or the slice lies at or above q.
  def passed(q: int): bool = v.fan.stay == v.mv and q <= (if (v.fan.behind) v.fan.pos else v.slice)
  def copied(q: int): bool = v.mbox.indices().exists(i => v.mbox[i].id == idOf(q) and v.mbox[i].cw == v.mv)
  def toldFor(q: int): bool = v.told.exists(g => g.lo < q and q <= g.hi and ent(q).el <= g.lid)
  // A message that the stay owes and that the log still holds is copied once fan-out has passed it, a gap or not. One
  // exception: the copy may be missing where q lies below the own place of the stay's next list above it, that list has
  // no `from` because line (3) was right about it with no fault (`r3`), and q lies in a gap told to the session.
  def line3Told(q: int): bool =
    val p = firstOf(stayLists.filter(x => x > q))
    p > 0 and ent(p).r3 and toldFor(q)
  val MovedStandingCopied: bool =
    1.to(v.last).forall(q => not(owed(q) and passed(q) and q >= v.lfirst) or copied(q) or line3Told(q))
  // One that fan-out passed without a copy is in a gap told to the session.
  val MovedNoSilentLoss: bool = 1.to(v.last).forall(q => not(owed(q) and passed(q) and not(copied(q))) or toldFor(q))
  // No copy of mail from before its topic's follow comes from a second take of a start place that fan-out's bucket
  // still held.
  val NoEarlyFollowMail: bool = not(v.gearly)
  // No list brings back a topic that the host ended after it saved the word of this move.
  val TopicStaysEnded: bool = not(v.gtopic)
  // R1: a list applies from its own place. A copy of the present stay of a message that the log still holds is one
  // that the stay's list in force at that message asks for, unless a "bucket" gap told under the copy's log identity
  // covers the message: after a bucket loss the new owner takes the start place of a later list again, and the design
  // allows what that copies ("Lists, historical chains and move starts": "After bucket loss the move note is gone. The
  // move starts again and skips extant copies, but a later topic can bring pre-follow mail.").
  def bucketTold(c: VCopy): bool =
    v.told.exists(g => g.why == "bucket" and g.lid == c.lid and g.lo < c.m and c.m <= g.hi)
  def unasked(c: VCopy): bool =
    c.cw == v.mv and sameEntry(c) and stayLists != Set() and not(ent(inForce(c.m)).tps.contains(ent(c.m).tp)) and
    not(bucketTold(c))
  val MovedNoUnaskedCopy: bool = v.mbox.indices().forall(i => not(unasked(v.mbox[i])))
  // No two copies of one message under one log identity and one move. A copy under an earlier identity may come again
  // (design line 160: "hosts hide permitted repeats by message id").
  val MovedNoRepeat: bool = v.mbox.indices().forall(i => v.mbox.indices().forall(j =>
    i >= j or v.mbox[i].id != v.mbox[j].id or v.mbox[i].lid != v.mbox[j].lid or v.mbox[i].cw != v.mbox[j].cw))
  val movedChecks: bool =
    MovedStandingCopied and MovedNoSilentLoss and NoEarlyFollowMail and TopicStaysEnded and MovedNoUnaskedCopy
    and MovedNoRepeat
}

// The search of module wayAMoves with every rule of the start place on: one move onto the new path; up to three
// messages of topics A and B, and the old side's deliveries before the move; two lists that the library states
// anew (a topic followed or ended, or a renewal); one stop of the read service; one stop of fan-out's owner; one loss
// of fan-out's bucket, while its slice stands at the log's end (a lagging slice loses mail to the one look's gap,
// which is not this rule); one backup and restore of the log and the records; the agent away once; up to three steps
// of 40 hours, each while fan-out has handled the whole log (it lags minutes, not days). The move back, the tool, the
// session's reads, suspensions and former owners are left out. Module wayAMovesNoRestoreTlc is the same search with
// the backup spent, without a restore.
module wayAMovesTlc {
  import wayAMoves.*
  var b: { msg: int, st: int, rss: int, stop: int, loss: int, hours: int, away: int, backup: int }
  def caughtUp: bool = v.own.on and v.own.todo == [] and v.slice == v.last and not(v.fan.behind)
  action init = all {
    vinitWith(Set("A")),
    b' = { msg: 0, st: 0, rss: 0, stop: 0, loss: 0, hours: 0, away: 0, backup: 0 },
  }
  action step = any {
    all { b.msg < 3, nondet tp = Set("A", "B").oneOf() vpublishOn(tp), b' = { ...b, msg: b.msg + 1 } },
    all { vdeliverOld, b' = b },
    all { v.mv < 1, vmove, b' = b },
    all { b.st < 2, nondet t = Set(Set("A"), Set("A", "B")).oneOf() vstate(t), b' = { ...b, st: b.st + 1 } },
    all { vrsDecide, b' = b },
    all { vrsList, b' = b },
    all { b.rss < 1, vrsStop, b' = { ...b, rss: b.rss + 1 } },
    all { vrsClose, b' = b },
    all { vsave, b' = b },
    all { vsliceStep, b' = b },
    all { vfollowStep, b' = b },
    all { vbackStep, b' = b },
    all { b.stop < 1, vstop, b' = { ...b, stop: b.stop + 1 } },
    all { vtakeover, b' = b },
    all { b.loss < 1, v.slice == v.last, vbucketLost, b' = { ...b, loss: b.loss + 1 } },
    all { b.hours < 3, caughtUp, vhours(40), b' = { ...b, hours: b.hours + 1 } },
    all { b.away < 1, vleave, b' = { ...b, away: b.away + 1 } },
    all { vreturn, b' = b },
    all { b.backup < 1, vbackup, b' = { ...b, backup: b.backup + 1 } },
    all { vrestore, b' = b },
  }
  val checks: bool = movedChecks
}

// wayAMovesTlc with the backup spent: the search without a restore. It is a module of its own because Quint's
// translation to TLA+ takes no second start that shares an action (vinitWith) with `init` (QNT409).
module wayAMovesNoRestoreTlc {
  import wayAMoves.*
  var b: { msg: int, st: int, rss: int, stop: int, loss: int, hours: int, away: int, backup: int }
  def caughtUp: bool = v.own.on and v.own.todo == [] and v.slice == v.last and not(v.fan.behind)
  action init = all {
    vinitWith(Set("A")),
    b' = { msg: 0, st: 0, rss: 0, stop: 0, loss: 0, hours: 0, away: 0, backup: 1 },
  }
  action step = any {
    all { b.msg < 3, nondet tp = Set("A", "B").oneOf() vpublishOn(tp), b' = { ...b, msg: b.msg + 1 } },
    all { vdeliverOld, b' = b },
    all { v.mv < 1, vmove, b' = b },
    all { b.st < 2, nondet t = Set(Set("A"), Set("A", "B")).oneOf() vstate(t), b' = { ...b, st: b.st + 1 } },
    all { vrsDecide, b' = b },
    all { vrsList, b' = b },
    all { b.rss < 1, vrsStop, b' = { ...b, rss: b.rss + 1 } },
    all { vrsClose, b' = b },
    all { vsave, b' = b },
    all { vsliceStep, b' = b },
    all { vfollowStep, b' = b },
    all { vbackStep, b' = b },
    all { b.stop < 1, vstop, b' = { ...b, stop: b.stop + 1 } },
    all { vtakeover, b' = b },
    all { b.loss < 1, v.slice == v.last, vbucketLost, b' = { ...b, loss: b.loss + 1 } },
    all { b.hours < 3, caughtUp, vhours(40), b' = { ...b, hours: b.hours + 1 } },
    all { b.away < 1, vleave, b' = { ...b, away: b.away + 1 } },
    all { vreturn, b' = b },
    all { b.backup < 1, vbackup, b' = { ...b, backup: b.backup + 1 } },
    all { vrestore, b' = b },
  }
  val checks: bool = movedChecks
}
