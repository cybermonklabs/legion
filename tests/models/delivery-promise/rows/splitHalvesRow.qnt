module splitHalvesRow {
  import promise.* from "../delivery_promise"

  action init = initProfile("splitHalves")
  action step = systemStep

  invariant splitHalves = splitHalvesHolds
  observation registerBeforeSeen = env.cut.k >= 0 and not(env.cut.spent.contains("register"))
  observation registerAfterSeen = env.cut.k >= 0 and env.cut.spent.contains("register")
  observation publishBeforeSeen = env.cut.k >= 0 and not(env.cut.spent.contains("publish"))
  observation publishAfterSeen = env.cut.k >= 0 and env.cut.spent.contains("publish")
  observation recordsKeptSeen = env.cut.k >= 0 and env.cut.kept
  observation recordsLostSeen = env.cut.k >= 0 and not(env.cut.kept)
  observation keepZeroSeen = env.cut.k == 0
  observation keepAboveZeroSeen = env.cut.k > 0
  observation keepAtMostOneSeen = env.cut.k >= 0 and env.cut.k <= 1
  observation keepAboveOneSeen = env.cut.k > 1
  observation keepAtMostTwoSeen = env.cut.k >= 0 and env.cut.k <= 2
  observation keepAboveTwoSeen = env.cut.k > 2
  observation streamsRestoreSeen = restoreCutSeen("streams")
  observation notificationsRestoreSeen = restoreCutSeen("notifications")
  observation fanoutRestoreSeen = restoreCutSeen("fanout")
  observation fanoutRecordsKeptSeen = restoreCutSeen("fanout") and env.cut.kept
}
