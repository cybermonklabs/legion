// -*- mode: Bluespec; -*-
/// When Envoy tells a session outside Legion, subscribed to its pull request's topics, that the pull
/// request's head conflicts with its base (dispatch://INFRA-6565/spec#b-r-envoy).
///
/// The model states Envoy's merge-state path (packages/envoy/internal/mergestate): the webhook
/// listener owes a read of a pull request with a subscriber on a push to its head or its base, and
/// on finding a new subscriber; Dispatch reads GitHub's `mergeable` and confirms a conflict with two
/// CONFLICTING reads at least a minute apart; the listener sends a separate copy to each session
/// following `notifications.github.<owner>.<repo>.pr.<n>.merge_state`. Each copy uses the session's
/// existing inbox. GitHub, the transport of its webhook deliveries and the subscribed session are the
/// environment. With READS false the model is Envoy before the change: nothing reads the merge
/// state, and nothing tells the session.
///
/// "Told" is a delivery to the live subscribed session, not a published message. The README names
/// the Go function each action states and what the model leaves out.
module stall_notice_envoy {
  // Catalog entries pair an exact sanitized topic with its canonical GitHub owner/name.
  pure def resolveCanonical(catalog: Set[(str,str)],subject: str): Set[str] = {
    val matching = catalog.filter(entry => entry._1 == subject).map(entry => entry._2)
    matching
  }

  pure def validTopicNumber(number: str): bool = Set("1","2147483647").contains(number)

  // A claim-clock projection executes three chunks: two 20-second queries complete before
  // the final chunk starts at 40 seconds. One clock tick is ten seconds; claims last three.
  type ClaimClock = { enabled: bool, phase: int, now: int, passAt: int, owner: str -> int, until: str -> int }
  pure val noClaimClock: ClaimClock = { enabled:false,phase:0,now:0,passAt:0,owner:Map("A"->0,"B"->0),until:Map("A"->0,"B"->0) }
  pure def chunkClaimUntil(passStarted: int, claimAt: int): int = claimAt + 3
  val freshChunkClaims = not(watch.bad.contains("freshChunkClaims"))
  // ---------------------------------------------------------------------------------------------
  // Bounds. Each instance fixes them (stall_notice_envoy_checks.qnt); the README gives each reason.
  // ---------------------------------------------------------------------------------------------

  /// The pull requests, all on one base, each with at most one subscribed session.
  const PRS: Set[str]
  /// Envoy's code: false before the change (no merge-state read), true with it.
  const READS: Set[bool]
  /// The largest head number: a pull request starts at head 0, and each push to it adds one.
  const MAX_HEAD: int
  /// Pushes to the base in one behaviour.
  const MAX_BASE: int
  /// Webhook deliveries lost for good, the redelivery sweep's 72 hours past.
  const MAX_LOST: int
  /// pull_request deliveries of an unchanged head: GitHub's redelivery of one, a ready_for_review,
  /// or an edit.
  const MAX_REPEAT: int
  /// Closes of a pull request; each can be followed by a reopen.
  const MAX_CLOSE: int
  /// Times the subscribed session goes offline (its consumer keeps its messages).
  const MAX_OFFLINE: int
  /// Times a subscription ends: the session unsubscribes, or it is gone and its row reaped.
  const MAX_LEAVE: int
  /// Subscriptions made after the behaviour starts (a late subscriber).
  const MAX_SUBSCRIBE: int
  /// Listener crashes between a publish and the clear of the record's pending event.
  const MAX_CRASH: int

  // ---------------------------------------------------------------------------------------------
  // Names.
  // ---------------------------------------------------------------------------------------------

  pure val OPEN = "open"
  pure val CLOSED = "closed"
  pure val MERGED = "merged"

  /// GitHub's `mergeable`: null (not computed), false or true.
  pure val UNKNOWN = "UNKNOWN"
  pure val MERGEABLE = "MERGEABLE"
  pure val CONFLICTING = "CONFLICTING"

  /// The one-minute wait between the two CONFLICTING reads that confirm a conflict
  /// (mergestate.ConfirmWait), in ticks of the 30-second ladder wait (mergestate.LadderWait).
  pure val CONFIRM_TICKS = 2

  // ---------------------------------------------------------------------------------------------
  // Types.
  // ---------------------------------------------------------------------------------------------

  /// GitHub's side of one pull request.
  type GitHub = { state: str, head: int, conflicts: bool, computed: bool }

  /// A first CONFLICTING read (mergestate.FirstRead): head -1 for none; age counts ticks since the
  /// read and stops at CONFIRM_TICKS.
  type FirstRead = { head: int, age: int }

  /// The pull request's record in envoy_merge_state (mergestate.Record). kept says the key exists;
  /// owed names a read obligation; ladder waits after an unknown answer; told retains decided
  /// heads; pending is the unpublished head or -1; closed is a terminal answer; standing is the
  /// confirmed current conflict or -1; reached names its recipients. history retains every sent
  /// (head, session) pair, observed names sessions seen by a scan, and interest is its retry lease.
  type Record = {
    kept: bool, owed: bool, ladder: bool, first: FirstRead, told: Set[int], pending: int, closed: bool,
    standing: int, reached: Set[int], prepared: Set[(int, int)],
    observed: Set[int], history: Set[(int, int)], interest: int, closeAge: int, merged: bool,
  }

  /// One answer of GitHub that Dispatch's reader holds before it writes it (mergestate.Answer).
  /// stale: a trigger owed a new read after this read began (Record.OwedSeq past Answer.Seq).
  type Answer = { state: str, head: int, mergeable: str, stale: bool }

  /// The webhook deliveries on their way to the listener: the heads of each pull request's
  /// pull_request events (opened, synchronize, reopened), in order, and the pushes to the base.
  type Net = { heads: str -> List[int], bases: List[int] }

  /// What the environment has spent of its bounds.
  type Spent = { base: int, lost: int, repeat: int, close: int, offline: int, leave: int, subscribe: int, crash: int, expiry: int, lateRecovery: int }

  /// One exhaustive scenario selects its limits once. The unrestricted instances use every
  /// instance bound together; scenario unions explore independent cases without their product.
  type Limits = {
    head: int, base: int, lost: int, repeat: int, close: int, offline: int, leave: int,
    subscribe: int, crash: int, lateRecovery: int, streamExpiry: bool, scanDeadline: bool,
  }
  pure val maximumLimits: Limits = {
    head: MAX_HEAD, base: MAX_BASE, lost: MAX_LOST, repeat: MAX_REPEAT, close: MAX_CLOSE,
    offline: MAX_OFFLINE, leave: MAX_LEAVE, subscribe: MAX_SUBSCRIBE, crash: MAX_CRASH,
    lateRecovery: 1, streamExpiry: true, scanDeadline: true,
  }

  /// The environment of a behaviour: Envoy's code and what it has spent.
  // Discovery retains the canonical catalog, the lossy subscription, and each record's target.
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

  /// What the properties and witnesses read, which no Envoy action reads (told and copied are of the
  /// pull request's current session). streak is the watch's own
  /// run of CONFLICTING reads of one head, which a MERGEABLE read or a read of another head ends;
  /// confirmed the heads read CONFLICTING again at least CONFIRM_TICKS into their streak; decided
  /// the heads an event was decided for; told the heads delivered to the live subscribed session;
  /// bad the names of the safety claims a step broke; seen the names of the witnesses reached;
  /// cleared and unknown the heads a MERGEABLE answer, and an `unknown` answer, was read for.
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

  // ---------------------------------------------------------------------------------------------
  // State.
  // ---------------------------------------------------------------------------------------------

  var gh: str -> GitHub
  var net: Net
  var rec: str -> Record
  /// Dispatch's reader: the answer it read and has not yet written, per pull request.
  var inflight: str -> List[Answer]
  /// Whether the pull request's topics have a subscribed session (an interest row), and whether
  /// that session is connected.
  var subs: str -> bool
  /// The subscribed session of each pull request: 0 for none, and a new number for each session
  /// that subscribes.
  var session: str -> int
  var live: str -> bool
  /// The heads of the merge-state events the stream holds for each pull request (the Nats-Msg-Id of
  /// each names its head), and those the session's consumer holds undelivered.
  var stream: str -> Set[(int, int)]
  var inbox: str -> Set[int]
  var env: Env
  var watch: Watch

  // ---------------------------------------------------------------------------------------------
  // Pure rules of Envoy, each as the Go function it names.
  // ---------------------------------------------------------------------------------------------

  pure val noFirst: FirstRead = { head: -1, age: 0 }
  pure val noRecord: Record = {
    kept: false, owed: false, ladder: false, first: noFirst, told: Set(), pending: -1, closed: false,
    standing: -1, reached: Set(), prepared: Set(), observed: Set(), history: Set(), interest: -1, closeAge: -1, merged: false,
  }

  /// mergestate.Record.Due: a read is due when one is owed or a first read waits a minute, and no
  /// `unknown` answer's 30-second wait runs.
  pure def due(x: Record): bool =
    x.kept and x.interest != 0 and not(x.closed) and not(x.ladder) and (x.owed or (x.first.head >= 0 and x.first.age >= CONFIRM_TICKS))

  /// mergestate.Record.Owe: a trigger owes a read, which a read already begun does not answer.
  pure def owe(x: Record): Record = { ...x, kept: true, owed: true, closed: false, interest: 3 }

  pure def observeTerminal(x: Record, state: str): Record = if (state == OPEN) { ...x, closeAge: -1, merged: false }
    else { ...x, closeAge: if (x.closeAge < 0) 0 else x.closeAge, merged: x.merged or state == MERGED }

  /// mergestate.Record.Apply: one answer of GitHub written to the record. It returns the record.
  pure def apply(x0: Record, a: Answer): Record = {
    // An answer read before the last trigger leaves that trigger's read owed.
    val owed = x0.owed and a.stale
    // The standing conflict ends with a read that finds its head clean, closed or replaced.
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

  // ---------------------------------------------------------------------------------------------
  // The watch: each step judged against the claims, from the state around the step and never from
  // Envoy's own answers.
  // ---------------------------------------------------------------------------------------------

  /// The watch after Dispatch wrote answer a of pull request i, its record now post.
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

  /// The watch after a trigger of pull request i: owing names whether it owed a read, should whether
  /// the claim of R13 owes one (a push to the head or to the base of a pull request with a
  /// subscriber).
  pure def watchedTrigger(w: Watch, i: str, sub: bool, owing: bool, should: bool): Watch = {
    ...w,
    bad: w.bad
      .union(if (owing and not(sub)) Set("owedOnlySubscribed") else Set())
      .union(if (should and not(owing)) Set("readsOnEachPush") else Set()),
  }

  // ---------------------------------------------------------------------------------------------
  // Initial states.
  // ---------------------------------------------------------------------------------------------

  pure val noSpent: Spent = { base: 0, lost: 0, repeat: 0, close: 0, offline: 0, leave: 0, subscribe: 0, crash: 0, expiry: 0, lateRecovery: 0 }

  /// The initial state of a behaviour: which pull requests are open, whether each head conflicts,
  /// which have a subscribed session, and Envoy's code. Each open pull request is at head 0, GitHub
  /// has not computed it, and its opened event is on its way.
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

  // ---------------------------------------------------------------------------------------------
  // The environment: GitHub and its webhook deliveries.
  // ---------------------------------------------------------------------------------------------

  /// A push to the pull request's branch: a new head, which conflicts or not (c), and which GitHub
  /// has not computed. Its synchronize delivery goes to the listener, or is lost for good (lose).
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

  /// A push to the base: each open pull request's head conflicts or not as c says, and GitHub
  /// computes each again. Its push delivery goes to the listener, or is lost for good.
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

  /// GitHub computes `mergeable` for the head and the base as they stand.
  action compute(i: str): bool = all {
    gh.get(i).state == OPEN,
    not(gh.get(i).computed),
    gh' = gh.set(i, { ...gh.get(i), computed: true }),
    net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }

  /// Another pull_request delivery of the head: GitHub's redelivery of one, a ready_for_review, an
  /// edit.
  action sameHeadEvent(i: str): bool = all {
    gh.get(i).state == OPEN,
    env.spent.repeat < env.limits.repeat,
    net' = { ...net, heads: net.heads.set(i, net.heads.get(i).append(gh.get(i).head)) },
    env' = { ...env, spent: { ...env.spent, repeat: env.spent.repeat + 1 } },
    gh' = gh, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, watch' = watch,
  }

  /// A closed pull request may reopen; a merged one never does.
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

  /// The pull request reopens at its head; its reopened delivery goes to the listener.
  action reopen(i: str): bool = all {
    gh.get(i).state == CLOSED,
    gh' = gh.set(i, { ...gh.get(i), state: OPEN, computed: false }),
    net' = { ...net, heads: net.heads.set(i, net.heads.get(i).append(gh.get(i).head)) },
    rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The environment: the subscribed session.
  // ---------------------------------------------------------------------------------------------

  /// The session's connection drops; its consumer keeps what is published for it.
  action offline(i: str): bool = all {
    live.get(i),
    env.spent.offline < env.limits.offline,
    live' = live.set(i, false),
    env' = { ...env, spent: { ...env.spent, offline: env.spent.offline + 1 } },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, stream' = stream, inbox' = inbox, watch' = watch,
  }

  /// The subscribed session connects again.
  action online(i: str): bool = all {
    subs.get(i),
    not(live.get(i)),
    live' = live.set(i, true),
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }

  /// The subscription ends: the session unsubscribes, or it is gone and the reaper removes its row
  /// with its consumer.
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

  /// A session subscribes to the pull request's topics (a new session, or the owner's session
  /// launched again). Its consumer starts after the last message the stream holds, so it receives no
  /// event published before it; what it has been told starts empty.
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

  /// The live session receives one event its consumer holds.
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

  // ---------------------------------------------------------------------------------------------
  // Envoy: the webhook listener.
  // ---------------------------------------------------------------------------------------------

  /// The webhook route hands a pull_request delivery (opened, synchronize, reopened) to the
  /// listener's requester (mergestate.Requester.Observe): a pull request with a subscriber owes a
  /// read, and an answer read before it no longer answers it. Before the change the delivery is
  /// published and nothing else happens.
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

  /// The webhook route hands a push to the base to the requester: each pull request on that base
  /// with a record and a subscriber owes a read (mergestate.Requester.Observe, basePushed).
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

  /// The listener's scan of the interest rows (mergestate.Listener.scan): a pull request with a
  /// subscriber and no record gets one, which owes a read.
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

  /// The listener publishes the record's pending event (mergestate.Listener.publish): the stream
  /// stores it once for its head (its Nats-Msg-Id names the head), the subscribed session's consumer
  /// takes a stored message, and the record's pending event is cleared, unless the listener crashes
  /// before that write (crash).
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

  /// The listener's scan finds a subscribed session that the standing conflict's event never
  /// reached (it subscribed after the publish, or nobody was subscribed then), while no trigger
  /// waits on a read, and sends that session a copy on its own topic (mergestate.Listener.copyOne).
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

  // ---------------------------------------------------------------------------------------------
  // Envoy: Dispatch's reader.
  // ---------------------------------------------------------------------------------------------

  /// Dispatch's reader reads GitHub for a record whose read is due (mergestate.Reader.pass, in
  /// batches of five pull requests per GraphQL query): GitHub answers for the head and the base as
  /// they stand.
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

  // Read eligibility uses the persisted claim's owner/deadline, not perfect in-flight exclusion.
  // A represents each of the two preceding chunks; B is the final chunk's pull request.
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

  /// Dispatch's reader writes the answer it read to the record (mergestate.Record.Apply, under the
  /// bucket's compare-and-swap).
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

  // Reader.Pass starts every due read. The replay's bound fits one query chunk.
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

  // Negative control only: expiry of an open PR's identity, as in the old CI bucket policy.
  action expireOpenIdentity(i: str): bool = all {
    rec.get(i).kept, env.spent.expiry == 0, inflight.get(i).length() == 0,
    rec' = rec.set(i, noRecord), stream' = stream.set(i, Set()), inbox' = inbox.set(i, Set()),
    env' = { ...env, spent: { ...env.spent, expiry: 1 } },
    gh' = gh, net' = net, inflight' = inflight, subs' = subs, session' = session, live' = live,
    watch' = { ...watch, copied: watch.copied.set(i, Set()) },
  }

  // One macro step is 60 days since the close the listener observed, not a bucket-wide TTL.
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

  // Listener records a subscription; invalid GraphQL numbers never start discovery.
  action requestNamespace: bool = all {
    env.namespace.enabled,not(env.namespace.requested),not(env.namespace.rejected),
    val n=env.namespace
    val normalized=n.aliases.filter(pair => pair._1==n.subject).fold(n.subject,(_,pair) => pair._2)
    // Four raw boundary inputs, not a second numeric parser. TLC integers cannot hold MAX_INT+1.
    val valid=validTopicNumber(n.number)
    env'={...env,namespace:{...n,normalized:normalized,requested:valid,rejected:not(valid)}},
    gh'=gh,net'=net,rec'=rec,inflight'=inflight,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,watch'=watch,
  }

  // Dispatch resolves every matching canonical repository, not a guessed reverse of the topic.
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

  // One PublishPending pass, used by the namespace conformance trace.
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

  // Recovery after 72 hours, after publication but before recording the sent triple.
  action recoverPastDuplicateWindow(i: str): bool = all {
    rec.get(i).pending >= 0, stream.get(i).size() > 0, env.spent.lateRecovery < env.limits.lateRecovery,
    stream' = stream.set(i, Set()), env' = { ...env, spent: { ...env.spent, lateRecovery: 1 } },
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, inbox' = inbox, watch' = watch,
  }

  /// The listener scans every 30 seconds; its interest lease lasts 90. A continuously subscribed
  /// record must be scanned before the clock can expire that lease. Otherwise weak fairness
  /// permits scans exactly after every expiry and starves the intermittently enabled reader.
  val scanBeforeLeaseExpiry = PRS.forall(i => not(subs.get(i) and rec.get(i).interest == 1))

  /// 30 seconds pass while a first read or an `unknown` answer waits. The reader writes each answer
  /// it read before the next tick (a stated bound).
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

  /// Nothing moves: the end of a bounded behaviour is no deadlock.
  action stutter: bool = all {
    gh' = gh, net' = net, rec' = rec, inflight' = inflight, subs' = subs, session' = session, live' = live, stream' = stream, inbox' = inbox, env' = env, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The steps.
  // ---------------------------------------------------------------------------------------------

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

  // ---------------------------------------------------------------------------------------------
  // Claims (dispatch://INFRA-6565/spec#b-r-claims, for a subscribed session: spec#b-r-envoy).
  // ---------------------------------------------------------------------------------------------

  /// Receipt identity is unconditional: a late restart never erases a duplicate.
  val onceForEachHead = not(watch.bad.contains("onceForEachHead"))
  /// The production two-write publication path requires recovery before stream deduplication expires.
  val recoveryWithinDuplicateWindow = env.spent.lateRecovery == 0
  val onceWithinDuplicateWindow = recoveryWithinDuplicateWindow implies onceForEachHead

  /// Never falsely: an event is decided only for a head read CONFLICTING twice, at least a minute
  /// apart, with no MERGEABLE read of it between.
  val toldOnlyConfirmed = not(watch.bad.contains("toldOnlyConfirmed"))

  /// GitHub's budget: a trigger owes a read only of a pull request with a subscriber.
  val owedOnlySubscribed = not(watch.bad.contains("owedOnlySubscribed"))

  /// The triggers of R13: a push to the head or to the base of a pull request with a subscriber
  /// (and a record, for the base) owes a read.
  val readsOnEachPush = not(watch.bad.contains("readsOnEachPush"))

  /// No trigger is lost to a read that began before it: its read stays owed.
  val noTriggerLost = not(watch.bad.contains("noTriggerLost"))

  /// Told in time: from the step that confirms a conflict of a head, an event of that head is decided.
  val toldInTime = PRS.forall(i => watch.confirmed.get(i).subseteq(watch.decided.get(i)))

  val subscriberLeaseLive = env.limits.scanDeadline implies not(watch.bad.contains("subscriberLeaseLive"))
  val knownTriggersBlockStaleCopies = (env.reads and env.spent.lost == 0) implies PRS.forall(i =>
    (gh.get(i).state == OPEN and rec.get(i).kept and rec.get(i).standing >= 0 and
      net.heads.get(i).length() == 0 and net.bases.length() == 0 and
      (gh.get(i).head != rec.get(i).standing or not(gh.get(i).conflicts))) implies rec.get(i).owed)
  val safety = and { onceWithinDuplicateWindow, toldOnlyConfirmed, owedOnlySubscribed, readsOnEachPush, noTriggerLost, toldInTime, subscriberLeaseLive, knownTriggersBlockStaleCopies }

  // ---------------------------------------------------------------------------------------------
  // Liveness: a head that conflicts and stays so is told to the session subscribed to its topics.
  // ---------------------------------------------------------------------------------------------

  /// Head h of i's pull request conflicts on GitHub while it is open and a session subscribed; a
  /// session that stays subscribed is one session (a new one starts what it was told afresh).
  def stuckAt(i: str, h: int): bool = {
    val g = gh.get(i)
    g.state == OPEN and g.head == h and g.conflicts and subs.get(i) and
      (not(env.namespace.enabled) or validTopicNumber(env.namespace.number))
  }

  // Told and its late-copy control use the same session-specific receipt decision.
  def received(i: str, s: int, h: int): bool = watch.receipts.contains((i, s, h))

  val vars = (gh, net, rec, inflight, subs, session, live, stream, inbox, env, watch)

  // The assumptions of Told, each its own conjunct so that a control can remove one alone.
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
  /// A behaviour of Envoy with the change, in which every delivery reaches the listener.
  temporal healthy = always(env.reads and env.spent.lost == 0 and env.spent.expiry == 0 and env.spent.lateRecovery == 0)
  temporal scanWithinLease = always(not(watch.bad.contains("subscriberLeaseLive")))
  /// A continuously subscribed session consumes its copy before transport retention removes it.
  temporal consumedBeforeExpiry = always(not(watch.seen.contains("expiredUnreadCopy")))

  /// Told: under every assumption, a head that stays conflicting is told to its subscribed session.
  temporal told = (fair and scanWithinLease and consumedBeforeExpiry) implies (healthy implies toldWhileStuck)

  // On the bounded histories every head/session predicate eventually stabilizes, and receipts
  // only grow. This form and Told therefore agree; CI checks both and refutes paired controls.
  val currentReceipts = PRS.forall(i => stuckAt(i,gh.get(i).head) implies received(i,session.get(i),gh.get(i).head))
  temporal toldCurrentWhileStuck = eventually(always(currentReceipts))
  temporal toldCurrent = (fair and scanWithinLease and consumedBeforeExpiry) implies (healthy implies toldCurrentWhileStuck)
  /// Told by Envoy before the change, which reads no merge state: a violate property, the five
  /// stalls of the Problem.
  temporal toldBeforeTheChange = (fair and scanWithinLease and consumedBeforeExpiry) implies (always(not(env.reads) and env.spent.lost == 0) implies toldWhileStuck)
  /// Told when a delivery is lost for good, the redelivery sweep's 72 hours past: the gap the
  /// README shows.
  temporal toldDespiteALostEvent = (fair and scanWithinLease and consumedBeforeExpiry) implies (always(env.reads) implies toldWhileStuck)
  // Each control removes one assumption and must give a counterexample.
  temporal toldWithoutEvents = and { consumedBeforeExpiry, scanWithinLease, fairGitHub, fairReads, fairTicks, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutGitHub = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairReads, fairTicks, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutReads = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairTicks, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutTicks = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairReads, fairPublish, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutPublish = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairReads, fairTicks, fairSessions } implies (healthy implies toldWhileStuck)
  temporal toldWithoutSessions = and { consumedBeforeExpiry, scanWithinLease, fairEvents, fairGitHub, fairReads, fairTicks, fairPublish } implies (healthy implies toldWhileStuck)
  temporal toldWithoutScanDeadline = (fair and consumedBeforeExpiry) implies (healthy implies toldWhileStuck)
  // This control can fail only after S1 actually received H, while S2 stays on that same H but
  // receives no copy. S1's earlier receipt must not satisfy S2's Told obligation.
  temporal toldWithoutLateCopies = and {
    consumedBeforeExpiry,scanWithinLease,fairEvents,fairGitHub,fairTicks,fairPublish,fairSessions,fairDiscovery,
    PRS.forall(i => weakFair(readStart(i),vars) and weakFair(applyAnswer(i),vars) and weakFair(scan(i),vars)),
  } implies (healthy implies PRS.forall(i => 0.to(MAX_HEAD).forall(h =>
    (eventually(watch.receipts.contains((i, 1, h))) and eventually(always(stuckAt(i, h) and session.get(i) == 2)))
      implies eventually(received(i, 2, h)))))
  /// Without the retention premise, a sent but unread copy can expire with no further publication.
  temporal toldWithoutRetention = (fair and scanWithinLease) implies (healthy implies toldWhileStuck)

  // The CI exports disjoin each original/current control. A counterexample must refute both.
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

  // ---------------------------------------------------------------------------------------------
  // Witnesses: each an observation the checker must reach.
  // ---------------------------------------------------------------------------------------------

  val toldOnce = watch.seen.contains("toldOnce")
  val toldTwoHeads = watch.seen.contains("toldTwoHeads")
  val oneEventAcrossBasePushes = watch.seen.contains("readAgainAfterEvent")
  /// A head read MERGEABLE, then made to conflict by a push to its base (#6058's shape), is told.
  val toldAfterABasePush = watch.seen.contains("toldAfterABasePush")
  val unknownThenConfirmed = watch.seen.contains("unknownThenConfirmed")
  val foundByScan = watch.seen.contains("foundByScan")
  val republishDeduped = watch.seen.contains("republishDeduped")
  val toldAfterOffline = watch.seen.contains("toldAfterOffline")
  val staleAnswerKeptOwed = watch.seen.contains("staleAnswerKeptOwed")
  /// A session that subscribed after its head's event was published is told by a copy.
  val lateSubscriberTold = watch.seen.contains("lateSubscriberTold")
}
