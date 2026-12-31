// -*- mode: Bluespec; -*-
// Scripted runs of module wayARecovery. Each passes on the form; each fault's run (`...FaultRec...`) fails on its
// fault's copy.
module way_a_recovery_test {
  import wayARecovery.* from "./way_a_recovery"

  // The recovery, the place write at 3, and a takeover before the slice passes U's list 5.
  action recovered: bool = initMain.then(recover).then(placeWrite).then(takeover)
  // The slice resolves U's list at each place: 3 at 4 (no copy of 4), 5 at 5 and 6. The pass copies 4 for M by list
  // 2, which counts from the move's start. A T message comes at the reused number 7: U's row names the lost list 7
  // under identity 1, which does not apply, so list 5 does, and U gets 7. The read service writes back M's renewal
  // (8) and U's list (9), each counting from its new number; the slice passes 9, U's newest entry, and U leaves the
  // noted set.
  action routed: bool = recovered.then(answer).then(resolve).then(answer).then(sliceStep)
    .then(resolve).then(sliceStep).then(resolve).then(sliceStep)
    .then(passStep).then(passStep).then(passStep)
    .then(publish).then(resolve).then(sliceStep).then(passStep)
    .then(writeBack).then(resolve).then(sliceStep).then(resolve).then(sliceStep)
  run withheldCaseRecTest = recovered.then(answer).expect(recChecks and x.ans == ("U", "withheld", true))
  // Fault RC3: before U's walk resolves, the followers answer with the row's list.
  run answerFromUnresolvedListFaultRecTest = recovered.then(answer).expect(RecWithheld)
  run recoveryCaseRecTest = routed.expect(recChecks and x.mbox.get("U") == Set((1, 1), (2, 7)) and x.mbox.get("M") == Set((1, 4))
    and x.noted == Set() and x.log.get(8).cnt == 8 and x.log.get(9).cnt == 9 and x.ans == ("U", "list", false))
  // Fault RC1: at 7 the lost list 7 applies by its plain number, and U gets no copy of 7.
  run plainNumberFaultRecTest =
    recovered.then(resolve).then(sliceStep).then(resolve).then(sliceStep).then(resolve).then(sliceStep).then(publish)
      .then(resolve).then(sliceStep)
      .expect(RecListApplies)
  // Fault RC2: the cap writes M's stored list {dM} with the owed position, as current; the pass takes it at 4, and M
  // gets no copy of 4.
  run eagerCapListFaultRecTest = initMain.then(recover).then(placeWrite).then(passStep).expect(RecOwedCopied)
  // U's renewal at 3 counts from its first writing (1), whose entry has ended by age: the T message at 2 lies after
  // it, and U gets 2. Fault RC4 counts the renewal from 3: no list of U applies at 2, and U gets no copy of 2.
  run agedRenewalCaseRecTest = initAged.then(sliceStep).expect(recChecks and x.mbox.get("U") == Set((1, 2)))
  run renewalByOwnNumberFaultRecTest = initAged.then(sliceStep).expect(RecOwedCopied)
  // Fault RC5: at 4 U's list 3 applies, but the topics of list 5, which counts from 5, come along: U gets 4.
  run unionOfCandidateListsFaultRecTest =
    initMain.then(recover).then(placeWrite).then(resolve).then(sliceStep).expect(RecNoUnaskedCopy)
  // The pass for M starts at the mark's effective owed position, R (3), and copies 4 again by list 2.
  run markOwedCaseRecTest = initMain.then(recover).then(placeWrite).then(passStep)
    .expect(recChecks and x.pp == 4 and x.mbox.get("M") == Set((1, 4)))
  // Fault RC6: the pass starts at the stored owed position 8 under identity 1, and passes 4 with no copy.
  run literalOldMarkPositionFaultRecTest = initMain.then(recover).then(placeWrite).expect(RecOwedCopied)
}
