// -*- mode: Bluespec; -*-
/// What starts a worker that the Legion daemon owes a start: a start row of the outbox, the task
/// roster, a launch that a boot owes, or the update round of the issue's pod. The model states how a
/// pause, its resume, a restart of the daemon, the end of a pod and an issue that leaves the workflow
/// and comes back take a start away, and what puts it back.
/// README.md names the Go that each action states and what the model leaves out.
module owed_start {

  /// Two kinds of claim. The task roster starts the claims of Dispatch tasks. Rows of the outbox start
  /// the architect.
  pure val PLANNER = "planner"
  pure val IMPLEMENTER = "implementer"
  pure val REVIEWER = "reviewer"
  pure val ARCHITECT = "architect"
  pure val ROLES = Set(PLANNER, IMPLEMENTER, REVIEWER, ARCHITECT)
  pure def isTask(r: str): bool = r != ARCHITECT

  /// The states of a claim. A launching claim has no process yet.
  pure val QUEUED = "queued"
  pure val LAUNCHING = "launching"
  pure val RUNNING = "running"

  /// How often each thing that takes a start away, or brings new work, may still happen.
  type Budget = { works: int, pauses: int, restarts: int, lostPods: int, leaves: int }

  /// Where a behaviour begins: the claims, those that are owed their first start, the roles that the
  /// issue's pod has a slot for (none when there is no pod), and the budget.
  type Start = { roles: Set[str], owed: Set[str], slots: Set[str], budget: Budget }

  const STARTS: Set[Start]

  type Claim = {
    // The daemon has made the claim. Its first start does so.
    made: bool,
    // The debt: the claim has work that no process has ended.
    owes: bool,
    state: str,
    // A start row stands in the outbox (an architect alone).
    row: bool,
    // The claim's own mark in the database that a boot owes it a launch (an architect alone).
    bootOwes: bool,
    // The claim is in this boot's list of launches to finish, in memory (an architect alone).
    booting: bool,
    // A read of the claim's task by the roster is asked for, in memory (a task claim alone).
    asked: bool,
    // The pod of the claim's last process, and the pod whose update round its start waits for.
    place: int,
    awaits: int,
    // The leave's stop mark stands in the database, and the daemon has read it with the claim (a task
    // claim alone).
    stopMark: bool,
    stopped: bool,
  }

  var claims: str -> Claim
  var paused: bool
  /// The issue is out of the workflow. A person takes it out and puts it back.
  var out: bool
  /// The issue's pod. A pod has the slots that it was built with, and none stands while slots is empty.
  var pod: { id: int, slots: Set[str] }
  var left: Budget
  /// An observation, never a daemon decision: a process started for a claim that owed nothing.
  var startedForNothing: bool

  def roles: Set[str] = claims.keys()

  def hasProcess(r: str): bool = {
    val c = claims.get(r)
    c.state == RUNNING and c.place == pod.id
  }

  def made: Set[str] = roles.filter(r => claims.get(r).made)

  action keepAllButClaims = all {
    paused' = paused,
    out' = out,
    pod' = pod,
    left' = left,
    startedForNothing' = startedForNothing,
  }


  // Work and sessions

  action workComes(r: str): bool = {
    val c = claims.get(r)
    all {
      left.works > 0,
      not(c.owes) or (not(isTask(r)) and not(c.row)),
      claims' = claims.set(r, { ...c, owes: true, row: not(isTask(r)), asked: isTask(r), stopped: false }),
      left' = { ...left, works: left.works - 1 },
      paused' = paused,
      out' = out,
      pod' = pod,
      startedForNothing' = startedForNothing,
    }
  }

  /// The worker has no debt left once it has done its work. A start row that still stands holds work
  /// that has not reached it.
  action workEnds(r: str): bool = {
    val c = claims.get(r)
    all {
      hasProcess(r),
      c.owes,
      not(c.row),
      claims' = claims.set(r, { ...c, owes: false }),
      keepAllButClaims,
    }
  }

  /// The daemon ends the session of a worker with nothing to do.
  action idleSessionEnds(r: str): bool = {
    val c = claims.get(r)
    all {
      hasProcess(r),
      not(c.owes),
      claims' = claims.set(r, { ...c, state: QUEUED }),
      keepAllButClaims,
    }
  }


  // The starts

  /// The claim's launch is written. The write pays each record of the debt that the claim holds,
  /// and it lifts the stop mark of a leave before it.
  pure def launched(c: Claim): Claim = {
    ...c,
    made: true, state: LAUNCHING, bootOwes: false, booting: false, place: 0, awaits: 0,
    stopMark: false,
  }

  /// The outbox runs the architect's start row. A pause holds the row. A row that finds the claim
  /// launching or running ends with nothing done.
  action rowRuns(r: str): bool = {
    val c = claims.get(r)
    all {
      c.row,
      not(paused),
      claims' = claims.set(r, { ...(if (c.state == QUEUED) launched(c) else c), row: false }),
      keepAllButClaims,
    }
  }

  /// The roster reads the task of the claim. It starts a queued claim whose task is not reported, and
  /// does nothing to one that is launching or runs, or that it knows as stopped. A read under a pause
  /// or outside the workflow starts nothing and is used up. While the pod that refused the start still
  /// stands, the read stays asked for.
  action rosterReads(r: str): bool = {
    val c = claims.get(r)
    val held = paused or out
    all {
      c.asked,
      held or c.awaits != pod.id,
      claims' = claims.set(r, {
        ...(if (not(held) and c.state == QUEUED and c.owes and not(c.stopped)) launched(c) else c),
        asked: false,
      }),
      keepAllButClaims,
    }
  }

  /// The boot puts back in the queue a launch that the last daemon did not finish.
  action bootRequeues(r: str): bool = {
    val c = claims.get(r)
    all {
      c.booting,
      c.state == LAUNCHING,
      claims' = claims.set(r, { ...c, state: QUEUED, bootOwes: true }),
      keepAllButClaims,
    }
  }

  /// The boot launches the claim. Under a pause the launch waits at the gate, as a launching claim.
  action bootLaunches(r: str): bool = {
    val c = claims.get(r)
    all {
      c.booting,
      c.state == QUEUED,
      claims' = claims.set(r, launched(c)),
      keepAllButClaims,
    }
  }

  /// The runtime answers a launch: the process starts, in a new pod where none stands, or the pod
  /// refuses it for want of its slot and the start waits for that pod's update round. A new pod has a
  /// slot for each claim that the daemon has made.
  action runtimeAnswers(r: str): bool = {
    val c = claims.get(r)
    val fits = pod.slots == Set() or pod.slots.contains(r)
    all {
      c.state == LAUNCHING,
      not(c.booting),
      claims' = claims.set(r,
        if (fits) { ...c, state: RUNNING, place: pod.id }
        else { ...c, state: QUEUED, awaits: pod.id, asked: true }),
      pod' = if (pod.slots == Set()) { ...pod, slots: made } else pod,
      startedForNothing' = (startedForNothing or (fits and not(c.owes))),
      paused' = paused,
      out' = out,
      left' = left,
    }
  }


  // The pause

  /// A pause ends no session.
  action pauseBegins = all {
    left.pauses > 0,
    not(paused),
    paused' = true,
    left' = { ...left, pauses: left.pauses - 1 },
    claims' = claims,
    out' = out,
    pod' = pod,
    startedForNothing' = startedForNothing,
  }

  /// A task's start whose paced turn comes under the pause is given up. Nothing but the resume asks for
  /// it again.
  action pauseDropsStart(r: str): bool = {
    val c = claims.get(r)
    all {
      paused,
      isTask(r),
      c.state == LAUNCHING,
      claims' = claims.set(r, { ...c, state: QUEUED }),
      keepAllButClaims,
    }
  }

  /// The resume lets the start rows go and asks the roster to read every task.
  action resume = all {
    paused,
    paused' = false,
    claims' = claims.keys().mapBy(r => { ...claims.get(r), asked: isTask(r) }),
    out' = out,
    pod' = pod,
    left' = left,
    startedForNothing' = startedForNothing,
  }


  // The issue leaves the workflow and comes back

  /// The leave queues a row that ends the session of each claim, and marks the claim as stopped. The
  /// running daemon does not learn of the mark.
  action issueLeaves = all {
    left.leaves > 0,
    not(out),
    out' = true,
    claims' = claims.keys().mapBy(r => {
      val c = claims.get(r)
      if (isTask(r) and c.made) { ...c, stopMark: true } else c
    }),
    left' = { ...left, leaves: left.leaves - 1 },
    paused' = paused,
    pod' = pod,
    startedForNothing' = startedForNothing,
  }

  /// The leave's row in the outbox or the release of the task ends the worker. A row that is still
  /// there after the return does nothing: the return raises the issue's generation.
  action leaveEnds(r: str): bool = {
    val c = claims.get(r)
    all {
      out,
      isTask(r),
      c.state != QUEUED,
      claims' = claims.set(r, { ...c, state: QUEUED }),
      keepAllButClaims,
    }
  }

  /// The return waits for the end of the processes and asks for the roster's read.
  /// That read gives the task to the worker anew, which lifts a stop mark that the daemon knows of.
  action issueComesBack = all {
    out,
    roles.forall(r => isTask(r) implies claims.get(r).state == QUEUED),
    out' = false,
    claims' = claims.keys().mapBy(r => { ...claims.get(r), asked: isTask(r), stopped: false }),
    left' = left,
    paused' = paused,
    pod' = pod,
    startedForNothing' = startedForNothing,
  }


  // The daemon stops and boots

  /// A claim as the next daemon reads it: only what the database holds. The boot asks for the
  /// roster's read. It knows a claim that had a launch or a process under a stop mark as stopped.
  def booted(r: str, c: Claim): Claim = {
    val unfinished = c.state == LAUNCHING
    {
      ...c,
      state: if (isTask(r) and unfinished) QUEUED else c.state,
      booting: not(isTask(r)) and (unfinished or c.bootOwes),
      asked: isTask(r),
      awaits: 0,
      stopped: c.stopped or (c.stopMark and c.state != QUEUED),
    }
  }

  action restart = all {
    left.restarts > 0,
    claims' = claims.keys().mapBy(r => booted(r, claims.get(r))),
    left' = { ...left, restarts: left.restarts - 1 },
    paused' = paused,
    out' = out,
    pod' = pod,
    startedForNothing' = startedForNothing,
  }


  // The issue's pod

  /// The pods that the walk of the update rounds reads the issue's claims in. A queued claim whose
  /// last process ran in a pod that no other claim runs in or waits for reads as in no pod.
  def podsRead: Set[int] = {
    val used = roles.filter(r => claims.get(r).state == RUNNING).map(r => claims.get(r).place)
      .union(roles.filter(r => claims.get(r).awaits != 0).map(r => claims.get(r).awaits))
    val last = roles.filter(r => claims.get(r).state == QUEUED and claims.get(r).place != 0)
      .map(r => claims.get(r).place)
    if (used == Set()) last else used
  }

  /// Whether the walk opens an update round over the pod that a start waits for, and replaces it.
  def roundOpens: bool = podsRead == Set(pod.id)

  /// The pod ends with every process in it. The roster reads the task of each claim that it ends.
  action podEnds(slots: Set[str]): bool = all {
    pod' = { id: pod.id + 1, slots: slots },
    claims' = claims.keys().mapBy(r => {
      val c = claims.get(r)
      if (hasProcess(r)) { ...c, state: QUEUED, asked: true } else { ...c, awaits: 0 }
    }),
    paused' = paused,
    out' = out,
    startedForNothing' = startedForNothing,
  }

  /// A worker with an unfinished task keeps the pod, with no time limit, and so does a pause.
  action roundReplacesPod = all {
    not(paused),
    roles.exists(r => claims.get(r).awaits == pod.id),
    roundOpens,
    roles.forall(r => hasProcess(r) implies not(claims.get(r).owes)),
    podEnds(made),
    left' = left,
  }

  action podIsLost = all {
    left.lostPods > 0,
    pod.slots != Set(),
    podEnds(Set()),
    left' = { ...left, lostPods: left.lostPods - 1 },
  }


  action init = {
    nondet start = STARTS.oneOf()
    all {
      claims' = start.roles.mapBy(r => {
        val owed = start.owed.contains(r)
        {
          made: false, owes: owed, state: QUEUED, row: owed and not(isTask(r)),
          bootOwes: false, booting: false, asked: owed and isTask(r), place: 0, awaits: 0, stopMark: false,
          stopped: false,
        }
      }),
      paused' = false,
      out' = false,
      pod' = { id: 1, slots: start.slots },
      left' = start.budget,
      startedForNothing' = false,
    }
  }

  action claimSteps(r: str): bool = any {
    workComes(r),
    workEnds(r),
    idleSessionEnds(r),
    rowRuns(r),
    rosterReads(r),
    bootRequeues(r),
    bootLaunches(r),
    runtimeAnswers(r),
    pauseDropsStart(r),
    leaveEnds(r),
  }

  action step = any {
    { nondet r = roles.oneOf() claimSteps(r) },
    pauseBegins,
    resume,
    issueLeaves,
    issueComesBack,
    restart,
    roundReplacesPod,
    podIsLost,
  }


  // The promises

  /// What will start a claim that owes a start and has no process.
  def hasWaker(r: str): bool = {
    val c = claims.get(r)
    or {
      c.state == LAUNCHING,
      c.row,
      c.booting,
      isTask(r) and (paused or out),
      c.asked and not(c.stopped) and (c.awaits == pod.id implies roundOpens),
    }
  }

  val owedStartHasAWaker = roles.forall(r => claims.get(r).owes implies (hasProcess(r) or hasWaker(r)))

  val oneDebtGivesOneStart = not(startedForNothing)


  /// Each step that the daemon or its runtime makes by itself is made at last, and each worker ends the
  /// work that it has. Nothing here says that a person resumes the project or puts the issue back.
  temporal daemonGoesOn = and {
    ROLES.forall(r => and {
      weakFair(roles.contains(r) and rowRuns(r), vars),
      weakFair(roles.contains(r) and rosterReads(r), vars),
      weakFair(roles.contains(r) and bootRequeues(r), vars),
      weakFair(roles.contains(r) and bootLaunches(r), vars),
      weakFair(roles.contains(r) and runtimeAnswers(r), vars),
      weakFair(roles.contains(r) and workEnds(r), vars),
    }),
    weakFair(roundReplacesPod, vars),
  }

  def vars = (claims, paused, out, pod, left, startedForNothing)

  def startIsOwed(r: str): bool = roles.contains(r) and claims.get(r).owes and not(hasProcess(r))

  temporal owedStartComes = daemonGoesOn implies
    ROLES.forall(r => always(startIsOwed(r) implies eventually(paused or out or not(startIsOwed(r)))))
}
