




module wayALossNear {
  import wayA.* from "./way_a"



  action readsOld(s: str): bool =
    val me = nodes.get(bkt.owner)
    val p = me.sc.get(s)
    all {
      log.lead.lost.keys().contains(p), not(me.read.keys().contains(p)) or me.read.get(p) == log.lead.lost.get(p).uid,
      rsReadsOld(bkt.owner, s),
    }
  action work: bool = all {
    bkt.owner != "",
    any {
      nondet s = SESSIONS.oneOf() nondet two = Set(false, true).oneOf()
      any {
        handle(bkt.owner, s, two), readsOld(s), check(bkt.owner, s), resolve(bkt.owner, s),
        writeRow(bkt.owner, s),
      },
      all { wire != Set(), nondet w = wire.oneOf() any { push(w), storeApply(w, true, false, false) } },
      rsLookAgain(bkt.owner), writeKeys(bkt.owner), writeM(bkt.owner), writePlace(bkt.owner),
    },
  }

  action newMessage: bool = all {
    rs.cutTo >= 0 or log.last < 4,
    nondet t = TOPICS.oneOf() publish(t),
  }


  action loses: bool = all {
    bkt.owner != "", log.last > 2,
    nondet k = 2.to(log.last - 1).oneOf() logCut(k),
  }
  action timePasses: bool = nondet d = Set(1, OLDLEAD, MIN).oneOf() tick(d)

  action timeWithinMinute: bool =
    nondet d = Set(1, OLDLEAD).oneOf() all { rs.cutTo < 0 or env.now + d < log.lead.since + MIN, tick(d) }


  val numbersSignSeen: bool = bkt.sign and ghost.signPlace >= 0 and not(ghost.placeShown)

  action init = initProfile("listLoss")
  action step = any { work, work, work, work, newMessage, loses, timePasses }
  action stepSoon = any { work, work, work, work, newMessage, loses, timeWithinMinute }
  action stepTaken = any { step, step, step, nondet r = REPLICAS.oneOf() takeover(r) }
}
