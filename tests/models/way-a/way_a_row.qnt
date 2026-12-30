// -*- mode: Bluespec; -*-
// Module wayARow: a session's row in envoy_fanout holds the number of its newest copy and, as a value of its own, that
// copy's stored time. At each entry that fan-out meets on the session's list subject it writes the row again,
// unchanged, also when the list was only written again for its age; the row lives 144 hours from its last write. The
// list is written again every 6 hours while the agent is present or marked, and at its sign-in. If fan-out meets a list
// and finds no row, it writes the session the gap entry, which brings the row back. Fan-out's next copy is written on
// the condition of the row's number; when that copy has ended, NATS refuses with 0, and the row's copy time decides: 71
// hours old or older, the copy has ended by age; younger is the sign. When the agent asks, the read service answers by
// its place: the next copy or gap entry that the mailbox still has; else the row decides: at the row's number
// everything was handled ("nothing"), below it copies have ended unread (the gap); with no row, "unknown". One session
// S, its list stated at time 0; time in hours; no damage, so no sign is right. Not modelled: the alert's condition on
// the slice's place, and lists that rest on none. Faults: RW1 row-lives-72, the row lives 72 hours; RW2
// renewal-time-as-copy, a renewal writes its own time as the copy's.
module wayARow {
  import waFault.* from "./way_a_fault"

  pure val AGE = 72
  pure val AGE71 = 71
  pure val ROWLIFE = if (FAULT == "row-lives-72") 72 else 144
  // A copy or a gap entry in S's mailbox, with its store time.
  type RItem = { t: int, gap: bool }
  // `items`: S's mailbox by number from 1. `first`: the mailbox's first number; the items below it have ended by age.
  // `row`: S's row: its newest item's number and stored time, and when the row was last written. `still`: fan-out
  // stands still and meets no entry. `listAt`: when S's newest list entry was stored. `place`: the number of the last
  // item that S's agent finished. `answer`: the read service's last answer to S ("": none yet).
  type RState = {
    now: int, items: List[RItem], first: int, row: { on: bool, num: int, ct: int, at: int }, present: bool,
    still: bool, listAt: int, place: int, answer: str, signed: bool,
  }
  var rs: RState

  // Fan-out has met S's first list: the row with the number 0.
  action rinit: bool = rs' = {
    now: 0, items: [], first: 1, row: { on: true, num: 0, ct: 0, at: 0 }, present: true, still: false, listAt: 0,
    place: 0, answer: "", signed: false,
  }
  // h hours pass: items and the row end by their age.
  action rpass(h: int): bool =
    val t = rs.now + h
    rs' = {
      ...rs, now: t, first: rs.items.indices().fold(1, (f, i) => if (rs.items[i].t + AGE <= t) f + 1 else f),
      row: { ...rs.row, on: rs.row.on and t < rs.row.at + ROWLIFE },
    }
  // Fan-out meets S's list entry: it writes the row again, unchanged (fault RW2 writes the renewal's time as the
  // copy's); with no row, the gap entry.
  def met(s: RState): RState =
    if (s.row.on) { ...s, row: { ...s.row, at: s.now, ct: if (FAULT == "renewal-time-as-copy") s.now else s.row.ct } }
    else {
      ...s, items: s.items.append({ t: s.now, gap: true }),
      row: { on: true, num: s.items.length() + 1, ct: s.now, at: s.now },
    }
  // S's list is written again (while the agent is present or marked), or at its sign-in; fan-out meets it unless it
  // stands still.
  def listed(s: RState): RState = if (s.still) { ...s, listAt: s.now } else met({ ...s, listAt: s.now })
  action rrenew: bool = all { rs.present, rs' = listed(rs) }
  action rleave: bool = all { rs.present, rs' = { ...rs, present: false } }
  action rback: bool = all { not(rs.present), rs' = listed({ ...rs, present: true }) }
  action rstill: bool = all { not(rs.still), rs' = { ...rs, still: true } }
  // Fan-out goes on and meets S's newest list entry, if the log still holds it.
  action rgo: bool = all {
    rs.still, rs' = if (rs.now < rs.listAt + AGE) met({ ...rs, still: false }) else { ...rs, still: false },
  }
  // Fan-out writes S's next copy on the condition of its row's number. If that copy has ended, NATS refuses with 0:
  // the row's copy time 71 hours old or older says it ended by age, and the copy is written on 0; younger is the sign.
  action rcopy: bool = all {
    rs.row.on, not(rs.still), not(rs.signed),
    rs' =
      if (rs.row.num == 0 or rs.row.num >= rs.first or rs.row.ct + AGE71 <= rs.now)
        { ...rs, items: rs.items.append({ t: rs.now, gap: false }), row: { on: true, num: rs.items.length() + 1, ct: rs.now, at: rs.now } }
      else { ...rs, signed: true },
  }
  // S's agent finishes its next item, which the mailbox still has.
  action rread: bool = all {
    rs.place < rs.items.length(), rs.place + 1 >= rs.first, rs' = { ...rs, place: rs.place + 1 },
  }
  // S's agent asks, and the read service answers.
  action rask: bool =
    val a =
      if (rs.place < rs.items.length() and rs.place + 1 >= rs.first) (if (rs.items[rs.place].gap) "gap" else "copy")
      else if (rs.row.on) (if (rs.row.num > rs.place) "gap" else "nothing")
      else "unknown"
    rs' = { ...rs, answer: a }

  // An unread copy that ended: a copy above S's place that the mailbox no longer has.
  def unreadEnded: bool = rs.items.indices().exists(i => i >= rs.place and not(rs.items[i].gap) and i + 1 < rs.first)
  // "Nothing" only when S's agent has finished every copy.
  val RowNoSilentLoss: bool = rs.answer != "nothing" or rs.items.indices().forall(i => i < rs.place or rs.items[i].gap)
  // A gap or "unknown" only when a copy ended unread.
  val RowNoFalseGap: bool = not(rs.answer == "gap" or rs.answer == "unknown") or unreadEnded
  // No damage is modelled, so no sign is right.
  val RowNoFalseSign: bool = not(rs.signed)
  val rowChecks: bool = RowNoSilentLoss and RowNoFalseGap and RowNoFalseSign
}
