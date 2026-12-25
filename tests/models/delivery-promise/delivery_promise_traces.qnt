module deliveredTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("window")
  action step = traceStep(settledWith("delivered"))
}

module retentionTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("absence")
  action step = traceStep(settledWith("retention"))
}

module storeLossTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("restore")
  action step = traceStep(settledWith("store_loss"))
}

module contextRetiredTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("absence")
  action step = traceStep(settledWith("context_retired"))
}

module repositoryWithheldTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("authority")
  action step = traceStep(settledWith("repository_withheld"))
}

module restartTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("restartRestore")
  action step = traceStep(settledWith("delivered") and mailbox.sid > 1)
}

module forcedRestartTrace {
  import promise.* from "./delivery_promise"
  var fencedOutSeen: bool
  action init = all { initProfile("restartRestore"), fencedOutSeen' = false }
  action step = all {
    traceStep(fencedOutSeen and settledWith("delivered") and mailbox.sid > 1 and mailbox.restoredThrough <= 2),
    fencedOutSeen' = (fencedOutSeen or fencedOut),
  }
}

module notificationsRelandedTrace {
  import promise.* from "./delivery_promise"
  action init = initProfile("notificationsRestore")
  action step = traceStep(settled and client("N").st == "up" and everything.exists(i => src(i).lost and src(i).kind == "register"))
}

module notificationsAgainTrace {
  import promise.* from "./delivery_promise"
  var againSeen: bool
  action init = all { initProfile("notificationsRestore"), againSeen' = false }
  action step = all {
    traceStep(againSeen and settled),
    againSeen' = (againSeen or CONTEXTS.exists(c => client(c).rseq == 0 and client(c).floor > 0)),
  }
}