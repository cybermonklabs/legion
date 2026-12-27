// The legacy CONTROL operations of the role: the one-shot admission record of each CONTROL id, the
// role's head and operation keys, the opaque act of the executor that won the start, and the real
// result of that act, while activations, clearing resets and generation moves change what is stored
// around them. A move drains the operation keys, stores its decision of each open id before its commit and
// applies it after. A role whose lease is Active has
// no legacy path, so the service offers no new admission, no dispatch and no start of an open record
// there.
module lease_control {
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_activation.* from "./lease_activation"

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
  // The role has no lease and its listener gate is open.
  pure val CONTROL_NOW: Now = {
    val n = servingNow(ABSENT_LEASE, EMPTY_MAILBOX, Map(), 0)
    { ...n, world: { ...n.world, listener: "open" }, ledger: { ...n.ledger, pairs: [] } }
  }

  // Sampling starts from empty, dispatched, won-start, uncertain and known states that the schedules
  // reach. The negative claim steps date fixture claims before the trace begins.
  pure def controlFixture(stage: int): ControlState = {
    val b = controlBinding(1, 1, 1)
    val state = if (stage == 1) "dispatched" else if (stage == 2) "started" else if (stage == 3) "effect_unknown" else "done"
    val r = { ...admitted(b), state: state, dispatched: -2, started: if (stage >= 2) -1 else 0,
      executor: if (stage >= 2) FIRST_EXECUTOR else NO_EXECUTOR, result: if (stage == 4) 1 else 0 }
    val keyed = stage == 2 or stage == 3
    val stored = { records: Map(1 -> r), head: if (stage >= 2) { ...NO_HEAD, present: true, open: if (keyed) 1 else 0 } else NO_HEAD,
      operations: if (keyed) Map(1 -> { executor: FIRST_EXECUTOR, ended: stage == 3, clears: 0 }) else Map(), stages: Map() }
    if (stage == 0) NO_CONTROLS else {
      ...NO_CONTROLS, keys: Map(1 -> stored), bound: Map(1 -> b), admissions: Map(1 -> 1, 2 -> 0), dispatches: Map(1 -> 1, 2 -> 0),
      starts: Map(1 -> (if (stage >= 2) 1 else 0), 2 -> 0), acts: Map(1 -> (if (stage >= 3) 1 else 0), 2 -> 0),
      known: if (stage == 4) Map(1 -> 1) else Map(), ready: if (stage == 2) Set(1) else Set(), lost: if (stage == 3) Set(1) else Set(),
    }
  }

  def controlKeys: ControlKeys = if (controls.keys.keys().contains(world.object.generation)) controls.keys.get(world.object.generation) else NO_CONTROL_KEYS
  def controlRecord(id: int): ControlRecord = if (controlKeys.records.keys().contains(id)) controlKeys.records.get(id) else NO_CONTROL
  // A move holds the role: its lease key is Activating, or Active for good.
  def controlHeld: bool = lease.state != "absent"

  pure def dropKey(m: int -> a, id: int): int -> a = m.keys().exclude(Set(id)).mapBy(k => m.get(k))
  pure def withRecord(k: ControlKeys, id: int, r: ControlRecord): ControlKeys = { ...k, records: k.records.put(id, r) }
  pure def counted(n: int -> int, id: int): int -> int = n.setBy(id, c => c + 1)
  pure def controlEvent(name: str, id: int, answer: str): ControlEvent = { ...NO_CONTROL_EVENT, name: name, id: id, answer: answer }

  // An open id, whose close a move decides: never executed with no won start, and uncertain with one.
  pure def controlOpen(r: ControlRecord): bool = r.closedBy == 0 and Set("admitted", "dispatched", "started").contains(r.state)
  pure def closeOf(r: ControlRecord): str = if (r.executor == NO_EXECUTOR) "never_executed" else "effect_unknown"

  // The answer of a same-id retry from its record. A won start claim with no result is uncertain,
  // marked or not, and only a move's close of an id that never started admits the retry fresh.
  pure def controlReplay(r: ControlRecord): str =
    if (r.state == "done") "result"
    else if (Set("started", "effect_unknown").contains(r.state)) "effect_unknown"
    else if (r.state == "never_executed") "fresh"
    else "in_flight"

  // The answer to a start by executor, which names the first condition that refuses it. A clearing
  // reset holds the starts back until its own attempt ended.
  pure def startAnswer(k: ControlKeys, r: ControlRecord, executor: ControlExecutor): str =
    if (executor.instance == "") "no_instance"
    else if (k.head.closed != 0) "unavailable"
    else if (k.head.clearing != 0 and not(k.operations.get(k.head.clearing).ended)) "unavailable"
    else if (k.head.open >= CONTROL_OPEN_LIMIT) "unavailable"
    else if (r.closedBy != 0) "closed"
    else if (r.state != "dispatched") "claimed"
    else "won"

  // The result comes from the executor that won the start claim, for the attempt that the record
  // keeps.
  pure def fromWinner(r: ControlRecord, executor: ControlExecutor, carried: ControlExecutor, attempt: int): bool = all {
    r.executor != NO_EXECUTOR,
    executor == r.executor,
    carried == r.executor,
    attempt == r.binding.attempt,
  }

  action initControls: bool = controls' = NO_CONTROLS
  action keepControls: bool = controls' = controls

  // The rest c and the current generation's keys k after the step of event e.
  action putControls(c: ControlState, k: ControlKeys, e: ControlEvent): bool =
    controls' = { ...c, keys: c.keys.put(world.object.generation, k), tick: c.tick + 1, event: e }
  action commitControls(c: ControlState, k: ControlKeys, e: ControlEvent): bool =
    all { putControls(c, k, e), commit({ ...now, outcome: NO_OUTCOME }) }

  // A step of a move, whose write checks the lease and writes it again.
  action commitMoved(c: ControlState, k: ControlKeys, e: ControlEvent): bool =
    all { putControls(c, k, e), commit({ ...now, lease: { ...lease, rev: lease.rev + 1 }, outcome: NO_OUTCOME }) }

  // The admission's answer while a move or a lease holds the role.
  def admissionAnswer: str = if (lease.state == "active") "leased" else if (lease.state == "activating") "preparing" else "admitted"
  // The admission writes the role's open head too, so no id is admitted beside a move that did not see it.
  pure def headWritten(k: ControlKeys): ControlKeys = { ...k, head: { ...k.head, present: true } }

  // A new id is admitted with its binding before any dispatch.
  action controlAdmit(id: int, b: ControlBinding): bool = {
    val event = { ...controlEvent("admit", id, admissionAnswer), request: b }
    all {
      controlRecord(id) == NO_CONTROL,
      if (admissionAnswer == "admitted")
        commitControls({ ...controls, bound: controls.bound.put(id, b), admissions: counted(controls.admissions, id) }, headWritten(withRecord(controlKeys, id, admitted(b))), event)
      else commitControls(controls, controlKeys, event),
    }
  }

  // A same-id retry replaces a record that a move closed never executed, and its claims are open again.
  // Under a lease the fresh request goes through it, so no legacy claim follows.
  action controlSupersede(id: int): bool = {
    val b = controls.bound.get(id)
    val fresh = withRecord(controlKeys, id, admitted(b))
    val answer = if (lease.state == "active") "admitted" else admissionAnswer
    val event = { ...controlEvent("supersede", id, answer), request: b }
    all {
      controlRecord(id).state == "never_executed",
      if (answer == "admitted")
        commitControls({ ...controls, admissions: counted(controls.admissions, id), dispatches: controls.dispatches.put(id, 0) },
          if (lease.state == "active") fresh else headWritten(fresh), event)
      else commitControls(controls, controlKeys, event),
    }
  }

  action controlDispatch(id: int): bool = {
    val r = controlRecord(id)
    val won = r.state == "admitted"
    all {
      r != NO_CONTROL,
      lease.state != "active",
      commitControls(
        { ...controls, dispatches: if (won) counted(controls.dispatches, id) else controls.dispatches },
        if (won) withRecord(controlKeys, id, { ...r, state: "dispatched", dispatched: controls.tick + 1 }) else controlKeys,
        { ...controlEvent("dispatch", id, if (won) "won" else "claimed"), won: won },
      ),
    }
  }

  // A start: its batch raises the head's count, creates the operation key and makes the record's
  // start claim. Only its winner may run the act.
  action controlStart(id: int, executor: ControlExecutor): bool = {
    val k = controlKeys
    val r = controlRecord(id)
    val answer = startAnswer(k, r, executor)
    val won = answer == "won"
    val started = {
      ...withRecord(k, id, { ...r, state: "started", started: controls.tick + 1, executor: executor }),
      head: { ...k.head, present: true, open: k.head.open + 1 },
      operations: k.operations.put(id, { executor: executor, ended: false, clears: 0 }),
    }
    all {
      r != NO_CONTROL,
      lease.state != "active" or k.head.closed != 0 or r.state != "dispatched",
      commitControls(
        if (won) { ...controls, starts: counted(controls.starts, id), ready: controls.ready.union(Set(id)) } else controls,
        if (won) started else k,
        { ...controlEvent("start", id, answer), executor: executor, won: won, held: controlHeld },
      ),
    }
  }

  // The winner of the start runs its opaque act.
  action controlAct(id: int): bool = all {
    controls.ready.contains(id),
    commitControls({ ...controls, acts: counted(controls.acts, id), ready: controls.ready.exclude(Set(id)) }, controlKeys,
      { ...controlEvent("act", id, "ran"), held: lease.state == "active" or lease.activation.phase == "quiesced" }),
  }

  // The act ran and its answer is lost.
  action controlLoseAnswer(id: int): bool = all {
    controls.acts.get(id) > 0,
    controlRecord(id).result == 0,
    not(controls.lost.contains(id)),
    commitControls({ ...controls, lost: controls.lost.union(Set(id)) }, controlKeys, controlEvent("loseAnswer", id, "lost")),
  }

  // The service marks a started record whose answer is lost.
  action controlUncertain(id: int): bool = all {
    controls.lost.contains(id),
    controlRecord(id).state == "started",
    commitControls(controls, withRecord(controlKeys, id, { ...controlRecord(id), state: "effect_unknown" }), controlEvent("uncertain", id, "effect_unknown")),
  }

  // The executor's connection closes: its attempt ends, and an act that it has not run never runs.
  action controlEnd(id: int): bool = all {
    controlKeys.operations.keys().contains(id),
    not(controlKeys.operations.get(id).ended),
    commitControls({ ...controls, ready: controls.ready.exclude(Set(id)) },
      { ...controlKeys, operations: controlKeys.operations.setBy(id, op => { ...op, ended: true }) }, controlEvent("end", id, "ended")),
  }

  // A result from executor that carries an executor and an attempt. A real result of the winner needs
  // its act. It gives the uncertain record its result, and deletes the operation key and lowers the
  // count only while that key exists. Every other result writes nothing.
  action controlResult(id: int, executor: ControlExecutor, carried: ControlExecutor, attempt: int, result: int): bool = {
    val k = controlKeys
    val r = controlRecord(id)
    val real = fromWinner(r, executor, carried, attempt)
    val won = real and r.state != "done"
    val keyed = k.operations.keys().contains(id)
    val done = withRecord(k, id, { ...r, state: "done", result: result })
    val answer = if (not(real)) "stale" else if (won or r.result == result) "result" else "conflict"
    all {
      r != NO_CONTROL,
      not(real) or controls.acts.get(id) > 0,
      commitControls(
        if (won and not(controls.known.keys().contains(id))) { ...controls, known: controls.known.put(id, result) } else controls,
        if (not(won)) k
        else if (not(keyed)) done
        else { ...done, head: { ...k.head, open: k.head.open - 1 }, operations: dropKey(k.operations, id) },
        { ...controlEvent("result", id, answer), executor: executor, carried: carried, attempt: attempt, result: result, won: won, stale: not(real) or (won and not(keyed)) },
      ),
    }
  }

  // A same-id request bound to b.
  action controlRetry(id: int, b: ControlBinding): bool = {
    val r = controlRecord(id)
    val same = r.binding == b
    all {
      r != NO_CONTROL,
      commitControls(controls, controlKeys,
        { ...controlEvent("retry", id, if (same) controlReplay(r) else "reuse"), request: b, result: if (same) r.result else 0 }),
    }
  }

  // A clearing reset starts for the ended key of an uncertain id, once every key's attempt ended.
  action controlResetStart(id: int): bool = {
    val k = controlKeys
    all {
      k.operations.keys().contains(id),
      k.operations.keys().forall(o => k.operations.get(o).ended),
      k.head.closed == 0,
      k.head.clearing == 0,
      commitControls(controls,
        { ...k, head: { ...k.head, clearing: CONTROL_RESET }, operations: k.operations.put(CONTROL_RESET, { executor: FIRST_EXECUTOR, ended: false, clears: id }) },
        { ...controlEvent("resetStart", id, "won"), executor: FIRST_EXECUTOR }),
    }
  }

  // The reset's real result deletes its own key, and the key that it clears while that key exists.
  action controlResetResult: bool = {
    val k = controlKeys
    all {
      k.head.clearing == CONTROL_RESET,
      {
        val id = k.operations.get(CONTROL_RESET).clears
        val open = if (k.operations.keys().contains(id)) k.head.open - 1 else k.head.open
        commitControls(controls, { ...k, head: { ...k.head, clearing: 0, open: open }, operations: dropKey(dropKey(k.operations, CONTROL_RESET), id) },
          { ...controlEvent("resetResult", id, "result"), executor: FIRST_EXECUTOR })
      },
    }
  }

  // The prepare closes the head in the batch that creates Activating.
  action controlPrepare: bool = all {
    prepare,
    putControls(controls, { ...controlKeys, head: { ...controlKeys.head, present: true, closed: lease.activation.id + 1 } }, controlEvent("prepare", 0, "activating")),
  }

  // The move deletes the operation keys that are left, once the attempt of each one ended.
  action controlDrain: bool = {
    val k = controlKeys
    val ended = k.operations.keys().forall(o => k.operations.get(o).ended)
    all {
      lease.state == "activating",
      lease.activation.phase == "prepared",
      k.operations != Map(),
      commitControls(controls, if (ended) { ...k, head: { ...k.head, open: 0, clearing: 0 }, operations: Map() } else k,
        controlEvent("drain", 0, if (ended) "drained" else "running")),
    }
  }

  // The move is quiesced once no operation key is left.
  action controlQuiesce: bool = {
    val drained = controlKeys.operations == Map()
    if (drained) all {
      quiesce,
      putControls({ ...controls, movers: controls.movers.union(Set(lease.activation.id)) }, controlKeys, controlEvent("quiesce", 0, "quiesced")),
    } else all {
      lease.state == "activating",
      lease.activation.phase == "prepared",
      not(lease.activation.expired),
      commitControls(controls, controlKeys, controlEvent("quiesce", 0, "undrained")),
    }
  }

  // The driver of activation by stores its decision to close an open id, under the lease that is
  // quiesced under by. The first decision of by stands, and one of an earlier move is replaced.
  action controlStage(id: int, by: int): bool = {
    val k = controlKeys
    val r = controlRecord(id)
    val stands = k.stages.keys().contains(id) and k.stages.get(id).activation == by
    val answer =
      if (lease.state == "activating" and lease.activation.phase == "prepared") "not_quiesced"
      else if (lease.state != "activating" or lease.activation.id != by) "mismatch"
      else if (stands) "stands"
      else "staged"
    val event = { ...controlEvent("stage", id, answer), activation: by }
    all {
      controlOpen(r),
      controls.movers.contains(by),
      if (answer == "staged")
        commitMoved(controls, { ...k, stages: k.stages.put(id, { activation: by, close: closeOf(r), admission: controls.admissions.get(id) }) }, event)
      else commitControls(controls, k, event),
    }
  }

  // The commit takes the role once the move decided each open id.
  action controlCommitActivation: bool = {
    val k = controlKeys
    val by = lease.activation.id
    val own = k.stages.keys().filter(id => k.stages.get(id).activation == by)
    val undecided = k.records.keys().filter(id => controlOpen(controlRecord(id))).exclude(own)
    if (undecided == Set()) all {
      commitActivation,
      putControls({ ...controls, committed: by, decided: controls.decided.union(own.map(id => { id: id, admission: k.stages.get(id).admission, activation: by })) },
        k, controlEvent("commit", 0, "active")),
    } else all {
      lease.state == "activating",
      lease.activation.phase == "quiesced",
      not(lease.activation.expired),
      commitControls(controls, k, controlEvent("commit", 0, "undecided")),
    }
  }

  // The first application of a decision that the Active lease committed closes the id and removes the
  // decision. An id that got its real result or its uncertain mark since keeps it. Without a committed
  // decision, as for a retry that was admitted since, the application changes nothing.
  action controlClose(id: int): bool = {
    val k = controlKeys
    val r = controlRecord(id)
    val due = lease.state == "active" and k.stages.keys().contains(id) and k.stages.get(id).activation == controls.committed
    val closed = if (controlOpen(r)) withRecord(k, id, { ...r, state: closeOf(r), closedBy: k.stages.get(id).activation }) else k
    all {
      k.stages.keys().contains(id) or controls.admissions.get(id) > 1,
      if (due) commitMoved(controls, { ...closed, stages: dropKey(k.stages, id) }, controlEvent("close", id, if (controlOpen(r)) closeOf(r) else "kept"))
      else commitControls(controls, k, controlEvent("close", id, "nothing")),
    }
  }

  action controlDeadline: bool = all { deadlinePasses, putControls(controls, controlKeys, controlEvent("deadline", 0, "expired")) }

  // The abort opens the head in the batch that deletes Activating.
  action controlAbort: bool = all {
    abort,
    putControls(controls, { ...controlKeys, head: { ...controlKeys.head, closed: 0, reopened: controls.tick + 1 } }, controlEvent("abort", 0, "aborted")),
  }

  // A generation move carries every record, and an Active lease with the decisions that it committed. It
  // drops the head, the operation keys, an Activating record and every other decision, and an executor
  // whose key the new generation lacks makes no legacy write. Where the lease key is lost before it, the
  // role has no lease.
  action controlGeneration(lost: bool): bool = {
    val g = world.object.generation + 1
    val object = { ...world.object, generation: g }
    val leased = lease.state == "active" and not(lost)
    val stages = controlKeys.stages.keys().filter(id => leased and controlKeys.stages.get(id).activation == controls.committed).mapBy(id => controlKeys.stages.get(id))
    val activation = if (lease.state == "active") controls.committed else lease.activation.id
    val moved = {
      ...controls, keys: controls.keys.put(g, { ...NO_CONTROL_KEYS, records: controlKeys.records, stages: stages }), tick: controls.tick + 1, ready: Set(),
      committed: if (leased) controls.committed else 0, event: controlEvent(if (lost) "loss" else "generation", 0, "copied"),
    }
    all {
      g <= CONTROL_LAST_GENERATION,
      not(lost) or lease.state == "active",
      controls' = moved,
      if (leased)
        grant({ ...now, lease: { ...lease, pair: { ...lease.pair, generation: g }, rev: 1 }, world: { ...world, object: object }, outcome: NO_OUTCOME })
      else
        commit({ ...now, lease: { ...ABSENT_LEASE, activation: { ...NO_ACTIVATION, id: activation } }, world: { ...world, object: object, listener: "open" }, outcome: NO_OUTCOME }),
    }
  }

  action controlOperationStep = {
    nondet id = CONTROL_IDS.oneOf()
    nondet owner = Set(1, 2).oneOf()
    nondet command = Set(1, 2).oneOf()
    nondet executor = CONTROL_EXECUTORS.oneOf()
    any {
      controlAdmit(id, controlBinding(owner, command, id)),
      controlDispatch(id),
      controlStart(id, executor),
      controlAct(id),
      controlLoseAnswer(id),
      controlUncertain(id),
      controlEnd(id),
    }
  }

  // A result or a retry, each as its winner or first caller sends it and with any other argument.
  action controlAnswerStep = {
    nondet id = CONTROL_IDS.oneOf()
    nondet owner = Set(1, 2).oneOf()
    nondet command = Set(1, 2).oneOf()
    nondet executor = CONTROL_EXECUTORS.oneOf()
    nondet carried = CONTROL_EXECUTORS.oneOf()
    nondet attempt = CONTROL_IDS.oneOf()
    nondet result = Set(1, 2).oneOf()
    val r = controlRecord(id)
    any {
      all { r.executor != NO_EXECUTOR, controlResult(id, r.executor, r.executor, r.binding.attempt, result) },
      all { r.executor != NO_EXECUTOR, controlResult(id, executor, r.executor, r.binding.attempt, result) },
      controlResult(id, executor, carried, attempt, result),
      controlRetry(id, r.binding),
      controlRetry(id, controlBinding(owner, command, attempt)),
    }
  }

  action controlMoveStep = {
    nondet id = CONTROL_IDS.oneOf()
    nondet by = CONTROL_IDS.oneOf()
    any { controlDrain, controlQuiesce, controlStage(id, lease.activation.id), controlStage(id, by), controlCommitActivation }
  }

  // What follows a decision: its application and the retry of an id that it closed.
  action controlApplyStep = {
    nondet id = CONTROL_IDS.oneOf()
    any { controlClose(id), controlSupersede(id) }
  }

  action controlLossStep = {
    nondet id = CONTROL_IDS.oneOf()
    any { controlResetStart(id), controlResetResult, controlEnd(CONTROL_RESET), controlDeadline, controlAbort, controlGeneration(false), controlGeneration(true) }
  }

  // A move takes many steps in a row, and a trace holds 30. So the steps that change nothing in it, and
  // more so those that end it, come only in some turns.
  action controlStep = {
    nondet turn = 1.to(4).oneOf()
    any {
      controlOperationStep,
      controlMoveStep,
      controlApplyStep,
      all { turn <= 2, controlAnswerStep },
      all { turn <= 2, controlPrepare },
      all { turn == 1, controlLossStep },
    }
  }

  // One id runs its act at most once.
  val controlActsAtMostOnce = CONTROL_IDS.forall(id => controls.acts.get(id) <= 1)

  // Each admission of an id has at most one won dispatch claim and one won start claim, and an act only
  // of a won start.
  val controlClaimsHaveOneWinner = CONTROL_IDS.forall(id => all {
    controls.dispatches.get(id) <= 1,
    controls.starts.get(id) <= controls.dispatches.get(id),
    controls.acts.get(id) == 0 or controls.starts.get(id) == 1,
  })

  // A known real result never changes, and each retry of its caller gets it.
  val controlKnownResultReplays = {
    val e = controls.event
    all {
      controls.known.keys().forall(id => controlRecord(id).state == "done" and controlRecord(id).result == controls.known.get(id)),
      e.name != "retry" or not(controls.known.keys().contains(e.id)) or e.request != controls.bound.get(e.id)
        or (e.answer == "result" and e.result == controls.known.get(e.id)),
    }
  }

  // An id with a won start and no known result never starts again, and each retry of its caller says
  // that the effect is unknown.
  val controlUncertainNeverRunsAgain = {
    val e = controls.event
    val uncertain = CONTROL_IDS.filter(id => controls.starts.get(id) > 0 and not(controls.known.keys().contains(id)))
    all {
      uncertain.forall(id => controls.starts.get(id) == 1 and Set("started", "effect_unknown").contains(controlRecord(id).state)),
      e.name != "retry" or not(uncertain.contains(e.id)) or e.request != controls.bound.get(e.id) or e.answer == "effect_unknown",
    }
  }

  // Only the executor that won the start gives a record its result, by its verified kind and identity
  // and its stated instance, for the attempt that the record keeps.
  val controlOnlyTheWinnerResolves = {
    val e = controls.event
    e.name != "result" or not(e.won) or all {
      e.executor.kind == controlRecord(e.id).executor.kind,
      e.executor.identity == controlRecord(e.id).executor.identity,
      e.executor.instance == controlRecord(e.id).executor.instance,
      e.carried == controlRecord(e.id).executor,
      e.attempt == controlRecord(e.id).binding.attempt,
    }
  }

  // Another kind, owner, scope, role, command, digest or attempt under a bound id changes nothing and
  // is refused.
  val controlReuseHasNoEffect = {
    val e = controls.event
    all {
      controlKeys.records.keys().forall(id => controlRecord(id).binding == controls.bound.get(id)),
      e.name != "retry" or e.request == controls.bound.get(e.id) or e.answer == "reuse",
    }
  }

  // No operation starts while a move holds the role, and none acts once the move is quiesced.
  val controlNoStartUnderActivation = not(controls.event.held) or (controls.event.name == "start" and not(controls.event.won))

  // A committed move decided each id that it found open.
  val controlMoveDecidesEachOpenId = controls.event.name != "commit" or controls.event.answer != "active" or
    controlKeys.records.keys().filter(id => controlOpen(controlRecord(id))).forall(id =>
      controls.decided.contains({ id: id, admission: controls.admissions.get(id), activation: controls.committed }))

  // A move closes only the admission of an id that it decided and committed.
  val controlClosesWhatItDecided = controlKeys.records.keys().forall(id => controlRecord(id).closedBy == 0 or
    controls.decided.contains({ id: id, admission: controls.admissions.get(id), activation: controlRecord(id).closedBy }))

  // The head counts exactly the operation keys other than a clearing reset's, whose place it names.
  val controlHeadCountsOperations = all {
    controlKeys.head.open == controlKeys.operations.keys().exclude(Set(CONTROL_RESET)).size(),
    (controlKeys.head.clearing == CONTROL_RESET) == controlKeys.operations.keys().contains(CONTROL_RESET),
  }
}
