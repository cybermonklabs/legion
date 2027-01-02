// -*- mode: Bluespec; -*-
/// The order in which the transactions of the Legion daemon ask Postgres for locks, across the trees
/// and the projects of one database. Each transaction asks for the first lock that it still lacks, in
/// LOCK_ORDER, and waits as Postgres makes it wait. The model checks that no transactions ever wait for
/// each other in a circle, that no row is written outside its tree's locks, and that transactions of
/// different trees and projects stay apart.
/// README.md names the Go and the SQL that each part states and what the model leaves out.
module lock_order {

  /// Every class of lock that a transaction can wait for, first to last. The advisory locks have the
  /// names of the daemon's registry (Keys in platform/pg/keys.go), or the name in their SQL.
  /// A lock's rank is its class's place here, and then its key's place in KEY_ORDER.
  pure val LOCK_ORDER: List[str] = List(
    "leader",
    "engine",
    "barrier",
    "tree",
    "admission",
    "pull_request",
    "pause.issue",
    "outbox.lifecycle",
    "outbox.catch-up",
    "hook-prompts-message",
    "intake_give_up_notice",
    "agentsession.descendants",
    "agentsession.workspace",
    "session_evidence_table",
    "ohmypi_session_tables",
    "outbox row",
    "selected_claims.owner",
  )

  /// The rows of an issue have no place in LOCK_ORDER: a transaction takes them at any time once it may
  /// write them.
  pure val ISSUE_ROW = "issue row"
  pure val ROWS: Set[str] = Set(ISSUE_ROW, "outbox row")

  /// The classes that no serving transaction waits for: three are asked for with a try, and the migrate
  /// lock is taken before the daemon serves.
  pure val NEVER_WAITED_FOR: Set[str] = Set("daemon", "merge_read", "claim_index_build", "migrate")

  /// The classes that keep projects, tasks, trees and passes of admission apart.
  pure val WIDE: Set[str] = Set("leader", "engine", "barrier", "tree", "admission")

  /// Every other class guards one short check of its own rows, whatever the tree or the project.
  pure val LEAVES: Set[str] =
    LOCK_ORDER.foldl(Set(), (found, class) => found.union(Set(class))).exclude(WIDE).exclude(ROWS)

  /// Two projects on one database, their trees, and an issue that begins in each tree.
  pure val PROJECT_OF: str -> str = Map("P1" -> "P", "P2" -> "P", "Q1" -> "Q")
  pure val FIRST_TREES: str -> str = Map("i1" -> "P1", "i2" -> "P2", "j1" -> "Q1")
  pure val KEY_ORDER: List[str] = List("P", "Q", "P1", "P2", "Q1", "i1", "i2", "j1", "all")

  pure def placesOf(names: List[str]): str -> int =
    names.indices().fold(Map(), (places, i) => places.put(names[i], i))
  pure val RANK: str -> int = placesOf(LOCK_ORDER)
  pure val KEY_RANK: str -> int = placesOf(KEY_ORDER)

  type Lock = { class: str, key: str, shared: bool }

  pure def exclusive(class: str, key: str): Lock = { class: class, key: key, shared: false }

  pure def conflicts(a: Lock, b: Lock): bool =
    a.class == b.class and a.key == b.key and not(a.shared and b.shared)

  pure def comesBefore(a: Lock, b: Lock): bool = or {
    RANK.get(a.class) < RANK.get(b.class),
    a.class == b.class and KEY_RANK.get(a.key) < KEY_RANK.get(b.key),
  }

  /// How a run holds its projects: each tree's key under shared barriers, the exclusive barriers alone,
  /// or no barrier at all.
  pure val TREES = "trees"
  pure val EXCLUSIVE = "exclusive"
  pure val NO_BARRIER = "no barrier"

  /// What one transaction is asked to do.
  type Work = {
    project: str,
    scope: str,
    // The issues whose rows it writes.
    issues: Set[str],
    // What it takes beside barriers, tree keys and the rows of its issues.
    locks: Set[Lock],
    // Under its tree keys it finds that it must write more than they cover.
    widens: bool,
    // The trees that it gives to issues.
    moves: str -> str,
  }

  pure def entered(w: Work): Set[str] = w.moves.keys().map(issue => w.moves.get(issue))

  /// A transaction that writes holds its project's leader gate in shared mode.
  pure def gate(project: str): Lock = { class: "leader", key: project, shared: true }

  pure def write(project: str, scope: str, issues: Set[str], locks: Set[Lock]): Work = {
    project: project, scope: scope, issues: issues, locks: locks.union(Set(gate(project))),
    widens: false, moves: Map(),
  }

  /// A fact that takes an engine key, an outbox row and every lock of LEAVES, each leaf on a key that it
  /// shares with the other such fact. No transaction of the daemon takes them all: it stands for each
  /// that takes some.
  pure def leafFact(issue: str): Work =
    write(PROJECT_OF.get(FIRST_TREES.get(issue)), TREES, Set(issue), LEAVES.map(c => exclusive(c, "all"))
      .union(Set(exclusive("engine", issue), exclusive("outbox row", issue))))

  /// A sweep of the messages that a consumer moved past: it tells the architects of i1 and i2 in one transaction.
  pure val SWEEP: Work = write("P", NO_BARRIER, Set(),
    tuples(Set("intake_give_up_notice", "outbox row"), Set("i1", "i2")).map(((class, issue)) => exclusive(class, issue)))

  /// The transactions, by what they stand for.
  pure val WORKS: str -> Work = Map(
    "fact of i1" -> write("P", TREES, Set("i1"), Set()),
    "fact of i2" -> write("P", TREES, Set("i2"), Set()),
    "fact of i1 and i2" -> write("P", TREES, Set("i1", "i2"), Set()),
    "second fact of i1 and i2" -> write("P", TREES, Set("i1", "i2"), Set()),
    "fact of i1 and j1" -> write("P", TREES, Set("i1", "j1"), Set()),
    "fact of i1 that widens" -> { ...write("P", TREES, Set("i1"), Set()), widens: true },
    "fact of i2 that widens" -> { ...write("P", TREES, Set("i2"), Set()), widens: true },
    "fact of i1 with every leaf" -> leafFact("i1"),
    "fact of i2 with every leaf" -> leafFact("i2"),
    "fact of j1 with every leaf" -> leafFact("j1"),
    "fact of i1 that drops catch-ups" -> write("P", TREES, Set("i1"),
      Set(exclusive("outbox.catch-up", "i1"), exclusive("outbox row", "i1"))),
    "lease of a catch-up of i1" -> write("P", NO_BARRIER, Set(),
      Set(exclusive("outbox.catch-up", "i1"), exclusive("outbox row", "i1"))),
    "sweep of i1 and i2" -> SWEEP,
    "second sweep of i1 and i2" -> SWEEP,
    "fact of i1 that takes a slot" -> write("P", EXCLUSIVE, Set("i1"), Set(exclusive("admission", "all"))),
    "pass of P" -> write("P", EXCLUSIVE, Set("i1", "i2"), Set(exclusive("admission", "all"))),
    "pass of Q" -> write("Q", EXCLUSIVE, Set("j1"), Set(exclusive("admission", "all"))),
    "move of i2 to P1" -> { ...write("P", EXCLUSIVE, Set("i1", "i2"), Set()), moves: Map("i2" -> "P1") },
    "move of i2 to Q1" -> { ...write("P", EXCLUSIVE, Set("i2", "j1"), Set()), moves: Map("i2" -> "Q1") },
    "move of j1 to P1" -> { ...write("Q", EXCLUSIVE, Set("i1", "j1"), Set()), moves: Map("j1" -> "P1") },
    "boot of P" -> { ...write("P", NO_BARRIER, Set(), Set()), locks: Set(exclusive("leader", "P")) },
  )

  /// How many transactions run beside each other: any two of WORKS, or any three.
  const AT_ONCE: int

  pure val TOGETHER: Set[Set[str]] = {
    val names = WORKS.keys()
    if (AT_ONCE == 2) tuples(names, names).map(((a, b)) => Set(a, b))
    else tuples(names, names, names).map(((a, b, c)) => Set(a, b, c))
  }

  type Txn = {
    work: Work,
    scope: str,
    // The projects whose barriers the run takes.
    projects: Set[str],
    // The trees that its issues were in when it read them, which it does once it holds its barriers, and
    // the trees that it moves them to.
    read: bool,
    trees: Set[str],
    held: Set[Lock],
    // The lock that it waits for, if any, and the transactions that it waits behind.
    asked: Set[Lock],
    behind: Set[str],
    ended: bool,
  }

  var txns: str -> Txn
  var treeOf: str -> str

  pure def begun(w: Work, scope: str, projects: Set[str]): Txn = {
    work: w, scope: scope, projects: projects, read: false, trees: Set(),
    held: Set(), asked: Set(), behind: Set(), ended: false,
  }

  // ---------------------------------------------------------------------------
  // What a transaction takes
  // ---------------------------------------------------------------------------

  pure def barriers(t: Txn): Set[Lock] =
    if (t.scope == NO_BARRIER) Set()
    else t.projects.map(p => { class: "barrier", key: p, shared: t.scope == TREES })

  pure def treeKeys(t: Txn): Set[Lock] =
    if (t.scope == TREES) t.trees.map(r => exclusive("tree", r)) else Set()

  pure def issueRows(t: Txn): Set[Lock] = t.work.issues.map(i => exclusive(ISSUE_ROW, i))

  pure def ordered(t: Txn): Set[Lock] = barriers(t).union(treeKeys(t)).union(t.work.locks)

  /// The transaction's issues are read once it holds its barriers, so that no move comes between.
  pure def canRead(t: Txn): bool = and {
    not(t.read),
    t.scope != NO_BARRIER,
    barriers(t).subseteq(t.held),
  }

  /// A tree of its issues belongs to a project whose barrier the run does not take.
  pure def outside(t: Txn): bool = t.trees.exists(r => not(t.projects.contains(PROJECT_OF.get(r))))

  pure def mayWrite(t: Txn): bool = t.read and barriers(t).union(treeKeys(t)).subseteq(t.held)

  /// The locks that the transaction may ask for next.
  pure def nextLocks(t: Txn): Set[Lock] =
    if (canRead(t) or outside(t)) Set()
    else {
      val missing = ordered(t).exclude(t.held)
      val first = missing.filter(l => missing.forall(m => not(comesBefore(m, l))))
      if (mayWrite(t)) first.union(issueRows(t).exclude(t.held)) else first
    }

  /// The run has all that it needs and is inside its work.
  pure def complete(t: Txn): bool = and {
    not(t.ended),
    t.read or t.scope == NO_BARRIER,
    not(outside(t)),
    ordered(t).union(issueRows(t)).subseteq(t.held),
  }

  pure def mustWiden(t: Txn): bool = t.work.widens and t.scope == TREES

  // ---------------------------------------------------------------------------
  // The steps of a transaction
  // ---------------------------------------------------------------------------

  /// Transaction i lets its locks go and goes on as the given one. A waiter that waited behind it alone
  /// holds its lock from this step.
  pure def lettingGo(now: str -> Txn, i: str, goesOn: Txn): str -> Txn =
    now.keys().mapBy(j =>
      if (j == i) goesOn
      else {
        val t = now.get(j)
        val behind = t.behind.exclude(Set(i))
        if (behind == Set()) { ...t, held: t.held.union(t.asked), asked: Set(), behind: Set() }
        else { ...t, behind: behind }
      })

  def active(i: str): bool = and {
    not(txns.get(i).ended),
    txns.get(i).asked == Set(),
  }

  /// It gets the lock, or it waits behind each transaction that holds the lock in a mode that conflicts
  /// or asked for it before in such a mode.
  action asks(i: str): bool = {
    val t = txns.get(i)
    nondet lock = oneOf(nextLocks(t))
    val behind = txns.keys().filter(j => and {
      j != i,
      txns.get(j).held.union(txns.get(j).asked).exists(l => conflicts(l, lock)),
    })
    all {
      txns' = txns.set(i,
        if (behind == Set()) { ...t, held: t.held.union(Set(lock)) }
        else { ...t, asked: Set(lock), behind: behind }),
      treeOf' = treeOf,
    }
  }

  action reads(i: str): bool = {
    val t = txns.get(i)
    all {
      canRead(t),
      txns' = txns.set(i, { ...t, read: true, trees: t.work.issues.map(issue => treeOf.get(issue)).union(entered(t.work)) }),
      treeOf' = treeOf,
    }
  }

  /// The run finds that its barriers or its keys are too narrow. It writes nothing, lets every lock go
  /// and runs again with a wider scope.
  action runsAgain(i: str): bool = {
    val t = txns.get(i)
    val projects = t.projects.union(t.trees.map(r => PROJECT_OF.get(r)))
    val scope = if (outside(t)) t.scope else EXCLUSIVE
    all {
      outside(t) or (mustWiden(t) and mayWrite(t)),
      txns' = lettingGo(txns, i, begun(t.work, scope, projects)),
      treeOf' = treeOf,
    }
  }

  action commits(i: str): bool = {
    val t = txns.get(i)
    all {
      complete(t),
      not(mustWiden(t)),
      txns' = lettingGo(txns, i, { ...begun(t.work, t.scope, t.projects), ended: true }),
      treeOf' = treeOf.keys().mapBy(issue =>
        if (t.work.moves.keys().contains(issue)) t.work.moves.get(issue) else treeOf.get(issue)),
    }
  }

  action runs(i: str): bool = all {
    txns.keys().contains(i),
    active(i),
    any { asks(i), reads(i), runsAgain(i), commits(i) },
  }

  action init = {
    nondet together = oneOf(TOGETHER)
    all {
      txns' = together.mapBy(i => {
        val w = WORKS.get(i)
        begun(w, w.scope, Set(w.project))
      }),
      treeOf' = FIRST_TREES,
    }
  }

  action step = {
    nondet i = oneOf(txns.keys())
    runs(i)
  }

  // ---------------------------------------------------------------------------
  // Properties
  // ---------------------------------------------------------------------------

  /// The transactions that i waits for, through any number of others.
  def waitsFor(i: str): Set[str] =
    txns.keys().fold(txns.get(i).behind, (found, _) => found.union(found.map(j => txns.get(j).behind).flatten()))

  val noWaitCycle = txns.keys().forall(i => not(waitsFor(i).contains(i)))

  pure def covers(t: Txn, tree: str): bool = t.held.exists(b => and {
    b.class == "barrier",
    b.key == PROJECT_OF.get(tree),
    not(b.shared) or t.held.contains(exclusive("tree", tree)),
  })

  val rowsWrittenUnderTheirTree = txns.keys().forall(i => {
    val t = txns.get(i)
    t.held.filter(l => l.class == ISSUE_ROW).forall(l => covers(t, treeOf.get(l.key)))
  })

  /// A transaction that is about to commit a move holds the locks of the tree that the issue leaves and of
  /// the tree that it enters.
  val movesHoldBothTrees = txns.keys().forall(i => {
    val t = txns.get(i)
    complete(t) implies t.work.moves.keys().forall(issue =>
      Set(treeOf.get(issue), t.work.moves.get(issue)).forall(tree => covers(t, tree)))
  })

  /// Each pair of a waiting transaction and one that it waits behind, with the lock between them.
  def waits(allowed: (Txn, Lock, Txn) => bool): bool = txns.keys().forall(i => {
    val t = txns.get(i)
    t.behind.forall(j => t.asked.forall(l => allowed(t, l, txns.get(j))))
  })

  val treesShareNoRow = waits((t, l, other) => or {
    t.scope != TREES,
    other.scope != TREES,
    t.trees.intersect(other.trees) != Set(),
    not(ROWS.contains(l.class)),
  })

  val projectsShareOnlyAdmission = waits((t, l, other) => or {
    t.projects.intersect(other.projects) != Set(),
    l.class == "admission",
    LEAVES.contains(l.class),
  })

  /// Two facts of different trees of one project are inside their work at the same time. A fact is known
  /// by the scope that its work asks for, so that a run under another scope fails this by its locks alone.
  val twoTreesAtOnce = tuples(txns.keys(), txns.keys()).exists(((i, j)) => {
    val a = txns.get(i)
    val b = txns.get(j)
    and {
      a.work.scope == TREES, b.work.scope == TREES,
      a.trees.intersect(b.trees) == Set(),
      tuples(a.trees, b.trees).exists(((r, s)) => PROJECT_OF.get(r) == PROJECT_OF.get(s)),
      complete(a), complete(b),
    }
  })

  temporal everyTransactionEnds =
    WORKS.keys().forall(i => runs(i).weakFair((txns, treeOf)))
      implies eventually(txns.keys().forall(i => txns.get(i).ended))
}
