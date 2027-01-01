// -*- mode: Bluespec; -*-
module way_a_open_both_2_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAOpenBothRuns.* from "./way_a_open_both_runs"

  // A first: A reads 7 from its own mailbox; B, opened after, has nothing of it.
  run aFirstCaseTest = afterEnd.then(osignin("A")).then(oread("A", 7)).then(osignin("B"))
    .expect(OpenBothCheck and NamedSessionRule and o.copies.get(7).box == "A" and o.dlv == Set((7, "A", "turn"))
      and not(canRead(o, "B", 7)))
  // B's library holds 7 but has not given it when A signs in: it drops it, and A acts on 7.
  run libraryDropCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(osignin("A")).then(odrop("B", 7))
    .then(oread("A", 7)).expect(OpenBothCheck and o.dlv == Set((7, "A", "turn")))
  // Fault "later-link-ignored": the later link B to C does not count, A's mailbox stays finished for C, and 8 is left.
  run laterLinkIgnoredTest = linkAgain.expect(NoStranded)
  run olderBStartsCaseTest = olderMsg.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.copies.get(6) == { name: "A", box: "A", dead: true } and not(noOlderB))
  // The same where A confirms 8 before B's page is handed: the page goes by what was judged at the look (not
  // confirmed), so B acts on 8 too, and nothing hides it.
  run pageAtChangeConfirmedCaseTest = pageForB.then(olook("B", 8)).then(osignin("A")).then(ofan).then(olook("A", 8))
    .then(opage("A", 8)).then(ogive("A", 8)).then(orcpt("A", 8)).then(opage("B", 8)).then(ogive("B", 8))
    .expect(OpenBothCheck and o.conf.contains(8) and o.dlv == Set((8, "A", "turn"), (8, "B", "turn")))
  // Then B starts and reads 6, or A does.
  run wayCBStartsCaseTest = wayCInflight.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "B", "turn")))
  // With the replicas' retries: B's takeover of A stops after the note, and its look stays open; C takes B (4); a
  // replica goes through B's look again and writes A to B (5), which leads to B's older handover.
  run wayRetryFindingTest = oinitWay("wayRetry").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A"))
    .then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tRetry("B", "A"))
    .then(tNote("B", "A")).then(tWrite("B", "A")).expect(not(noOlderTarget))
}
