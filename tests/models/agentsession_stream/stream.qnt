module stream {
  pure val CLIENTS = Set("a", "b")
  pure val MAX_COMMITS = 4
  pure val MAX_CHECKPOINTS = 1
  pure val MAX_DROPS = 1
  pure val MAX_DISCONNECTS = 1

  pure val IDLE = "idle"
  pure val REPLAYING = "replaying"
  pure val LIVE = "live"
  pure val GONE = "gone"

  type Client = {
    phase: str,
    kind: str,
    window: bool,
    behind: bool,
    snap: int,
    start: int,
    streamAt: int,
    kick: bool,
    responded: bool,
    seen: int,
    gapped: bool,
    doubled: bool,
    shown: Set[int],
  }

  pure val FRESH: Client = {
    phase: IDLE,
    kind: "",
    window: false,
    behind: false,
    snap: 0,
    start: 1,
    streamAt: 1,
    kick: false,
    responded: false,
    seen: 0,
    gapped: false,
    doubled: false,
    shown: Set(),
  }

  var logHead: int
  var covers: int
  var checkpoints: int
  var listening: bool
  var notices: int
  var drops: int
  var missed: bool
  var disconnects: int
  var clients: str -> Client

  pure def opened(kind: str, start: int, snap: int, window: bool): Client =
    { ...FRESH, phase: REPLAYING, kind: kind, window: window, snap: snap, start: start, streamAt: start, seen: start - 1 }

  pure def shownUpTo(c: Client, firstSeq: int, lastSeq: int): Client =
    if (firstSeq > lastSeq) c
    else {
      ...c,
      gapped: c.gapped or firstSeq > c.seen + 1,
      doubled: c.doubled or firstSeq <= c.seen,
      seen: lastSeq,
      shown: c.shown.union(firstSeq.to(lastSeq)),
    }

  pure def kicked(c: Client): Client = if (c.phase == LIVE) { ...c, kick: true } else c

  action keepLog = all {
    logHead' = logHead,
    covers' = covers,
    checkpoints' = checkpoints,
  }

  action keepListen = all {
    listening' = listening,
    notices' = notices,
    drops' = drops,
    missed' = missed,
  }

  action keepClients = all {
    clients' = clients,
    disconnects' = disconnects,
  }

  action kickAll = all {
    clients' = CLIENTS.mapBy(id => kicked(clients.get(id))),
    disconnects' = disconnects,
  }

  action setClient(id: str, c: Client): bool = all {
    clients' = clients.set(id, c),
    disconnects' = disconnects,
    keepLog,
    keepListen,
  }

  action init = all {
    logHead' = 0,
    covers' = 0,
    checkpoints' = 0,
    listening' = true,
    notices' = 0,
    drops' = 0,
    missed' = false,
    disconnects' = 0,
    clients' = CLIENTS.mapBy(_ => FRESH),
  }

  action commit = all {
    logHead < MAX_COMMITS,
    logHead' = logHead + 1,
    covers' = covers,
    checkpoints' = checkpoints,
    listening' = listening,
    notices' = if (listening) notices + 1 else notices,
    drops' = drops,
    missed' = (missed or not(listening)),
    keepClients,
  }

  action notice = all {
    notices > 0,
    notices' = notices - 1,
    listening' = listening,
    drops' = drops,
    missed' = missed,
    keepLog,
    kickAll,
  }

  action lose = all {
    listening,
    drops < MAX_DROPS,
    listening' = false,
    notices' = 0,
    drops' = drops + 1,
    missed' = (missed or notices > 0),
    keepLog,
    keepClients,
  }

  action redial = all {
    not(listening),
    listening' = true,
    notices' = notices,
    drops' = drops,
    missed' = missed,
    keepLog,
    kickAll,
  }

  action checkpoint(upTo: int): bool = all {
    checkpoints < MAX_CHECKPOINTS,
    covers < upTo,
    upTo <= logHead,
    logHead' = logHead,
    covers' = upTo,
    checkpoints' = checkpoints + 1,
    keepListen,
    keepClients,
  }

  action load(id: str): bool = all {
    clients.get(id).phase == IDLE,
    setClient(id, opened("load", covers + 1, logHead, covers > 0)),
  }

  action replay(id: str): bool = {
    val c = clients.get(id)
    all {
      c.phase == REPLAYING,
      c.seen < c.snap,
      setClient(id, shownUpTo(c, c.seen + 1, c.seen + 1)),
    }
  }

  action listen(id: str): bool = {
    val c = clients.get(id)
    all {
      c.phase == REPLAYING,
      c.seen >= c.snap,
      setClient(id, { ...c, phase: LIVE, streamAt: c.snap + 1, kick: true, behind: logHead > c.snap }),
    }
  }

  action respond(id: str): bool = {
    val c = clients.get(id)
    all {
      c.phase == LIVE,
      not(c.responded),
      setClient(id, { ...c, responded: true }),
    }
  }

  action drain(id: str): bool = {
    val c = clients.get(id)
    all {
      c.phase == LIVE,
      c.kick,
      setClient(id, shownUpTo({ ...c, kick: false, streamAt: logHead + 1 }, c.streamAt, logHead)),
    }
  }

  action disconnect(id: str): bool = {
    val c = clients.get(id)
    all {
      disconnects < MAX_DISCONNECTS,
      c.phase == REPLAYING or c.phase == LIVE,
      clients' = clients.set(id, { ...c, phase: GONE, kick: false }),
      disconnects' = disconnects + 1,
      keepLog,
      keepListen,
    }
  }

  action reload(id: str): bool = {
    val c = clients.get(id)
    val fromCheckpoint = c.seen < covers
    val firstSeq = if (fromCheckpoint) covers + 1 else c.seen + 1
    all {
      c.phase == GONE,
      setClient(id, opened("reload", firstSeq, logHead, fromCheckpoint)),
    }
  }

  action resume(id: str): bool = all {
    clients.get(id).phase == GONE,
    setClient(id, opened("resume", logHead + 1, logHead, false)),
  }

  action step = any {
    commit,
    notice,
    lose,
    redial,
    nondet upTo = 1.to(MAX_COMMITS).oneOf()
    checkpoint(upTo),
    nondet id = CLIENTS.oneOf()
    any { load(id), replay(id), listen(id), respond(id), drain(id), disconnect(id), reload(id), resume(id) },
  }

  val StreamContiguous = CLIENTS.forall(id => not(clients.get(id).gapped) and not(clients.get(id).doubled))

  val ReplayBeforeResponse = CLIENTS.forall(id => {
    val c = clients.get(id)
    c.responded implies c.start.to(c.snap).subseteq(c.shown)
  })

  val quiet = and {
    logHead == MAX_COMMITS,
    listening,
    notices == 0,
    CLIENTS.forall(id => clients.get(id).phase != REPLAYING and not(clients.get(id).kick)),
  }

  val CaughtUp = quiet implies CLIENTS.forall(id => clients.get(id).phase == LIVE implies clients.get(id).seen == logHead)

  observation listenedBehindTheLog = CLIENTS.exists(id => {
    val c = clients.get(id)
    and { c.behind, c.phase == LIVE, c.seen == logHead, c.seen > c.snap }
  })

  observation reloadedFromTheCheckpoint = CLIENTS.exists(id => {
    val c = clients.get(id)
    and { c.kind == "reload", c.window, c.phase == LIVE, c.responded, c.seen >= c.start }
  })

  observation reloadedAfterTheLastSeen = CLIENTS.exists(id => {
    val c = clients.get(id)
    and { c.kind == "reload", not(c.window), covers > 0, c.phase == LIVE, c.responded, c.seen >= c.start }
  })

  observation resumedAndStreamed = CLIENTS.exists(id => {
    val c = clients.get(id)
    and { c.kind == "resume", c.phase == LIVE, c.seen >= c.start }
  })

  observation caughtUpAfterALostNotice = and {
    missed,
    quiet,
    CLIENTS.exists(id => {
      val c = clients.get(id)
      and { c.phase == LIVE, c.snap < logHead, c.seen == logHead }
    }),
  }

  run replayThenLiveTest =
    init
      .then(commit)
      .then(load("a"))
      .then(commit)
      .then(replay("a"))
      .then(listen("a"))
      .then(respond("a"))
      .then(drain("a"))
      .then(notice)
      .then(notice)
      .then(drain("a"))
      .expect(and { clients.get("a").seen == 2, listenedBehindTheLog, StreamContiguous, ReplayBeforeResponse })

  run lostNoticeTest =
    init
      .then(load("a"))
      .then(listen("a"))
      .then(drain("a"))
      .then(commit)
      .then(lose)
      .then(commit)
      .then(redial)
      .then(drain("a"))
      .then(commit)
      .then(notice)
      .then(drain("a"))
      .then(commit)
      .then(notice)
      .then(drain("a"))
      .expect(and { clients.get("a").seen == 4, quiet, CaughtUp, caughtUpAfterALostNotice, StreamContiguous })

  run reloadFromTheCheckpointTest =
    init
      .then(commit)
      .then(commit)
      .then(load("a"))
      .then(replay("a"))
      .then(replay("a"))
      .then(listen("a"))
      .then(respond("a"))
      .then(drain("a"))
      .then(disconnect("a"))
      .then(commit)
      .then(commit)
      .then(checkpoint(3))
      .then(reload("a"))
      .then(replay("a"))
      .then(listen("a"))
      .then(respond("a"))
      .expect(and { reloadedFromTheCheckpoint, clients.get("a").shown == Set(4), StreamContiguous, ReplayBeforeResponse })

  run reloadAfterTheLastSeenTest =
    init
      .then(commit)
      .then(commit)
      .then(checkpoint(1))
      .then(load("a"))
      .then(replay("a"))
      .then(listen("a"))
      .then(respond("a"))
      .then(disconnect("a"))
      .then(commit)
      .then(commit)
      .then(reload("a"))
      .then(replay("a"))
      .then(replay("a"))
      .then(listen("a"))
      .then(respond("a"))
      .expect(and { reloadedAfterTheLastSeen, clients.get("a").shown == Set(3, 4), StreamContiguous, ReplayBeforeResponse })

  run resumeIsForwardOnlyTest =
    init
      .then(commit)
      .then(load("a"))
      .then(replay("a"))
      .then(listen("a"))
      .then(respond("a"))
      .then(disconnect("a"))
      .then(commit)
      .then(commit)
      .then(resume("a"))
      .then(listen("a"))
      .then(respond("a"))
      .then(drain("a"))
      .then(commit)
      .then(notice)
      .then(drain("a"))
      .expect(and { resumedAndStreamed, clients.get("a").shown == Set(4), StreamContiguous, ReplayBeforeResponse })
}
