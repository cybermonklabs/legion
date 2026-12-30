// The six retention schedules and the input-claim schedules ICV1 to ICV8, each a run of the
// composed model that reaches it, with the migration from today's claims, the generation's moves
// and recoveries, and the recovery of a pending recipient refusal.
module lease_schedules {
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_activation.* from "./lease_activation"
  import lease_claims.* from "./lease_claims"
  import lease_generation.* from "./lease_generation"
  import lease_receipts.* from "./lease_receipts"
  import lease_expiry.* from "./lease_expiry"
  import lease_refusal.* from "./lease_refusal"
  import lease_retention.* from "./lease_retention"
  import lease_delivery.* from "./lease_delivery"
  import lease_recovery.* from "./lease_recovery"
  import lease_inputs.* from "./lease_inputs"
  import lease_scan.* from "./lease_scan"
  import lease_forward.* from "./lease_forward"
  import role_epoch_lease_steps.* from "./role_epoch_lease"
  import role_epoch as R from "./role_epoch"

  // A schedule starts from today's claims and the lease state start. It assigns no focus: its
  // steps are named, so no focus chooses among them.
  action startAt(start: Now): bool = all { R::init, apply(start) }

  // The request of a step called name, which answers answer where the model takes it.
  pure def asked(name: str, answer: str): Outcome = { ...NO_OUTCOME, name: name, result: answer }

  // The model refuses the step of request after schedule. A run that ends in a step that fails
  // leaves no state for it, so the state before it holds the request, for the code to refuse too.
  run refuses(schedule: bool, request: Outcome, step: (Outcome) => bool): bool =
    schedule
      .then(commit({ ...now, outcome: { ...request, refused: true } }))
      .then(step(request).fail())

  def stateA: Project = lease.projects.get("a")
  def stateB: Project = lease.projects.get("b")

  // Schedule 1: the later copy is stored, the earlier copy passes its deadline and its expiry
  // pauses; the later receipt retries with no credit; a file-store restart keeps the protected
  // earlier copy; the expiry, its marker and notice complete; the host gets the gap before the
  // later mail; the expiry raised no handled position.
  run schedule1LaterCopyBeforeEarlierDeadlineTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(publish("a"))
      .then(ageCopy(1))
      .then(expiryPause("a"))
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(fileStoreRestart)
      .expect(mailbox.entries.get(1).present)
      .then(expiryResume)
      .expect(outcome.result == "expired" and stateA.floor == 1 and stateA.handled == 0)
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(deliver("a"))
      .expect(world.host.log == [{ pub: 1, project: "a", kind: "gap" }])
      .then(deliver("a"))
      .expect(world.host.log[1] == { pub: 2, project: "a", kind: "data" })
      .then(receipt(2))
      .expect(outcome.result == "success" and stateA.handled == 2 and mailbox.notices.size() == 1)

  // Schedule 2: the earlier copy passes its deadline before the later store and keeps TTL never;
  // the later receipt inspects the leader's prefix and retries until the earlier expiry, its
  // notice and its gap come first.
  run schedule2EarlierDeadlineBeforeLaterStoreTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(ageCopy(1))
      .expect(mailbox.entries.get(1).ttl == "never")
      .then(publish("a"))
      .then(receipt(2))
      .expect(outcome.result == "retry")
      .then(expire("a"))
      .expect(stateA.handled == 0 and stateA.floor == 1)
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(deliver("a"))
      .expect(world.host.log[0] == { pub: 1, project: "a", kind: "gap" })
      .then(receipt(2))
      .expect(outcome.result == "success" and stateA.handled == 2 and mailbox.notices.size() == 1)

  // Schedule 3: the earlier copy is stored and its index key is not yet written, so its sender has no
  // answer; the later receipt still finds the stored copy, and both wait until the earlier send is
  // completed and its copy is received.
  run schedule3EarlierCopyWithoutIndexTest =
    startAt(RECEIPTS_NOW)
      .then(storeCopy("a"))
      .then(publish("a"))
      .expect(not(mailbox.entries.get(1).indexed) and mailbox.entries.get(2).indexed and not(bucket.records.get(1).answered))
      .then(deliver("a"))
      .then(deliver("a"))
      .expect(world.host.log == [{ pub: 1, project: "a", kind: "data" }, { pub: 2, project: "a", kind: "data" }])
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(receipt(1))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(writeIndex(1))
      .expect(outcome.result == "stored" and mailbox.entries.get(1).indexed and bucket.records.get(1).answered)
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(receipt(1))
      .expect(outcome.result == "success" and stateA.handled == 1)
      .then(receipt(2))
      .expect(outcome.result == "success" and stateA.handled == 2)

  // A send whose copy never reached the stream ends by the old-record rule while an expiry holds its
  // project's slot. The same write records its loss, a retry answers lost at once, and the loss gets
  // its marker and its one notice when the slot is free.
  run oldSendEndsWithItsLossTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(publishDuplicate("a"))
      .expect(outcome.result == "unavailable" and accepting(bucket, 2) and mailbox.tail == 1)
      .then(ageCopy(1))
      .then(expire("a"))
      .then(endSend(2))
      .expect(stateA.slot.pub == 1 and bucket.records.get(2).owed and bucket.records.get(2).origin == "old_record")
      .then(retrySend(2))
      .expect(outcome.result == "lost")
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(installOwed(2))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .expect(not(bucket.records.get(2).owed) and mailbox.notices.filter(n => n.pub == 2 and n.reason == "lost").size() == 1)

  // A restore finds an old send's loss that no marker told yet: its record names no sequence and its
  // project's slot is free. The recovery stores the marker before the role serves and before new
  // mail, and the loss is then told once. The sender's retry is answered at once throughout.
  run oldLossIsMarkedBeforeServingTest =
    startAt(RECEIPTS_NOW)
      .then(publish("b"))
      .then(publish("a"))
      .then(publishDuplicate("a"))
      .then(endSend(3))
      .then(retrySend(3))
      .expect(outcome.result == "lost" and bucket.records.get(3).seq == 0 and stateA.slot == EMPTY_SLOT)
      .then(restoreStream(1))
      .then(reconcileRecord(2))
      .then(reconcileRecord(3))
      .expect(mailbox.entries.get(3) == markerEntry("a", 3, "loss", 3, 2) and bucket.records.get(3).owed)
      .then(recoveryDone)
      .then(retrySend(3))
      .expect(outcome.result == "lost")
      .then(publish("a"))
      .then(installOwed(3))
      .expect(stateA.slot.marker)
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .expect(stateA.slot == EMPTY_SLOT and mailbox.notices.filter(n => n.pub == 3).size() == 1 and not(bucket.records.get(3).owed))

  // The role does not serve while that marker is missing.
  run unmarkedOldLossHoldsServingTest =
    refuses(startAt(RECEIPTS_NOW)
      .then(publish("b"))
      .then(publish("a"))
      .then(publishDuplicate("a"))
      .then(endSend(3))
      .then(restoreStream(1))
      .then(reconcileRecord(2)), asked("recoveryDone", "serving"), _ => recoveryDone)

  // A restore takes away the marker of an old send's loss that was told in full. The recovery stores
  // one more marker and no second notice.
  run restoredOldLossGetsItsMarkerAgainTest =
    startAt(RECEIPTS_NOW)
      .then(publish("b"))
      .then(publishDuplicate("a"))
      .then(endSend(2))
      .then(installOwed(2))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .expect(bucket.records.get(2).seq == 2 and not(bucket.records.get(2).owed))
      .then(restoreStream(1))
      .expect(markersOf(mailbox, 2, "lost", NOWHERE) == Set())
      .then(reconcileRecord(2))
      .then(recoveryDone)
      .expect(mailbox.entries.get(2) == markerEntry("a", 2, "loss", 2, 2) and mailbox.notices.size() == 1 and not(bucket.records.get(2).owed))

  // Open counterexample to oneDecisionPerMessage. A recovery loses the record of a refused send, and the
  // sender's retry stores a second copy under the same id. A bucket copy from before both brings back
  // the first send's open record, whose dead letter names the first decision again. That record names
  // the first copy, so the holder cannot refuse the second one, and its receipt decides the id a second
  // time. The decision that the record owes, whose dead letter and notice are stored, then takes the slot
  // and leaves it, though another message lies at the first copy's sequence, and the project's later mail
  // is received.
  run resentIdIsDecidedTwiceTest =
    startAt(DECIDED_NOW)
      .then(restoreStream(1))
      .then(reconcileRecord(3))
      .then(reconcileRecord(2))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(recreateLeaseBucket)
      .then(reconcileOrphan(1))
      .then(recoveryDone)
      .then(retrySend(3))
      .expect(outcome.result == "stored" and outcome.seq == 5)
      .then(publish("a"))
      .then(restoreBoth(5))
      .then(reconcileRecord(3))
      .then(reconcileRecord(2))
      .then(recoveryDone)
      .expect(oneDecisionPerMessage)
      .then(refuse(5))
      .expect(outcome.result == "malformed" and oneDecisionPerMessage)
      .then(receipt(5))
      .expect(outcome.result == "success" and not(oneDecisionPerMessage))
      .then(installOwed(3))
      .expect(stateB.slot.marker and stateB.slot.notice)
      .then(clearSlot("b"))
      .expect(stateB.slot == EMPTY_SLOT and not(bucket.records.get(3).owed))
      .then(publish("b"))
      .then(receipt(mailbox.tail))
      .expect(outcome.result == "success" and stateB.handled == mailbox.tail)

  // A move holds the role: a send is unavailable and leaves no record, also where its caller does not
  // see the project.
  run movingRoleRecordsNoSendTest =
    startAt(MIGRATE_NOW)
      .then(prepare)
      .then(publishMoving("a", true))
      .then(publishMoving("a", false))
      .expect(outcome.result == "unavailable" and bucket.records == Map())

  // Another writer's copy has a forward's id. Evidence of another action settles nothing; the
  // execution settles the forward on that copy, so the count falls and the barrier rises, once. The
  // other forward finds its own copy after a lost answer and leaves the barrier.
  run forwardSettlesOnItsOwnEvidenceTest =
    startAt(FORWARD_NOW)
      .then(admitForward)
      .then(admitForward)
      .then(foreignForward(1))
      .then(wrongForward(1, "binding"))
      .then(wrongForward(1, "copy"))
      .then(wrongForward(1, "result"))
      .then(wrongForward(1, "digest"))
      .expect(forward.count == 2 and forward.barrier == 0)
      .then(runForward(1))
      .expect(forward.count == 1 and forward.barrier == 8)
      .then(repeatForward(1))
      .then(loseForward(2))
      .then(runForward(2))
      .expect(forward.count == 0 and forward.barrier == 8)

  // A move's scan finds another writer's copy under an open forward's id. Its decision settles the
  // forward after the commit and raises the barrier to the scan.
  run movedForwardRaisesTheBarrierTest =
    startAt(FORWARD_NOW)
      .then(admitForward)
      .then(foreignForward(1))
      .then(prepare)
      .then(quiesce)
      .then(decideForwardMove(1))
      .then(commitActivation)
      .expect(forward.count == 1 and forward.barrier == 0)
      .then(applyForwardMove(1))
      .expect(forward.count == 0 and forward.barrier == 3)

  // A move does not commit while it has not decided an open forward.
  run undecidedForwardHoldsTheCommitTest =
    refuses(startAt(FORWARD_NOW).then(admitForward).then(foreignForward(1)).then(prepare).then(quiesce), asked("commitActivation", "active"), _ => commitActivation)

  // The generation takes the prefixed id form. A prefixed forward changes neither the count nor the
  // barrier, also where it settles on another writer's copy and where it completes again.
  run prefixedForwardLeavesTheRecordTest =
    startAt(FORWARD_NOW)
      .then(admitForward)
      .then(runForward(1))
      .then(switchForward)
      .then(admitForward)
      .expect(outcome.result == "prefixed")
      .then(foreignForward(2))
      .then(runForward(2))
      .then(repeatForward(2))
      .then(admitForward)
      .then(runForward(3))
      .expect(forward.count == 0 and forward.barrier == 0 and forward.sends.get(3).state == "stored")

  // An outstanding legacy-form forward keeps the generation on the legacy id form.
  run outstandingForwardStopsTheSwitchTest = refuses(startAt(FORWARD_NOW).then(admitForward), asked("switchForward", "switched"), _ => switchForward)

  // A copy whose send is not completed does not expire, also past its deadline: the completion
  // comes first.
  run acceptingCopyDoesNotExpireTest =
    refuses(startAt(RECEIPTS_NOW).then(storeCopy("a")).then(ageCopy(1)), { ...asked("expire", "expired"), project: "a", seq: 1 }, q => expire(q.project))

  // A stream restored above the stored copy of an accepting send keeps the send accepting; the
  // service then completes it from the copy, which the record names by the history that stored it.
  run acceptingCopyKeepsItsHistoryTest =
    startAt(RECEIPTS_NOW)
      .then(storeCopy("a"))
      .then(publish("b"))
      .then(restoreStream(1))
      .then(reconcileRecord(2))
      .then(recoveryDone)
      .expect(bucket.records.get(1).state == "accepting")
      .then(writeIndex(1))
      .expect(outcome.result == "stored" and mailbox.history == 2 and bucket.records.get(1).original == { seq: 1, history: 1 })

  // The bucket's copy holds a send that is not completed, and the stream comes back below its copy.
  // Since the bucket was copied, the send was completed and refused, or expired, and its sender was
  // told. Its record keeps that decision with one marker for its place, and nothing is sent again.
  run openRecordKeepsItsRefusalTest =
    startAt(RECEIPTS_NOW)
      .then(publish("b"))
      .then(storeCopy("a"))
      .then(copyBucket)
      .then(writeIndex(2))
      .then(refuse(2))
      .then(storeMarker("a"))
      .then(refusalMove("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(restoreBoth(1))
      .then(reconcileRecord(2))
      .expect(bucket.records.get(2).state == "refused" and bucket.records.get(2).bound and not(bucket.records.get(2).owed) and mailbox.entries.get(2).kind == "loss")
      .then(recoveryDone)
      .expect(mailbox.notices.size() == 1 and seqOf(mailbox, 2) == 0)

  run openRecordKeepsItsExpiryTest =
    startAt(RECEIPTS_NOW)
      .then(publish("b"))
      .then(storeCopy("a"))
      .then(copyBucket)
      .then(writeIndex(2))
      .then(ageCopy(1))
      .then(ageCopy(2))
      .then(expire("a"))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(restoreBoth(1))
      .then(reconcileRecord(2))
      .expect(bucket.records.get(2).state == "expired" and bucket.records.get(2).bound and not(bucket.records.get(2).owed) and mailbox.entries.get(2).kind == "bound")
      .then(recoveryDone)
      .expect(mailbox.notices.size() == 1 and seqOf(mailbox, 2) == 0)

  // Schedule 4: the settled expiry's replay admission is purged before the later store; the
  // protected original and its marker stay above handled progress, the host gets the gap of its
  // identity before the later mail, and no second notice follows.
  run schedule4ReplayPurgeKeepsEvidenceTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(ageCopy(1))
      .then(expire("a"))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(purgeAdmission(1))
      .expect(mailbox.entries.get(1).present and mailbox.entries.get(2).kind == "marker" and mailbox.entries.get(2).present)
      .expect(not(bucket.records.keys().contains(1)))
      .then(publish("a"))
      .then(deliver("a"))
      .then(deliver("a"))
      .then(deliver("a"))
      .expect(world.host.log == [{ pub: 1, project: "a", kind: "gap" }, { pub: 1, project: "a", kind: "gap" }, { pub: 2, project: "a", kind: "data" }])
      .expect(mailbox.notices.size() == 1)

  // Schedule 5: the stream comes back below project b's three copies; before the role serves,
  // each unsettled record gets its current-history loss marker at its own sequence and is ended
  // lost, so the markers come before new mail; once it serves, each lost notice is installed in
  // turn, with unknown read state.
  run schedule5RestoreBelowOldMessagesTest =
    startAt(RECOVER_NOW)
      .then(restoreStream(2))
      .expect(replicas.recovering and mailbox.history == 2 and mailbox.tail == 2)
      .then(reconcileRecord(3))
      .expect(mailbox.entries.get(3) == markerEntry("b", 3, "loss", 3, 2) and bucket.records.get(3).state == "lost" and stateB.slot == EMPTY_SLOT)
      .then(reconcileRecord(4))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(publish("b"))
      .expect(outcome.seq == 6)
      .then(deliver("b"))
      .then(deliver("b"))
      .then(deliver("b"))
      .then(deliver("b"))
      .expect(world.host.log == [{ pub: 3, project: "b", kind: "gap" }, { pub: 4, project: "b", kind: "gap" }, { pub: 5, project: "b", kind: "gap" }, { pub: 6, project: "b", kind: "data" }])
      .then(installOwed(3))
      .expect(stateB.slot.kind == "lost" and stateB.slot.readState == "unknown" and stateB.slot.marker)
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(installOwed(4))
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(installOwed(5))
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .expect(mailbox.notices.filter(n => n.reason == "lost" and n.readState == "unknown").size() == 3)

  // A move leaves a finished record in the generation before. There it answers for 72 hours after its
  // first answer, and then its id is new. The move takes an open record along, which answers on.
  run leftRecordAnswersForItsWindowTest =
    startAt(RECOVER_NOW)
      .then(sweep(1))
      .then(restoreStream(4))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(retrySend(1))
      .expect(outcome.result == "stored" and outcome.seq == 1 and mailbox.tail == 5)
      .then(ageCopy(2))
      .expect(bucket.records.get(1).state == "handled")
      .then(retrySend(1))
      .expect(outcome.result == "stored" and outcome.seq == 6 and mailbox.entries.get(6).pub == 1 and bucket.records.get(1).seq == 6)

  // A recovery that writes a left record again takes it into the new generation, where it stays for as
  // long as it owes its decision.
  run rewrittenRecordIsNotLeftTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(ageCopy(1))
      .then(expire("a"))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(publish("b"))
      .then(restoreStream(1))
      .expect(bucket.left == Set(1))
      .then(reconcileRecord(1))
      .then(reconcileRecord(2))
      .then(recoveryDone)
      .then(ageCopy(1))
      .expect(bucket.records.keys() == Set(1, 2) and bucket.records.get(1).owed)

  // A record that answers no more still serves a recovery: after a restore from before the marker of a told
  // expiry, the decision is owed again, so the marker is stored again and the holder gets its gap.
  run silentRecordServesARecoveryTest =
    startAt(DECIDED_NOW)
      .then(restoreStream(4))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(ageCopy(1))
      .then(restoreStream(3))
      .then(reconcileRecord(2))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .expect(bucket.records.get(2).owed and gapsKeepDurableEvidence and gapBeforeLaterMail)
      .then(installOwed(2))
      .then(storeMarker("a"))
      .then(deliver("a"))
      .expect(world.host.log == [{ pub: 2, project: "a", kind: "gap" }])

  // A send under an id whose record answers no more is a new message, and the old message's decision says
  // nothing of its copy.
  run newSendUnderAnEndedIdTest =
    startAt(SWEPT_NOW)
      .then(storeCopy("b"))
      .then(restoreStream(7))
      .then(recoveryDone)
      .then(ageCopy(5))
      .then(retrySend(1))
      .expect(outcome.result == "stored" and bucket.records.get(1).state == "open" and gapsKeepDurableEvidence)

  // Schedule 5: the lease bucket is made again empty while the stream stays; every orphan copy
  // gets its record back with unknown read state, the vacant lease of the next generation invents
  // no handled progress, and a copy whose deadline passes expires with unknown read state.
  run schedule5RecreatedBucketTest =
    startAt(RECOVER_NOW)
      .then(recreateLeaseBucket)
      .then(reconcileOrphan(1))
      .then(reconcileOrphan(2))
      .then(reconcileOrphan(3))
      .then(reconcileOrphan(4))
      .then(reconcileOrphan(5))
      .expect(bucket.records.keys().forall(pub => not(bucket.records.get(pub).answered)))
      .then(recoveryDone)
      .expect(bucket.records.keys().forall(pub => bucket.records.get(pub).uncertain))
      .expect(bucket.records.keys().forall(pub => bucket.records.get(pub).answered))
      .expect(lease.holder == "" and lease.pair == { generation: 2, count: 200 } and stateA.handled == 0)
      .then(ageCopy(1))
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")

  // No mail is left when the bucket is lost again, and a refusal's dead letter names the holder: the
  // role keeps a vacant lease and never falls back to today's claims.
  run recreatedBucketKeepsALeaseWithoutMailTest =
    startAt(SWEPT_NOW)
      .then(restoreBoth(4))
      .then(pendingEvidence("a"))
      .then(pendingEvidence("b"))
      .then(recoveryDone)
      .then(recreateLeaseBucket)
      .expect(PROJECTS.forall(p => presentData(mailbox, p) == Set()) and lease == recoveredLease(3))
      .then(recoveryDone)
      .expect(replicas.serving)

  // With a loss's marker alone nothing proves an earlier lease, and the role gets none.
  run recreatedBucketGivesNoLeaseOnALossMarkerTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(receipt(1))
      .then(publish("a"))
      .then(sweep(1))
      .then(restoreStream(1))
      .then(reconcileRecord(2))
      .then(recoveryDone)
      .then(recreateLeaseBucket)
      .expect(mailbox.entries.keys().forall(s => mailbox.entries.get(s).kind == "loss") and mailbox.entries.keys() != Set() and lease.state == "absent")
      .then(recoveryDone)
      .expect(lease.state == "absent")

  // Schedule 5: the stream comes back below a committed expiry whose marker was never stored;
  // before the role serves, the expiry keeps its reason and notice id and gains one
  // current-history loss marker, which its slot and its record name; its notice follows serving,
  // no second sender decision is made, and a retry answers stored from the record, while a retry
  // of a record that recovery ended lost answers unavailable until that loss's notice is stored, and
  // lost from then on, also while its slot is not clear.
  run schedule5PendingWinnerTest =
    startAt(RECOVER_NOW)
      .then(restoreStream(1))
      .then(pendingEvidence("a"))
      .expect(mailbox.entries.get(2) == markerEntry("a", 2, "bound", 2, 2) and stateA.slot.seq == 2 and stateA.slot.marker and stateA.floor == 2)
      .then(reconcileRecord(3))
      .then(reconcileRecord(4))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(storeNotice("a"))
      .expect(mailbox.notices.map(n => (n.pub, n.nonce, n.reason, n.readState)) == Set((2, 1, "expired", "unread")))
      .expect(ledger.decisions.filter(d => d.pub == 2).size() == 1)
      .then(retrySend(2))
      .expect(outcome.result == "stored" and outcome.seq == 2)
      .then(retrySend(3))
      .expect(outcome.result == "unavailable")
      .then(installOwed(3))
      .then(storeNotice("b"))
      .then(retrySend(3))
      .expect(outcome.result == "lost" and bucket.records.get(3).answered and stateB.slot.pub == 3)
      .then(clearSlot("b"))
      .then(retrySend(3))
      .expect(outcome.result == "lost")

  // Schedule 5: a second recovery brings back the bucket's older copy, whose pending expiry and
  // record name the lost copy at the sequence that the first recovery's marker holds. The slot and
  // the record take that marker's coordinates, and no second marker is stored.
  run schedule5PendingWinnerFoundAgainTest =
    startAt(RECOVER_NOW)
      .then(restoreStream(1))
      .then(pendingEvidence("a"))
      .then(reconcileRecord(3))
      .then(reconcileRecord(4))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(restoreBoth(4))
      .expect(stateA.slot.seq == 2 and bucket.records.get(2).history == 1 and mailbox.entries.get(2).history == 2)
      .then(pendingEvidence("a"))
      .expect(mailbox.tail == 4 and stateA.slot.seq == 2 and bucket.records.get(2).seq == 2 and bucket.records.get(2).history == 2)

  // Schedule 5: the bucket's copy predates the last admission and the stream comes back below
  // its copy; a retry of that publication is decided fresh under the new generation.
  run schedule5FreshRetryTest =
    startAt(RECOVER_NOW)
      .then(restoreBoth(4))
      .then(recoveryDone)
      .then(retrySend(5))
      .expect(outcome.result == "stored" and outcome.generation == 2 and mailbox.entries.get(outcome.seq).pub == 5)

  // Schedule 5: the lease bucket and the stream come back together; the host's positions are
  // clamped to the recovered tail, so it receives the new history's markers. The bucket's copy may
  // predate a read, so each record that it does not show ended has unknown read state.
  run schedule5RestoreBothClampsHostTest =
    startAt(RECOVER_NOW)
      .then(restoreBoth(2))
      .expect(world.host.position == Map("a" -> 1, "b" -> 2))
      .expect(bucket.records.keys().forall(pub => bucket.records.get(pub).uncertain == (pub != 1)))

  // Schedule 5: after one recovery ended project b's records lost, the bucket comes back from its
  // older copy while the stream keeps their lost markers; deciding a record lost again takes its
  // marker's nonce and stores no second marker.
  run schedule5LostMarkerFoundAgainTest =
    startAt(RECOVER_NOW)
      .then(restoreStream(2))
      .then(reconcileRecord(3))
      .then(reconcileRecord(4))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(restoreBoth(4))
      .then(reconcileRecord(3))
      .expect(mailbox.tail == 4 and liveDecisions(ledger).filter(d => d.pub == 3) == Set(decision(3, "b", "lost", "unknown", 2)))
      .then(reconcileRecord(4))
      .then(recoveryDone)
      .expect(mailbox.entries.keys().filter(s => mailbox.entries.get(s).kind == "loss").size() == 2)

  // Schedule 5: the bucket comes back from its older copy, with project a's expiry and project b's
  // refusal pending, while the stream keeps neither copy but one unread copy of each project. Each
  // decision keeps its own sequence, the expiry gets its own marker again before the role serves,
  // and neither the floor nor the position passes the unread copy, which its holder then receives.
  run schedule5SweptWhilePending =
    startAt(SWEPT_NOW)
      .then(restoreBoth(6))
      .expect(stateA.slot.seq == 1 and stateB.slot.seq == 2)
      .then(reconcileOrphan(5))
      .then(reconcileOrphan(6))
      .then(pendingEvidence("a"))
      .expect(mailbox.entries.get(7) == markerEntry("a", 1, "marker", 7, 2) and stateA.slot.seq == 1 and stateA.slot.marker and stateA.floor == 1)
      .then(recoveryDone)

  run schedule5SweptWhilePendingKeepsUnreadTest =
    schedule5SweptWhilePending
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(receipt(5))
      .expect(stateA.handled == 5 and stateA.floor == 1)
      .then(storeMarker("b"))
      .then(refusalMove("b"))
      .expect(stateB.handled == 2)
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(receipt(6))
      .expect(stateB.handled == 6 and mailbox.notices.size() == 2)
      .expect(liveDecisions(ledger).filter(d => d.pub <= 2).size() == 2 and mailbox.entries.keys().forall(s => mailbox.entries.get(s).kind != "loss"))

  // Schedule 5: recovery stores no evidence marker above the tail for the pending refusal.
  run schedule5SweptRefusalNeedsNoEvidenceTest =
    refuses(startAt(SWEPT_NOW).then(restoreBoth(6)).then(reconcileOrphan(5)).then(reconcileOrphan(6)).then(pendingEvidence("a")), { ...asked("pendingEvidence", "stored"), project: "b" }, q => pendingEvidence(q.project))

  // Schedule 6: several copies of one project expire one at a time, each with its own notice,
  // with a crash between the notices; the project never holds two pending slots.
  run schedule6FirstExpiry =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(publish("a"))
      .then(publish("a"))
      .then(ageCopy(1))
      .then(ageCopy(2))
      .then(expire("a"))
      .expect(stateA.slot.pub == 1)

  run schedule6OneSlotPerProjectTest = refuses(schedule6FirstExpiry, { ...asked("expire", "expired"), project: "a", seq: 2 }, q => expire(q.project))

  run schedule6SerialNoticesTest =
    schedule6FirstExpiry
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(expiryPause("a"))
      .then(crash)
      .then(expire("a"))
      .expect(stateA.slot.pub == 2)
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(deliver("a"))
      .then(deliver("a"))
      .then(deliver("a"))
      .expect(world.host.log == [{ pub: 1, project: "a", kind: "gap" }, { pub: 2, project: "a", kind: "gap" }, { pub: 3, project: "a", kind: "data" }])
      .then(receipt(3))
      .expect(stateA.handled == 3 and mailbox.notices.map(n => n.pub) == Set(1, 2))

  // Schedule 6: a receipt's prefix spans more than one page; another project's receipt changes
  // the whole lease revision, and the continuation still completes within the pages it spans: the
  // page that finds no message left before the target commits the receipt.
  run schedule6BoundedContinuationTest =
    startAt(SCAN_NOW)
      .then(scanStart(7))
      .then(scanPage)
      .expect(outcome.result == "retry" and replicas.scan.position == 3)
      .then(receipt(5))
      .expect(stateB.handled == 5)
      .then(scanPage)
      .expect(outcome.result == "retry" and replicas.scan.position == 4)
      .then(scanPage)
      .expect(outcome.result == "success" and stateA.handled == 7 and ledger.pages == 3 and replicas.scan.target == 0)

  // Schedule 6: the marker and the notice of one project's expiry are messages and write no lease
  // key, so the other project's expiry, which read the lease before them, commits.
  run evidenceStoresLeaveTheRevisionTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(publish("b"))
      .then(ageCopy(1))
      .then(ageCopy(2))
      .then(expire("a"))
      .then(expiryPause("b"))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(expiryResume)
      .expect(outcome.result == "expired" and stateB.floor == 2)

  // A new admission writes the lease again, so an expiry that read the lease before it gives up. The
  // completion of a stored copy writes no lease key.
  run admissionRaisesTheRevisionTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(ageCopy(1))
      .then(storeCopy("b"))
      .then(expiryPause("a"))
      .then(publish("b"))
      .then(expiryResume)
      .expect(outcome.result == "retry" and stateA.floor == 0)
      .then(expiryPause("a"))
      .then(writeIndex(2))
      .then(expiryResume)
      .expect(outcome.result == "expired" and stateA.floor == 1)

  // ICV1: a claim authorized while expiry is due but uncommitted makes the paused expiry give up;
  // the expiry then commits with unknown read state, a new claim against it answers expired, and
  // the call authorized before it completes with no credit.
  run icv1ExpiryOrderingTest =
    startAt(INPUTS_NOW)
      .then(ageCopy(1))
      .then(expiryPause("a"))
      .then(inputClaim(1))
      .expect(outcome.result == "authorized")
      .then(expiryResume)
      .expect(outcome.result == "retry")
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")
      .then(inputClaim(1))
      .expect(outcome.result == "expired")
      .then(nativeAdmit("x1"))
      .then(completeAttempt("x1"))
      .expect(outcome.result == "success" and stateA.handled == 0)

  // ICV1: with the expiry first, the claim answers expired and authorizes nothing.
  run icv1ExpiryFirstTest =
    startAt(INPUTS_NOW)
      .then(ageCopy(1))
      .then(expire("a"))
      .then(inputClaim(1))
      .expect(outcome.result == "expired" and world.attempts.keys() == Set())

  // ICV2: the native host admits, the service crashes before any receipt, and the replayed binding
  // keeps the expiry's read state unknown.
  run icv2NativePersistenceCrashTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(nativeAdmit("x1"))
      .then(ageCopy(1))
      .then(expiryPause("a"))
      .then(crash)
      .then(replayClaim("x1"))
      .expect(outcome.result == "authorized")
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")

  // ICV3: replacing O leaves a valid receipt of the earlier attempt valid; after a holder move the
  // old owner's claim, clear and receipt refuse and write nothing.
  run icv3ReplacementAndFailedClearTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(inputClaim(2))
      .then(nativeAdmit("x1"))
      .then(completeAttempt("x1"))
      .expect(outcome.result == "success" and stateA.handled == 1)
      .then(leaseClaim("s2"))
      .expect(stateA.uncertain == 2 and stateA.owner == NO_OWNER)
      .then(replayClaim("x2"))
      .expect(outcome.result == "not_holder")
      .then(clearOwner("x2"))
      .expect(outcome.result == "stale" and stateA.uncertain == 2)
      .then(nativeAdmit("x2"))
      .then(completeAttempt("x2"))
      .expect(outcome.result == "other_holder" and stateA.handled == 1)

  // ICV4: an exact-owner clear whose answer is lost, replayed after a different attempt claimed,
  // changes neither the new O nor its exposure; an older id then claims anew, keeping K.
  run icv4LostClearAnswerTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(nativeEnd("x1"))
      .then(clearOwner("x1"))
      .expect(outcome.result == "cleared")
      .then(inputClaim(2))
      .then(clearOwner("x1"))
      .expect(outcome.result == "stale" and stateA.owner.attempt == "x2" and stateA.exposed == 2)
      .then(claimInput("replayClaim", "s1", FIRST_PAIR, "x1", 1))
      .expect(outcome.result == "authorized" and stateA.owner.attempt == "x1" and stateA.uncertain == 2)

  // ICV4: while the id names the current O, a claim that binds it to another copy conflicts and writes
  // nothing, and its own binding still answers.
  run icv4ConflictingBindingTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(claimInput("replayClaim", "s1", FIRST_PAIR, "x1", 2))
      .expect(outcome.result == "conflict" and stateA.owner.seq == 1 and stateA.exposed == 1)
      .then(replayClaim("x1"))
      .expect(outcome.result == "authorized")

  // ICV5: a read-ahead claim does not wait for the paused earlier call and keeps its exposure in
  // K; after a local stop and a lost pair race, no cancellation commits and the successor claims
  // the unread original under its own attempt; the expiry stays unknown.
  run icv5CancellationAndReadAheadTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(inputClaim(2))
      .expect(outcome.result == "authorized" and stateA.uncertain == 1)
      .then(nativeEnd("x2"))
      .then(clearOwner("x2"))
      .expect(stateA.exposed == 1)
      .then(localStop("s1"))
      .then(leaseClaim("s2"))
      .then(staleReceipt("s1", FIRST_PAIR, 1))
      .expect(outcome.result == "other_holder")
      .then(cancelReceipt(1, "stop"))
      .expect(outcome.result == "refused")
      .then(inputClaim(1))
      .expect(outcome.result == "authorized" and outcome.who == "s2")
      .then(ageCopy(1))
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")

  // ICV5: with proof that every attempt on the input cannot commit, the cancellation commits.
  run icv5ProvedCancellationTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(nativeEnd("x1"))
      .then(cancelReceipt(1, "all"))
      .expect(outcome.result == "success" and stateA.handled == 1 and ledger.decisions.exists(d => d.kind == "cancelled"))

  // ICV5: the join of the current O's attempt says nothing of the replaced one, which still admits the
  // input.
  run icv5InheritedExposureNeedsItsOwnProofTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(inputClaim(1))
      .expect(stateA.uncertain == 1 and stateA.owner.attempt == "x2")
      .then(nativeEnd("x2"))
      .then(cancelReceipt(1, "current"))
      .expect(outcome.result == "refused" and stateA.handled == 0)
      .then(nativeAdmit("x1"))
      .then(completeAttempt("x1"))
      .expect(outcome.result == "success" and stateA.handled == 1)

  // ICV8: a rollback to a lease from before the claim loses K, so no K covers the input while the
  // earlier attempt can still commit. The join of the current O's attempt cancels nothing; the proof
  // for both does.
  run icv8LostExposureCancelsNothing =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(restorePreClaim)
      .then(inputClaim(1))
      .expect(stateA.uncertain == 0 and stateA.owner.attempt == "x2")
      .then(nativeEnd("x2"))
      .then(cancelReceipt(1, "current"))
      .expect(outcome.result == "refused" and stateA.handled == 0)

  run icv8LostExposureStillAdmitsTest =
    icv8LostExposureCancelsNothing
      .then(nativeAdmit("x1"))
      .expect(world.attempts.get("x1").state == "admitted" and not(decidedPub(ledger, 1)))

  run icv8FullProofCancelsAfterRollbackTest =
    icv8LostExposureCancelsNothing
      .then(nativeEnd("x1"))
      .then(cancelReceipt(1, "all"))
      .expect(outcome.result == "success" and stateA.handled == 1 and ledger.decisions.exists(d => d.kind == "cancelled"))

  // ICV6: a rollback loses the recorded gate. The capture waits until a step of its own closes it
  // again on the lease that came back.
  run icv6RollbackRecordsTheGateAgainTest =
    startAt(EXPOSURE_NOW)
      .then(closeGate)
      .then(restorePreClaim)
      .expect(world.gate == "closed" and not(lease.gated))
      .then(closeGate)
      .then(captureBoundary)
      .expect(lease.boundary == 3)

  run icv6CaptureWaitsForTheRecordedGateTest =
    refuses(startAt(EXPOSURE_NOW).then(closeGate).then(restorePreClaim), asked("captureBoundary", "captured"), _ => captureBoundary)

  // ICV6: conservatism ends only after the exposure gate closes and L is captured, and a copy a
  // legacy path showed expires with unknown read state.
  run icv6Exposed = startAt(EXPOSURE_NOW).then(legacyExpose(1))

  run icv6ConservatismWaitsForTheGateTest = refuses(icv6Exposed, asked("endConservatism", "ended"), _ => endConservatism)

  run icv6GateClosed = icv6Exposed.then(closeGate)

  run icv6ClosedGateStopsLegacyExposureTest = refuses(icv6GateClosed, { ...asked("legacyExpose", "shown"), seq: 2 }, q => legacyExpose(q.seq))

  run icv6LegacyStallAndCutTest =
    icv6GateClosed
      .then(captureBoundary)
      .expect(lease.boundary == 3)
      .then(endConservatism)
      .expect(not(lease.conservative) and stateA.exposed == 3)
      .then(ageCopy(1))
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")

  // ICV7: a valid clear and a later receipt before publication change nothing of the frozen notice.
  run icv7FrozenNoticeReplayTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(ageCopy(1))
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")
      .then(nativeEnd("x1"))
      .then(clearOwner("x1"))
      .then(receipt(2))
      .expect(stateA.handled == 2)
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .expect(mailbox.notices.map(n => (n.pub, n.nonce, n.reason, n.readState)) == Set((1, 2, "expired", "unknown")))

  // ICV8: a rollback to a pre-claim lease leaves the record's read state unknown, so its expiry
  // does not claim known unread.
  run icv8PreClaimRestoreTest =
    startAt(INPUTS_NOW)
      .then(inputClaim(1))
      .then(restorePreClaim)
      .expect(bucket.records.get(1).uncertain and stateA.exposed == 0)
      .then(ageCopy(1))
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")

  // ICV8: compaction does not cover a copy whose notice is pending; once the notice is stored it
  // compacts, and the notice stays.
  run icv8PendingNoticeBlocksCompactionTest = refuses(startAt(RETAIN_NOW), { ...asked("compact", "covered"), project: "b" }, q => compact(q.project))

  run icv8CompactionKeepsPendingNoticeTest =
    startAt(RETAIN_NOW)
      .then(storeMarker("b"))
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(compact("b"))
      .expect(stateB.range.through == 5 and mailbox.notices.exists(n => n.pub == 3))

  // The legacy holder's role moves to the lease at a first pair above its legacy epoch; after
  // quiescence no legacy write of the role happens.
  run migrationQuiesced =
    startAt(MIGRATE_NOW)
      .then(legacyClaim("s1", LEASE_PROCESS))
      .then(prepare)
      .then(legacyRelease)
      .then(legacyClaim("s2", LEASE_PROCESS))
      .then(quiesce)

  run migrationQuiescedStopsLegacyWritesTest = refuses(migrationQuiesced, { ...asked("legacyClaim", "claimed"), who: "s1" }, q => legacyClaim(q.who, LEASE_PROCESS))

  // The commit takes the legacy holder at the first held count of the generation, on the listener side,
  // with legacy conservatism still in force.
  run migrationFromTodaysClaimsTest =
    migrationQuiesced
      .then(commitActivation)
      .expect(lease.state == "active" and lease.holder == "s2" and lease.pair == { generation: 1, count: 101 } and world.listener == "closed")
      .expect(lease.side == "listener" and lease.conservative)

  // A restore of the lease bucket advances the object, and the move serves a higher generation
  // than any pair the lease granted.
  run generationRestoreTest =
    startAt(GENERATION_SERVING_NOW)
      .then(leaseClaim("s2"))
      .then(restoreBucket)
      .then(moveBegin)
      .then(moveCopy)
      .then(moveServe(1))
      .expect(replicas.serving and lease.pair == { generation: 3, count: 301 } and ledger.pairs == [{ generation: 1, count: 101 }, { generation: 2, count: 201 }, { generation: 2, count: 202 }, { generation: 3, count: 301 }])

  // A recipient refusal installs its slot, stores its dead-letter record, moves the position, then
  // stores its notice and clears. A handled receipt for the copy answers retry while the slot
  // names it, after the move too, and canonical success with no write once the slot clears.
  run refusalRecorded =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(refuse(1))
      .expect(stateA.slot.kind == "refused" and stateA.slot.seq == 1)
      .then(storeMarker("a"))
      .expect(mailbox.deadLetters == Set({ pub: 1, seq: 1, history: 1, by: FIRST_HOLDER }))

  run refusalNoticeWaitsForTheMoveTest = refuses(refusalRecorded, { ...asked("storeNotice", "refused"), project: "a" }, q => storeNotice(q.project))

  run refusalOrderTest =
    refusalRecorded
      .then(receipt(1))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(refusalMove("a"))
      .expect(stateA.handled == 1)
      .then(receipt(1))
      .expect(outcome.result == "retry")
      .then(storeNotice("a"))
      .expect(mailbox.notices.exists(n => n.pub == 1 and n.reason == "refused"))
      .then(clearSlot("a"))
      .then(receipt(1))
      .expect(outcome.result == "success" and stateA.handled == 1 and not(ledger.decisions.exists(d => d.pub == 1 and d.kind == "handled")))

  // While a refusal holds the slot, a later receipt waits: before its position move, after it, and
  // after its notice, until the slot clears.
  run refusalHoldsLaterReceiptsTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(publish("a"))
      .then(refuse(1))
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(storeMarker("a"))
      .then(refusalMove("a"))
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 1)
      .then(storeNotice("a"))
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 1)
      .then(clearSlot("a"))
      .then(receipt(2))
      .expect(outcome.result == "success" and outcome.credit and stateA.handled == 2)

  // A descriptor covers the trailing marker of the last eligible copy, and that marker is deleted
  // under it.
  run retentionCoversTrailingMarkerTest =
    startAt(RETAIN_NOW)
      .then(compact("a"))
      .expect(stateA.range.through == 4 and stateA.handled == 0)
      .then(compactDelete(4))
      .expect(not(mailbox.entries.get(4).present))

  // The end of legacy conservatism raises E and K of each project to at least L.
  run conservatismEndRaisesExposureAndKTest =
    icv6GateClosed
      .then(captureBoundary)
      .then(endConservatism)
      .expect(PROJECTS.forall(p => lease.projects.get(p).exposed >= 3 and lease.projects.get(p).uncertain >= 3))

  // An object rolled back to generation 1 while the stamp says moving:2 moves to 3: the move
  // counts the stamp's generation, and the copy of no key before it added no generation.
  run rollbackBelowMovingStampTest =
    startAt(GENERATION_ADVANCED_NOW)
      .then(moveBegin)
      .expect(bucket.stamp == { kind: "moving", gen: 2, nonce: 0 })
      .then(moveCopyPartial)
      .expect(not(bucket.generations.keys().contains(2)))
      .then(rollbackObject(O1_MOVING))
      .then(moveBegin)
      .expect(world.object.generation == 3 and world.object.from == 1)

  // Helper 1 of the move to generation 2 serves under its own attempt's nonce; helper 2 holds
  // another.
  run generationServedByHelperOne =
    startAt(GENERATION_ADVANCED_NOW)
      .then(moveBegin)
      .then(moveCopy)
      .expect(replicas.helpers.get(1).stamp == servingStamp(2, 2) and replicas.helpers.get(2).stamp == servingStamp(2, 3))
      .then(moveServe(1))
      .expect(replicas.serving and world.object.stamp == servingStamp(2, 2) and bucket.stamp == servingStamp(2, 2))

  // A later move to the same generation draws new nonces, so its helpers never put an earlier
  // attempt's stamp back.
  run generationLaterMoveDrawsNewNonces =
    generationServedByHelperOne
      .then(rollbackObject(O2_MOVING))
      .then(moveBegin)
      .then(moveResume)
      .expect(replicas.helpers.get(1).stamp == servingStamp(2, 4) and replicas.helpers.get(2).stamp == servingStamp(2, 5))
      .then(moveServe(1))
      .expect(replicas.serving and bucket.stamp == servingStamp(2, 4))
      .then(rollbackObject({ ...O2_MOVING, state: "serving", stamp: servingStamp(2, 2) }))

  // A start that reads the object's old stamp beside the bucket's newer one does not serve.
  run generationOldStampDoesNotServeTest = refuses(generationLaterMoveDrawsNewNonces, asked("startServe", "serving"), _ => startServe)

  // An attempt compares with the stamp that won the object's compare-and-set, so a late helper's
  // stamp ends it.
  run generationLateStampEndsAttemptTest =
    generationServedByHelperOne
      .then(attemptStart)
      .expect(replicas.attempt.stamp == world.object.stamp)
      .then(attemptWrite)
      .expect(outcome.result == "current")
      .then(rollbackObject(O2_MOVING))
      .then(moveBegin)
      .then(moveResume)
      .then(rollbackObject({ ...O2_MOVING, state: "serving", stamp: servingStamp(2, 2) }))
      .then(lateStamp(2))
      .expect(outcome.result == "stamped" and bucket.stamp == servingStamp(2, 6))
      .then(attemptAnswer)
      .expect(outcome.result == "retry" and ledger.answered == Set())

  // A later move puts the same moving stamp again, at a new revision: the helper of the ended move,
  // which acknowledged under the earlier one, puts no stamp back.
  run generationEndedMovePutsNoStampTest =
    generationServedByHelperOne
      .then(rollbackObject(O2_MOVING))
      .then(moveBegin)
      .expect(bucket.stamp == movingStamp(2))
      .then(rollbackObject({ ...O2_MOVING, state: "serving", stamp: servingStamp(2, 2) }))
      .then(lateStamp(2))
      .expect(outcome.result == "refused" and bucket.stamp == movingStamp(2))

  // A generation whose complete key the bucket holds is resumed only once the move's first steps
  // chose its source: a rollback to the raised object undoes that choice.
  run generationResumeWaitsForItsSourceTest =
    refuses(
      startAt(GENERATION_SERVING_NOW).then(rollbackObject(FIRST_OBJECT)).then(startRaise).then(moveBegin)
        .then(rollbackObject({ generation: 2, state: "moving", from: 0, stamp: NO_STAMP })),
      asked("moveResume", "resumed"), _ => moveResume)

  // A helper whose object an outside writer rolled back puts its stamp, and its Replace
  // conflicts; the move starts again and serves a higher generation.
  run generationRollbackConflictsTest =
    startAt(GENERATION_ADVANCED_NOW)
      .then(moveBegin)
      .then(moveCopy)
      .then(rollbackObject(O1_MOVING))
      .then(moveServe(1))
      .expect(outcome.result == "object_conflict" and bucket.stamp == servingStamp(2, 2) and world.object == O1_MOVING and not(replicas.serving))
      .then(moveBegin)
      .expect(world.object.generation == 3 and world.object.from == 2)
      .then(moveCopy)
      .then(moveServe(1))
      .expect(replicas.serving and world.object.generation == 3 and bucket.stamp == world.object.stamp)

  // After the bucket is recreated, a late helper's compare-and-set on its moving stamp is refused.
  run generationLateStampAfterRecreation =
    generationServedByHelperOne
      .then(recreateBucket)
      .then(lateStamp(2))
      .expect(outcome.result == "refused" and bucket.stamp == NO_STAMP)

  run generationLateStampRefusedAfterRecreationTest = refuses(generationLateStampAfterRecreation, asked("startServe", "serving"), _ => startServe)

  // After a recreation, a move with no complete source is a recovery: with no retained copy it
  // writes no lease, and the role reads absent.
  run generationRecoveryWithoutCopyTest =
    startAt(GENERATION_SERVING_NOW)
      .then(recreateBucket)
      .then(startRaise)
      .expect(world.object == { generation: 3, state: "moving", from: 0, stamp: NO_STAMP })
      .then(moveBegin)
      .expect(world.object.generation == 3 and world.object.from == 0)
      .then(moveCopy)
      .expect(outcome.result == "empty" and lease == ABSENT_LEASE and bucket.generations.get(3) == { lease: false, complete: true, writes: Set(), rev: 0 })
      .then(moveServe(1))
      .expect(replicas.serving and lease.state == "absent")

  // With a retained copy, the recovery rebuilds the vacant lease on the listener side,
  // legacy conservative, and the copy's record with unknown read state, which counts as answered
  // from the recovery's end.
  run generationRecoveryWithCopyTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(recreateBucket)
      .then(startRaise)
      .then(moveBegin)
      .then(moveCopy)
      .expect(outcome.result == "copied" and lease == recoveredLease(2) and ledger.pairs == [FIRST_PAIR, { generation: 2, count: 200 }])
      .then(moveServe(1))
      .expect(replicas.serving and lease.pair == { generation: 2, count: 200 } and lease.side == "listener" and lease.conservative)
      .expect(bucket.records.get(1).state == "open" and bucket.records.get(1).uncertain and bucket.records.get(1).answered)

  // After an outside writer rolls the object back to generation 1's serving value, the start
  // raises the object it read by one, to 2; the move's first step finds no key above generation 2
  // apart from its own, so it resumes generation 2, whose complete key the bucket holds.
  run generationRollbackStartRaisesByOneTest =
    startAt(GENERATION_SERVING_NOW)
      .then(rollbackObject(FIRST_OBJECT))
      .then(startRaise)
      .expect(world.object == { generation: 2, state: "moving", from: 0, stamp: NO_STAMP })
      .then(moveBegin)
      .expect(world.object == { generation: 2, state: "moving", from: 1, stamp: NO_STAMP } and bucket.stamp == movingStamp(2))
      .then(moveResume)
      .then(moveServe(1))
      .expect(replicas.serving and world.object.generation == 2 and lease.pair == { generation: 2, count: 201 })

  // An expiry that a rollback to a pre-claim lease lost is kept, as owed, on its stored marker and
  // notice: the message is not decided again, no input claim gets it, and nothing is stored twice.
  run expiryKeptAfterTheRollbackTest =
    startAt(INPUTS_NOW)
      .then(ageCopy(1))
      .then(expire("a"))
      .then(storeMarker("a"))
      .expect(mailbox.entries.get(4) == markerEntry("a", 1, "marker", 4, 1))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(restorePreClaim)
      .expect(bucket.records.get(1).state == "expired" and bucket.records.get(1).owed and stateA.floor == 0)
      .then(inputClaim(1))
      .expect(outcome.result == "expired")
      .then(installOwed(1))
      .expect(stateA.floor == 1 and stateA.slot.marker and stateA.slot.notice)
      .then(clearSlot("a"))
      .expect(not(bucket.records.get(1).owed) and mailbox.tail == 4 and mailbox.notices.size() == 1)

  // An owed decision takes no slot and no position while an earlier copy of its project is unread.
  run owedDecisionWaitsBehindAnUnreadCopy =
    startAt(INPUTS_NOW)
      .then(receipt(1))
      .then(ageCopy(1))
      .then(ageCopy(2))
      .then(expire("a"))
      .then(storeMarker("a"))
      .then(storeNotice("a"))
      .then(clearSlot("a"))
      .then(restorePreClaim)
      .expect(bucket.records.get(2).owed and bucket.records.get(1).state == "open")

  run owedDecisionTakesNoSlotTest = refuses(owedDecisionWaitsBehindAnUnreadCopy, { ...asked("installOwed", "installed"), pub: 2 }, q => installOwed(q.pub))

  run owedDecisionFollowsTheReceiptTest =
    owedDecisionWaitsBehindAnUnreadCopy
      .then(receipt(1))
      .then(installOwed(2))
      .expect(stateA.floor == 2 and stateA.handled == 1)
      .then(clearSlot("a"))
      .expect(mailbox.notices.size() == 1)

  // The bucket comes back from a copy older than an expiry and a refusal whose evidence and notices
  // the other stores still hold. Before the role serves, each record owes that decision; the slot
  // then takes each once, the expiry only after the earlier copy, whose receipt was lost, is
  // received again, and no sender is told twice.
  run decidedInAnotherStore =
    startAt(DECIDED_NOW)
      .then(restoreBoth(4))
      .then(reconcileRecord(2))
      .expect(bucket.records.get(2).state == "expired" and bucket.records.get(2).owed)
      .then(reconcileRecord(3))
      .expect(bucket.records.get(3).state == "refused" and bucket.records.get(3).owed)
      .then(recoveryDone)
      .expect(mailbox.tail == 4 and stateA.floor == 0 and stateB.handled == 0)

  run decidedInAnotherStoreIsNotRefusedAgainTest =
    decidedInAnotherStore
      .then(refuse(3))
      .expect(outcome.result == "retry" and stateB.slot == EMPTY_SLOT)

  run decidedInAnotherStoreWaitsForTheUnreadCopyTest = refuses(decidedInAnotherStore, { ...asked("installOwed", "installed"), pub: 2 }, q => installOwed(q.pub))

  run decidedInAnotherStoreIsKeptTest =
    decidedInAnotherStore
      .then(installOwed(3))
      .then(refusalMove("b"))
      .then(clearSlot("b"))
      .then(receipt(1))
      .then(installOwed(2))
      .then(clearSlot("a"))
      .expect(stateA.floor == 2 and stateB.handled == 3 and mailbox.notices.size() == 2 and mailbox.tail == 4)
      .expect(bucket.records.keys().forall(pub => not(bucket.records.get(pub).owed)))

  // The same with the stream back below the expiry's marker and the refused copy: the expiry gets
  // its marker again, and the refusal one lost marker, which its position move passes.
  run decidedInAnotherStoreGetsItsEvidenceTest =
    startAt(DECIDED_NOW)
      .then(restoreBoth(2))
      .then(reconcileRecord(2))
      .then(reconcileRecord(3))
      .expect(mailbox.entries.get(3) == markerEntry("b", 3, "loss", 3, 2) and bucket.records.get(3).history == 2)
      .then(recoveryDone)
      .then(receipt(1))
      .then(installOwed(2))
      .then(storeMarker("a"))
      .expect(mailbox.entries.get(4) == markerEntry("a", 2, "marker", 4, 2))
      .then(clearSlot("a"))
      .then(installOwed(3))
      .then(refusalMove("b"))
      .then(clearSlot("b"))
      .expect(stateB.handled == 3 and mailbox.notices.size() == 2)

  // An empty bucket keeps the same decisions: a rebuilt record is looked at as a carried one is.
  run decidedInAnotherStoreWithNoRecordTest =
    startAt(DECIDED_NOW)
      .then(recreateLeaseBucket)
      .then(reconcileOrphan(1))
      .then(reconcileOrphan(2))
      .then(reconcileOrphan(3))
      .then(reconcileOrphan(5))
      .then(reconcileRecord(2))
      .then(reconcileRecord(3))
      .then(recoveryDone)
      .expect(bucket.records.get(1).state == "open" and bucket.records.get(2).state == "expired" and bucket.records.get(3).state == "refused")

  // Compaction keeps the last stored record of each role mailbox subject: project a's trailing
  // marker stays, though project b's copy comes after it.
  run retentionWidenedOverTrailingMarker =
    startAt(RETAIN_NOW)
      .then(ageCopy(6))
      .then(compact("a"))
      .expect(stateA.range.through == 7)
      .then(compactDelete(6))
      .expect(not(mailbox.entries.get(6).present))

  run retentionKeepsEachSubjectsAnchorTest = refuses(retentionWidenedOverTrailingMarker, { ...asked("compactDelete", "deleted"), seq: 7 }, q => compactDelete(q.seq))

  // Project b's first copy is refused and settled; its second copy's refusal is pending with its
  // dead-letter record when the stream comes back below both. The pending refusal keeps its
  // reason, nonce and dead-letter record.
  run refusalAboveTail =
    startAt(RECOVER_NOW)
      .then(refuse(3))
      .then(storeMarker("b"))
      .then(refusalMove("b"))
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(refuse(4))
      .expect(stateB.slot.kind == "refused" and stateB.slot.seq == 4 and stateB.slot.nonce == 3)
      .then(storeMarker("b"))
      .then(restoreStream(2))
      .expect(replicas.recovering and stateB.handled == 2 and stateB.slot.seq == 4 and mailbox.deadLetters.map(x => x.pub) == Set(3, 4))

  // Recovery takes the evidence of pending slots before it decides any loss.
  run refusalAboveTailEvidenceFirstTest = refuses(refusalAboveTail, { ...asked("reconcileRecord", "lost"), pub: 5 }, q => reconcileRecord(q.pub))

  // Recovery stores one current-history lost marker, which the slot records; once the role
  // serves, the move passes that marker's sequence, never the old one, the notice keeps the
  // committed nonce, and no second decision is made. The settled refusal gets a lost marker of its
  // own, which a later move passes.
  run refusalAboveTailMovesPastLostMarkerTest =
    refusalAboveTail
      .then(pendingEvidence("b"))
      .expect(mailbox.entries.get(3) == markerEntry("b", 4, "loss", 3, 2) and stateB.slot.seq == 3 and stateB.slot.nonce == 3 and stateB.slot.marker)
      .then(reconcileRecord(3))
      .expect(mailbox.entries.get(4) == markerEntry("b", 3, "loss", 4, 2) and bucket.records.get(3).owed)
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(refusalMove("b"))
      .expect(stateB.handled == 3)
      .then(storeNotice("b"))
      .expect(mailbox.notices.exists(n => n.pub == 4 and n.nonce == 3 and n.reason == "refused"))
      .then(clearSlot("b"))
      .expect(ledger.decisions.filter(d => d.pub == 4) == Set({ ...decision(4, "b", "refused", "", 3), by: FIRST_HOLDER }) and mailbox.deadLetters.map(x => x.pub) == Set(3, 4))
      .then(installOwed(3))
      .then(refusalMove("b"))
      .expect(stateB.handled == 4)
      .then(clearSlot("b"))
      .expect(mailbox.notices.filter(n => n.pub == 3).size() == 1 and not(bucket.records.get(3).owed))

  // The recovered refusal holds a later receipt though its copy is gone from the stream: no stored
  // copy blocks the prefix, and the slot does.
  run refusalAboveTailHoldsLaterReceiptsTest =
    refusalAboveTail
      .then(pendingEvidence("b"))
      .then(reconcileRecord(3))
      .then(reconcileRecord(5))
      .then(recoveryDone)
      .then(publish("b"))
      .then(receipt(6))
      .expect(outcome.result == "retry" and stateB.slot.seq == 3 and stateB.handled == 2)
}
