// -*- mode: Bluespec; -*-
/// Scripted runs of lists.qnt. O is in every list, T came with the move, X is followed later.
/// W1 to W15 are the cases of INFRA-9025's inputs. README.md names the run that catches each
/// planted fault. Nothing here is chosen at random, so each run is one trace.
module lists_test {
  import lists(ONE = 4, TWO = 2).* from "./lists"

  pure val O = Set("O")
  pure val OT = Set("O", "T")
  pure val OX = Set("O", "X")
  pure val OTX = Set("O", "T", "X")

  // One program with this list, or two. The move brings O and T.
  action one(a: Set[str]): bool = setup(Map("A" -> a), OT)
  action two(a: Set[str], b: Set[str]): bool = setup(Map("A" -> a, "B" -> b), OT)

  action registers(p: str): bool = register(p, false)
  action begins(p: str): bool = start(p).then(registers(p))
  // The registration commits, and the program stops before the answer.
  action beginsAndStops(p: str): bool = start(p).then(register(p, true))
  action sendsFollows(p: str): bool = change(p, true, false)
  action sendsUnfollows(p: str): bool = change(p, false, false)

  def holds(topics: Set[str]): bool = ctx.state == "registered" and ctx.follows == topics and safety
  // Catch-up follows these topics, and program p knows it, has them in its list and is done.
  def ends(p: str, topics: Set[str]): bool = and {
    holds(topics), programs.get(p) == { runs: true, up: true, has: topics, current: true },
    hosts.get(p).list == topics, hosts.get(p).dropped == Set(),
  }

  // ---- one program ----

  /// W1. The list lacks T. The first registration activates the move. Then a restart.
  run w1RestartTest = one(O).then(begins("A")).expect(ends("A", OT))
    .then(stop("A")).then(start("A")).expect(ends("A", OT))

  /// W2. The program stops before the answer of that registration.
  run w2StopBeforeTheAnswerTest = one(O).then(beginsAndStops("A")).then(start("A")).expect(ends("A", OT))

  /// W3. The context is retired while the program runs.
  run w3RetiredWhileItRunsTest = one(O).then(begins("A")).then(retire).then(read("A")).then(registers("A"))
    .expect(ends("A", OT))

  /// W4. The context is retired after a stop, also after a stop before the answer.
  run w4RetiredAfterAStopTest = one(O).then(begins("A")).then(stop("A")).then(retire).then(begins("A"))
    .expect(ends("A", OT))
  run w4RetiredAfterAStopBeforeTheAnswerTest = one(O).then(beginsAndStops("A")).then(retire)
    .then(begins("A")).expect(ends("A", OT))

  /// W11. The access changes after the activation, also after a stop before its answer.
  run w11ChangeOfAccessTest = one(O).then(begins("A")).then(changeAccess).then(read("A"))
    .then(registers("A")).expect(ends("A", OT))
  run w11ChangeOfAccessBeforeTheAnswerTest = one(O).then(beginsAndStops("A")).then(changeAccess)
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
    .then(retire).then(begins("A")).expect(ends("A", O))

  /// T ends on the native path, then the context is retired. T must not come back.
  run retiredAfterAnUnfollowTest = one(O).then(begins("A")).then(unfollow("A", "T"))
    .then(sendsUnfollows("A")).then(stop("A")).then(retire).then(begins("A")).expect(ends("A", O))

  /// T ends on the native path, then the access changes. The new context's read must not give T again.
  run aDropBeforeAChangeOfAccessTest = one(O).then(begins("A")).then(unfollow("A", "T"))
    .then(sendsUnfollows("A")).then(changeAccess).then(read("A")).then(registers("A")).expect(ends("A", O))

  /// Native, back, T ends on the old path, native again. The retired head still holds T.
  run nativeBackUnfollowNativeTest = one(O).then(begins("A")).then(moveBack).then(unfollow("A", "T"))
    .then(moveAgain).then(begins("A")).expect(ends("A", O))

  /// The session lost the project of T, which the retired head holds and the list lacks. No rule of
  /// catch-up asks for the project of a topic, so the registration commits.
  run aLostProjectTest = one(O).then(beginsAndStops("A")).then(retire).then(start("A"))
    .then(registers("A")).expect(ends("A", OT))

  /// A lost head gives nothing to join. The host reports it, and T, which only it held, ends.
  run aLostHeadTest = one(O).then(beginsAndStops("A")).then(loseHead(true)).then(begins("A"))
    .expect(ends("A", O) and not(due.contains("T")))
  run aLostHeadAfterAnUnfollowTest = one(O).then(begins("A")).then(unfollow("A", "T"))
    .then(sendsUnfollows("A")).then(loseHead(true)).then(read("A")).then(registers("A")).expect(ends("A", O))

  /// The host loses its store, the list and the dropped topics together. No topic is lost.
  run aLostStoreTest = one(O).then(begins("A")).then(follow("A", "X")).then(sendsFollows("A"))
    .then(stop("A")).then(loseStore("A")).then(start("A")).expect(ends("A", OTX))

  /// The limit. X stood only in the first context and in the store that the host lost, and then the
  /// access changes. The new context cannot know X, so it ends without a word.
  run aLostStoreAndAChangeOfAccessTest = one(O).then(begins("A")).then(follow("A", "X"))
    .then(sendsFollows("A")).then(stop("A")).then(loseStore("A")).then(changeAccess).then(begins("A"))
    .expect(ends("A", OT))

  /// The limit of an open move. T ends, and then a restore loses the latch before the move tool has
  /// ended the move. The next registration activates the move again, and T is back for good.
  run aSecondActivationBringsADroppedTopicBackTest = one(O).then(begins("A")).then(unfollow("A", "T"))
    .then(sendsUnfollows("A")).then(loseHead(false)).then(read("A")).then(registers("A")).expect(ends("A", OT))

  // ---- two programs of one session ----

  /// W5. Both start at once. A commits first, so B is refused and reads.
  run w5TwoStartsAtOnceTest = two(O, O).then(start("A")).then(start("B")).then(registers("A"))
    .then(read("B")).expect(ends("B", OT))

  /// W6. The lists differ: only B's holds T, and the move did not bring it.
  run w6TheListsDifferTest = setup(Map("A" -> O, "B" -> OT), O).then(begins("B")).then(sendsFollows("B"))
    .then(start("A")).expect(ends("A", OT))

  /// W7. The head is lost while the move is open, and both programs report it.
  run w7LostWhileTheMoveIsOpenTest = two(O, OX).then(begins("A")).then(start("B")).then(loseHead(false))
    .then(read("A")).then(read("B")).then(registers("A")).then(read("B")).then(sendsFollows("B"))
    .expect(ends("B", OTX))

  /// W8. B follows X while A starts. A's start registers nothing, so it cannot replace B's list.
  run w8AFollowOfTheOtherProgramTest = two(O, O).then(begins("B")).then(start("A"))
    .then(follow("B", "X")).then(sendsFollows("B")).then(read("A")).expect(ends("A", OTX))

  /// W9. A finds its context retired, and B registers first.
  run w9TheOtherProgramRegistersFirstTest = two(O, OX).then(begins("A")).then(retire).then(read("A"))
    .then(begins("B")).then(read("A")).expect(ends("A", OTX))

  /// W10. B's list was in force, the context is retired, and A starts.
  run w10TheOtherProgramsRetiredListTest = two(O, OX).then(begins("B")).then(sendsFollows("B"))
    .then(stop("B")).then(retire).then(begins("A")).expect(ends("A", OTX))

  /// W13. Catch-up's store is restored after the move ended, and the latch is gone.
  run w13ARestoreAfterTheMoveTest = two(OT, O).then(begins("A")).then(endMove).then(loseHead(false))
    .then(read("A")).then(registers("A")).then(start("B")).expect(ends("B", OT))

  /// The limit with two programs. B registers the new context before it read that A follows X. X
  /// is not followed there until A reads that context.
  run aChangeOfAccessWithTwoProgramsTest = two(O, O).then(begins("A")).then(start("B"))
    .then(follow("A", "X")).then(sendsFollows("A")).then(changeAccess)
    .then(read("B")).then(registers("B")).expect(holds(OT))
    .then(read("A")).then(sendsFollows("A")).expect(ends("A", OTX))
}
