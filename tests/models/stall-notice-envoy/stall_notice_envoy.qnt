// -*- mode: Bluespec; -*-
module stall_notice_envoy {
  pure def resolveCanonical(catalog: Set[(str,str)],subject: str): Set[str] = {
    val matching = catalog.filter(entry => entry._1 == subject).map(entry => entry._2)
    matching
  }

  pure def validTopicNumber(number: str): bool = Set("1","2147483647").contains(number)

  type ClaimClock = { enabled: bool, phase: int, now: int, passAt: int, owner: str -> int, until: str -> int }
  pure val noClaimClock: ClaimClock = { enabled:false,phase:0,now:0,passAt:0,owner:Map("A"->0,"B"->0),until:Map("A"->0,"B"->0) }
  pure def chunkClaimUntil(passStarted: int, claimAt: int): int = claimAt + 3
  val freshChunkClaims = not(watch.bad.contains("freshChunkClaims"))

  const PRS: Set[str]
  const READS: Set[bool]
  const MAX_HEAD: int
  const MAX_BASE: int
  const MAX_LOST: int
  const MAX_REPEAT: int
  const MAX_CLOSE: int
  const MAX_OFFLINE: int
  const MAX_LEAVE: int
  const MAX_SUBSCRIBE: int
  const MAX_CRASH: int


  pure val OPEN = "open"
  pure val CLOSED = "closed"
  pure val MERGED = "merged"

  pure val UNKNOWN = "UNKNOWN"
  pure val MERGEABLE = "MERGEABLE"
  pure val CONFLICTING = "CONFLICTING"

  pure val CONFIRM_TICKS = 2


  type GitHub = { state: str, head: int, conflicts: bool, computed: bool }

  type FirstRead = { head: int, age: int }

  type Record = {
    kept: bool, owed: bool, ladder: bool, first: FirstRead, told: Set[int], pending: int, closed: bool,
    standing: int, reached: Set[int], prepared: Set[(int, int)],
    observed: Set[int], history: Set[(int, int)], interest: int, closeAge: int, merged: bool,
  }

  type Answer = { state: str, head: int, mergeable: str, stale: bool }

  type Net = { heads: str -> List[int], bases: List[int] }

  type Spent = { base: int, lost: int, repeat: int, close: int, offline: int, leave: int, subscribe: int, crash: int, expiry: int, lateRecovery: int }

  type Limits = {
    head: int, base: int, lost: int, repeat: int, close: int, offline: int, leave: int,
    subscribe: int, crash: int, lateRecovery: int, streamExpiry: bool, scanDeadline: bool,
  }
  pure val maximumLimits: Limits = {
    head: MAX_HEAD, base: MAX_BASE, lost: MAX_LOST, repeat: MAX_REPEAT, close: MAX_CLOSE,
    offline: MAX_OFFLINE, leave: MAX_LEAVE, subscribe: MAX_SUBSCRIBE, crash: MAX_CRASH,
    lateRecovery: 1, streamExpiry: true, scanDeadline: true,
  }

  type Namespace = {
    enabled: bool, catalog: Set[(str,str,str)], aliases: Set[(str,str)], subject: str, normalized: str,
    number: str, requested: bool, resolved: bool, rejected: bool, targets: Set[str], bindings: str -> str,
  }
  pure val noNamespace: Namespace = {
    enabled:false,catalog:Set(),aliases:Set(),subject:"",normalized:"",number:"1",
    requested:false,resolved:false,rejected:false,targets:Set(),bindings:Map(),
  }
  pure def canonicalFor(n: Namespace, i: str): str = if (n.enabled) n.bindings.get(i) else "o/r"
  pure def sourceFor(n: Namespace, i: str): str = if (not(n.enabled)) i
    else n.catalog.filter(entry => entry._2 == canonicalFor(n,i)).fold(i,(_,entry) => entry._3)
  pure def knownFlag(flags: str -> bool, i: str): bool = if (flags.keys().contains(i)) flags.get(i) else false
  type Env = { reads: bool, spent: Spent, retired: Set[str], limits: Limits, namespace: Namespace, clock: ClaimClock }

  type Watch = {
    streak: str -> FirstRead,
    confirmed: str -> Set[int],
    decided: str -> Set[int],
    told: str -> Set[int],
    copied: str -> Set[int],
    bad: Set[str],
    seen: Set[str],
    cleared: str -> Set[int],
    unknown: str -> Set[int],
    receipts: Set[(str, int, int)],
    canonicalReads: Set[(str,str)],
    canonicalPublishes: Set[(str,str)],
  }


  var gh: str -> GitHub
  var net: Net
  var rec: str -> Record
  var inflight: str -> List[Answer]
  var subs: str -> bool
  var session: str -> int
  var live: str -> bool
  var stream: str -> Set[(int, int)]
  var inbox: str -> Set[int]
  var env: Env
  var watch: Watch


  pure val noFirst: FirstRead = { head: -1, age: 0 }
  pure val noRecord: Record = {
    kept: false, owed: false, ladder: false, first: noFirst, told: Set(), pending: -1, closed: false,
    standing: -1, reached: Set(), prepared: Set(), observed: Set(), history: Set(), interest: -1, closeAge: -1, merged: false,
  }

  pure def due(x: Record): bool =
    x.kept and x.interest != 0 and not(x.closed) and not(x.ladder) and (x.owed or (x.first.head >= 0 and x.first.age >= CONFIRM_TICKS))

  pure def owe(x: Record): Record = { ...x, kept: true, owed: true, closed: false, interest: 3 }

  pure def observeTerminal(x: Record, state: str): Record = if (state == OPEN) { ...x, closeAge: -1, merged: false }
    else { ...x, closeAge: if (x.closeAge < 0) 0 else x.closeAge, merged: x.merged or state == MERGED }

  pure def apply(x0: Record, a: Answer): Record = {
    val owed = x0.owed and a.stale
    val x = observeTerminal(if (a.state != OPEN or a.mergeable == MERGEABLE or a.head != x0.standing) { ...x0, standing: -1 } else x0, a.state)
    if (a.stale) { ...x0, owed: true }
    else if (a.state != OPEN) { ...noRecord, kept: true, owed: false, closed: true, told: x.told,
      history: x.history, observed: x.observed, prepared: x.prepared, closeAge: x.closeAge, merged: x.merged }
    else if (a.mergeable == UNKNOWN) { ...x, ladder: true }
    else if (a.mergeable == MERGEABLE) { ...x, owed: owed, ladder: false, first: noFirst }
    else if (x.standing == a.head) { ...x, owed: owed, ladder: false, first: noFirst }
    else if (x.first.head == a.head and x.first.age >= CONFIRM_TICKS)
      { ...x, owed: owed, ladder: false, first: noFirst, told: x.told.union(Set(a.head)),
        pending: if (x.told.contains(a.head)) x.pending else a.head, standing: a.head,
        reached: x.history.filter(pair => pair._1 == a.head).map(pair => pair._2) }
    else if (x.first.head == a.head) { ...x, owed: owed, ladder: false }
    else { ...x, owed: owed, ladder: false, first: { head: a.head, age: 0 } }
  }


  pure def watchedAnswer(w: Watch, i: str, pre: Record, post: Record, a: Answer): Watch = {
    val streak = w.streak.get(i)
    val confirms = not(a.stale) and a.state == OPEN and a.mergeable == CONFLICTING and streak.head == a.head and streak.age >= CONFIRM_TICKS
    val decides = post.pending >= 0 and post.pending != pre.pending
    val nextStreak =
      if (a.stale) streak
      else if (a.state != OPEN or a.mergeable == MERGEABLE) noFirst
      else if (a.mergeable == CONFLICTING and streak.head != a.head) { head: a.head, age: 0 }
      else streak
    {
      ...w,
      streak: w.streak.set(i, nextStreak),
      confirmed: if (confirms) w.confirmed.set(i, w.confirmed.get(i).union(Set(a.head))) else w.confirmed,
      decided: if (decides) w.decided.set(i, w.decided.get(i).union(Set(post.pending))) else w.decided,
      cleared: if (a.state == OPEN and a.mergeable == MERGEABLE) w.cleared.set(i, w.cleared.get(i).union(Set(a.head))) else w.cleared,
      unknown: if (a.state == OPEN and a.mergeable == UNKNOWN) w.unknown.set(i, w.unknown.get(i).union(Set(a.head))) else w.unknown,
      bad: w.bad
        .union(if (decides and w.decided.get(i).contains(post.pending)) Set("onceForEachHead") else Set())
        .union(if (decides and not(confirms and post.pending == a.head)) Set("toldOnlyConfirmed") else Set())
        .union(if (a.stale and pre.owed and not(post.owed)) Set("noTriggerLost") else Set()),
      seen: w.seen
        .union(if (decides and w.cleared.get(i).contains(a.head)) Set("toldAfterABasePush") else Set())
        .union(if (decides and w.unknown.get(i).contains(a.head)) Set("unknownThenConfirmed") else Set())
        .union(if (a.state == OPEN and a.mergeable == CONFLICTING and w.decided.get(i).contains(a.head) and not(decides)) Set("readAgainAfterEvent") else Set())
        .union(if (a.stale and pre.owed and post.owed) Set("staleAnswerKeptOwed") else Set()),
    }
  }

  pure def watchedTrigger(w: Watch, i: str, sub: bool, owing: bool, should: bool): Watch = {
    ...w,
    bad: w.bad
      .union(if (owing and not(sub)) Set("owedOnlySubscribed") else Set())
      .union(if (should and not(owing)) Set("readsOnEachPush") else Set()),
  }


  pure val noSpent: Spent = { base: 0, lost: 0, repeat: 0, close: 0, offline: 0, leave: 0, subscribe: 0, crash: 0, expiry: 0, lateRecovery: 0 }

  action initWithClock(open: str -> bool, conflicts: str -> bool, subscribed: str -> bool, reads: bool, limits: Limits, namespace: Namespace, clock: ClaimClock): bool = all {
    gh' = PRS.mapBy(i => { state: if (not(open.keys().contains(i))) MERGED else if (open.get(i)) OPEN else CLOSED,
      head:0,conflicts:knownFlag(conflicts,i),computed:namespace.enabled }),
    net' = { heads: PRS.mapBy(i => if (knownFlag(open,i) and not(namespace.enabled)) List(0) else List()), bases: List() },
    rec' = PRS.mapBy(i => noRecord),
    inflight' = PRS.mapBy(i => List()),
    subs' = PRS.mapBy(i => knownFlag(subscribed,i)),
    session' = PRS.mapBy(i => if (knownFlag(subscribed,i)) 1 else 0),
    live' = PRS.mapBy(i => knownFlag(subscribed,i)),
    stream' = PRS.mapBy(i => Set()),
    inbox' = PRS.mapBy(i => Set()),
    env' = { reads:reads,spent:noSpent,retired:PRS.exclude(open.keys()),limits:limits,namespace:namespace,clock:clock },
    watch' = {
      streak: PRS.mapBy(i => noFirst), confirmed: PRS.mapBy(i => Set()), decided: PRS.mapBy(i => Set()),
      told: PRS.mapBy(i => Set()), copied: PRS.mapBy(i => Set()), bad: Set(), seen: Set(),
      canonicalReads:Set(),canonicalPublishes:Set(),
      cleared: PRS.mapBy(i => Set()), unknown: PRS.mapBy(i => Set()), receipts: Set(),
    },
  }

  action initWithNamespace(open: str -> bool, conflicts: str -> bool, subscribed: str -> bool, reads: bool, limits: Limits, namespace: Namespace): bool =
    initWithClock(open,conflicts,subscribed,reads,limits,namespace,noClaimClock)

  action initClaimClock: bool = initWithClock(Map("A"->true,"B"->true),Map(),Map(),true,maximumLimits,noNamespace,{...noClaimClock,enabled:true})

  action initWithLimits(open: str -> bool, conflicts: str -> bool, subscribed: str -> bool, reads: bool, limits: Limits): bool =
    initWithNamespace(open,conflicts,subscribed,reads,limits,noNamespace)

  action initNamespaceCase(ambiguous: bool, number: str, former: bool): bool = {
    val active = if (ambiguous) Map("A"->true,"B"->true) else Map("A"->true)
    val catalog = Set(("acme/site_io","acme/site.io","A")).union(
      if (ambiguous) Set(("acme/site_io","acme/site_io","B")) else Set())
    initWithNamespace(active,active,active,true,
      {head:0,base:0,lost:0,repeat:0,close:0,offline:0,leave:0,subscribe:0,crash:0,lateRecovery:0,streamExpiry:false,scanDeadline:true},
      {...noNamespace,enabled:true,catalog:catalog,bindings:PRS.mapBy(_ => ""),number:number,
        subject:if (former) "legacy/site_io" else "acme/site_io",
        aliases:if (former) Set(("legacy/site_io","acme/site_io")) else Set()})
  }

  action initWith(open: str -> bool, conflicts: str -> bool, subscribed: str -> bool, reads: bool): bool =
    initWithLimits(open, conflicts, subscribed, reads, maximumLimits)

  action init = {
    nondet reads = READS.oneOf()
    nondet conflicts = PRS.setOfMaps(Set(true, false)).oneOf()
    nondet subscribed = PRS.setOfMaps(Set(true, false)).oneOf()
    nondet scanDeadline = Set(true,false).oneOf()
    initWithLimits(PRS.mapBy(i => true), conflicts, subscribed, reads, {...maximumLimits,scanDeadline:scanDeadline})
  }


  action pushHeadWith(i: str, c: bool, lose: bool): bool = all {
    gh.get(i).state == OPEN,
    gh.get(i).head < env.limits.head,
    lose implies env.spent.lost < env.limits.lost,
    val h = gh.get(i).head + 1
    all {
      gh' = gh.set(i, { ...gh.get(i), head: h, conflicts: c, computed: false }),
      net' = if (lose) net else { ...net, heads: net.heads.set(i, net.heads.get(i).append(h)) },
    },
    env' = if (lose) { ...env, spent: { ...env.spent, lost: env.spent.lost + 1 } } else env,
    rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, watch' = watch,
  }

  action pushHead(i: str): bool = {
    nondet c = Set(true, false).oneOf()
    nondet lose = Set(true, false).oneOf()
    pushHeadWith(i, c, lose)
  }

  action returnToHead(i: str, h: int): bool = all {
    gh.get(i).state == OPEN, h >= 0, h < gh.get(i).head, env.spent.repeat < env.limits.repeat,
    gh' = gh.set(i,{ ...gh.get(i),head:h,computed:false }),
    net' = { ...net,heads:net.heads.set(i,net.heads.get(i).append(h)) },
    env' = { ...env,spent:{ ...env.spent,repeat:env.spent.repeat+1 } },
    rec' = rec,inflight' = inflight,subs' = subs,session' = session,live' = live,stream' = stream,inbox' = inbox,watch' = watch,
  }

  action returnHead(i: str): bool = { nondet h = 0.to(MAX_HEAD).oneOf() returnToHead(i,h) }

  action pushBaseWith(c: str -> bool, lose: bool): bool = all {
    env.spent.base < env.limits.base,
    lose implies env.spent.lost < env.limits.lost,
    gh' = gh.keys().mapBy(i => {
      val g = gh.get(i)
      if (g.state == OPEN) { ...g, conflicts: c.get(i), computed: false } else g
    }),
    net' = if (lose) net else { ...net, bases: net.bases.append(env.spent.base + 1) },
    env' = { ...env, spent: { ...env.spent, base: env.spent.base + 1, lost: if (lose) env.spent.lost + 1 else env.spent.lost } },
    rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, watch' = watch,
  }

  action pushBase: bool = {
    nondet c = PRS.setOfMaps(Set(true, false)).oneOf()
    nondet lose = Set(true, false).oneOf()
    pushBaseWith(c, lose)
  }

  action compute(i: str): bool = all {
    gh.get(i).state == OPEN,
    not(gh.get(i).computed),
    gh' = gh.set(i, { ...gh.get(i), computed: true }),
    net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }

  action sameHeadEvent(i: str): bool = all {
    gh.get(i).state == OPEN,
    env.spent.repeat < env.limits.repeat,
    net' = { ...net, heads: net.heads.set(i, net.heads.get(i).append(gh.get(i).head)) },
    env' = { ...env, spent: { ...env.spent, repeat: env.spent.repeat + 1 } },
    gh' = gh, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, watch' = watch,
  }

  action close(i: str): bool = all {
    env.spent.close < env.limits.close,
    gh.get(i).state == OPEN,
    gh' = gh.set(i, { ...gh.get(i), state: CLOSED }),
    env' = { ...env, spent: { ...env.spent, close: env.spent.close + 1 } },
    net' = { ...net, heads: net.heads.set(i, net.heads.get(i).append(gh.get(i).head)) }, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, watch' = watch,
  }

  action merge(i: str): bool = all {
    env.spent.close < env.limits.close, gh.get(i).state == OPEN,
    gh' = gh.set(i, { ...gh.get(i), state: MERGED }),
    env' = { ...env, spent: { ...env.spent, close: env.spent.close + 1 } },
    net' = { ...net, heads: net.heads.set(i, net.heads.get(i).append(gh.get(i).head)) },
    rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, watch' = watch,
  }

  action reopen(i: str): bool = all {
    gh.get(i).state == CLOSED,
    gh' = gh.set(i, { ...gh.get(i), state: OPEN, computed: false }),
    net' = { ...net, heads: net.heads.set(i, net.heads.get(i).append(gh.get(i).head)) },
    rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }


  action offline(i: str): bool = all {
    live.get(i),
    env.spent.offline < env.limits.offline,
    live' = live.set(i, false),
    env' = { ...env, spent: { ...env.spent, offline: env.spent.offline + 1 } },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, stream' = stream, inbox' = inbox, watch' = watch,
  }

  action online(i: str): bool = all {
    subs.get(i),
    not(live.get(i)),
    live' = live.set(i, true),
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }

  action leave(i: str): bool = all {
    subs.get(i),
    env.spent.leave < env.limits.leave,
    subs' = subs.set(i, false),
    session' = session,
    live' = live.set(i, false),
    inbox' = inbox.set(i, Set()),
    env' = { ...env, spent: { ...env.spent, leave: env.spent.leave + 1 } },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, stream' = stream, watch' = watch,
  }

  action subscribe(i: str): bool = all {
    not(env.retired.contains(i)),
    not(subs.get(i)),
    env.spent.subscribe < env.limits.subscribe,
    subs' = subs.set(i, true),
    session' = session.set(i, 2 + env.spent.subscribe),
    live' = live.set(i, true),
    inbox' = inbox.set(i, Set()),
    env' = { ...env, spent: { ...env.spent, subscribe: env.spent.subscribe + 1 } },
    watch' = { ...watch, told: watch.told.set(i, Set()), copied: watch.copied.set(i, Set()) },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, stream' = stream,
  }

  action deliverWith(i: str, h: int): bool = all {
    live.get(i),
    inbox.get(i).contains(h),
    inbox' = inbox.set(i, inbox.get(i).exclude(Set(h))),
    watch' = {
      ...watch,
      told: watch.told.set(i, watch.told.get(i).union(Set(h))),
      receipts: watch.receipts.union(Set((i, session.get(i), h))),
      bad: watch.bad.union(if (watch.told.get(i).contains(h)) Set("onceForEachHead") else Set()),
      seen: watch.seen
        .union(Set("toldOnce"))
        .union(if (watch.told.get(i).exclude(Set(h)).size() > 0) Set("toldTwoHeads") else Set())
        .union(if (env.spent.offline > 0) Set("toldAfterOffline") else Set())
        .union(if (watch.copied.get(i).contains(h)) Set("lateSubscriberTold") else Set()),
    },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, env' = env,
  }

  action deliver(i: str): bool = nondet h = inbox.get(i).oneOf() deliverWith(i, h)


  action applyHeadEvent(i: str): bool = all {
    net.heads.get(i).length() > 0,
    val owing = env.reads and (subs.get(i) or rec.get(i).kept)
    all {
      rec' = if (owing) rec.set(i, observeTerminal({ ...owe(rec.get(i)), interest: if (subs.get(i)) 3 else 0 }, gh.get(i).state)) else rec,
      inflight' = if (owing) inflight.set(i, inflight.get(i).foldl(List(), (l, a) => l.append({ ...a, stale: true }))) else inflight,
      watch' = watchedTrigger(watch, i, subs.get(i), owing and subs.get(i), env.reads and subs.get(i)),
      net' = { ...net, heads: net.heads.set(i, net.heads.get(i).slice(1, net.heads.get(i).length())) },
    },
    gh' = gh, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action applyBaseEvent: bool = all {
    net.bases.length() > 0,
    val owing = PRS.filter(i => env.reads and rec.get(i).kept and not(rec.get(i).closed) and subs.get(i))
    val known = PRS.filter(i => env.reads and rec.get(i).kept and not(rec.get(i).closed))
    all {
      rec' = rec.keys().mapBy(i => if (known.contains(i)) { ...owe(rec.get(i)), interest: if (owing.contains(i)) 3 else 0 } else rec.get(i)),
      inflight' = inflight.keys().mapBy(i =>
        if (known.contains(i)) inflight.get(i).foldl(List(), (l, a) => l.append({ ...a, stale: true })) else inflight.get(i)),
      watch' = PRS.fold(watch, (w, i) =>
        watchedTrigger(w, i, subs.get(i), owing.contains(i), env.reads and rec.get(i).kept and not(rec.get(i).closed) and subs.get(i))),
      net' = { ...net, bases: net.bases.slice(1, net.bases.length()) },
    },
    gh' = gh, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action scan(i: str): bool = all {
    not(env.namespace.enabled) or (env.namespace.resolved and env.namespace.targets.contains(i)),
    env.reads,
    subs.get(i),
    not(env.retired.contains(i)),
    not(rec.get(i).kept) or rec.get(i).interest < 3 or not(rec.get(i).observed.contains(session.get(i))),
    val fresh = not(rec.get(i).kept) or (not(rec.get(i).observed.contains(session.get(i))) and rec.get(i).standing < 0)
    all {
      rec' = rec.set(i, { ...(if (fresh) owe(rec.get(i)) else rec.get(i)), interest: 3, observed: rec.get(i).observed.union(Set(session.get(i))) }),
      watch' = watchedTrigger({ ...watch, seen: watch.seen.union(Set("foundByScan")) }, i, subs.get(i), fresh, false),
      inflight' = if (fresh) inflight.set(i, inflight.get(i).foldl(List(), (answers,a) => answers.append({ ...a, stale: true }))) else inflight,
    },
    gh' = gh, net' = net, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action publishWith(i: str, crash: bool): bool = all {
    env.reads,
    rec.get(i).pending >= 0 or rec.get(i).prepared.size() > 0,
    crash implies env.spent.crash < env.limits.crash,
    val h = rec.get(i).pending
    val s = session.get(i)
    val x = rec.get(i)
    val targets = if (h >= 0 and subs.get(i)) Set((h, s)) else Set()
    val prepared = x.prepared.union(targets).exclude(x.history)
    val fresh = prepared.exclude(stream.get(i))
    val heads = fresh.filter(pair => pair._2 == s and subs.get(i)).map(pair => pair._1)
    all {
      stream' = stream.set(i, stream.get(i).union(fresh)),
      inbox' = inbox.set(i, inbox.get(i).union(heads)),
      rec' = rec.set(i, if (crash) { ...x, prepared: prepared } else { ...x, pending: -1, prepared: Set(),
        reached: x.reached.union(prepared.filter(pair => pair._1 == x.standing).map(pair => pair._2)),
        history: x.history.union(prepared) }),
      env' = if (crash) { ...env, spent: { ...env.spent, crash: env.spent.crash + 1 } } else env,
      watch' = { ...watch, seen: watch.seen.union(if (fresh.size() == 0) Set("republishDeduped") else Set()),
        canonicalPublishes:if (env.namespace.enabled and fresh.size()>0)
          watch.canonicalPublishes.union(Set((i,canonicalFor(env.namespace,i)))) else watch.canonicalPublishes },
    },
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live,
  }

  action publish(i: str): bool = publishWith(i, false)

  action copyToLateSubscriber(i: str): bool = all {
    env.reads,
    subs.get(i),
    val x = rec.get(i)
    all {
      x.kept,
      x.standing >= 0,
      x.pending < 0,
      not(x.owed),
      not(x.reached.contains(session.get(i))),
      rec' = rec.set(i, { ...x, reached: x.reached.union(Set(session.get(i))), history: x.history.union(Set((x.standing, session.get(i)))) }),
      inbox' = if (stream.get(i).contains((x.standing, session.get(i)))) inbox else inbox.set(i, inbox.get(i).union(Set(x.standing))),
      watch' = { ...watch, copied: if (not(stream.get(i).contains((x.standing, session.get(i)))))
        watch.copied.set(i, watch.copied.get(i).union(Set(x.standing))) else watch.copied },
    },
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live,
    stream' = stream.set(i, stream.get(i).union(Set((rec.get(i).standing, session.get(i))))), env' = env,
  }


  action readStartNormal(i: str): bool = all {
    env.reads,
    due(rec.get(i)),
    inflight.get(i).length() == 0,
    val g = gh.get(sourceFor(env.namespace,i))
    val m = if (not(g.computed)) UNKNOWN else if (g.conflicts) CONFLICTING else MERGEABLE
    inflight' = inflight.set(i, List({ state: g.state, head: g.head, mergeable: m, stale: false })),
    watch' = {...watch,canonicalReads:if (env.namespace.enabled) watch.canonicalReads.union(Set((i,canonicalFor(env.namespace,i)))) else watch.canonicalReads},
    gh' = gh, net' = net, rec' = rec, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action claimClockRead(i: str, owner: int): bool = all {
    env.clock.owner.get(i)==0 or env.clock.until.get(i)<=env.clock.now,
    val c = env.clock
    val acquired = {...c,owner:c.owner.set(i,owner),until:c.until.set(i,chunkClaimUntil(c.passAt,c.now)),phase:c.phase+1}
    env' = {...env,clock:acquired},
    inflight' = inflight.set(i,inflight.get(i).append({state:OPEN,head:0,mergeable:MERGEABLE,stale:false})),
    gh'=gh,net'=net,rec'=rec,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,watch'=watch,
  }

  action readStart(i: str): bool = if (env.clock.enabled) claimClockRead(i,1) else readStartNormal(i)

  action completeEarlierChunk: bool = {
    val c = env.clock
    all {
      c.phase==1 or c.phase==3,
      env'={...env,clock:{...c,now:c.now+2,owner:c.owner.set("A",0),phase:c.phase+1}},
      inflight'=inflight.set("A",List()),
      gh'=gh,net'=net,rec'=rec,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,watch'=watch,
    }
  }

  action competingChunkReader: bool = {
    val c = env.clock
    val taken = c.owner.get("B")==0 or c.until.get("B")<=c.now
    all {
      env.clock.phase==5,
      env'={...env,clock:{...c,phase:6,owner:if(taken)c.owner.set("B",2)else c.owner}},
      inflight'=if(taken)inflight.set("B",inflight.get("B").append({state:OPEN,head:0,mergeable:MERGEABLE,stale:false}))else inflight,
      watch'={...watch,bad:watch.bad.union(if(taken)Set("freshChunkClaims")else Set())},
      gh'=gh,net'=net,rec'=rec,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,
    }
  }

  action claimClockStep: bool = if(env.clock.phase==0 or env.clock.phase==2)readStart("A")
    else if(env.clock.phase==1 or env.clock.phase==3)completeEarlierChunk
    else if(env.clock.phase==4)readStart("B")
    else if(env.clock.phase==5)competingChunkReader
    else stutter

  action applyAnswer(i: str): bool = all {
    inflight.get(i).length() > 0,
    val a = inflight.get(i)[0]
    val pre = rec.get(i)
    val post = apply(pre, a)
    all {
      rec' = rec.set(i, post),
      inflight' = inflight.set(i, List()),
      watch' = watchedAnswer(watch, i, pre, post, a),
    },
    gh' = gh, net' = net, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action readPass: bool = all {
    env.reads, PRS.forall(i => inflight.get(i).length() == 0), PRS.exists(i => due(rec.get(i))),
    inflight' = PRS.mapBy(i => {
      val g = gh.get(sourceFor(env.namespace,i))
      if (due(rec.get(i))) List({ state: g.state, head: g.head,
        mergeable: if (not(g.computed)) UNKNOWN else if (g.conflicts) CONFLICTING else MERGEABLE, stale: false }) else List()
    }),
    watch' = {...watch,canonicalReads:if (env.namespace.enabled) watch.canonicalReads.union(
      PRS.filter(i => due(rec.get(i))).map(i => (i,canonicalFor(env.namespace,i)))) else watch.canonicalReads},
    gh' = gh, net' = net, rec' = rec, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action applyPass: bool = all {
    PRS.exists(i => inflight.get(i).length() > 0),
    rec' = PRS.mapBy(i => if (inflight.get(i).length() == 0) rec.get(i) else apply(rec.get(i), inflight.get(i)[0])),
    watch' = PRS.fold(watch, (w, i) => if (inflight.get(i).length() == 0) w
      else watchedAnswer(w, i, rec.get(i), apply(rec.get(i), inflight.get(i)[0]), inflight.get(i)[0])),
    inflight' = PRS.mapBy(i => List()),
    gh' = gh, net' = net, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action expireOpenIdentity(i: str): bool = all {
    rec.get(i).kept, env.spent.expiry == 0, inflight.get(i).length() == 0,
    rec' = rec.set(i, noRecord), stream' = stream.set(i, Set()), inbox' = inbox.set(i, Set()),
    env' = { ...env, spent: { ...env.spent, expiry: 1 } },
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live,
    watch' = { ...watch, copied: watch.copied.set(i, Set()) },
  }

  action closedRetentionPasses(i: str): bool = all {
    rec.get(i).kept, rec.get(i).closeAge >= 0, rec.get(i).closeAge < 2, not(rec.get(i).merged),
    rec' = rec.set(i, { ...rec.get(i), closeAge: 2 }),
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }


  action prune(i: str): bool = all {
    rec.get(i).kept, inflight.get(i).length() == 0,
    rec.get(i).merged or rec.get(i).closeAge == 2,
    val closedExpired = not(rec.get(i).merged) and rec.get(i).closeAge == 2
    all {
      rec' = rec.set(i, if (closedExpired) { ...noRecord,kept:true,closed:true,
        told:rec.get(i).told,history:rec.get(i).history,prepared:rec.get(i).prepared } else noRecord),
      stream' = if (closedExpired) stream.set(i, Set()) else stream,
      inbox' = if (closedExpired) inbox.set(i, Set()) else inbox,
      env' = if (rec.get(i).merged) { ...env, retired: env.retired.union(Set(i)) } else env,
      watch' = { ...watch, streak: watch.streak.set(i,noFirst),
        seen:watch.seen.union(if (closedExpired and inbox.get(i).size()>0) Set("expiredUnreadCopy") else Set()) },
    },
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live,
  }

  action requestNamespace: bool = all {
    env.namespace.enabled,not(env.namespace.requested),not(env.namespace.rejected),
    val n=env.namespace
    val normalized=n.aliases.filter(pair => pair._1==n.subject).fold(n.subject,(_,pair) => pair._2)
    val valid=validTopicNumber(n.number)
    env'={...env,namespace:{...n,normalized:normalized,requested:valid,rejected:not(valid)}},
    gh'=gh,net'=net,rec'=rec,inflight'=inflight,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,watch'=watch,
  }

  action discoverNamespace: bool = all {
    env.namespace.enabled,env.namespace.requested,not(env.namespace.resolved),
    val n=env.namespace
    val names=resolveCanonical(n.catalog.map(entry => (entry._1,entry._2)),n.normalized)
    val selected=n.catalog.filter(entry => entry._1==n.normalized and names.contains(entry._2))
    val targets=selected.map(entry => entry._3)
    val bindings=PRS.mapBy(i => selected.filter(entry => entry._3==i).fold("",(_,entry) => entry._2))
    all {
    env'={...env,namespace:{...n,resolved:true,targets:targets,bindings:bindings}},
    rec'=PRS.mapBy(i => if (targets.contains(i)) {...owe(rec.get(i)),interest:3,observed:Set(session.get(i))} else rec.get(i)),
    gh'=gh,net'=net,inflight'=inflight,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,watch'=watch,
    },
  }

  action publishNamespace: bool = all {
    env.namespace.enabled,PRS.exists(i => rec.get(i).pending>=0),
    val sending=PRS.filter(i => rec.get(i).pending>=0)
    all {
    rec'=PRS.mapBy(i => if (sending.contains(i)) {...rec.get(i),pending:-1,prepared:Set(),reached:Set(session.get(i)),
      history:rec.get(i).history.union(Set((rec.get(i).pending,session.get(i))))} else rec.get(i)),
    stream'=PRS.mapBy(i => if (sending.contains(i)) stream.get(i).union(Set((rec.get(i).pending,session.get(i)))) else stream.get(i)),
    inbox'=PRS.mapBy(i => if (sending.contains(i) and not(stream.get(i).contains((rec.get(i).pending,session.get(i)))))
      inbox.get(i).union(Set(rec.get(i).pending)) else inbox.get(i)),
    watch'={...watch,canonicalPublishes:watch.canonicalPublishes.union(sending.map(i => (i,canonicalFor(env.namespace,i))))},
    gh'=gh,net'=net,inflight'=inflight,subs'=subs,session'=session,live'=live,env'=env,
    },
  }

  action deliverNamespace: bool = all {
    env.namespace.enabled,PRS.exists(i => inbox.get(i).size()>0),
    val sending=PRS.filter(i => inbox.get(i).size()>0)
    val copies=sending.map(i => (i,session.get(i),rec.get(i).standing))
    all {
    watch'={...watch,told:PRS.mapBy(i => if(sending.contains(i)) watch.told.get(i).union(inbox.get(i)) else watch.told.get(i)),
      receipts:watch.receipts.union(copies),
      bad:watch.bad.union(if (copies.intersect(watch.receipts).size()>0) Set("onceForEachHead") else Set())},
    inbox'=PRS.mapBy(_ => Set()),
    gh'=gh,net'=net,rec'=rec,inflight'=inflight,subs'=subs,session'=session,live'=live,stream'=stream,env'=env,
    },
  }

  val canonicalRepositoryIdentity = not(env.namespace.enabled) or and {
    env.namespace.resolved implies env.namespace.targets == env.namespace.catalog.filter(entry => entry._1==env.namespace.normalized).map(entry => entry._3),
    watch.canonicalReads.union(watch.canonicalPublishes).forall(pair =>
      env.namespace.catalog.exists(entry => entry._3==pair._1 and entry._2==pair._2)),
    env.namespace.rejected implies not(env.namespace.requested or env.namespace.resolved),
  }

  action expireSettledStream(i: str): bool = all {
    env.limits.streamExpiry,
    rec.get(i).pending < 0, rec.get(i).prepared.size() == 0, inbox.get(i).size() == 0, stream.get(i).size() > 0,
    stream' = stream.set(i,Set()),
    gh' = gh,net' = net,rec' = rec,inflight' = inflight,subs' = subs,session' = session,live' = live,inbox' = inbox,env' = env,watch' = watch,
  }

  action recoverPastDuplicateWindow(i: str): bool = all {
    rec.get(i).pending >= 0, stream.get(i).size() > 0, env.spent.lateRecovery < env.limits.lateRecovery,
    stream' = stream.set(i, Set()), env' = { ...env, spent: { ...env.spent, lateRecovery: 1 } },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, inbox' = inbox, watch' = watch,
  }

  val scanBeforeLeaseExpiry = PRS.forall(i => not(subs.get(i) and rec.get(i).interest == 1))

  action tick: bool = all {
    PRS.forall(i => inflight.get(i).length() == 0),
    env.limits.scanDeadline implies scanBeforeLeaseExpiry,
    PRS.exists(i => rec.get(i).interest > 0 or rec.get(i).ladder or (rec.get(i).first.head >= 0 and rec.get(i).first.age < CONFIRM_TICKS)),
    rec' = rec.keys().mapBy(i => {
      val x = rec.get(i)
      val f = if (x.first.head >= 0 and x.first.age < CONFIRM_TICKS) { ...x.first, age: x.first.age + 1 } else x.first
      { ...x, ladder: false, first: f, interest: if (x.interest > 0) x.interest - 1 else x.interest }
    }),
    watch' = { ...watch,
      bad: watch.bad.union(if (not(scanBeforeLeaseExpiry)) Set("subscriberLeaseLive") else Set()),
      streak: watch.streak.keys().mapBy(i => {
      val r = watch.streak.get(i)
      if (r.head >= 0 and r.age < CONFIRM_TICKS) { ...r, age: r.age + 1 } else r
    }) },
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env,
  }

  action stutter: bool = all {
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }


  action environment = any {
    nondet i = PRS.oneOf() any {
      pushHead(i), returnHead(i), compute(i), sameHeadEvent(i), close(i), merge(i), reopen(i), offline(i), online(i), leave(i), subscribe(i), deliver(i), closedRetentionPasses(i), recoverPastDuplicateWindow(i), expireSettledStream(i),
    },
    pushBase,
    stutter,
  }

  action crashOnPublish(i: str): bool = publishWith(i, true)

  action envoy = any {
    nondet i = PRS.oneOf() any { applyHeadEvent(i), scan(i), copyToLateSubscriber(i), publish(i), crashOnPublish(i), readStart(i), applyAnswer(i), prune(i) },
    applyBaseEvent, tick,
    requestNamespace,discoverNamespace,
  }

  action step = if(env.clock.enabled) claimClockStep else any { environment, envoy }


  val onceForEachHead = not(watch.bad.contains("onceForEachHead"))
  val recoveryWithinDuplicateWindow = env.spent.lateRecovery == 0
  val onceWithinDuplicateWindow = recoveryWithinDuplicateWindow implies onceForEachHead

  val toldOnlyConfirmed = not(watch.bad.contains("toldOnlyConfirmed"))

  val owedOnlySubscribed = not(watch.bad.contains("owedOnlySubscribed"))

  val readsOnEachPush = not(watch.bad.contains("readsOnEachPush"))

  val noTriggerLost = not(watch.bad.contains("noTriggerLost"))

  val toldInTime = PRS.forall(i => watch.confirmed.get(i).subseteq(watch.decided.get(i)))

  val subscriberLeaseLive = env.limits.scanDeadline implies not(watch.bad.contains("subscriberLeaseLive"))
  val knownTriggersBlockStaleCopies = (env.reads and env.spent.lost == 0) implies PRS.forall(i =>
    (gh.get(i).state == OPEN and rec.get(i).kept and rec.get(i).standing >= 0 and
      net.heads.get(i).length() == 0 and net.bases.length() == 0 and
      (gh.get(i).head != rec.get(i).standing or not(gh.get(i).conflicts))) implies rec.get(i).owed)
  val safety = and { onceWithinDuplicateWindow, toldOnlyConfirmed, owedOnlySubscribed, readsOnEachPush, noTriggerLost, toldInTime, subscriberLeaseLive, knownTriggersBlockStaleCopies }


  def stuckAt(i: str, h: int): bool = {
    val g = gh.get(i)
    g.state == OPEN and g.head == h and g.conflicts and subs.get(i) and
      (not(env.namespace.enabled) or validTopicNumber(env.namespace.number))
  }

  def received(i: str, s: int, h: int): bool = watch.receipts.contains((i, s, h))

  val vars = (gh, net, rec, inflight, subs, session, live, stream, inbox, env, watch)

  temporal fairEvents = PRS.forall(i => weakFair(applyHeadEvent(i), vars)) and weakFair(applyBaseEvent, vars)
  temporal fairGitHub = PRS.forall(i => weakFair(compute(i), vars))
  temporal fairDiscovery = weakFair(requestNamespace,vars) and weakFair(discoverNamespace,vars)
  temporal fairReads = fairDiscovery and PRS.forall(i =>
    weakFair(readStart(i), vars) and weakFair(applyAnswer(i), vars) and weakFair(scan(i), vars) and weakFair(copyToLateSubscriber(i), vars))
  temporal fairTicks = weakFair(tick, vars)
  temporal fairPublish = PRS.forall(i => weakFair(publish(i), vars))
  temporal fairSessions = PRS.forall(i => weakFair(online(i), vars) and weakFair(deliver(i), vars))

  temporal toldWhileStuck = PRS.forall(i => 0.to(MAX_HEAD).forall(h => 1.to(MAX_SUBSCRIBE + 1).forall(s =>
    eventually(always(stuckAt(i, h) and session.get(i) == s)) implies eventually(received(i, s, h)))))

  temporal fair = and { fairEvents, fairGitHub, fairReads, fairTicks, fairPublish, fairSessions }
  temporal healthy = always(env.reads and env.spent.lost == 0 and env.spent.expiry == 0 and env.spent.lateRecovery == 0)
  temporal scanWithinLease = always(not(watch.bad.contains("subscriberLeaseLive")))
  temporal consumedBeforeExpiry = always(not(watch.seen.contains("expiredUnreadCopy")))

  temporal told = (fair and scanWithinLease and consumedBeforeExpiry) implies (healthy implies toldWhileStuck)

  val currentReceipts = PRS.forall(i => stuckAt(i,gh.get(i).head) implies received(i,session.get(i),gh.get(i).head))
  temporal toldCurrentWhileStuck = eventually(always(currentReceipts))
  temporal toldCurrent = (fair and scanWithinLease and consumedBeforeExpiry) implies (healthy implies toldCurrentWhileStuck)
  temporal toldBeforeTheChange = (fair and scanWithinLease and consumedBeforeExpiry) implies (always(not(env.reads) and env.spent.lost == 0) implies toldWhileStuck)
  temporal toldDespiteALostEvent = (fair and scanWithinLease and consumedBeforeExpiry) implies (always(env.reads) implies toldWhileStuck)
  temporal toldWithoutEvents = and { consumedBeforeExpiry, scanWithinLease, fairGitHub, fairReads, fairTicks, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutGitHub = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairReads, fairTicks, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutReads = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairTicks, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutTicks = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairReads, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutPublish = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairReads, fairTicks, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutSessions = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairReads, fairTicks, fairPublish } implies (healthy implies toldWhileStuck)
  temporal toldWithoutScanDeadline = (fair and consumedBeforeExpiry) implies (healthy implies toldWhileStuck)
  temporal toldWithoutLateCopies = and {
    consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairTicks,fairPublish,fairSessions,fairDiscovery,
    PRS.forall(i => weakFair(readStart(i),vars) and weakFair(applyAnswer(i),vars) and weakFair(scan(i),vars)),
  } implies (healthy implies PRS.forall(i => 0.to(MAX_HEAD).forall(h =>
    (eventually(watch.receipts.contains((i, 1, h))) and eventually(always(stuckAt(i, h) and session.get(i) == 2)))
      implies eventually(received(i, 2, h)))))
  temporal toldWithoutRetention = (fair and scanWithinLease) implies (healthy implies toldWhileStuck)

  temporal toldCurrentBeforeTheChange = (fair and scanWithinLease and consumedBeforeExpiry) implies (always(not(env.reads) and env.spent.lost==0) implies toldCurrentWhileStuck)
  temporal toldCurrentDespiteALostEvent = (fair and scanWithinLease and consumedBeforeExpiry) implies (always(env.reads) implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutEvents = and {consumedBeforeExpiry,scanWithinLease,fairGitHub,fairReads,fairTicks,fairPublish,fairSessions} implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutGitHub = and {consumedBeforeExpiry,scanWithinLease,fairEvents,fairReads,fairTicks,fairPublish,fairSessions} implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutReads = and {consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairTicks,fairPublish,fairSessions} implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutTicks = and {consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairReads,fairPublish,fairSessions} implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutPublish = and {consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairReads,fairTicks,fairSessions} implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutSessions = and {consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairReads,fairTicks,fairPublish} implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutScanDeadline = (fair and consumedBeforeExpiry) implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutLateCopies = and {
    consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairTicks,fairPublish,fairSessions,fairDiscovery,
    PRS.forall(i => weakFair(readStart(i),vars) and weakFair(applyAnswer(i),vars) and weakFair(scan(i),vars)),
  } implies (healthy implies toldCurrentWhileStuck)
  temporal toldCurrentWithoutRetention = (fair and scanWithinLease) implies (healthy implies toldCurrentWhileStuck)


  val toldOnce = watch.seen.contains("toldOnce")
  val toldTwoHeads = watch.seen.contains("toldTwoHeads")
  val oneEventAcrossBasePushes = watch.seen.contains("readAgainAfterEvent")
  val toldAfterABasePush = watch.seen.contains("toldAfterABasePush")
  val unknownThenConfirmed = watch.seen.contains("unknownThenConfirmed")
  val foundByScan = watch.seen.contains("foundByScan")
  val republishDeduped = watch.seen.contains("republishDeduped")
  val toldAfterOffline = watch.seen.contains("toldAfterOffline")
  val staleAnswerKeptOwed = watch.seen.contains("staleAnswerKeptOwed")
  val lateSubscriberTold = watch.seen.contains("lateSubscriberTold")
}
