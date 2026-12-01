// One pinned simulation produces the small CI delivery/read replay catalogue.
// Deep retains the unconstrained phase/hold trace set and every individual module.
module stall_notice_stalls_ci_replay {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  pure val plans = Map(
    "checks-failed" -> { cause: "checks-failed", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("publishProgress", "progressArrives", "tell", "launch", "resume", "deliverAny") },
    "checks-missing" -> { cause: "checks-missing", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "clock", "clock", "tell", "launch", "resume", "deliverAny") },
    "mergeable-null" -> { cause: "mergeable-null", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "clock", "secondNull", "tell", "launch", "resume", "deliverAny") },
    "merge-state-unread" -> { cause: "merge-state-unread", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "clock", "clock", "clock", "tell", "launch", "resume", "deliverAny") },
    "merge-evidence-incomplete" -> { cause: "merge-evidence-incomplete", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "clock", "clock", "clock", "tell", "launch", "resume", "deliverAny") },
    "behind" -> { cause: "behind", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "tell", "launch", "resume", "deliverAny") },
    "draft" -> { cause: "draft", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "tell", "launch", "resume", "deliverAny") },
    "review-requested" -> { cause: "review-requested", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "tell", "launch", "resume", "deliverAny") },
    "dequeued" -> { cause: "dequeued", phase: "merging", held: false, origin: "startup", accepting: true, steps: List("observe", "queueRead", "queueRead", "queueRead", "queueRead", "queueRead", "tell", "launch", "resume", "deliverAny") },
    "closed-unmerged" -> { cause: "closed-unmerged", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "tell", "launch", "resume", "deliverAny") },
    "acquisition-unavailable" -> { cause: "acquisition-unavailable", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "clock", "clock", "clock", "tell", "launch", "resume", "deliverAny") },
    "DequeueFallbackReplacement" -> { cause: "dequeued", phase: "merging", held: true, origin: "startup", accepting: true, steps: List("observe", "queueUnmerged", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny") },
    "ClosedTerminalRetry" -> { cause: "closed-unmerged", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny") },
    "AcquisitionTerminalRetry" -> { cause: "acquisition-unavailable", phase: "testing", held: false, origin: "handoff", accepting: true, steps: List("observe", "clock", "clock", "clock", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny") },
    "HeldTerminalReplay" -> { cause: "checks-failed", phase: "testing", held: true, origin: "startup", accepting: true, steps: List("publishProgress", "progressArrives", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny") },
    "PartialReadThenWhole" -> { cause: "checks-missing", phase: "reviewing", held: false, origin: "startup", accepting: true, steps: List("partialRead", "observe", "clock", "clock", "clock", "wholeRead", "tell", "launch", "resume", "deliverAny") },
    "MissingCheckHeadSource" -> { cause: "checks-missing", phase: "testing", held: false, origin: "head", accepting: true, steps: List("observe", "clock", "clock", "tell", "launch", "resume", "deliverAny") },
    "MissingCheckReopenSource" -> { cause: "checks-missing", phase: "testing", held: false, origin: "reopen", accepting: true, steps: List("observe", "clock", "clock", "tell", "launch", "resume", "deliverAny") },
    "UnreceivedHeldForward" -> { cause: "checks-failed", phase: "testing", held: true, origin: "startup", accepting: false, steps: List("publishProgress", "progressArrives", "tell", "launch", "resume", "deliverAny", "acceptForwards", "deliverAny") },
    "UnreceivedHistoricalForward" -> { cause: "closed-unmerged", phase: "testing", held: false, origin: "startup", accepting: false, steps: List("observe", "tell", "launch", "resume", "deliverAny", "acceptForwards", "deliverAny") },
    "AppRecheckKeepsItsBasis" -> { cause: "checks-missing", phase: "testing", held: false, origin: "startup", accepting: true, steps: List("observe", "clock", "clock", "tell", "appMismatch", "appRecheck", "appRecheck", "matchingApp") }
  )
  var caseName: str
  var pc: int
  action init = {
    nondet name = plans.keys().oneOf()
    val plan = plans.get(name)
    all { caseName' = name, pc' = 0,
      R::initIn(plan.cause, plan.phase, plan.held, plan.origin, "free", plan.accepting) }
  }
  action step = {
    val steps = plans.get(caseName).steps
    val name = if (pc < steps.length()) steps.nth(pc) else "frame"
    all { pc < 18, caseName' = caseName, pc' = pc + 1,
      if (name == "acceptForwards") R::acceptForwards
      else if (name == "appMismatch") R::appMismatch
      else if (name == "appRecheck") R::appRecheck
      else if (name == "clock") R::clock
      else if (name == "deliverAny") R::deliverAny
      else if (name == "endRetired") R::endRetired
      else if (name == "frame") R::frame
      else if (name == "launch") R::launch
      else if (name == "matchingApp") R::matchingApp
      else if (name == "observe") R::observe
      else if (name == "partialRead") R::partialRead
      else if (name == "progressArrives") R::progressArrives
      else if (name == "publishProgress") R::publishProgress
      else if (name == "queueRead") R::queueRead
      else if (name == "queueUnmerged") R::queueUnmerged
      else if (name == "ready") R::ready
      else if (name == "resume") R::resume
      else if (name == "retire") R::retire
      else if (name == "secondNull") R::secondNull
      else if (name == "tell") R::tell
      else if (name == "wholeRead") R::wholeRead
      else all { false, R::frame },
    }
  }
}
