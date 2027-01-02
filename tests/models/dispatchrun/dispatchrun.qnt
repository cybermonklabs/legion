module dispatchrun {
  type Run = {
    live: Set[int], used: Set[int], leases: Set[int],
    minted: int -> int, sent: Set[int],
    first: int, root: int, bound: int,
    phase: str, turn: int, inputs: Set[int], applies: int -> int,
    terminals: int, pendingEnd: bool, frames: int,
    lateFrame: bool, lateInput: bool, badGrant: bool,
    op: str, pod: int, arg: int, allowed: bool
  }

  var s: Run
  pure val pods = Set(1, 2)

  action init = s' = {
    live: pods, used: Set(), leases: Set(),
    minted: Map(1 -> 0, 2 -> 0), sent: Set(),
    first: 0, root: 0, bound: 0, phase: "absent", turn: 0,
    inputs: Set(), applies: Map(1 -> 0, 2 -> 0),
    terminals: 0, pendingEnd: false, frames: 0,
    lateFrame: false, lateInput: false, badGrant: false,
    op: "init", pod: 0, arg: 0, allowed: true
  }

  def owns(p: int): bool = s.live.contains(p) and s.leases.contains(p)
  def open: bool = s.terminals == 0
  def ready: bool = s.bound != 0 and s.phase != "closed" and s.phase != "closing"
  def claimable(p: int): bool = s.leases.contains(p) or (s.leases.size() == 0 and not(s.used.contains(p)))
  def frameAllowed(p: int): bool = owns(p) and open
  def sideAllowed: bool = open
  def tokenAllowed(n: int): bool = open and s.bound != 0 and s.bound == n
  def canApply: bool = s.applies.get(s.turn) == 0
  def terminalAllowed: bool = open
  pure def cleanupOwed: bool = true

  action claim(p: int): bool = all {
    s.live.contains(p) and open and claimable(p) and not(s.leases.contains(p)),
    s' = { ...s, used: s.used.union(Set(p)), leases: s.leases.union(Set(p)), op: "claim", pod: p }
  }

  action expire = all {
    s.leases.size() > 0,
    s' = { ...s, leases: Set(), op: "expire" }
  }

  action crash(p: int): bool = all {
    s.live.contains(p),
    s' = { ...s, live: s.live.exclude(Set(p)), op: "crash", pod: p }
  }

  action restart(p: int): bool = all {
    not(s.live.contains(p)),
    s' = { ...s, live: s.live.union(Set(p)), op: "restart", pod: p }
  }

  action mint(p: int, n: int): bool = all {
    owns(p) and open and s.bound == 0 and s.minted.get(n) == 0,
    s' = { ...s, minted: s.minted.set(n, p), op: "mint", pod: p, arg: n }
  }

  action send(p: int, n: int): bool = all {
    owns(p) and open and s.minted.get(n) == p and not(s.sent.contains(n)),
    s' = { ...s, sent: s.sent.union(Set(n)), op: "send", pod: p, arg: n }
  }

  // Gateway commit is independent of a late, lost, or retried Start response.
  action start(n: int): bool = all {
    s.sent.contains(n),
    s' = if (s.root == 0) {
      { ...s, first: n, root: n, phase: "idle", op: "start", arg: n }
    } else {
      { ...s, op: "start", arg: n }
    }
  }

  action bind(p: int): bool = all {
    owns(p) and open and s.root != 0 and s.bound == 0 and s.minted.get(s.root) != 0,
    s' = { ...s, bound: s.root, op: "bind", pod: p }
  }

  action probe(n: int): bool = all {
    s.minted.get(n) != 0,
    s' = { ...s, op: "probe", arg: n, allowed: tokenAllowed(n),
      badGrant: s.badGrant or (tokenAllowed(n) and (not(open) or n != s.first)) }
  }

  action input(n: int): bool = all {
    ready and (if (n == 1) open else sideAllowed),
    s' = if (s.inputs.contains(n)) {
      { ...s, op: "duplicate", arg: n }
    } else {
      val begins = s.phase == "idle" or s.phase == "turn-ended"
      { ...s, inputs: s.inputs.union(Set(n)), phase: "running",
        turn: if (begins) s.turn + 1 else s.turn,
        lateInput: s.lateInput or not(open), op: "input", arg: n }
    }
  }

  action apply(n: int): bool = all {
    s.phase == "running" and tokenAllowed(n) and canApply and s.applies.get(s.turn) < 2,
    s' = { ...s, applies: s.applies.set(s.turn, s.applies.get(s.turn) + 1), op: "apply", arg: n }
  }

  action finish = all {
    s.phase == "running",
    s' = { ...s, phase: "turn-ended", op: "finish" }
  }

  action frame(p: int): bool = all {
    s.used.contains(p) and s.frames < 2 and frameAllowed(p),
    s' = { ...s, frames: s.frames + 1, lateFrame: s.lateFrame or not(open), op: "frame", pod: p }
  }

  action terminal(p: int): bool = all {
    owns(p) and terminalAllowed and s.terminals < 2,
    s' = { ...s, terminals: s.terminals + 1, pendingEnd: cleanupOwed, op: "terminal", pod: p }
  }

  // A missing root is not a negative receipt once an attempt was minted.
  action sweep = all {
    s.pendingEnd,
    s' = if (s.phase == "closed" or (s.root == 0 and pods.forall(n => s.minted.get(n) == 0))) {
      { ...s, pendingEnd: false, op: "sweep" }
    } else {
      { ...s, phase: if (s.root != 0) "closing" else s.phase, op: "sweep" }
    }
  }

  action closeConfirmed = all {
    s.phase == "closing",
    s' = { ...s, phase: "closed", op: "closed" }
  }

  action step = {
    nondet p = pods.oneOf()
    nondet n = pods.oneOf()
    any { claim(p), expire, crash(p), restart(p), mint(p, n), send(p, n), start(n), bind(p),
      probe(n), input(n), apply(n), finish, frame(p), terminal(p), sweep, closeConfirmed }
  }

  val OneTerminal = s.terminals <= 1
  val NoFrameAfterTerminal = not(s.lateFrame)
  val AtMostOneApplyPerTurn = pods.forall(n => s.applies.get(n) <= 1)
  val BearerDeadAfterEnd = not(s.badGrant) and (open or pods.forall(n => not(tokenAllowed(n))))
  val NoInputAfterEnd = not(s.lateInput)
  val OneConsumer = s.leases.size() <= 1
  val SessionClosedAfterEnd = open or s.pendingEnd or s.phase == "closed" or
    (s.root == 0 and pods.forall(n => s.minted.get(n) == 0))
  val StartAndGrantStayBound = s.root == s.first and (s.bound == 0 or s.bound == s.first)
  val allSafe = OneTerminal and NoFrameAfterTerminal and AtMostOneApplyPerTurn and BearerDeadAfterEnd and
    NoInputAfterEnd and OneConsumer and SessionClosedAfterEnd and StartAndGrantStayBound

  run losingStartTest = init.then(claim(1)).then(mint(1, 1)).then(send(1, 1)).then(crash(1)).then(expire)
    .then(claim(2)).then(mint(2, 2)).then(send(2, 2)).then(start(2)).then(start(1)).then(bind(2))
    .then(probe(1)).expect(not(s.allowed)).then(probe(2)).expect(s.allowed and s.first == 2 and allSafe)

  run lateStartCleanupTest = init.then(claim(1)).then(mint(1, 1)).then(send(1, 1)).then(terminal(1))
    .then(sweep).expect(s.pendingEnd).then(start(1)).then(probe(1)).expect(not(s.allowed))
    .then(sweep).expect(s.phase == "closing" and s.pendingEnd).then(closeConfirmed).then(sweep)
    .expect(s.phase == "closed" and not(s.pendingEnd) and allSafe)

  run appliedAndEmptyTurnsTest = init.then(claim(1)).then(mint(1, 1)).then(send(1, 1)).then(start(1))
    .then(bind(1)).then(input(1)).then(input(1)).then(apply(1)).then(finish).then(input(2)).then(finish)
    .expect(s.inputs.size() == 2 and s.turn == 2 and s.applies.get(1) == 1 and s.applies.get(2) == 0 and allSafe)
}
