module publish_order_delivery_test {
  import publish_order_delivery.* from "./publish_order_delivery"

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

  run aSecondRefusalEndsWithoutStorageTest = init.then(commit("a", Set(SESSION))).then(read)
    .then(send(1, SESSION)).then(refuse(1, SESSION)).then(refuse(1, SESSION))
    .expect(stream == [] and refused == Set({ event: 1, to: SESSION }) and settled == refused)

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
    .then(commit("a", Set(TOPIC))).then(commit("a", Set(SESSION, ROLE, HTTP))).then(read)
    .expect(not(canSend(2, SESSION)) and not(canSend(2, ROLE)) and not(canSend(2, HTTP)))
    .then(send(1, TOPIC)).then(store(1, TOPIC)).then(answer(1, TOPIC))
    .expect(canSend(2, SESSION) and canSend(2, ROLE) and canSend(2, HTTP))

  run aRefusedSendHoldsTheLaterCopyUntilItsStandInSettlesTest = init
    .then(commit("a", Set(SESSION))).then(commit("a", Set(SESSION))).then(read)
    .then(send(1, SESSION)).then(refuse(1, SESSION))
    .expect(not(canSend(2, SESSION)))
    .then(store(1, SESSION))
    .expect(not(canSend(2, SESSION)))
    .then(answer(1, SESSION)).then(send(2, SESSION)).then(store(2, SESSION)).then(answer(2, SESSION))
    .expect(once and inOrder)

  run aKnownHolderSharesTheSessionAndIntentKeyTest = init
    .then(commit("a", Set(ROLE))).then(commit("a", Set(SESSION, HTTP))).then(read)
    .then(send(1, ROLE))
    .expect(not(canSend(2, SESSION)) and not(canSend(2, HTTP)))
    .then(store(1, ROLE)).then(answer(1, ROLE))
    .expect(canSend(2, SESSION) and canSend(2, HTTP))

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
