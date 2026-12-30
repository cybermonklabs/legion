



module wayAListNear {
  import wayA.* from "./way_a"

  val asking: Set[str] = RSPROGRAMS.filter(p => SESSIONS.contains(rsSession(p)))
  def busy: Set[(str, str)] = rs.lists.keys().filter(k => rs.lists.get(k).stage != "idle")
  action workGoesOn: bool = all {
    busy != Set(),
    nondet k = busy.oneOf()
    any {
      rsListLook(k._1, k._2), rsListNote(k._1, k._2), rsListPut(k._1, k._2), rsListSend(k._1, k._2),
      all {
        RSPROGRAMS.contains(k._2),
        nondet stored = Set(true, false).oneOf()
        any { rsListMake(k._1, k._2), rsListPresence(k._1, k._2, stored) },
      },
    },
  }
  action messageGoesOn: bool = any {
    all {
      rs.pending != Set(),
      nondet x = rs.pending.oneOf() nondet r = REPLICAS.oneOf() nondet c = rsPairs(r).oneOf() rsTakeOn(r, c, x),
    },
    nondet r = REPLICAS.oneOf() nondet p = asking.oneOf() rsListLook(r, p),
    all { rs.sends != Set(), nondet x = rs.sends.oneOf() any { rsListLand(x), rsListHear(x), rsListUnheard(x) } },
    all { rs.outbox != Set(), nondet x = rs.outbox.oneOf() any { rsSend(x), rsDeliver(x) } },
  }
  action asksList: bool =
    nondet p = asking.oneOf()
    val base = rs.programs.get(p).host.base
    any {
      nondet topic = TOPICS.oneOf() rsListAsk(p, rs.nextRequestId, { ...NOASK, base: base, remove: Set(topic) }),
      rsListAsk(p, rs.nextRequestId, { ...NOASK, start: true, base: base }),
      rsListAsk(p, rs.nextRequestId, { ...NOASK, ends: true, base: base }),
      rsGiveUp(p, "list"),
      nondet r = REPLICAS.oneOf() nondet s = SESSIONS.oneOf() rsListOpen(r, s, true),
    }

  action init = nondet p = RSLISTSEARCHED.oneOf() initProfile(p)
  action step = any { workGoesOn, messageGoesOn, asksList, systemStep }
}
