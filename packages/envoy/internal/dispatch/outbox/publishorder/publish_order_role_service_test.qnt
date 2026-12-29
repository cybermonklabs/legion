module publish_order_role_service_test {
  import publish_order_role_service.* from "./publish_order_role_service"

  pure val roleA: Dest = { project: "pA", role: "reviewer" }
  pure val roleB: Dest = { project: "pB", role: "reviewer" }

  run maybeStoredRetryReusesMessageIDTest = init.then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA }))
    .then(replyRetrySameID({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }, true))
    .then(send({ event: 1, dest: roleA }))
    .then(replyStoredOrDelivered({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .expect(log.length() == 1 and once and laneOrder)

  run retryableRefusalAllocatesFreshIDTest = init.then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA }))
    .then(replyRetryNewID({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .then(send({ event: 1, dest: roleA }))
    .then(replyStoredOrDelivered({ copy: { event: 1, dest: roleA }, msgId: 2, standIn: false }))
    .expect(log.length() == 1 and log[0].msgId == 2 and once and laneOrder)

  run tooLargeRetriesOnceWithoutPayloadTest = init.then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA }))
    .then(replyTooLarge({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .then(send({ event: 1, dest: roleA }))
    .then(replyStoredOrDelivered({ copy: { event: 1, dest: roleA }, msgId: 2, standIn: true }))
    .expect(log.length() == 1 and log[0].standIn and once)

  run distinctProjectRolesKeepIndependentLanesTest = init
    .then(commit("o1", roleA)).then(commit("o1", roleB))
    .then(send({ event: 2, dest: roleB }))
    .then(replyStoredOrDelivered({ copy: { event: 2, dest: roleB }, msgId: 1, standIn: false }))
    .then(send({ event: 1, dest: roleA }))
    .then(replyStoredOrDelivered({ copy: { event: 1, dest: roleA }, msgId: 2, standIn: false }))
    .expect(log.length() == 2 and once and laneOrder and roleA != roleB)

  run storedThenRefusedWithAnotherIDBreaksOnceTest = init.then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA }))
    .then(store({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .then(replyRetryNewID({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .then(send({ event: 1, dest: roleA }))
    .then(replyStoredOrDelivered({ copy: { event: 1, dest: roleA }, msgId: 2, standIn: false }))
    .expect(log.length() == 2 and not(once) and not(laneOrder))

  run storedThenTooLargeWithAnotherIDBreaksOnceTest = init.then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA }))
    .then(store({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .then(replyTooLarge({ copy: { event: 1, dest: roleA }, msgId: 1, standIn: false }))
    .then(send({ event: 1, dest: roleA }))
    .then(replyStoredOrDelivered({ copy: { event: 1, dest: roleA }, msgId: 2, standIn: true }))
    .expect(log.length() == 2 and not(once) and not(laneOrder))
}
