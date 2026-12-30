module lease_mark_schedules_test {
  import lease_mark_schedules.* from "./lease_mark_schedules"
  import lease_marks.* from "./lease_marks"
  import lease_mark_log.* from "./lease_mark_log"
  import lease_log.* from "./lease_log"
  import lease_control_state.* from "./lease_control_state"
  import role_epoch_lease_steps.* from "./role_epoch_lease"
  import lease_replica.* from "./lease_replica"
  import lease_expiry.* from "./lease_expiry"
  import lease_retention.* from "./lease_retention"

  run markedHolderClaimAndReapTest = initMarkCase("suspend", 0)
    .then(applySuspend(1, 1, Set("a")))
    .then(markClaim("s2", "p1", "soft", 0)).expect(suspendMarkClaims and lease.holder == "s1")
    .then(markReap(0)).expect(suspendMarkClaims and lease.holder == "s1")
    .then(markClaim("s2", "p1", "hard", 0)).expect(suspendMarkClaims and lease.holder == "s2")
  run endedMarkRestoresOrdinaryClaimTest = initMarkCase("suspend", 3)
    .then(applySuspend(1, 1, Set("a"))).then(endSuspend(1, 1))
    .then(markClaim("s2", "p1", "soft", 0)).expect(suspendMarkClaims and lease.holder == "s2")
  run twoMarksAndSameNRewriteTest = initMarkCase("suspend", 3)
    .then(markAdmit("a")).then(markCopy(1)).then(markIndex(1)).then(markStored(1, 0))
    .then(markAdmit("b")).then(markCopy(2)).then(markIndex(2)).then(markStored(2, 0))
    .then(applySuspend(1, 1, Set("a"))).then(learnMark(0)).expect(suspendMarkWakes and marks.wakes.size() == 1)
    .then(endSuspend(1, 1)).then(applySuspend(1, 2, Set("b"))).then(learnMark(0))
    .expect(suspendMarkWakes and marks.wakes.size() == 2)
    .then(rewriteSuspend).then(learnMark(0)).expect(suspendMarkWakes and marks.wakes.size() == 2)
  run indexThenCompareAndSetWakesTest = initMarkCase("markread", 4)
    .then(markAdmit("a")).then(markCopy(1)).then(applySuspend(1, 1, Set("a")))
    .then(noneWaits(0)).expect(P0)
    .then(markIndex(1)).then(markStored(1, 0)).expect(P1a and marks.wakes.size() == 1)
  run fullBucketRefusesEveryFreshDecisionTest = initMarkCase("markread", 15)
    .then(readSuspend(0, "cached")).then(markFull(true))
    .then(markClaim("s2", "p1", "soft", 0)).expect(P4 and lease.holder == "s1")
    .then(endMarkUnreadability).then(retrySoftClaim(0)).expect(P4 and lease.holder == "s2")
  pure def expiryFixture(n: Now): Now = {
    val sl = { ...EMPTY_SLOT, kind: "expired", seq: 1, pub: 1, nonce: 7, readState: "unread" }
    val l = { ...n.lease, projects: n.lease.projects.setBy("a", pr => { ...pr, floor: 1, slot: sl }) }
    val r = { ...openRecord("a", 1, n.mailbox.history), state: "expired", answered: true }
    {
      ...n, lease: l,
      mailbox: { ...n.mailbox, tail: 1, entries: Map(1 -> { ...copyEntry("a", 1, 1), history: n.mailbox.history }) },
      bucket: { ...n.bucket, pubs: 1, records: Map(1 -> r) },
      ledger: decide(n.ledger, 1, "a", "expired", "unread", 7),
    }
  }
  run chainedPendingHelpersUseTheirArgumentTest = initMarkCase("markread", 14).expect({
    val n = expiryFixture(now)
    val marker = markerStored(n, "a")
    val notice = noticeStored(marker, "a")
    val clear = slotCleared(notice, "a")
    val purge = admissionPurged(clear, 1)
    all {
      now.mailbox.tail == 0, markerDue(n, "a"), marker.mailbox.tail == 2,
      marker.outcome == { ...outcomeOf("storeMarker", "expired", n.lease), project: "a", seq: 1, pub: 1 },
      noticeDue(marker, "a"), notice.mailbox.notices.size() == 1,
      notice.outcome == { ...outcomeOf("storeNotice", "expired", marker.lease), project: "a", seq: 1, pub: 1 },
      clearDue(notice, "a"), clear.lease.projects.get("a").slot == EMPTY_SLOT,
      clear.bucket.records.get(1).ended, clear.lease.rev == n.lease.rev + 1,
      clear.outcome == { ...outcomeOf("clearSlot", "expired", notice.lease), project: "a", seq: 1, pub: 1 },
      purgeDue(clear, 1), not(purge.bucket.records.keys().contains(1)), purge.bucket.purged.contains(1),
      purge.outcome == { ...outcomeOf("purgeAdmission", "purged", clear.lease), project: "a", seq: 1, pub: 1 },
    }
  })
  // Each step keeps the CONTROL state, as in the composed model, since the safety of a pass reads it.
  run minuteDrainsExpiryInDurableOrderTest = all { initMarkCase("markread", 14), controls' = NO_CONTROLS }
    .then(all { markAdmit("a"), controls' = controls }).then(all { markCopy(1), controls' = controls })
    .then(all { markIndex(1), controls' = controls }).then(all { markStored(1, 0), controls' = controls })
    .then(all { expireMarkMail(1), controls' = controls }).then(all { minutePass(0), controls' = controls })
    .expect(all {
      marks.witness.length() == 4,
      marks.witness[0].step == "passStart",
      marks.witness[1].step == "storeMarker",
      marks.witness[1].mailbox.tail == 2,
      marks.witness[1].lease.projects.get("a").slot.kind == "expired",
      marks.witness[2].step == "storeNotice",
      not(marks.witness[2].bucket.records.get(1).ended),
      marks.witness[3].step == "clearSlot",
      marks.witness[3].bucket.records.get(1).ended,
      marks.witness[3].lease.projects.get("a").slot == EMPTY_SLOT,
      bucket.records.keys().contains(1), minutePassSafety,
    })
    .then(all { minutePass(0), controls' = controls })
    .expect(bucket.records.keys().contains(1) and marks.witness.length() == 1 and minutePassSafety)
  run minuteHoldsNoticeOnItsStartReadTest = initMarkCase("markread", 14).expect({
    val n = expiryFixture(now)
    val held = { ...n, bucket: { ...n.bucket, records: n.bucket.records.setBy(1, r => { ...r, state: "accepting" }) } }
    val result = passPendingProject({ current: n, witness: [] }, held, "a")
    all {
      result.witness.length() == 1, result.witness[0].step == "storeMarker",
      result.current.mailbox.notices == Set(),
      result.current.lease.projects.get("a").slot.kind == "expired",
    }
  })
  run minuteOnlyPurgesAnInitiallySettledAnswerTest = initMarkCase("markread", 14).expect({
    val n = expiryFixture(now)
    val mail = {
      project: "a", stage: "stored", seq: 1, admitted: NO_SUSPEND, storedAt: 1,
      wakePending: false, answerEnded: true, ignored: false,
    }
    val start = { ...n, replicas: { ...n.replicas, marks: { ...n.replicas.marks, mail: Map(1 -> mail) } } }
    val first = minuteRun(start, start.replicas.marks, true)
    val later = minuteRun(first.current, first.current.replicas.marks, true)
    all {
      first.current.bucket.records.keys().contains(1),
      first.current.bucket.records.get(1).ended,
      not(later.current.bucket.records.keys().contains(1)),
      later.current.bucket.purged.contains(1),
      later.witness[later.witness.length() - 1].step == "purgeAdmission",
    }
  })
}
