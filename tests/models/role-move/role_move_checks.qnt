// -*- mode: Bluespec; -*-
/// The instances of role_move that the checks run. Whole searches visit every state of several small settings, and
/// samples go through all of them. README.md says what each setting is for.

/// The settings of the whole searches. Each part ends within the five minutes of a check.
module role_move_settings {
  pure val PLAIN = Set(
    { name: "claims", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b", "c"),
      acts: Set("claim"), begins: 3, moves: 2, loses: Set() },
    { name: "releases and renewals", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "release", "renewal"), begins: 3, moves: 2, loses: Set() },
    { name: "a message and a claim", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"),
      acts: Set("claim", "release", "send"), begins: 3, moves: 2, loses: Set() },
  )
  pure val PLAIN_MAIL = Set(
    { name: "messages", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1", "m2"), sessions: Set(),
      acts: Set("send"), begins: 2, moves: 2, loses: Set() },
    { name: "a way back", serves: "service", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end"), begins: 2, moves: 2, loses: Set() },
    { name: "a way back with a receipt", serves: "service", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end", "receipt"), begins: 1, moves: 2, loses: Set() },
    { name: "a way back with a send", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set(),
      acts: Set("send"), begins: 2, moves: 2, loses: Set() },
    { name: "ends", serves: "listener", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end"), begins: 2, moves: 2, loses: Set() },
  )
  pure val SENDS = Set(
    { name: "one record, a send and a claim, one unread", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
      acts: Set("claim", "send"), begins: 2, moves: 2, loses: Set() },
  )
  pure val SENDS_ENDS = Set(
    { name: "one record, a send and an end, from the listener", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set(),
      acts: Set("end", "send"), begins: 3, moves: 2, loses: Set() },
    { name: "one record, a send and an end, from the service", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set(),
      acts: Set("end", "send"), begins: 3, moves: 2, loses: Set() },
  )
  pure val ENDS_TWICE = Set(
    { name: "an end, and each message on both sides, from the listener", serves: "listener", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end", "twice"), begins: 1, moves: 2, loses: Set() },
    { name: "an end, and each message on both sides, from the service", serves: "service", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end", "twice"), begins: 1, moves: 2, loses: Set() },
  )
  pure val NOBODY_HOLDS = Set(
    { name: "one record, nobody holds, two acts", serves: "listener", holder: "nobody", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
      acts: Set("claim", "end", "send"), begins: 2, moves: 2, loses: Set() },
    { name: "one record, ends and sends, three moves from the service", serves: "service", holder: "nobody", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set(),
      acts: Set("end", "send"), begins: 3, moves: 3, loses: Set() },
  )
  pure val LOST = Set(
    { name: "a lost cutoff, two claims", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "renewal"), begins: 2, moves: 2, loses: Set("roles") },
    { name: "a lost cutoff, a way back", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set(), sessions: Set("b"),
      acts: Set("claim"), begins: 1, moves: 2, loses: Set("roles") },
  )
  pure val LOST_SENDS = Set(
    { name: "a lost cutoff, a message", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"),
      acts: Set("claim", "send"), begins: 2, moves: 2, loses: Set("roles") },
  )
  pure val LOST_MAIL = Set(
    { name: "a lost cutoff of messages", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1", "m2"), sessions: Set(),
      acts: Set("send"), begins: 2, moves: 2, loses: Set("mail") },
  )
  pure val RECORDS = Set(
    { name: "two records, claims", serves: "both", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b", "c"),
      acts: Set("claim"), begins: 2, moves: 2, loses: Set() },
    { name: "two records, messages", serves: "both", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end"), begins: 2, moves: 2, loses: Set() },
    { name: "two records after a move", serves: "both, after a move", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end"), begins: 2, moves: 2, loses: Set() },
    { name: "two records, a lost cutoff", serves: "both", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"),
      acts: Set("claim"), begins: 1, moves: 2, loses: Set("roles") },
    { name: "two records, three movers", serves: "both", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set(), begins: 0, moves: 3, loses: Set() },
    { name: "two records, releases and renewals", serves: "both", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "release", "renewal"), begins: 2, moves: 2, loses: Set() },
  )
  pure val RECORDS_SENDS = Set(
    { name: "two records, a send and an end", serves: "both", holder: "nobody", client: "new", mail: [], messages: Set("m1"), sessions: Set(),
      acts: Set("end", "send"), begins: 3, moves: 2, loses: Set() },
    { name: "two records, a send", serves: "both", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set("m3"), sessions: Set(),
      acts: Set("send"), begins: 2, moves: 2, loses: Set() },
    { name: "two records, a claim and nothing unread", serves: "both", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"),
      acts: Set("claim", "send"), begins: 2, moves: 2, loses: Set() },
  )
  pure val SMALL = Set(
    { name: "copies of the service, no claim", serves: "service", holder: "a", client: "today", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set(), begins: 0, moves: 2, loses: Set() },
    { name: "copies of the service, one message", serves: "service", holder: "a", client: "today", mail: ["m1"], messages: Set(), sessions: Set("b"),
      acts: Set("claim"), begins: 1, moves: 2, loses: Set() },
  )
  pure val LOST_MOVERS = Set(
    { name: "a lost cutoff, three movers and no message", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"),
      acts: Set("claim"), begins: 1, moves: 3, loses: Set("roles") },
  )
  pure val LOST_MOVERS_MAIL = Set(
    { name: "a lost cutoff, three movers and no claim", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set(), sessions: Set(),
      acts: Set(), begins: 0, moves: 3, loses: Set("roles") },
  )
  /// Too large for a check. The ci depth takes samples of these, and the deep depth visits them whole.
  pure val LARGE = Set(
    { name: "two records, a send and a claim", serves: "both", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set("m3"), sessions: Set("b"),
      acts: Set("claim", "send"), begins: 2, moves: 2, loses: Set() },
    { name: "copies of the service", serves: "service", holder: "a", client: "today", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"),
      acts: Set("claim"), begins: 1, moves: 2, loses: Set() },
    { name: "a lost cutoff, three movers", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set(), sessions: Set("b"),
      acts: Set("claim"), begins: 1, moves: 3, loses: Set("roles") },
    { name: "one record, a send and a claim", serves: "listener", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set("m3"), sessions: Set("b"),
      acts: Set("claim", "send"), begins: 2, moves: 2, loses: Set() },
  )
  pure val LARGE_NOBODY = Set(
    { name: "one record, nobody holds, from the listener", serves: "listener", holder: "nobody", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
      acts: Set("claim", "end", "send"), begins: 3, moves: 2, loses: Set() },
    { name: "one record, nobody holds, three moves from the service", serves: "service", holder: "nobody", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
      acts: Set("claim", "end", "send"), begins: 3, moves: 3, loses: Set() },
  )
}

module role_move_ci {
  import role_move_settings.*
  import role_move(SETTINGS = PLAIN.union(PLAIN_MAIL).union(SENDS_ENDS).union(LOST).union(LOST_SENDS).union(LOST_MAIL).union(RECORDS).union(RECORDS_SENDS).union(LARGE).union(LARGE_NOBODY)) as M from "./role_move"
  action init = M::init
  action step = M::step
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
  observation moved = M::moved
  observation cameBack = M::cameBack
  observation newHolder = M::newHolder
  observation toldOfAnEnd = M::toldOfAnEnd
}

module role_move_plain {
  import role_move_settings.*
  import role_move(SETTINGS = PLAIN) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_plain_mail {
  import role_move_settings.*
  import role_move(SETTINGS = PLAIN_MAIL) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_sends {
  import role_move_settings.*
  import role_move(SETTINGS = SENDS) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_sends_ends {
  import role_move_settings.*
  import role_move(SETTINGS = SENDS_ENDS.union(ENDS_TWICE)) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_nobody {
  import role_move_settings.*
  import role_move(SETTINGS = NOBODY_HOLDS) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_lost {
  import role_move_settings.*
  import role_move(SETTINGS = LOST) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_lost_sends {
  import role_move_settings.*
  import role_move(SETTINGS = LOST_SENDS) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_lost_mail {
  import role_move_settings.*
  import role_move(SETTINGS = LOST_MAIL) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_records {
  import role_move_settings.*
  import role_move(SETTINGS = RECORDS) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_records_sends {
  import role_move_settings.*
  import role_move(SETTINGS = RECORDS_SENDS) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_small {
  import role_move_settings.*
  import role_move(SETTINGS = SMALL) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_lost_movers {
  import role_move_settings.*
  import role_move(SETTINGS = LOST_MOVERS) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_lost_movers_mail {
  import role_move_settings.*
  import role_move(SETTINGS = LOST_MOVERS_MAIL) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_large {
  import role_move_settings.*
  import role_move(SETTINGS = LARGE) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

module role_move_large_nobody {
  import role_move_settings.*
  import role_move(SETTINGS = LARGE_NOBODY) as M from "./role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val noReadMessageEnds = M::noReadMessageEnds
}

/// The traces of the replay. Between the steps of a move it asks a rule about what no step shows: an act that may not go
/// on, a look that fails, an end that may not begin. asked is that question with the answer of the model.
module role_move_replay {
  import role_move(SETTINGS = Set(
    { name: "to the service", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
      acts: Set("claim", "end", "release", "renewal", "send"), begins: 6, moves: 3, loses: Set("mail", "roles") },
    { name: "back", serves: "service", holder: "a", client: "today", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "end", "release", "renewal"), begins: 6, moves: 3, loses: Set("roles") },
    { name: "nobody holds the role", serves: "listener", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "end"), begins: 6, moves: 3, loses: Set() },
    { name: "back while a message ends", serves: "service", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end"), begins: 1, moves: 1, loses: Set() },
  )) as M from "./role_move"

  /// For a look, cutoff and after are the cutoffs before the write and at the look, and same says whether the note is still
  /// the one that the act went by. For "done", cutoff is the one behind which a message was stored, and after the place.
  type Question = {
    rule: str, act: str, side: str, note: M::Note, atLeader: bool, cutoff: int, after: int, same: bool, record: str, byMover: bool, says: str,
  }
  var asked: Question
  pure val NOTHING: Question = {
    rule: "", act: "", side: "", note: { number: 0, side: "", leaves: "", started: false }, atLeader: false, cutoff: 0, after: 0,
    same: false, record: "", byMover: false, says: "",
  }

  pure def yes(b: bool): str = if (b) "yes" else "no"
  pure def answer(q: Question): str =
    if (q.rule == "go on") M::mayGoOn(q.act, q.side, q.note, q.atLeader, q.cutoff)
    else if (q.rule == "look") M::lookSays(q.act, q.cutoff == q.after, q.after, q.same, q.record)
    else if (q.rule == "end") yes(M::mayEnd(q.side, q.byMover, q.note, q.cutoff))
    else if (q.rule == "done") yes(M::isDone(q.after, { of: "m1", at: M::LANE, era: q.cutoff, by: "sender", ends: M::NO_MARK, epoch: 0 }))
    else yes(q.note.side == M::MOVING)

  action ask = {
    nondet rule = Set("go on", "look", "end", "done", "give up").oneOf()
    nondet act = Set("claim", "renewal", "release").union(if (rule == "look") Set() else Set("message", "give_out", "answer")).oneOf()
    nondet side = M::SIDES.oneOf()
    nondet note = Set(M::now.note, M::now.quiet).union(M::SIDES.map(s =>
      { number: M::now.last.get(s), side: s, leaves: M::NOBODY, started: true })).filter(n => n.number > 0).oneOf()
    nondet atLeader = Set(true, false).oneOf()
    nondet cutoff = 0.to(note.number + 1).oneOf()
    nondet after = Set(0, cutoff, cutoff + 1).oneOf()
    nondet same = Set(true, false).oneOf()
    nondet record = Set("stands", "found", "renewed", "replaced").oneOf()
    nondet byMover = Set(true, false).oneOf()
    val q = {
      rule: rule, act: act, side: side, note: note, atLeader: atLeader, cutoff: cutoff, after: after, same: same, record: record,
      byMover: byMover, says: "",
    }
    all { M::become(M::now, M::acts, M::movers), asked' = { ...q, says: answer(q) } }
  }

  action init = all { M::init, asked' = NOTHING }
  action step = any { all { M::step, asked' = NOTHING }, ask }
}

/// The traces for the steps of a mover. Movers step more often here than chance would let them, so that moves end, and
/// more messages end between their copy and the stop.
module role_move_replay_mover {
  import role_move(SETTINGS = Set(
    { name: "to the service", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
      acts: Set("claim", "end", "release", "send"), begins: 4, moves: 3, loses: Set("roles") },
    { name: "back", serves: "service", holder: "a", client: "today", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "end", "release"), begins: 4, moves: 3, loses: Set("roles") },
    { name: "nobody holds the role", serves: "listener", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "end"), begins: 4, moves: 3, loses: Set() },
    { name: "back while a message ends or is read", serves: "service", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end", "receipt"), begins: 1, moves: 2, loses: Set() },
    { name: "two records", serves: "both", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set("b", "c"),
      acts: Set("claim"), begins: 3, moves: 3, loses: Set("roles") },
    { name: "two records, nobody at the listener", serves: "both", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"),
      acts: Set("claim", "end"), begins: 3, moves: 3, loses: Set() },
    { name: "two records after a move", serves: "both, after a move", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end"), begins: 2, moves: 3, loses: Set() },
    { name: "each message on both sides, from the listener", serves: "listener", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end", "twice"), begins: 2, moves: 3, loses: Set() },
    { name: "each message on both sides, from the service", serves: "service", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(),
      acts: Set("end", "twice"), begins: 2, moves: 3, loses: Set() },
  )) as M from "./role_move"
  action moves: bool = { nondet p = M::movers.oneOf() M::moverStep(p) }
  /// An end of a message that a mover has copied ahead, which leaves a void copy.
  action ends: bool = all {
    M::movers.exists(p => p.at == "copy ahead"),
    any {
      { nondet i = M::now.box.get("service").indices().oneOf() M::endAtService(i) },
      { nondet i = M::now.box.get("listener").indices().oneOf() M::beginEnd(i) },
      { nondet a = M::acts.oneOf() M::mark(a) },
    },
  }
  action init = M::init
  action step = any { moves, moves, moves, ends, M::step }
}
