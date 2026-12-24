// Turn progress abstraction of liveness.qnt. Delivery IDs, executor commands, fence epochs on
// individual records, and safety histories cannot decide whether the open turn still owes work.
// The shared protocol checks those details, including the late Run after settlement.
module turn {
  var phase: str
  var tool: str
  var epoch: int
  var lease: bool
  var executorLost: bool
  var cancel: bool
  var failures: int
  var reason: str

  action init = all {
    phase' = "new", tool' = "none", epoch' = 1, lease' = true,
    executorLost' = false, cancel' = false, failures' = 0, reason' = "",
  }
  action keepTurn = all { phase' = phase, tool' = tool, cancel' = cancel }
  action keepLease = all { epoch' = epoch, lease' = lease }
  action keepRecovery = all { executorLost' = executorLost, failures' = failures, reason' = reason }
  val open = phase == "open"
  val healthy = open and failures == 0

  action start = all {
    phase == "new", phase' = "open", tool' = tool, cancel' = cancel,
    keepLease, keepRecovery,
  }
  action driverWork = all {
    healthy, lease,
    any {
      all { tool == "none", phase' = phase, tool' = "planned" },
      all { tool == "planned", phase' = phase, tool' = "sent" },
      // Reconciliation can report the Run missing before its delayed delivery, or
      // after the executor has dropped it. This call now has its terminal result.
      all { tool.in(Set("sent", "lostRun")), phase' = phase, tool' = "settled" },
      all { tool == "unreachable", phase' = phase, tool' = "settled" },
      all { cancel or tool.in(Set("none", "settled")), phase' = "ended", tool' = tool },
    },
    cancel' = cancel, keepLease, keepRecovery,
  }
  action executorWork = all {
    healthy,
    any {
      all { tool == "sent", lease, tool' = "starting" },
      all { tool == "starting", tool' = "running" },
      all { tool == "running", tool' = "settled" },
      all { tool == "orphan", tool' = "settled" },
    },
    phase' = phase, cancel' = cancel, keepLease, keepRecovery,
  }
  action reacquire = all {
    healthy, not(lease), epoch == 1,
    epoch' = 2, lease' = true, keepTurn, keepRecovery,
  }
  action progress = any { start, driverWork, executorWork, reacquire }

  action loseLease = all {
    healthy, lease,
    epoch' = epoch, lease' = false, keepTurn, keepRecovery,
  }
  action loseExecutor = all {
    healthy, not(executorLost), tool.in(Set("sent", "starting", "running")),
    executorLost' = true,
    tool' = if (tool == "sent") "lostRun" else if (tool == "starting") "orphan" else "unreachable",
    phase' = phase, cancel' = cancel, failures' = failures, reason' = reason, keepLease,
  }
  // Sending a cancel is the client's choice, not a fair action.
  action clientCancel = all {
    healthy, not(cancel), cancel' = true,
    phase' = phase, tool' = tool, keepLease, keepRecovery,
  }
  action failedResume = all {
    open, not(lease), failures < 3,
    failures' = failures + 1,
    reason' = if (failures == 2) "session resume failed" else reason,
    executorLost' = executorLost, keepTurn, keepLease,
  }
  action retryResume = all { failures > 0, failedResume }
  action stutter = all { keepTurn, keepLease, keepRecovery }
  action step = any { progress, loseLease, loseExecutor, clientCancel, failedResume, stutter }

  val vars = (phase, tool, epoch, lease, executorLost, cancel, failures, reason)
  // A healthy active turn keeps the last available lease in this finite instance.
  temporal stableLastLease = always((healthy and epoch == 2) implies lease)
  temporal fair = weakFair(progress, vars) and weakFair(retryResume, vars) and stableLastLease
  temporal TurnEventuallyEnds = fair implies always(open implies eventually(phase == "ended" or reason != ""))
}
