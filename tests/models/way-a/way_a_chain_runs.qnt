
module wayAChainRuns {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a_read_service"

  action chainStart: bool =
    initProfile("readChain").then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsAdoptS1).then(rsMail("r1", "s2a", 3))
      .then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(2)))))
  action chainGoesOn: bool = rsProgramStops("s2a").then(rsProgramStops("s2b")).then(rsAdopt("s2", "s3"))
  def chainGave: bool = RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
    and rs.last.answer.givenAgain[0].session == "s1" and rs.last.answer.givenAgain[0].seq == 2
  run rsChainReachesEndCaseTest =
    chainStart.then(chainGoesOn).expect(rsNames("s3") == Set("s1", "s2")
      and rs.records.get("s3").unfinished == Set("s1", "s2") and rsNames("s2") == Set())

  run rsGiveAgainAlongChainCaseTest =
    chainStart.then(chainGoesOn).then(rsGiveAgainIn("s1", "s3", 5)).then(rsMail("r1", "s3a", 6)).expect(chainGave)

  run rsStretchGoesAlongChainCaseTest =
    chainStart.then(rsGiveAgainIn("s1", "s2", 5)).then(chainGoesOn).then(rsMail("r1", "s3a", 6)).expect(chainGave)
  run rsGiveAgainByReplacedCaseTest =
    chainStart.then(chainGoesOn).expect(rsGiveAgainAnswerIn("s1", "s2", 9) == "replaced"
      and rsGiveAgainAnswerIn("s1", "s3", 9) == "marked")

  run rsOwnWaitsAlongChainCaseTest =
    chainStart.then(chainGoesOn).then(rsMail("r1", "s3a", 5)).expect(RSPredecessorBeforeOwn
      and rs.last.answer.through.keys() == Set("s1", "s2") and rs.last.answer.retryAfterMs > 0)


  action chainPage: bool =
    initProfile("readChain").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(loseCopy(5)).then(rsAdoptS1).then(chainGoesOn).then(rsMail("r1", "s3a", 1))
  run rsPageEndsInFirstMailboxCaseTest =
    chainPage.expect(RSPageCut and RSPageEnds and rs.last.answer.copies.length() == 2 and rs.last.answer.more
      and rs.last.answer.through.keys() == Set("s1", "s2") and rs.last.answer.through.get("s2") == RSZERO
      and rs.last.answer.gaps == Set() and rs.records.get("s2").gaps.size() == 1)
  run rsPageGoesOnFaultControl = chainPage.expect(not(RSPageCut))
  run rsChainOneLinkFaultControl =
    chainStart.then(chainGoesOn).expect(not(rsNames("s3").contains("s1")))
  run rsAdoptForgetsFaultControl =
    chainStart.then(chainGoesOn).expect(not(rsNames("s3").contains("s1")))
}
