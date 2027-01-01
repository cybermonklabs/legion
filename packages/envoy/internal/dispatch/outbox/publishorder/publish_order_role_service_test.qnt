module publish_order_role_service_test {
  import publish_order_role_service.* from "./publish_order_role_service"

  pure val roleA: Dest = { project: "pA", role: "reviewer" }
  pure val roleB: Dest = { project: "pB", role: "reviewer" }

  // A fault can give a try another id. These answer the one try that is out.
  action stored = { nondet a = inFlight.oneOf() store(a) }
  action taken = { nondet a = inFlight.oneOf() replyTaken(a) }
  action again = { nondet a = inFlight.oneOf() replyAgain(a) }
  action tooLarge = { nondet a = inFlight.oneOf() replyTooLarge(a) }

  // The service stored the first try, and its answer was lost.
  run everyTryHasOneIDTest = init.then(commit("o1", roleA)).then(send({ event: 1, dest: roleA }))
    .then(stored).then(again)
    .then(send({ event: 1, dest: roleA })).then(stored).then(taken)
    .expect(once)
    .expect(log.length() == 1 and laneOrder and settledStored)

  // The copy without its payload has the id of the copy that was too large.
  run aStandInKeepsTheIDTest = init.then(commit("o1", roleA)).then(send({ event: 1, dest: roleA }))
    .then(tooLarge).then(send({ event: 1, dest: roleA }))
    .then(stored).then(taken)
    .expect(log == [{ copy: { event: 1, dest: roleA }, id: { event: 107, dest: roleA, retry: 0 }, standIn: true }] and once)

  run aSecondRefusalForItsSizeEndsTheCopyTest = init.then(commit("o1", roleA)).then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA })).then(tooLarge)
    .expect(not(canSend({ event: 2, dest: roleA })))
    .then(send({ event: 1, dest: roleA })).then(tooLarge)
    .expect(ended == Set({ event: 1, dest: roleA }) and log == [])
    .then(send({ event: 2, dest: roleA })).then(stored).then(taken)
    .expect(once and laneOrder and settledStored)

  // A copy that waits for a running controller holds the owner's later copy for that role.
  run aWaitingCopyHoldsTheNextTest = init.then(commit("o1", roleA)).then(commit("o1", roleA))
    .then(send({ event: 1, dest: roleA })).then(again)
    .expect(canSend({ event: 1, dest: roleA }) and not(canSend({ event: 2, dest: roleA })))

  run eachProjectsRoleHasItsOwnLaneTest = init.then(commit("o1", roleA)).then(commit("o1", roleB))
    .then(send({ event: 2, dest: roleB })).then(stored).then(taken)
    .then(send({ event: 1, dest: roleA })).then(stored).then(taken)
    .expect(log.length() == 2 and once and laneOrder)
}
