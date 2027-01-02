// -*- mode: Bluespec; -*-
// Histories of module wayAStays for the real writer of copies. A fixed history counts its steps in `turn`, which is no
// variable of the model.

// The mailbox holds four copies of an earlier stay. The writer of the present stay is refused on them, on the gap for a
// subagent's early mail and on a former owner's gap, and takes no floor from any of them.
module staysMoved {
  import wayAStays.K from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.initWith from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.lateGap from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.read from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.subGap from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.writeCopy from "../../../../../tests/models/way-a/way_a_stays"

  var turn: int

  action init: bool = all { turn' = 0, initWith(range(1, K + 1).foldl([], (l, p) => l.append({ kind: "copy", src: p, stay: 1 }))) }

  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, read },
      all { turn == 1, read },
      all { turn == 2, writeCopy },
      all { turn == 3, writeCopy },
      all { turn == 4, subGap },
      all { turn == 5, writeCopy },
      all { turn == 6, writeCopy },
      all { turn == 7, lateGap },
      all { turn == 8, read },
      all { turn == 9, writeCopy },
      all { turn == 10, writeCopy },
    },
  }
}

// The mailbox is empty at first. The next owner's writer knows none of the two copies that stand, and its first refusal
// shows it both.
module staysRestarted {
  import wayAStays.initWith from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.read from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.restart from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.writeCopy from "../../../../../tests/models/way-a/way_a_stays"

  var turn: int

  action init: bool = all { turn' = 0, initWith([]) }

  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, read },
      all { turn == 1, writeCopy },
      all { turn == 2, read },
      all { turn == 3, writeCopy },
      all { turn == 4, restart },
      all { turn == 5, read },
      all { turn == 6, writeCopy },
      all { turn == 7, read },
      all { turn == 8, read },
      all { turn == 9, writeCopy },
    },
  }
}

// A former owner's copy of the first message lands late, and its gap with no number lands behind it. The writer takes the
// floor from that copy, below the gap.
module staysLateCopy {
  import wayAStays.K from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.initWith from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.lateCopy from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.lateGap from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.read from "../../../../../tests/models/way-a/way_a_stays"
  import wayAStays.writeCopy from "../../../../../tests/models/way-a/way_a_stays"

  var turn: int

  action init: bool = all { turn' = 0, initWith(range(1, K + 1).foldl([], (l, p) => l.append({ kind: "copy", src: p, stay: 1 }))) }

  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, read },
      all { turn == 1, lateCopy },
      all { turn == 2, lateGap },
      all { turn == 3, read },
      all { turn == 4, writeCopy },
      all { turn == 5, writeCopy },
    },
  }
}
