module review_regressions_test {
  import stall_notice_envoy(
    PRS = Set("A"), READS = Set(true), MAX_HEAD = 2, MAX_BASE = 3,
    MAX_LOST = 1, MAX_REPEAT = 1, MAX_CLOSE = 1, MAX_OFFLINE = 1,
    MAX_LEAVE = 1, MAX_SUBSCRIBE = 1, MAX_CRASH = 1,
  ).* from "./stall_notice_envoy"

  action start = initWith(Map("A" -> true), Map("A" -> true), Map("A" -> true), true)
  run readNow = readStart("A").then(applyAnswer("A"))
  run confirm = compute("A").then(readNow).then(tick).then(tick).then(readNow)
  run firstReceipt = start.then(applyHeadEvent("A")).then(confirm)
    .then(publish("A")).then(deliverWith("A",0))

  run reopenedSurvivesClosedAnswerTest = start.then(applyHeadEvent("A"))
    .then(close("A")).then(readStart("A")).then(reopen("A"))
    .then(applyHeadEvent("A")).then(applyAnswer("A"))
    .expect(rec.get("A").owed and not(rec.get("A").closed) and noTriggerLost)

  run recurringConflictStandsTest = firstReceipt
    .then(pushBaseWith(Map("A" -> false), false)).then(applyBaseEvent)
    .then(compute("A")).then(readNow)
    .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(confirm)
    .expect(rec.get("A").standing == 0 and rec.get("A").pending == -1 and onceForEachHead)

  run crashThenNewSessionTest = start.then(applyHeadEvent("A")).then(confirm)
    .then(crashOnPublish("A")).then(deliverWith("A", 0))
    .then(leave("A")).then(subscribe("A")).then(publish("A")).then(deliverWith("A",0))
    .expect(watch.receipts.contains(("A",1,0)) and watch.receipts.contains(("A",2,0)))

  // The first session's receipt cannot discharge the second session's obligation.
  run firstReceiptDoesNotTellSecondSessionTest = firstReceipt
    .then(leave("A")).then(subscribe("A"))
    .expect(watch.receipts.contains(("A",1,0)) and not(received("A",2,0)) and not(currentReceipts))

  run newSubscriberRefreshesCleanRecordTest = start.then(applyHeadEvent("A"))
    .then(pushBaseWith(Map("A" -> false),false)).then(compute("A")).then(readNow)
    .then(leave("A")).then(subscribe("A")).then(scan("A"))
    .expect(rec.get("A").owed)

  run returningShaKeepsSentIdentityTest = firstReceipt
    .then(pushHeadWith("A",true,false)).then(applyHeadEvent("A")).then(confirm)
    .then(publish("A")).then(deliverWith("A",1))
    .then(returnToHead("A",0)).then(applyHeadEvent("A")).then(confirm)
    .expect(rec.get("A").standing == 0 and rec.get("A").pending == -1 and inbox.get("A") == Set() and onceForEachHead)

  run normalStreamExpiryKeepsSentIdentityTest = firstReceipt.then(expireSettledStream("A"))
    .then(sameHeadEvent("A")).then(applyHeadEvent("A")).then(readNow)
    .expect(rec.get("A").history.contains((0,1)) and rec.get("A").pending == -1 and stream.get("A") == Set())

  // Negative control: the old policy expires an open PR's identity and permits a duplicate.
  run openIdentityExpiryCanRepeatTest = firstReceipt.then(expireOpenIdentity("A"))
    .then(scan("A")).then(readNow).then(tick).then(tick).then(readNow)
    .then(publish("A")).then(deliverWith("A",0))
    .expect(env.spent.expiry == 1 and not(onceForEachHead))

  run recoveryPastDuplicateWindowCanRepeatTest = start.then(applyHeadEvent("A")).then(confirm)
    .then(crashOnPublish("A")).then(deliverWith("A",0))
    .then(recoverPastDuplicateWindow("A")).then(publish("A")).then(deliverWith("A",0))
    .expect(env.spent.lateRecovery == 1 and not(onceForEachHead))

  run unknownRetainsObligationTest = start.then(applyHeadEvent("A")).then(readNow)
    .then(tick).then(readNow).then(tick).then(readNow)
    .expect(rec.get("A").owed and rec.get("A").ladder)

  run noSubscribersStopRetriesAfterLeaseTest = start.then(scan("A")).then(readNow)
    .then(leave("A")).then(tick).then(tick).then(tick)
    .expect(rec.get("A").interest == 0 and not(due(rec.get("A"))))



  run existingPublicationIsNotALateCopyTest = start.then(applyHeadEvent("A")).then(confirm)
    .then(crashOnPublish("A")).then(close("A")).then(applyHeadEvent("A")).then(readNow)
    .then(reopen("A")).then(applyHeadEvent("A")).then(confirm)
    .then(copyToLateSubscriber("A")).then(deliverWith("A",0))
    .expect(not(lateSubscriberTold))

  run retentionDropsCopyAttributionTest = firstReceipt.then(leave("A")).then(subscribe("A"))
    .then(copyToLateSubscriber("A")).then(expireOpenIdentity("A"))
    .expect(watch.copied.get("A") == Set())

  run unknownRetry = tick.then(scan("A")).then(readNow)
  run fiveUnknownRetries = unknownRetry.then(unknownRetry).then(unknownRetry).then(unknownRetry).then(unknownRetry)
  run twentyFiveUnknownAnswersKeepInterestTest = start.then(scan("A")).then(readNow)
    .then(fiveUnknownRetries).then(fiveUnknownRetries).then(fiveUnknownRetries)
    .then(fiveUnknownRetries).then(fiveUnknownRetries)
    .expect(rec.get("A").owed and rec.get("A").ladder and rec.get("A").interest == 3)

  run crashRecoveryRetainsAbsentRecipientTest = start.then(applyHeadEvent("A")).then(confirm)
    .then(crashOnPublish("A")).then(deliverWith("A",0)).then(leave("A")).then(subscribe("A"))
    .then(publish("A"))
    .expect(rec.get("A").history.contains((0,1)) and rec.get("A").history.contains((0,2)))

  run closedIdentityRemainsBeforeBoundTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .expect(rec.get("A").kept and rec.get("A").closeAge == 0 and rec.get("A").history.contains((0,1)))

  run mergedIdentityIsPrunedTest = firstReceipt.then(merge("A")).then(applyHeadEvent("A")).then(prune("A"))
    .expect(not(rec.get("A").kept) and env.retired.contains("A"))

  run observedReopenPreventsPruningTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(reopen("A")).then(applyHeadEvent("A"))
    .expect(rec.get("A").closeAge == -1 and not(rec.get("A").merged) and rec.get("A").history.contains((0,1)))

  run closedCompactionKeepsReopenIdentityTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(prune("A")).then(reopen("A")).then(applyHeadEvent("A"))
    .then(confirm).expect(rec.get("A").history.contains((0,1)) and rec.get("A").pending < 0 and onceForEachHead)

  run reopenBeforeClosedCompactionKeepsIdentityTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(reopen("A")).then(prune("A")).then(applyHeadEvent("A"))
    .then(confirm).expect(rec.get("A").history.contains((0,1)) and rec.get("A").pending < 0 and onceForEachHead)

  run liveSubscriberRefreshPrecedesLeaseExpiryTest = start.then(applyHeadEvent("A"))
    .then(compute("A")).then(scan("A")).then(readNow).then(tick).then(tick)
    .expect(not(scanBeforeLeaseExpiry) and due(rec.get("A")))
    .then(scan("A")).expect(scanBeforeLeaseExpiry and due(rec.get("A")))
    .then(tick).expect(rec.get("A").interest == 2 and subscriberLeaseLive)

  run missingScanDeadlineCanStarveReadTest = initWithLimits(Map("A"->true),Map("A"->true),Map("A"->true),true,
      {...maximumLimits,scanDeadline:false})
    .then(applyHeadEvent("A")).then(compute("A")).then(scan("A")).then(tick).then(tick).then(tick)
    .expect(rec.get("A").interest == 0 and watch.receipts.size() == 0 and watch.bad.contains("subscriberLeaseLive"))
    .then(scan("A")).then(tick).then(tick).then(tick)
    .expect(rec.get("A").interest == 0 and watch.receipts.size() == 0)

  run inactiveHeadPushCannotHideANewHeadFromNextSessionTest = firstReceipt
    .then(leave("A")).then(pushHeadWith("A",true,false)).then(applyHeadEvent("A"))
    .expect(knownTriggersBlockStaleCopies and not(due(rec.get("A"))))
    .then(subscribe("A")).then(scan("A")).expect(rec.get("A").owed)
    .then(confirm).then(publish("A")).then(deliverWith("A",1))
    .expect(received("A",2,1) and onceForEachHead)

  run inactiveBasePushCannotCopyAClearedConflictTest = firstReceipt
    .then(leave("A")).then(pushBaseWith(Map("A"->false),false)).then(applyBaseEvent)
    .expect(knownTriggersBlockStaleCopies and not(due(rec.get("A"))))
    .then(subscribe("A")).then(scan("A")).expect(rec.get("A").owed)
    .then(compute("A")).then(readNow).expect(rec.get("A").standing < 0 and not(received("A",2,0)))

  run inactiveObservedReopenCancelsRetirementTest = firstReceipt
    .then(close("A")).then(applyHeadEvent("A")).then(leave("A"))
    .then(reopen("A")).then(applyHeadEvent("A"))
    .expect(rec.get("A").kept and rec.get("A").closeAge == -1 and not(due(rec.get("A"))))
  run closedRetirementKeepsSentIdentityTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(prune("A"))
    .expect(rec.get("A").history.contains((0,1)))

  run closedRetirementKeepsReceiptObserverTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(prune("A"))
    .expect(watch.receipts.contains(("A",1,0)) and watch.told.get("A").contains(0))

  action forgetCompactedDeliveryHistory = all {
    rec'=rec.set("A",{...rec.get("A"),history:Set(),reached:Set()}),
    gh'=gh,net'=net,inflight'=inflight,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,env'=env,watch'=watch,
  }

  // Keep the head decision, lose only sent sessions: only the second receipt can flag this fault.
  run closedIdentityLossCannotHideDuplicateReceiptTest = firstReceipt.then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(prune("A")).then(forgetCompactedDeliveryHistory)
    .then(reopen("A")).then(applyHeadEvent("A")).then(confirm)
    .then(copyToLateSubscriber("A")).then(deliverWith("A",0))
    .expect(not(onceForEachHead) and watch.receipts.contains(("A",1,0)))

  run closedCompactionRestartsConfirmationClockTest = start.then(compute("A")).then(applyHeadEvent("A"))
    .then(readStart("A")).then(close("A")).then(applyAnswer("A")).then(applyHeadEvent("A"))
    .then(reopen("A")).then(compute("A")).then(closedRetentionPasses("A")).then(prune("A"))
    .then(applyHeadEvent("A")).then(scan("A")).then(tick).then(tick).then(readNow)
    .expect(toldInTime and rec.get("A").pending < 0)
    .then(scan("A")).then(tick).then(tick).then(readNow)
    .expect(toldInTime and rec.get("A").pending == 0)

  run lateRecoveryCannotHideDuplicateReceiptTest = start.then(applyHeadEvent("A")).then(confirm)
    .then(crashOnPublish("A")).then(deliverWith("A",0))
    .then(recoverPastDuplicateWindow("A")).then(publish("A")).then(deliverWith("A",0))
    .expect(not(onceForEachHead))

  run unreadExpiryIsObservableTest = firstReceipt.then(leave("A")).then(subscribe("A"))
    .then(copyToLateSubscriber("A")).then(close("A")).then(applyHeadEvent("A"))
    .then(closedRetentionPasses("A")).then(prune("A"))
    .expect(watch.seen.contains("expiredUnreadCopy") and watch.receipts.contains(("A",1,0))
      and not(received("A",2,0)) and rec.get("A").history.contains((0,2)))

}
