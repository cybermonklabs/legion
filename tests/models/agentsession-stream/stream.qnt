module stream {
  type Client = { phase: int, from: int, cursor: int, snapshot: int,
                  seen: List[int], replied: bool, kick: bool, reopened: bool }

  var committed: int
  var listening: bool
  var redialed: bool
  var clients: int -> Client

  pure val ids = Set(0, 1)
  pure val limit = 4
  pure val blank = { phase: 0, from: 0, cursor: 0, snapshot: 0,
                     seen: [], replied: false, kick: false, reopened: false }

  action init = all {
    committed' = 0,
    listening' = true,
    redialed' = false,
    clients' = Map(0 -> blank, 1 -> blank),
  }

  action commit = all {
    committed < limit,
    committed' = committed + 1,
    clients' = ids.fold(clients, (m, i) => {
      val c = clients.get(i)
      if (listening and c.phase == 2) m.set(i, { ...c, kick: true }) else m
    }),
    listening' = listening,
    redialed' = redialed,
  }

  action drop = all {
    listening and not(redialed),
    listening' = false,
    clients' = clients,
    committed' = committed,
    redialed' = redialed,
  }

  action redial = all {
    not(listening),
    listening' = true,
    redialed' = true,
    clients' = ids.fold(clients, (m, i) => {
      val c = clients.get(i)
      if (c.phase == 2) m.set(i, { ...c, kick: true }) else m
    }),
    committed' = committed,
  }

  action setClient(i: int, c: Client): bool = all {
    clients' = clients.set(i, c),
    committed' = committed,
    listening' = listening,
    redialed' = redialed,
  }

  action attach(i: int): bool = {
    val c = clients.get(i)
    val from = if (c.reopened) committed else 0
    all {
      c.phase == 0,
      setClient(i, { ...c, phase: 1, from: from, cursor: from, snapshot: committed }),
    }
  }

  action replay(i: int): bool = {
    val c = clients.get(i)
    val target = c.cursor + 1
    all {
      c.phase == 1 and c.cursor < c.snapshot,
      setClient(i, { ...c, cursor: target, seen: c.seen.append(target) }),
    }
  }

  action respond(i: int): bool = {
    val c = clients.get(i)
    all {
      c.phase == 1 and c.cursor == c.snapshot,
      setClient(i, { ...c, phase: 2, replied: true, kick: true }),
    }
  }

  action drain(i: int): bool = {
    val c = clients.get(i)
    val target = c.cursor + 1
    all {
      c.phase == 2 and c.kick,
      setClient(i, if (c.cursor == committed) { ...c, kick: false }
        else { ...c, cursor: target, seen: c.seen.append(target) }),
    }
  }

  action disconnect(i: int): bool = {
    val c = clients.get(i)
    all {
      c.phase == 2 and not(c.reopened),
      setClient(i, { ...blank, reopened: true }),
    }
  }

  action clientStep = {
    nondet i = ids.oneOf()
    any { attach(i), replay(i), respond(i), drain(i), disconnect(i) }
  }

  action step = any { commit, drop, redial, clientStep }

  val StreamContiguous = ids.forall(i => {
    val c = clients.get(i)
    c.cursor == c.from + c.seen.length() and
      c.seen.indices().forall(j => c.seen[j] == c.from + j + 1)
  })

  val ReplayBeforeResponse = ids.forall(i => {
    val c = clients.get(i)
    c.replied implies c.cursor >= c.snapshot
  })

  val CaughtUp = (committed == limit and listening) implies ids.forall(i => {
    val c = clients.get(i)
    (c.phase == 2 and not(c.kick)) implies c.cursor == committed
  })
}
