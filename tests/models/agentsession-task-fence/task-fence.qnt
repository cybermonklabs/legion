module taskFence {
  type Lease = { epoch: int, live: bool }
  type Receipt = { writer: int, parent: Lease }
  pure val absent = { writer: 0, parent: { epoch: 0, live: false } }

  var parent: Lease
  var oldEpoch: int
  var child: Receipt
  var task: Receipt
  var triedStaleCreate: bool
  var triedStaleDelivery: bool

  action init = all {
    parent' = { epoch: 1, live: true }, oldEpoch' = 1,
    child' = absent, task' = absent,
    triedStaleCreate' = false, triedStaleDelivery' = false,
  }

  action keepWrites = all {
    child' = child, task' = task,
    triedStaleCreate' = triedStaleCreate, triedStaleDelivery' = triedStaleDelivery,
  }

  action expire = all {
    parent.live,
    parent' = { ...parent, live: false }, oldEpoch' = oldEpoch,
    keepWrites,
  }

  action takeOver = all {
    not(parent.live), parent.epoch == oldEpoch,
    parent' = { epoch: 2, live: true }, oldEpoch' = oldEpoch,
    keepWrites,
  }

  action oldCreate = all {
    child == absent,
    parent' = parent, oldEpoch' = oldEpoch, task' = task,
    triedStaleCreate' = (triedStaleCreate or oldEpoch != parent.epoch),
    triedStaleDelivery' = triedStaleDelivery,
    child' = if (parent.live and oldEpoch == parent.epoch)
      { writer: oldEpoch, parent: parent } else child,
  }

  action deliver(writer: int): bool = all {
    child != absent,
    parent' = parent, oldEpoch' = oldEpoch, child' = child,
    triedStaleCreate' = triedStaleCreate,
    triedStaleDelivery' = (triedStaleDelivery or writer != parent.epoch),
    task' = if (task == absent and parent.live and writer == parent.epoch)
      { writer: writer, parent: parent } else task,
  }

  action oldDeliver = deliver(oldEpoch)
  action recover = all { parent.epoch != oldEpoch, deliver(parent.epoch) }
  action step = any { expire, takeOver, oldCreate, oldDeliver, recover }

  val FencedTaskWrites = all {
    child != absent implies (child.parent.live and child.writer == child.parent.epoch),
    task != absent implies (child != absent and task.parent.live and task.writer == task.parent.epoch),
  }

  val IndInv = all {
    parent.in(Set({ epoch: 1, live: true }, { epoch: 1, live: false },
      { epoch: 2, live: true }, { epoch: 2, live: false })),
    oldEpoch == 1, triedStaleCreate.in(Bool), triedStaleDelivery.in(Bool),
    child.in(Set(absent, { writer: 1, parent: { epoch: 1, live: true } })),
    task.in(Set(absent, { writer: 1, parent: { epoch: 1, live: true } },
      { writer: 2, parent: { epoch: 2, live: true } })),
    task != absent implies child != absent,
  }

  run staleCreateTest =
    init.then(expire).then(takeOver).then(oldCreate)
      .expect(triedStaleCreate and FencedTaskWrites)

  run staleDeliveryTest =
    init.then(oldCreate).then(expire).then(takeOver).then(oldDeliver)
      .expect(triedStaleDelivery and FencedTaskWrites)

  run staleCreateLeavesNoChildTest =
    init.then(expire).then(takeOver).then(oldCreate)
      .expect(child == absent and task == absent)

  run recoveryAfterTakeoverTest =
    init.then(oldCreate).then(expire).then(takeOver).then(oldDeliver)
      .expect(child.writer == 1 and task == absent)
      .then(recover)
      .expect(child.writer == 1 and task.writer == 2)

  run deliveredTaskNotReplacedTest =
    init.then(oldCreate).then(oldDeliver).then(expire).then(takeOver).then(recover)
      .expect(task.writer == 1)

  run expiredCreateTest =
    init.then(expire).then(oldCreate)
      .expect(not(parent.live) and child == absent and FencedTaskWrites)
}
