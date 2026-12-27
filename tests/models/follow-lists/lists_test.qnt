// -*- mode: Bluespec; -*-
/// Scripted runs of lists.qnt. O is in every list, T came with the move, X is followed later.
/// W1 to W15 are the cases of INFRA-9025's inputs. README.md names the run that catches each
/// planted fault. Nothing here is chosen at random, so each run is one trace.
module lists_test {
  import lists(ONE = 4, TWO = 3).* from "./lists"

  pure val O = Set("O")
  pure val OT = Set("O", "T")
  pure val OX = Set("O", "X")
  pure val OTX = Set("O", "T", "X")

  // One program with this list, or two. The move brings O and T.
  action one(a: Set[str]): bool = setup(Map("A" -> a), OT)
  action two(a: Set[str], b: Set[str]): bool = setup(Map("A" -> a, "B" -> b), OT)

  action reads(p: str): bool = read(p, access)
  action registers(p: str): bool = register(p, false)
  action begins(p: str): bool = start(p).then(registers(p))
  // The registration commits, and the program stops before the answer.
  action beginsAndStops(p: str): bool = start(p).then(register(p, true))
  action sendsFollows(p: str): bool = change(p, true, false)
  action sendsUnfollows(p: str): bool = change(p, false, false)
  // T ends, and that commits.
  action endsT(p: str): bool = unfollow(p, "T").then(sendsUnfollows(p))
  action followsX(p: str): bool = follow(p, "X").then(sendsFollows(p))
  // The program goes over to the context that the access gives now.
  action goesOver(p: str): bool = reads(p).then(registers(p)).then(retiresOld(p))

  def holds(topics: Set[str]): bool =
    heads.get(access) == { state: "registered", follows: topics } and safety
  // Catch-up follows these topics, and program p knows it, has them in its list and is done.
  def ends(p: str, topics: Set[str]): bool = and {
    holds(topics), programs.get(p) == { runs: true, up: true, has: topics, current: true, at: access },
    hosts.get(p).list == topics, hosts.get(p).dropped == Set(),
  }

  // ---- one program ----

  /// W1. The list lacks T. The first registration activates the move. Then a restart.
  run w1RestartTest = one(O).then(begins("A")).expect(ends("A", OT))
    .then(stop("A")).then(start("A")).expect(ends("A", OT))

  /// W2. The program stops before the answer of that registration.
  run w2StopBeforeTheAnswerTest = one(O).then(beginsAndStops("A")).then(start("A")).expect(ends("A", OT))

  /// W3. The context is retired while the program runs.
  run w3RetiredWhileItRunsTest = one(O).then(begins("A")).then(retire("c1")).then(reads("A")).then(registers("A"))
    .expect(ends("A", OT))

  /// W4. The context is retired after a stop, also after a stop before the answer.
  run w4RetiredAfterAStopTest = one(O).then(begins("A")).then(stop("A")).then(retire("c1")).then(begins("A"))
    .expect(ends("A", OT))
  run w4RetiredAfterAStopBeforeTheAnswerTest = one(O).then(beginsAndStops("A")).then(retire("c1"))
    .then(begins("A")).expect(ends("A", OT))

  /// W12. T is dropped before the first native start. The activation brings it for a moment.
  run w12DroppedBeforeTheStartTest = one(OT).then(unfollow("A", "T")).then(begins("A"))
    .expect(holds(OT)).then(sendsUnfollows("A")).expect(ends("A", O))

  /// T is dropped, and the program stops before it registers.
  run aDropAndAStopBeforeTheFirstRegistrationTest = one(OT).then(start("A")).then(unfollow("A", "T"))
    .then(stop("A")).then(begins("A")).then(sendsUnfollows("A")).expect(ends("A", O))

  /// W15. X is followed after the move tool read the row, and before the first native start.
  run w15FollowedBeforeTheStartTest = one(O).then(follow("A", "X")).then(begins("A"))
    .expect(holds(OT) and not(settled)).then(sendsFollows("A")).expect(ends("A", OTX))

  /// The program stops after a call, before it sends the change.
  run aFollowBeforeAStopTest = one(O).then(begins("A")).then(follow("A", "X")).then(stop("A"))
    .then(start("A")).expect(not(settled)).then(sendsFollows("A")).expect(ends("A", OTX))
  run anUnfollowBeforeAStopTest = one(O).then(begins("A")).then(unfollow("A", "T")).then(stop("A"))
    .then(start("A")).expect(not(settled)).then(sendsUnfollows("A")).expect(ends("A", O))

  /// T is dropped, and the context is retired before the unfollow went out.
  run aDropBeforeARetirementTest = one(O).then(begins("A")).then(unfollow("A", "T")).then(stop("A"))
    .then(retire("c1")).then(begins("A")).expect(ends("A", O))

  /// T ends on the native path, then the context is retired. T must not come back.
  run retiredAfterAnUnfollowTest = one(O).then(begins("A")).then(endsT("A")).then(stop("A"))
    .then(retire("c1")).then(begins("A")).expect(ends("A", O))

  /// Native, back, T ends on the old path, native again. The retired head still holds T.
  run nativeBackUnfollowNativeTest = one(O).then(begins("A")).then(moveBack).then(unfollow("A", "T"))
    .then(moveAgain).then(begins("A")).expect(ends("A", O))

  /// The session lost the project of T, which the retired head holds and the list lacks. No rule of
  /// catch-up asks for the project of a topic, so the registration commits.
  run aLostProjectTest = one(O).then(beginsAndStops("A")).then(retire("c1")).then(start("A"))
    .then(registers("A")).expect(ends("A", OT))

  /// A lost head gives nothing to join. The host reports it, and T, which only it held, ends.
  run aLostHeadTest = one(O).then(beginsAndStops("A")).then(loseHeads(true)).then(begins("A"))
    .expect(ends("A", O) and not(due.contains("T")))
  run aLostHeadAfterAnUnfollowTest = one(O).then(begins("A")).then(endsT("A")).then(loseHeads(true))
    .then(reads("A")).then(registers("A")).expect(ends("A", O))

  // ---- a change of access ----

  /// W11. The access changes after the activation, also after a stop before its answer.
  run w11ChangeOfAccessTest = one(O).then(begins("A")).then(changeAccess).then(goesOver("A"))
    .expect(ends("A", OT) and heads.get("c1").state == "retired")
  run w11ChangeOfAccessBeforeTheAnswerTest = one(O).then(beginsAndStops("A")).then(changeAccess)
    .then(begins("A")).expect(ends("A", OT))

  /// T is dropped, and the access changes before the unfollow went out.
  run aDropBeforeAChangeOfAccessTest = one(O).then(begins("A")).then(unfollow("A", "T"))
    .then(changeAccess).then(goesOver("A")).expect(ends("A", O))

  /// T ends in the second context, and the access goes back. The retired first context still holds T.
  run aReturnToARetiredContextTest = one(O).then(begins("A")).then(changeAccess).then(goesOver("A"))
    .then(endsT("A")).then(changeAccess).then(goesOver("A")).expect(ends("A", O))
  /// The same, with a stop between the read and the registration.
  run aReturnWithAStopTest = one(O).then(begins("A")).then(changeAccess).then(goesOver("A"))
    .then(endsT("A")).then(changeAccess).then(reads("A")).then(stop("A")).then(begins("A")).expect(ends("A", O))
  /// The limit of a return. The first context is not retired yet, so it stands, and T is back.
  run aReturnBeforeTheRetirementTest = one(O).then(begins("A")).then(changeAccess).then(reads("A"))
    .then(registers("A")).then(endsT("A")).then(changeAccess).then(reads("A")).expect(ends("A", OT))

  // ---- a restore while the move is open: the same move is activated again ----

  /// T ended. The host took this move in before, so its list decides, and T is gone.
  run aSecondActivationTest = one(O).then(begins("A")).then(endsT("A")).then(loseHeads(false))
    .then(reads("A")).then(registers("A")).expect(holds(OT)).then(sendsUnfollows("A")).expect(ends("A", O))
  /// The limit: a stop before the answer of the second activation. T is back.
  run aStopBeforeTheSecondAnswerTest = one(O).then(begins("A")).then(endsT("A")).then(loseHeads(false))
    .then(reads("A")).then(register("A", true)).then(start("A")).expect(ends("A", OT))
  /// The other program activates it, and it took the move in before.
  run aSecondActivationByTheOtherProgramTest = two(O, O).then(begins("A")).then(endsT("A")).then(start("B"))
    .then(loseHeads(false)).then(reads("B")).then(registers("B")).then(sendsUnfollows("B"))
    .then(reads("A")).expect(ends("A", O) and ends("B", O))
  /// The other program activates it, and it never took the move in. T is back in both lists.
  run aSecondActivationByANewProgramTest = two(O, O).then(begins("A")).then(endsT("A"))
    .then(loseHeads(false)).then(begins("B")).then(reads("A")).expect(ends("A", OT))
  /// T ended, and was followed again after the copy. The older list decides, and T ends. The lost
  /// head was reported.
  run aSecondActivationWithAnOlderStoreTest = one(O).then(begins("A")).then(endsT("A")).then(copyStore("A"))
    .then(follow("A", "T")).then(sendsFollows("A")).then(loseHeads(false)).then(storeOld("A"))
    .then(begins("A")).then(sendsUnfollows("A")).expect(ends("A", O) and not(due.contains("T")))

  // ---- the store of the host ----

  /// The store is lost. Nothing goes out for this session any more, and the agent was told.
  run aLostStoreTest = one(O).then(begins("A")).then(storeLost("A"))
    .expect(ids == Set() and due == Set() and safety)
  /// The store of one program is lost, and then the access changes. The other one takes X over.
  run aLostStoreOfOneProgramTest = two(O, O).then(begins("A")).then(followsX("A")).then(storeLost("A"))
    .then(changeAccess).then(begins("B")).expect(ends("B", OTX))

  /// An older store lacks X, which the head holds: the start brings X back.
  run anOlderStoreTest = one(O).then(begins("A")).then(copyStore("A")).then(followsX("A"))
    .then(storeOld("A")).then(start("A")).expect(ends("A", OTX))
  /// The access changes as well. The library reads the old context first, so X is kept.
  run anOlderStoreAndAChangeOfAccessTest = one(O).then(begins("A")).then(copyStore("A")).then(followsX("A"))
    .then(storeOld("A")).then(changeAccess).then(begins("A")).expect(ends("A", OTX))
  /// T ended since the copy. It comes back, which a person accepted.
  run anOlderStoreBringsATopicBackTest = one(O).then(begins("A")).then(copyStore("A")).then(endsT("A"))
    .then(storeOld("A")).then(start("A")).then(sendsFollows("A")).expect(ends("A", OT))
  /// The older store is put back on the old path, and X is in its row alone. The second move is not
  /// the one that the host took in, so X is kept.
  run anOlderStoreBeforeASecondMoveTest = one(O).then(begins("A")).then(moveBack).then(copyStore("A"))
    .then(follow("A", "X")).then(storeOld("A")).then(moveAgain).then(begins("A")).expect(ends("A", OTX))
  /// The limit of a pending unfollow. The older store still has to end T, which the session followed
  /// again since. T ends, and nobody is told.
  run anOlderStoreWithAPendingUnfollowTest = one(O).then(begins("A")).then(unfollow("A", "T"))
    .then(copyStore("A")).then(sendsUnfollows("A")).then(follow("A", "T")).then(sendsFollows("A"))
    .then(storeOld("A")).expect(heads.get("c1").follows == OT).then(start("A")).then(sendsUnfollows("A"))
    .expect(ends("A", O))
  /// The limit of the record. The older store names c1, X was followed in c2, and the access goes
  /// back to c1. Nobody reads c2, so X ends, and nobody is told.
  run anOlderStoreNamesAnotherContextTest = one(O).then(begins("A")).then(copyStore("A"))
    .then(changeAccess).then(goesOver("A")).then(followsX("A")).then(storeOld("A")).then(changeAccess)
    .then(begins("A")).expect(ends("A", OT) and heads.get("c2").follows == OTX)

  // ---- two programs of one session ----

  /// W5. Both start at once. A commits first, so B is refused and reads.
  run w5TwoStartsAtOnceTest = two(O, O).then(start("A")).then(start("B")).then(registers("A"))
    .then(reads("B")).expect(ends("B", OT))

  /// W6. The lists differ: only B's holds T, and the move did not bring it.
  run w6TheListsDifferTest = setup(Map("A" -> O, "B" -> OT), O).then(begins("B")).then(sendsFollows("B"))
    .then(start("A")).expect(ends("A", OT))

  /// W7. The head is lost while the move is open, and both programs report it.
  run w7LostWhileTheMoveIsOpenTest = two(O, OX).then(begins("A")).then(start("B")).then(loseHeads(false))
    .then(reads("A")).then(reads("B")).then(registers("A")).then(reads("B")).then(sendsFollows("B"))
    .expect(ends("B", OTX))

  /// W8. B follows X while A starts. A's start registers nothing, so it cannot replace B's list.
  run w8AFollowOfTheOtherProgramTest = two(O, O).then(begins("B")).then(start("A"))
    .then(followsX("B")).then(reads("A")).expect(ends("A", OTX))

  /// W9. A finds its context retired, and B registers first.
  run w9TheOtherProgramRegistersFirstTest = two(O, OX).then(begins("A")).then(retire("c1")).then(reads("A"))
    .then(begins("B")).then(reads("A")).expect(ends("A", OTX))

  /// W10. B's list was in force, the context is retired, and A starts.
  run w10TheOtherProgramsRetiredListTest = two(O, OX).then(begins("B")).then(sendsFollows("B"))
    .then(stop("B")).then(retire("c1")).then(begins("A")).expect(ends("A", OTX))

  /// W13. Catch-up's store is restored after the move ended, and the latch is gone.
  run w13ARestoreAfterTheMoveTest = two(OT, O).then(begins("A")).then(endMove).then(loseHeads(false))
    .then(reads("A")).then(registers("A")).then(start("B")).expect(ends("B", OT))

  /// Only A follows X, and B goes over first. B takes X over from the old context.
  run theFirstProgramTakesOverAllTest = two(O, O).then(begins("A")).then(start("B")).then(followsX("A"))
    .then(changeAccess).then(goesOver("B")).expect(ends("B", OTX))
  /// The limit: B's follow of X commits in the old context after A has read it. The old context takes
  /// the mail of X until A retires it. From then on none does, until B reads the new one.
  run aFollowWhileTheAccessChangesTest = two(O, OX).then(begins("B")).then(changeAccess).then(start("A"))
    .then(sendsFollows("B")).then(registers("A"))
    .expect(holds(OT) and heads.get("c1") == { state: "registered", follows: OTX })
    .then(retiresOld("A"))
    .expect(holds(OT) and heads.get("c1") == { state: "retired", follows: OTX } and not(settled))
    .then(reads("B")).then(sendsFollows("B")).expect(ends("B", OTX))
}
