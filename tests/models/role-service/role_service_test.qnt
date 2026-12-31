// -*- mode: Bluespec; -*-
/// Orders of events that are too long for the simulator to meet by chance. The run ends with the
/// property that the planted fault on it breaks, and each step before that can also be taken with it.
module role_service_test {
  import role_service(BUDGETS = Set()).* from "./role_service"

  pure val MAIL = "from a session"

  action crashOf(who: str): bool = crash(acts.filter(a => a.of == who).getOnlyElement())
  action does(what: str): bool = nextWrite(acts.filter(a => a.todo[0] == what).getOnlyElement())

  run holds = begin({ messages: Set(MAIL), sends: 2, holders: 1, losses: 0 }).then(claim("a", false, false, false)).then(does(LEASE))

  /// The end of a first copy is slow. The holder confirms that copy meanwhile, and the sender, who had
  /// no answer, sends the message again.
  run slowEndOfAnOldCopyTest =
    holds.then(send(MAIL, false, false)).then(crashOf(MAIL)).then(expire(MAIL))
      .then(receipt(MAIL, false)).then(does(CONFIRM))
      .then(send(MAIL, false, false)).then(does(STORED))
      .then(does(ENDED)).then(does(GAP)).then(does(DELETE)).expect(noMessageEndsUntold)
}
