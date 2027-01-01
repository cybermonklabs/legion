module publish_order_delivery_test {
  import publish_order_delivery.* from "./publish_order_delivery"

  // A fault can add a step. These take a step only where the model has it.
  action stay = all {
    events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight,
    ids' = ids, standIns' = standIns, settled' = settled, refused' = refused, stream' = stream, kept' = kept,
    failedHandover' = failedHandover, marked' = marked,
  }
  action begins(owner: str, d: str): bool = if (canBegin(owner)) begin(owner, Set(d)) else stay
  action finishes(e: int): bool = if (open.contains(e)) finish(e) else stay
  action sends(e: int, d: str): bool = if (canSend(e, d)) send(e, d) else stay
  action stores(e: int, d: str): bool = if (flight.contains(copy(e, d))) store(e, d) else stay
  action answers(e: int, d: str): bool = if (flight.contains(copy(e, d))) answer(e, d) else stay
  action marks(e: int): bool = if (canMark(e)) mark(e) else stay

  // A second transaction of one owner waits for the first. If both were open, the later sequence could commit and go first.
  run oneOwnerHasOneOpenTransactionTest = init.then(begin("a", Set(TOPIC))).then(begins("a", TOPIC)).then(finishes(2))
    .then(read).then(sends(2, TOPIC)).then(stores(2, TOPIC)).then(answers(2, TOPIC))
    .then(finish(1)).then(read).then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC))
    .expect(directOrder)
    .expect(events.keys() == Set(1) and stream.length() == 1)

  // Two owners take their ids in one order and commit in the other. Each keeps its own sequence.
  run aLowerIDOfAnotherOwnerCommitsLaterTest = init.then(begin("a", Set(TOPIC))).then(commit("b", Set(TOPIC))).then(read)
    .expect(not(canSend(1, TOPIC)))
    .then(send(2, TOPIC)).then(store(2, TOPIC)).then(answer(2, TOPIC)).then(mark(2))
    .then(finish(1)).then(commit("a", Set(TOPIC))).then(read)
    .expect(canSend(1, TOPIC) and not(canSend(3, TOPIC)))
    .then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC))
    .then(send(3, TOPIC)).then(store(3, TOPIC)).then(answer(3, TOPIC))
    .expect(stream.foldl([], (entries, m) => entries.append(m.id.event)) == [114, 107, 121] and inOrder and once)

  run aRollbackLeavesAGapInTheIDsAloneTest = init.then(begin("a", Set(TOPIC))).then(rollBack(1)).then(commit("a", Set(TOPIC)))
    .expect(events.keys() == Set(2) and events.get(2) == { id: 114, owner: "a", seq: 1 } and owed == Set(copy(2, TOPIC)))

  run anotherOwnerProgressesWhileTheFirstWaitsTest = init
    .then(commit("a", Set(TOPIC))).then(commit("b", Set(TOPIC))).then(commit("a", Set(TOPIC)))
    .expect(events.get(1) == { id: 107, owner: "a", seq: 1 } and events.get(2) == { id: 114, owner: "b", seq: 1 } and events.get(3) == { id: 121, owner: "a", seq: 2 })
    .then(read).then(send(1, TOPIC)).then(send(2, TOPIC)).then(store(2, TOPIC)).then(answer(2, TOPIC))
    .expect(not(canSend(3, TOPIC)) and stream.length() == 1 and stream[0].copy == { event: 2, to: TOPIC })
    .then(store(1, TOPIC)).then(answer(1, TOPIC)).then(send(3, TOPIC)).then(store(3, TOPIC)).then(answer(3, TOPIC))
    .expect(once and inOrder and settled == Set({ event: 1, to: TOPIC }, { event: 2, to: TOPIC }, { event: 3, to: TOPIC }))

  run aLegacyForwardRetryKeepsItsIDTest = init.then(commit("a", Set(ROLE))).then(read)
    .then(send(1, ROLE)).then(store(1, ROLE)).then(noAnswer(1, ROLE))
    .then(send(1, ROLE)).then(store(1, ROLE)).then(answer(1, ROLE))
    .expect(stream.length() == 1 and once and inOrder)

  run aRefusalStoresOnlyItsStandInTest = init.then(commit("a", Set(SESSION))).then(read)
    .then(send(1, SESSION)).then(refuse(1, SESSION)).then(store(1, SESSION)).then(answer(1, SESSION))
    .expect(stream.length() == 1 and stream[0].standIn and once)

  // The stand-in is refused too. The refusal is recorded, the event is marked, and nothing sends the copy again.
  run aSecondRefusalIsFinalTest = init.then(commit("a", Set(SESSION))).then(read)
    .then(send(1, SESSION)).then(refuse(1, SESSION)).then(refuse(1, SESSION))
    .then(read).then(sends(1, SESSION)).then(stores(1, SESSION))
    .expect(refusedIsFinal)
    .then(mark(1))
    .expect(stream == [] and refused == Set(copy(1, SESSION)) and marked == Set(1) and settledWhole)

  // The topic has the event, and its wake is on the way.
  run anEventIsMarkedAfterItsLastAnswerTest = init.then(commit("a", Set(TOPIC))).then(readWakes(Set(1)))
    .then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC)).then(send(1, WAKE)).then(marks(1))
    .expect(settledWhole)
    .expect(marked == Set())
    .then(store(1, WAKE)).then(answer(1, WAKE)).then(mark(1))
    .expect(marked == Set(1) and settledWhole and once)

  // The stream has the wake, and the outbox has not heard so.
  run aStoredCopyIsNotYetAnsweredTest = init.then(commit("a", Set(TOPIC))).then(readWakes(Set(1)))
    .then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC)).then(send(1, WAKE)).then(store(1, WAKE)).then(marks(1))
    .expect(settledWhole)
    .expect(marked == Set())
    .then(answer(1, WAKE)).then(mark(1))
    .expect(marked == Set(1) and settledWhole and once)

  run anHTTPAnswerLostAfterAcceptanceUsesOneKeyTest = init.then(commit("a", Set(HTTP))).then(read)
    .then(send(1, HTTP)).then(store(1, HTTP)).then(noAnswer(1, HTTP))
    .then(send(1, HTTP)).then(store(1, HTTP)).then(answer(1, HTTP))
    .expect(stream.length() == 1 and once and inOrder)

  run aFailedKeptHandoverLeavesAnOpenOrderFailureTest = init
    .then(commit("a", Set(KEPT))).then(commit("a", Set(ROLE))).then(read)
    .then(send(1, KEPT)).then(store(1, KEPT)).then(answer(1, KEPT))
    .then(handoverFailed(1)).then(send(2, ROLE)).then(store(2, ROLE)).then(answer(2, ROLE))
    .then(drain(1))
    .expect(once and not(inOrder))

  run rolesAndDirectSessionsKeepDifferentDestinationsTest = init
    .then(commit("a", Set(SESSION, SERVICE_A, SERVICE_B))).then(read)
    .then(send(1, SESSION)).then(store(1, SESSION)).then(answer(1, SESSION))
    .then(send(1, SERVICE_A)).then(store(1, SERVICE_A)).then(answer(1, SERVICE_A))
    .then(send(1, SERVICE_B)).then(store(1, SERVICE_B)).then(answer(1, SERVICE_B))
    .expect(stream.length() == 3 and once and inOrder and SERVICE_A != SERVICE_B and SERVICE_A != SESSION)

  run anEarlierTopicHoldsEveryLaterKeyTest = init
    .then(commit("a", Set(TOPIC))).then(commit("a", DESTS.exclude(Set(TOPIC)))).then(read)
    .expect(DESTS.forall(d => not(canSend(2, d))))
    .then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC))
    .expect(DESTS.exclude(Set(TOPIC)).forall(d => canSend(2, d)))

  run aRefusedSendHoldsTheLaterCopyUntilItsStandInSettlesTest = init
    .then(commit("a", Set(SESSION))).then(commit("a", Set(SESSION))).then(read)
    .then(send(1, SESSION)).then(refuse(1, SESSION))
    .expect(not(canSend(2, SESSION)))
    .then(store(1, SESSION))
    .expect(not(canSend(2, SESSION)))
    .then(answer(1, SESSION)).then(send(2, SESSION)).then(store(2, SESSION)).then(answer(2, SESSION))
    .expect(once and inOrder)

  // One session holds the role, and a later event goes to it directly and as a mention.
  run aKnownHolderSharesTheSessionAndIntentKeyTest = init
    .then(commit("a", Set(ROLE))).then(commit("a", Set(SESSION, HTTP))).then(read)
    .then(send(1, ROLE)).then(sends(2, SESSION)).then(stores(2, SESSION)).then(store(1, ROLE)).then(answer(1, ROLE))
    .expect(directOrder)
    .expect(stream.length() == 1 and canSend(2, SESSION) and canSend(2, HTTP))

  run aSuccessfulHandoverPrecedesTheLaterForwardTest = init
    .then(commit("a", Set(KEPT))).then(commit("a", Set(ROLE))).then(read)
    .then(send(1, KEPT)).then(store(1, KEPT)).then(handover(1)).then(answer(1, KEPT))
    .then(send(2, ROLE)).then(store(2, ROLE)).then(answer(2, ROLE)).then(drain(1))
    .expect(stream.length() == 2 and once and inOrder)

  run anotherMessageIDDuplicatesTheSameCopyTest = init.then(commit("a", Set(SESSION))).then(read)
    .then(send(1, SESSION)).then(store(1, SESSION)).then(noAnswer(1, SESSION))
    .then(sendWithID(1, SESSION, { event: 107, to: SESSION, retry: 1 })).then(store(1, SESSION))
    .expect(stream.length() == 2 and not(once))

  run aLiveWakeIsOwedAtThePassReadTest = init.then(commit("a", Set(TOPIC))).then(commit("a", Set(TOPIC)))
    .expect(not(owed.contains(copy(1, WAKE))))
    .then(readWakes(Set(1, 2)))
    .expect(owed.contains(copy(1, WAKE)) and owed.contains(copy(2, WAKE)) and not(canSend(2, WAKE)))
    .then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC))
    .then(send(1, WAKE)).then(store(1, WAKE)).then(answer(1, WAKE))
    .expect(canSend(2, WAKE) and sessionInOrder)
}
