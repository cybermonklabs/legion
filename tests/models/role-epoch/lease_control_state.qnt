// The state of the role's legacy CONTROL operations, and their safety properties, each a pure definition
// over the state c that its caller passes and, where it reads the keys, the generation g that serves.
// It imports nothing, so a model that composes other steps can take both without this one's steps.
module lease_control_state {
  // The verified kind and identity of an executor's connection, and the instance id that its request
  // states, which a restart changes.
  type ControlExecutor = { kind: str, identity: str, instance: str }
  // What a CONTROL id is bound to at its admission.
  type ControlBinding = { kind: str, owner: int, scope: int, role: int, command: int, digest: int, attempt: int }
  // A CONTROL admission record: its binding, its state, the steps of its two claims (0 before each),
  // the executor that won the start, the known real result (0 when none) and the activation whose
  // close it holds (0 when none).
  type ControlRecord = {
    binding: ControlBinding, state: str, dispatched: int, started: int, executor: ControlExecutor, result: int, closedBy: int,
  }
  // The role's head: whether the key exists, the activation that closed it, the count of the
  // operation keys other than a clearing reset's, the clearing reset that holds the reserved place,
  // and the step of the last abort.
  type ControlHead = { present: bool, closed: int, open: int, clearing: int, reopened: int }
  // An operation key: the executor that started it, whether its attempt ended, which its connection
  // shows and the key does not record, and the id that a clearing reset clears.
  type ControlOperation = { executor: ControlExecutor, ended: bool, clears: int }
  // A move's stored decision to close an open id: the activation, the close, and the admission of the
  // id that it was decided for, which the stored value does not tell from a later one of the same request.
  type ControlStage = { activation: int, close: str, admission: int }
  // The CONTROL keys of one generation, with the moves' stored decisions.
  type ControlKeys = { records: int -> ControlRecord, head: ControlHead, operations: int -> ControlOperation, stages: int -> ControlStage }
  // An admission of an id that a committed activation decided to close.
  type ControlDecided = { id: int, admission: int, activation: int }
  // The last CONTROL step with its arguments and its answer: whether it won a claim or gave a record
  // its result, whether a result was stale to the operation keys, and whether an activation held the
  // role as an operation started or acted. A stage names the activation whose driver makes it.
  type ControlEvent = {
    name: str, id: int, answer: str, request: ControlBinding, executor: ControlExecutor, carried: ControlExecutor,
    attempt: int, result: int, won: bool, stale: bool, held: bool, activation: int,
  }
  // The keys of each generation, the steps taken, which date the claims, and beside them what the
  // properties read: the first binding of each id, how often it was admitted, the won claims of its last
  // admission, its acts and its first real result; the won starts whose act has not run and the acts
  // whose answer was lost; the activations that quiesced, whose drivers can still run, the one whose
  // import the Active lease owes (0 when none), and the closes that committed moves decided.
  type ControlState = {
    keys: int -> ControlKeys, tick: int, bound: int -> ControlBinding, dispatches: int -> int, starts: int -> int, acts: int -> int,
    known: int -> int, ready: Set[int], lost: Set[int], admissions: int -> int,
    movers: Set[int], committed: int, decided: Set[ControlDecided], event: ControlEvent,
  }

  var controls: ControlState

  pure val CONTROL_IDS = Set(1, 2)
  // The operation id of the clearing reset.
  pure val CONTROL_RESET = 3
  pure val CONTROL_LAST_GENERATION = 3
  // The most operation keys that the head counts, N_ctl.
  pure val CONTROL_OPEN_LIMIT = 2
  pure val NO_EXECUTOR: ControlExecutor = { kind: "", identity: "", instance: "" }
  pure val FIRST_EXECUTOR: ControlExecutor = { kind: "listener", identity: "x1", instance: "i1" }
  // The first listener after a restart.
  pure val RESTARTED_EXECUTOR: ControlExecutor = { ...FIRST_EXECUTOR, instance: "i2" }
  pure val OTHER_EXECUTOR: ControlExecutor = { ...FIRST_EXECUTOR, identity: "x2" }
  pure val OTHER_KIND_EXECUTOR: ControlExecutor = { ...FIRST_EXECUTOR, kind: "daemon" }
  pure val UNSTATED_EXECUTOR: ControlExecutor = { ...FIRST_EXECUTOR, instance: "" }
  pure val CONTROL_EXECUTORS = Set(FIRST_EXECUTOR, RESTARTED_EXECUTOR, OTHER_EXECUTOR, OTHER_KIND_EXECUTOR, UNSTATED_EXECUTOR)
  pure def controlBinding(owner: int, command: int, attempt: int): ControlBinding =
    { kind: "control", owner: owner, scope: 1, role: 1, command: command, digest: command, attempt: attempt }
  pure val NO_BINDING: ControlBinding = { ...controlBinding(0, 0, 0), kind: "" }
  pure def admitted(b: ControlBinding): ControlRecord =
    { binding: b, state: "admitted", dispatched: 0, started: 0, executor: NO_EXECUTOR, result: 0, closedBy: 0 }
  pure val NO_CONTROL: ControlRecord = { ...admitted(NO_BINDING), state: "" }
  pure val NO_HEAD: ControlHead = { present: false, closed: 0, open: 0, clearing: 0, reopened: 0 }
  pure val NO_CONTROL_KEYS: ControlKeys = { records: Map(), head: NO_HEAD, operations: Map(), stages: Map() }
  pure val NO_CONTROL_EVENT: ControlEvent = {
    name: "", id: 0, answer: "", request: NO_BINDING, executor: NO_EXECUTOR, carried: NO_EXECUTOR,
    attempt: 0, result: 0, won: false, stale: false, held: false, activation: 0,
  }
  pure val NO_CONTROLS: ControlState = {
    keys: Map(1 -> NO_CONTROL_KEYS), tick: 0, bound: Map(),
    dispatches: CONTROL_IDS.mapBy(_ => 0), starts: CONTROL_IDS.mapBy(_ => 0), acts: CONTROL_IDS.mapBy(_ => 0),
    known: Map(), ready: Set(), lost: Set(), admissions: CONTROL_IDS.mapBy(_ => 0),
    movers: Set(), committed: 0, decided: Set(), event: NO_CONTROL_EVENT,
  }
  // The CONTROL keys of generation g, and the record of id among them.
  pure def controlKeysAt(c: ControlState, g: int): ControlKeys = if (c.keys.keys().contains(g)) c.keys.get(g) else NO_CONTROL_KEYS
  pure def controlRecordAt(c: ControlState, g: int, id: int): ControlRecord =
    if (controlKeysAt(c, g).records.keys().contains(id)) controlKeysAt(c, g).records.get(id) else NO_CONTROL
  // An open id, whose close a move decides: never executed with no won start, and uncertain with one.
  pure def controlOpen(r: ControlRecord): bool = r.closedBy == 0 and Set("admitted", "dispatched", "started").contains(r.state)

  // One id runs its act at most once.
  pure def controlActsAtMostOnceAt(c: ControlState): bool = CONTROL_IDS.forall(id => c.acts.get(id) <= 1)

  // Each admission of an id has at most one won dispatch claim and one won start claim, and an act only
  // of a won start.
  pure def controlClaimsHaveOneWinnerAt(c: ControlState): bool = CONTROL_IDS.forall(id => all {
    c.dispatches.get(id) <= 1,
    c.starts.get(id) <= c.dispatches.get(id),
    c.acts.get(id) == 0 or c.starts.get(id) == 1,
  })

  // A known real result never changes, and each retry of its caller gets it.
  pure def controlKnownResultReplaysAt(c: ControlState, g: int): bool = {
    val e = c.event
    all {
      c.known.keys().forall(id => controlRecordAt(c, g, id).state == "done" and controlRecordAt(c, g, id).result == c.known.get(id)),
      e.name != "retry" or not(c.known.keys().contains(e.id)) or e.request != c.bound.get(e.id)
        or (e.answer == "result" and e.result == c.known.get(e.id)),
    }
  }

  // An id with a won start and no known result never starts again, and each retry of its caller says
  // that the effect is unknown.
  pure def controlUncertainNeverRunsAgainAt(c: ControlState, g: int): bool = {
    val e = c.event
    val uncertain = CONTROL_IDS.filter(id => c.starts.get(id) > 0 and not(c.known.keys().contains(id)))
    all {
      uncertain.forall(id => c.starts.get(id) == 1 and Set("started", "effect_unknown").contains(controlRecordAt(c, g, id).state)),
      e.name != "retry" or not(uncertain.contains(e.id)) or e.request != c.bound.get(e.id) or e.answer == "effect_unknown",
    }
  }

  // Only the executor that won the start gives a record its result, by its verified kind and identity
  // and its stated instance, for the attempt that the record keeps.
  pure def controlOnlyTheWinnerResolvesAt(c: ControlState, g: int): bool = {
    val e = c.event
    e.name != "result" or not(e.won) or all {
      e.executor.kind == controlRecordAt(c, g, e.id).executor.kind,
      e.executor.identity == controlRecordAt(c, g, e.id).executor.identity,
      e.executor.instance == controlRecordAt(c, g, e.id).executor.instance,
      e.carried == controlRecordAt(c, g, e.id).executor,
      e.attempt == controlRecordAt(c, g, e.id).binding.attempt,
    }
  }

  // Another kind, owner, scope, role, command, digest or attempt under a bound id changes nothing and
  // is refused.
  pure def controlReuseHasNoEffectAt(c: ControlState, g: int): bool = {
    val e = c.event
    all {
      controlKeysAt(c, g).records.keys().forall(id => controlRecordAt(c, g, id).binding == c.bound.get(id)),
      e.name != "retry" or e.request == c.bound.get(e.id) or e.answer == "reuse",
    }
  }

  // No operation starts while a move holds the role, and none acts once the move is quiesced.
  pure def controlNoStartUnderActivationAt(c: ControlState): bool = not(c.event.held) or (c.event.name == "start" and not(c.event.won))

  // A committed move decided each id that it found open.
  pure def controlMoveDecidesEachOpenIdAt(c: ControlState, g: int): bool = c.event.name != "commit" or c.event.answer != "active" or
    controlKeysAt(c, g).records.keys().filter(id => controlOpen(controlRecordAt(c, g, id))).forall(id =>
      c.decided.contains({ id: id, admission: c.admissions.get(id), activation: c.committed }))

  // A move closes only the admission of an id that it decided and committed.
  pure def controlClosesWhatItDecidedAt(c: ControlState, g: int): bool = controlKeysAt(c, g).records.keys().forall(id => controlRecordAt(c, g, id).closedBy == 0 or
    c.decided.contains({ id: id, admission: c.admissions.get(id), activation: controlRecordAt(c, g, id).closedBy }))

  // The head counts exactly the operation keys other than a clearing reset's, whose place it names.
  pure def controlHeadCountsOperationsAt(c: ControlState, g: int): bool = all {
    controlKeysAt(c, g).head.open == controlKeysAt(c, g).operations.keys().exclude(Set(CONTROL_RESET)).size(),
    (controlKeysAt(c, g).head.clearing == CONTROL_RESET) == controlKeysAt(c, g).operations.keys().contains(CONTROL_RESET),
  }
}
