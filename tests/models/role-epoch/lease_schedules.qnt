// The six retention schedules and the input-claim schedules ICV1 to ICV8, each a run of the
// composed model that reaches it, with the migration from today's claims and a generation
// recovery.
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
  import role_epoch_lease_steps.* from "./role_epoch_lease"
  import role_epoch as R from "./role_epoch"

  // A schedule starts from today's claims and the lease state start. It assigns no focus: its
  // steps are named, so no focus chooses among them.
  action startAt(start: Now): bool = all { R::init, apply(start) }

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

  // Schedule 3: the earlier copy is stored and its index key is not yet written; the later
  // receipt still finds the stored copy and retries until the earlier one is decided.
  run schedule3EarlierCopyWithoutIndexTest =
    startAt(RECEIPTS_NOW)
      .then(publish("a"))
      .then(publish("a"))
      .then(writeIndex(2))
      .then(receipt(2))
      .expect(outcome.result == "retry" and stateA.handled == 0)
      .then(writeIndex(1))
      .then(receipt(1))
      .expect(outcome.result == "success" and stateA.handled == 1)
      .then(receipt(2))
      .expect(outcome.result == "success" and stateA.handled == 2)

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
      .then(publish("a"))
      .then(deliver("a"))
      .then(deliver("a"))
      .then(deliver("a"))
      .expect(world.host.log == [{ pub: 1, project: "a", kind: "gap" }, { pub: 1, project: "a", kind: "gap" }, { pub: 2, project: "a", kind: "data" }])
      .expect(mailbox.notices.size() == 1)

  // Schedule 5: the stream comes back below project b's three copies; each unsettled record gets
  // one loss decision with unknown read state and a current-history loss marker at its own
  // sequence before new mail.
  run schedule5RestoreBelowOldMessagesTest =
    startAt(RECOVER_NOW)
      .then(restoreStream(2))
      .expect(replicas.recovering and mailbox.history == 2 and mailbox.tail == 2)
      .then(reconcileRecord(5))
      .expect(stateB.slot.kind == "lost" and stateB.slot.readState == "unknown")
      .then(storeMarker("b"))
      .expect(mailbox.entries.get(3).kind == "loss" and mailbox.entries.get(3).gapSeq == 3)
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(reconcileRecord(4))
      .then(storeMarker("b"))
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(reconcileRecord(3))
      .then(storeMarker("b"))
      .then(storeNotice("b"))
      .then(clearSlot("b"))
      .then(recoveryDone)
      .then(publish("b"))
      .expect(outcome.seq == 6 and mailbox.notices.filter(n => n.reason == "lost").size() == 3)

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
      .then(recoveryDone)
      .expect(bucket.records.keys().forall(pub => bucket.records.get(pub).uncertain))
      .expect(lease.holder == "" and lease.pair == { generation: 2, count: 0 } and stateA.handled == 0)
      .then(ageCopy(1))
      .then(expire("a"))
      .expect(stateA.slot.readState == "unknown")

  // Schedule 5: the stream comes back below a committed expiry whose marker was never stored;
  // the expiry keeps its reason and notice id, gains one current-history loss marker, and no
  // second sender decision.
  run schedule5PendingWinnerTest =
    startAt(RECOVER_NOW)
      .then(restoreStream(1))
      .then(storeMarker("a"))
      .expect(mailbox.entries.get(2).kind == "loss" and mailbox.entries.get(2).gapSeq == 2)
      .then(storeNotice("a"))
      .expect(mailbox.notices == Set({ pub: 2, nonce: 1, reason: "expired", readState: "unread" }))
      .expect(ledger.decisions.filter(d => d.pub == 2).size() == 1)

  // Schedule 5: the bucket's copy predates the last admission and the stream comes back below
  // its copy; a retry of that publication is decided fresh under the new generation.
  run schedule5FreshRetryTest =
    startAt(RECOVER_NOW)
      .then(restoreBoth(4))
      .then(recoveryDone)
      .then(retrySend(5))
      .expect(outcome.result == "stored" and outcome.generation == 2 and mailbox.entries.get(outcome.seq).pub == 5)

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

  run schedule6OneSlotPerProjectTest = schedule6FirstExpiry.then(expire("a").fail())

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
      .then(receipt(3))
      .expect(stateA.handled == 3 and mailbox.notices.map(n => n.pub) == Set(1, 2))

  // Schedule 6: a receipt's prefix spans more than one page; another project's receipt changes
  // the whole lease revision, and the continuation still completes within the pages it spans.
  run schedule6BoundedContinuationTest =
    startAt(SCAN_NOW)
      .then(scanStart(3))
      .then(scanPage)
      .then(receipt(1))
      .then(scanPage)
      .then(scanPage)
      .expect(stateA.handled == 3 and ledger.pages <= ledger.span and replicas.scan.target == 0)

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
      .expect(outcome.result == "refused")
      .then(clearOwner("x2"))
      .expect(outcome.result == "refused" and stateA.uncertain == 2)
      .then(nativeAdmit("x2"))
      .then(completeAttempt("x2"))
      .expect(outcome.result == "refused" and stateA.handled == 1)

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
      .expect(outcome.result == "refused" and stateA.owner.attempt == "x2" and stateA.exposed == 2)
      .then(claimInput("replayClaim", "s1", FIRST_PAIR, "x1", 1))
      .expect(outcome.result == "authorized" and stateA.owner.attempt == "x1" and stateA.uncertain == 2)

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
      .expect(outcome.result == "refused")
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

  // ICV6: conservatism ends only after the exposure gate closes and L is captured, and a copy a
  // legacy path showed expires with unknown read state.
  run icv6Exposed = startAt(EXPOSURE_NOW).then(legacyExpose(1))

  run icv6ConservatismWaitsForTheGateTest = icv6Exposed.then(endConservatism.fail())

  run icv6GateClosed = icv6Exposed.then(closeGate)

  run icv6ClosedGateStopsLegacyExposureTest = icv6GateClosed.then(legacyExpose(2).fail())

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
      .expect(mailbox.notices == Set({ pub: 1, nonce: 2, reason: "expired", readState: "unknown" }))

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
  run icv8PendingNoticeBlocksCompactionTest = startAt(RETAIN_NOW).then(compact("b").fail())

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

  run migrationQuiescedStopsLegacyWritesTest = migrationQuiesced.then(legacyClaim("s1", LEASE_PROCESS).fail())

  run migrationFromTodaysClaimsTest =
    migrationQuiesced
      .then(commitActivation)
      .expect(lease.state == "active" and lease.holder == "s2" and lease.pair == { generation: 1, count: 1 } and world.listener == "closed")

  // A restore of the lease bucket advances the object, and the move serves a higher generation
  // than any pair the lease granted.
  run generationRestoreTest =
    startAt(GENERATION_SERVING_NOW)
      .then(leaseClaim("s2"))
      .then(restoreBucket)
      .then(moveBegin)
      .then(moveCopy)
      .then(moveServe(1))
      .expect(replicas.serving and lease.pair == { generation: 3, count: 1 } and ledger.pairs == [{ generation: 1, count: 1 }, { generation: 2, count: 1 }, { generation: 2, count: 2 }, { generation: 3, count: 1 }])
}
