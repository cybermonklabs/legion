// -*- mode: Bluespec; -*-
module way_a_open_both_1_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAOpenBothRuns.* from "./way_a_open_both_runs"

  // Both at the same time: B's host has 7 open when A signs in; B's receipt moves no number, and A acts on 7 too.
  run bothCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(ogive("B", 7)).then(osignin("A"))
    .then(orcpt("B", 7)).then(oread("A", 7))
    .expect(OpenBothCheck and not(noBoth) and o.openAtChange == Set((7, "B")) and o.conf == Set(7))
  // Fault "finished-kept": after C's sign-in A's mailbox still counts as finished, and 7 is left.
  run finishedKeptTest = overAgain.expect(NoStranded)
  run linkAgainCaseTest = linkAgain.then(oread("C", 8))
    .expect(OpenBothCheck and not(noLinkAgain) and o.copies.get(8).box == "A" and o.dlv == Set((8, "C", "turn")))
  // Fault "handover-only": A stops at its handover (4) and does not get 7.
  run handoverOnlyTest = afterEnd.then(osignin("A")).expect(NoStranded)
  run pageAtChangeCaseTest = pageForB.then(olook("B", 8)).then(osignin("A")).then(ofan).then(opage("B", 8))
    .then(olook("A", 8)).then(ogive("B", 8)).then(oend("B")).then(opage("A", 8)).then(ogive("A", 8))
    .expect(OpenBothCheck and o.openAtChange.contains((8, "B")) and o.dlv == Set((8, "A", "turn"), (8, "B", "turn")))
  run wayCInflightFindingTest = wayCInflight.expect(not(noOlderTarget) and not(noOrphan) and OpenBothCheck
    and NamedSessionRule and o.copies.get(6) == { name: "A", box: "A", dead: true } and o.rec.names.get("C") == Set("B", "A"))
  // Where C closes B's record before B's takeover notes A, the note is refused and no handover of A is written.
  run wayCClosedCaseTest = oinitWay("wayC").then(tStart("B", "A")).then(oend("B")).then(tStart("C", "B"))
    .then(tNote("B", "A").fail())
}
