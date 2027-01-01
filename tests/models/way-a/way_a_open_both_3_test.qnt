// -*- mode: Bluespec; -*-
module way_a_open_both_3_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAOpenBothRuns.* from "./way_a_open_both_runs"

  // B first: A's chain ends at B, which reads A's mailbox and confirms 7; A, opened after, sees it as a card.
  run bFirstCaseTest = afterEnd.then(osignin("B")).then(oread("B", 7)).then(osignin("A")).then(ofetch("A", 7))
    .expect(OpenBothCheck and o.dlv == Set((7, "B", "turn"), (7, "A", "card")))
  run overAgainCaseTest = overAgain.then(oread("C", 7)).then(oread("C", 8))
    .expect(OpenBothCheck and not(noOverAgain) and o.dlv == Set((7, "C", "turn"), (8, "C", "turn")))
  run olderAStartsCaseTest = olderMsg.then(osignin("A")).then(oread("A", 6)).expect(OpenBothCheck and not(noOlderA))
  // Fault "link-before-dead": 7 lies in B's mailbox; A signs in and cannot get it, and nobody reads B's mailbox.
  run linkBeforeDeadTest = afterEnd.then(osignin("A")).expect(NamedSessionRule)
  // A page judged after the change stays forbidden: once A has signed in, the service judges no page of 8 for B.
  run lookAfterChangeRefusedCaseTest = pageForB.then(osignin("A")).then(olook("B", 8).fail())
  run wayCAStartsCaseTest = wayCInflight.then(osignin("A")).then(oread("A", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "A", "turn")))
  run wayRenewCaseTest = renewA.expect(noOlderTarget and walk(o, "A", o.last + 1).end == "C")
}
