module workflow {
  import plan_form.* from "./plan_form"

  // Each plan of PLANS runs with each text of TEXTS that accepts it, under the bounds K to DEFECTS;
  // each setup of SETUPS with its own text and bounds (examples.qnt: FIXTURES and WITNESSES).
  // Init picks one setup.
  const PLANS: List[Plan]
  const TEXTS: Set[str]
  const SETUPS: List[Setup]
  // The planted fault of every run: one rule of RULES, one refusal of `refusalFaults`, the sub-owner's
  // report ("action-subReport"), the owner's restart ("action-restart"), the told owner's CI actions
  // ("action-owner-ci"), the told owner's defect repair ("action-owner-defect") or the reduction R1
  // ("reduction-r1"); "" for none. A probe of `refusalProbes` allows refused plans; only
  // `probe-keyed-as-written` also drops `v-substitute`, so each step keeps the agent its key names.
  // `facts` records it in the run's Info, where `rule` and `actionOn` read it.
  const DROP: str
  // The setups a run starts from: the empty set selects every admitted setup; a nonempty set selects each
  // admitted setup of SETUPS whose name it holds and each admitted setup of a plan of PLANS whose Plan.name
  // it holds (a plan's Setup.name is ""), so a name that names neither selects nothing.
  const FOCUS: Set[str]
  // The reduction of the setups of PLANS: Legion handles each event to quiescence. While one of
  // Legion's moves outside REDUCE_OUTSIDE is enabled, no other move fires: of an agent, the
  // environment, the owner, or Legion in REDUCE_OUTSIDE. Each setup of SETUPS names its own reduction,
  // with the same REDUCE_OUTSIDE.
  const REDUCE: bool
  // The moves of Legion, by name, that an act of an agent, the environment or the owner may come before
  // in a reduced run: plan_form.qnt's REDUCE_ALL (none, `all`) or REDUCE_CHAINS_UNCODED (`chains+uncoded`;
  // README.md, "Reductions"). Every other move of Legion runs to quiescence.
  const REDUCE_OUTSIDE: Set[str]
  const K: int
  const CI_FAILS: int
  const CLEANUPS: int
  const MERGE_REFUSALS: int
  const STOPS: int
  const VERSIONS: int
  const DEFECTS: int
  // Whether the state records the last act's flags (tookHead, joinedReturn, nextChanged) that only the witnesses
  // didTakeHead, didJoinedReturn and didNextChange read. A check of the properties alone sets it false: each
  // property reads the same state without them.
  const WITNESS_FLAGS: bool

  pure val RULES: Set[str] = Set(
    "start-needs",       // R7
    "part-parent",       // R10
    "part-added",        // R10, R24
    "agent-free",        // R6 (steps and fixes)
    "fix-step-order",    // R7a
    "fix-only-push",     // R7a
    "own-pass",          // R26
    "return-destination",// R7, R24
    "group-reported",    // R25
    "default-common-head", // R25
    "preserve-done",     // R7
    "rejoin-repaired",   // R24
    "take-offer",        // R24
    "last-at-head",      // R7
    "all-attesters",     // R7, R24, R26
    "no-open-fix",       // R7a
    "current-ci",        // R7, R7a
    "separate-merge",    // R12
    "merge-needs",       // R12
    "merge-retro",       // R13
    "parts-done",        // R10
    "fix-eligible",      // R7a
    "fix-once",          // R7a
    "fix-drained",       // R7a
    "ci-notice-once",    // R7a
    "restart-stopped",   // R16
    "defect-after-last", // R22, R23
    "next-change-done",  // R22
    "close-done",        // R22
    "close-ci",          // R22
    "close-no-defect",   // R22
    "close-production", // R13, R22: every actual-merge production look must pass before automatic close.
    "production-pending-notice", // R22: a look that ends tells the owner which checks lack passes.
    "retro-findings-notice", // R23: findings after close go to the project's controller.
    "refusal-complete", // R14: no refusal for another missing step, including a missing reviewer.
    "v-confirm-stale",   // R7, R13, R24; F-A: fixes.go confirmations
    "v-cleanup-readonly",// R24, R26; F-A: fixes.go confirmations
    "v-substitute",      // R6, R24, R26: variants.go mustReplace
    "v-late-defect",     // R7, R22; F-C: model.go report
    "v-serialize-joined",// R6, R14; F-E: model.go acquisition, including joined keys
    "v-notify-head",     // R24; F-A: fixes.go broadcast
    "v-adopt-head",      // R24; F-A: model.go earlyOK, fixes.go broadcast
    "v-targets-done",    // R7, R24; the early-start arm: variants.go canFinalize
    "v2-retro-once",     // R13; finding 2 (INFRA-6542 R5)
    "v2-ci-stop",        // R7a; finding 6 (INFRA-6542 R5)
    "v3-return-together",// R7, R24; finding 8 (INFRA-6542 R5)
    "v4-return-ends-replay", // R7, R24; finding 9 (INFRA-6542 R5)
    // Root spec version 40's rules where the model's variant4 departed from it (INFRA-6542, plan v47)
    "fail-records-verdicts", // R7, R24
    "return-shares-rework",  // R7a, R24
    "rerun-failure-goes-on", // R7, R24
    "merger-at-attested",    // R7, R13
    "replay-ended-notice",   // R24
    "return-waits-fix",      // R7, R7a
    "add-wait-cycle",        // R10, R14
    "version-wait-cycle",    // R14, R16
    "version-add-wait-cycle",// R14, R16: delivery of an additional slot
    "version-task-editable", // R16
    "version-task-owner",    // R16
    "version-references",    // R14, R16: references to removed tasks
    "disposition-required", "disposition-retention", "disposition-transfer",
    "cancellation-no-pass", "retention-immutable", "close-agreed", "close-included",
    "composition-cycle", "composition-resolves", "affected-waits", "repository-subjects",
    "handover-ack", "handover-preserves", "claim-source", "claim-exclusive",
    "canonical-admission", "start-reservation", "management-fence",
    "default-child-boundary", "child-file-preserves", "child-work-not-checks", "legacy-task-waits",
    "manual-no-pass", "declaration-admission", "lost-session-notice", "session-authorship", "cutover-preserves",
    "subworkflow-selected", "explicit-child-scope", "owner-ready-at-subject", "attests-not-done",
    // The complete v44 domain: fenced handover, containment, source authority, owner keys and fresh replacements.
    "ack-current", "reparent-supported", "source-approval", "execution-access", "owner-key-current",
    "resubstitute-current", "resubstitute-disjoint", "composition-holds", "refusal-atomic", "refusal-answers",
    // R7, R7a, R25 and the Design's counts; CI checks and a fix's own outcome.
    "return-counts", "returns-never-stop", "fix-delivers", "fix-failure", "deferred-review",
    // R13, R22, R23 and the Design: evidence, production looks, the close, next changes, defects and the retro.
    "check-failure-next", "evidence-invalidates", "production-look", "production-reopen",
    "post-close-notifies", "next-change-work", "defect-exclusive", "retro-agent",
    "cause-issue", "issue-continuation", "request-routing", "request-classification",
    "request-obligation", "request-requeue", "run-history", "issue-close-scope",
    // R31 and the Design: child and legacy waits.
    "park-keeps-verification", "invalidation-scoped", "legacy-explicit-replace", "legacy-part-specific",
    // R22 and the root architect's reading: the external interruption of a person's close; and the Design of
    // version 44: the handover of a labelled child of a tree that left the workflow.
    "interruption-notice", "interruption-scope", "interruption-stands", "interruption-open", "handover-selection",
    "defect-exemption-standing", "defect-exemption-scope", "defect-exemption-cached",
    "close-defect-exemption", "defect-notice"
  )
  // A guard of rule `name` of RULES: `condition`, or true when dropped; `probe-keyed-as-written` drops only
  // `v-substitute` so that keyed-attester plans run as written.
  pure def rule(w: WorkflowState, name: str, condition: bool): bool = condition or name == w.info.drop or
    (w.info.drop == "control-filter-removed" and name == "disposition-required") or
    (w.info.drop == "probe-keyed-as-written" and name == "v-substitute")
  // Whether the action fault `dropName` leaves its action on in run w.
  pure def actionOn(w: WorkflowState, dropName: str): bool = w.info.drop != dropName

  type Phase = Wait | Run | Last | Merging | Done | Stopped
  type SState = Idle | Ready | Active | Reported
  type Head = Set[int]
  type RunBindings = int -> int
  type Rep = { ok: bool, failed: Set[int], ret: int, rd: Head, toFix: bool, runs: RunBindings }
  type Pass = { step: int, stepRun: int, target: int, runId: int, rd: Head, agent: int }
  type Notice = (int, str)
  type Offer = { known: bool, head: Head }
  // A fix: its state, the head it reads, whether it got a failed report or pushed, and `held`, the step that a
  // return which landed on the task while the fix was open sends the task to once the fix ended (-1 for none;
  // the rule return-waits-fix). `checks` are the failing CI checks that the fix got (R7a: each failure at the head
  // of the task); `failed` and `ret` are the fix's own verdict and the earlier step that its report names (-1, none).
  // `reviews` retains the actual review requests whose shared return waits for this fix, even after their source
  // groups settle. They count one review round when that return occurs, not when the fix receives them.
  type Fix = {
    st: str, from: Head, gotRep: bool, pushed: bool, held: int, checks: Set[int], failed: bool, ret: int,
    reviews: Set[Pass]
  }
  type ProbeBack = { phase: Phase, pos: int, base: Head, readOnly: Set[int] }
  type Budget = {
    ciFails: int -> int, cleanups: int -> int, mergeRefusals: int -> int,
    stops: int, versions: int, defects: int
  }
  type Archive = { repository: int, tag: int, head: Head, pushed: bool }
  // A refused request's answer to its sender `to`, with the holder (-1 for none) or the unmet condition (`reason`),
  // naming the request it answers (R30): its input set (`request`: "takeover", "claim", "start" or "command"), the issue
  // or task it is about (`subject`, -1 for a claim) and its other fields (-1, Set() or "" where it has none). Each
  // request gets at most one answer, so two refusals with one recipient, holder and reason are two answers.
  type Answer = {
    to: int, subject: int, holder: int, reason: str, request: str, fence: int, parent: int, tasks: Set[int], command: str
  }
  // An acknowledgement of the management handover of `issue` to `requester`, by the holder at that fence (R30).
  type Ack = { issue: int, requester: int, fence: int, holder: int }
  // R22 and the root architect's reading (R2, External interruption): a unit that a person's manual close interrupts,
  // the issue that close closed, and the task whose merge the unit's selected route needed, or whose milestone its
  // need waits for.
  type Interruption = { unit: int, issue: int, merge: int }
  // Legion's notice of an interruption to the unit's managing owner (`to`): which closed issue and which merge
  // prevent its delivery.
  type InterruptNotice = { to: int, unit: int, issue: int, merge: int }
  // A receipt is keyed to the defect, not the task's reusable "told" marker; it names the owner at recording time.
  type DefectNotice = { defect: int, to: int }
  // A defect or another cause of the next change, with its identity (R22, R23, Design): a role's report after the last
  // step (`role`), a later failure of a done task (`late`), a check that Dispatch computes as failed after a merge
  // (`check`), a failed production look (`production`) and a request for new work (`request`, by a person or the
  // controller). `state` is `waiting`, `returned` (a return's report carries it), `taken` (a selected task takes it and
  // the owner withdrew it), `next` (the next change of generation `at` takes it) or `gone` (its cause disappeared).
  // `at` is the task that took it, or the generation of the next change. A defect is never both returned and taken
  // by a next change.
  type Defect = {
    id: int, issue: int, kind: str, task: int, runId: int, check: (int, int), by: str, state: str, at: int, work: RunBindings
  }
  // An ordinary run archives the original task's execution, rather than copying its canonical identity or erasing
  // the previous run. Writes and authors remain in the lifetime maps and retain their existing commit numbers.
  type RunRecord = {
    task: int, runId: int, phase: Phase, pos: int, head: Head, revisions: Head, start: Head, base: Head,
    states: int -> SState, reports: int -> Rep, agents: int -> int, passes: Set[Pass], required: Set[int],
    implementation: bool, needs: RunBindings, parts: RunBindings, holds: Boundary -> RunBindings, fix: Fix,
    writes: int -> int, failures: int -> int, merges: int, retros: int, merger: bool, retroRunning: bool
  }
  // One record per actual merge: the actor, actual branch, newly delivered commits, and the work instances it carries.
  type MergeRecord = { task: int, runId: int, head: Head, added: Head, units: Set[(int, int)], subjects: Set[int], requiring: Set[int] }
  type GraphState = {
    input: Composition, origins: int -> (int, int), issueOf: int -> int, repository: int -> int,
    issues: int -> IssueDef, manager: int -> int, live: Set[int], fence: int -> int,
    acknowledged: Set[Ack], takeovers: Set[Takeover], claims: Set[SubsetClaim],
    starts: Set[QueuedStart], executors: int -> Set[int], gated: Set[int],
    bindings: int -> int, dispositions: int -> Disposition, archives: Set[Archive], archivesLeft: int, tagNames: Set[int],
    filed: Set[int], ready: Set[int], holds: Set[Boundary], legacyGate: Set[int],
    checks: Set[(int, int)], checkPasses: Set[(int, int)], answers: Set[Answer], refusals: Set[Refusal],
    revisions: int -> Head, production: Set[int], productionPasses: Set[int], personMayClose: int -> int,
    closes: int -> List[str], acceptedRefs: Set[WorkRef], grants: Set[(int, int)],
    authors: int -> int, lossesLeft: int, cutoversLeft: int, definition: Plan, unplanned: Set[int],
    defaultIntegration: bool,
    // The current containing issue of each issue (-1 for a root), separate from each task's original source issue
    // (`origins`, `issueOf`). Takeover changes it only where asked (R30).
    containment: int -> int,
    // Source issues whose required approval is pending; late management commands not yet delivered.
    approvals: Set[int], commands: Set[Command],
    // Authoritative evidence: agreed checks that Dispatch computes as failed, production looks that failed or ended
    // with no observation, and the budgets of such observations and of the periodic reminders.
    checkFails: Set[(int, int)], productionFails: Set[int], productionEnded: Set[int], observationsLeft: int,
    remindersLeft: int,
    // New-work requests not yet made; dropped or parked children; owner-keyed steps whose agent is bound.
    requests: Set[Request], parked: Set[int], ownerBound: Set[int],
    // R22 and the root architect's reading: Legion's diagnosis of each external interruption as it stands after the
    // last act, each notice that told an interrupted unit's managing owner, and the resumes of agents still to come.
    interrupted: Set[Interruption], interruptNotices: Set[InterruptNotice], resumesLeft: int,
    defectNotices: Set[DefectNotice],
    runs: int -> int, doneRuns: Set[(int, int)], history: Set[RunRecord],
    needs: int -> RunBindings, parts: int -> RunBindings, holdsRead: Boundary -> RunBindings,
    runRoots: Set[int], commitRuns: int -> int, merged: Set[MergeRecord], commissioned: int -> RunBindings
  }
  // Every fact that depends only on the accepted plan, text, bounds and fault, computed by `facts` from
  // plan_form.qnt's definitions. Only acceptance of a later version replaces it; VERSIONS=0 keeps it constant.
  type Info = {
    name: str, text: str, bounds: Bounds, reduce: bool, twins: Set[str], drop: str,
    tasks: Set[int], steps: Set[int], taskOf: int -> int, roleOf: int -> Role,
    assignedOf: int -> int, posOf: int -> int, stepsOf: int -> Set[int], implOf: int -> Set[int],
    positionsOf: int -> Set[int], ngroups: int -> int, groupAt: (int, int) -> Set[int],
    targetsOf: int -> Set[int], attesters: int -> Set[int], attestedBy: int -> Set[int],
    attesting: Set[int], needs: int -> Set[int], parent: int -> int, parts: int -> Set[int],
    subtree: int -> Set[int], upstream: int -> Set[int], downstream: int -> Set[int],
    tracked: int -> Set[int], sub: Set[int], added: Set[int], addBranch: int -> Set[int],
    initial: Set[int], mergesBy: Set[int], implTasks: Set[int], firstImpl: int -> int,
    lastImpl: int -> int, defaultShape: Set[int], freshAgent: int,
    // The rule add-wait-cycle: each pair of the tasks present before a sub-owner adds its next part and that
    // sub-owner's task, where that part makes a cycle of waits with the tasks present (plan_form.qnt, `waitCycle`).
    refusedAdds: Set[(Set[int], int)],
    composition: Composition, origins: int -> (int, int), issueOf: int -> int, repository: int -> int,
    mergeNeeds: int -> Set[int], badComposition: bool, badKeys: bool, badDeclarations: bool,
    // Each CI check's task, and each task's CI checks: its own (the task's id) and `Composition.ciChecks`.
    ciTask: int -> int, ciOf: int -> Set[int],
    // The task that each next change runs, in order, and the steps whose key is `owner` (R6).
    nextWork: int -> List[int], changeWeight: int, ownerKeys: Set[int]
  }
  type WorkflowState = {
    info: Info, graph: GraphState, phase: int -> Phase, pos: int -> int, head: int -> Head,
    startHead: int -> Head, base: int -> Head, sst: int -> SState, rep: int -> Rep,
    writes: int -> int, nfail: int -> int, passes: Set[Pass], mainSet: Head,
    retros: int -> int, merges: int -> int, notices: Set[Notice], offers: int -> Head,
    waitOn: int -> Set[int], early: int -> Set[int], ci: int -> str, fix: int -> Fix,
    fixedAt: Set[int], left: Budget, defects: Set[Defect], closed: Set[int],
    subst: int -> int, probe: int -> Set[int],
    present: Set[int], repairing: Set[int], announce: Set[int], paused: Set[int],
    restarted: Set[int], tookHead: bool, joinedReturn: bool, nextChanged: bool,
    sent: int -> Offer, toTell: int -> Offer,
    probeBack: int -> ProbeBack,
    // Only setups with explicit proposals retain their accepted plan and pending candidates here. The first
    // entry is accepted; each later entry is a proposal, unread by admission. With no proposals (in particular
    // every existing VERSIONS=0 plan) this is the constant empty list and no new action is enabled.
    versions: List[Proposal],
    // The immutable finite definition universe: original/version slots and bounded continuation/default slots.
    // Runtime maps hold one execution per canonical task. `runtimePlan` supplies active generated definitions to
    // composition validation without admitting an unpublished version.
    slots: Plan,
    // Witness-only: an accepted nonempty version change, not a restart or refusal, and an owner's later version that
    // recovers an already diagnosed interruption by selecting a valid route. Constant false at VERSIONS=0.
    versionChanged: bool, interruptionRecovered: bool,
    // Witness history only: defect IDs waiting on their own interruption when an accepted version repaired it.
    // Reachability bookkeeping only: never a permission or Completion-exemption input.
    recoveredDefects: Set[int],
    // The completion measure of this state (`measure`), a function of the rest: each step computes the
    // measure of the state it reaches alone and compares it with this one.
    measured: List[int],
    // R7, R25 and the Design: each task's returns and review rounds, and each count at which Legion told the owner
    // and prompted the agents: (task, "hook" or "review-cap", count), and (0, "next-change", count).
    returns: int -> int, rounds: int -> int, thresholds: Set[(int, str, int)],
    // R22: the next changes that started; the merged tasks whose merger has not ended its step (or an hour passed).
    generation: int -> int, mergers: Set[int],
    // R13 and the Design: the agent that does each task's retro (-1 for none yet), and the retros that still run.
    retroAgent: int -> int, retroRunning: Set[int]
  }
  // Arguments for action selection and transition monitors, not state. `parent` is a takeover's requested parent.
  type Args = { id: int, push: bool, targets: Set[int], ret: int, res: str, parent: int }
  var state: WorkflowState
  var viol: Set[str]

  pure val noRep: Rep = { ok: false, failed: Set(), ret: -1, rd: Set(), toFix: false, runs: Map() }
  pure val noOffer: Offer = { known: false, head: Set() }
  pure val noFix: Fix = {
    st: "none", from: Set(), gotRep: false, pushed: false, held: -1, checks: Set(), failed: false, ret: -1,
    reviews: Set()
  }
  pure val noProbe: ProbeBack = { phase: Wait, pos: -1, base: Set(), readOnly: Set() }
  pure def arg(id: int): Args = { id: id, push: false, targets: Set(), ret: -1, res: "", parent: -1 }
  // The run's text, from the state's constant part: `approved` states root spec version 50 and applies every rule of
  // RULES (plan_form.qnt, `isV40`); `v37` states version 37, which only the tests of findings 1 to 7 run
  // (workflow_test.qnt; README.md, "Findings"): it applies none of the rules that version 40 adds, and takes version
  // 37's path in their place. `v40Rule` is a rule that only the approved text applies.
  pure def v40(w: WorkflowState): bool = isV40(w.info.text)
  pure def v40Rule(w: WorkflowState, name: str): bool = v40(w) and not(rule(w, name, false))

  pure def owner(p: Plan, t: int): int = {
    val parent = p.tasks.get(t).parent
    if (parent == -1) 0 else p.tasks.get(parent).subAgent
  }
  // R5, R25: the default steps' fixed shape; the acceptance is the owner's.
  pure def defaultShaped(p: Plan, t: int, manager: int): bool = {
    pure def roles(g) = group(p, t, g).map(s => p.steps.get(s).role)
    and {
      groups(p, t) == 4, taskSteps(p, t).size() == 5, roles(0) == Set(Other), roles(1) == Set(Impl),
      roles(2) == Set(Tester, Review),
      group(p, t, 3).forall(s => p.steps.get(s).role == Other and p.steps.get(s).agent == manager)
    }
  }
  // Deployment role/model definitions and experiment choices are immutable admission inputs.
  pure def declaredAgent(p: Plan, c: Composition, s: int): int =
    if (c.keys.keys().contains(s)) c.sessions.get(c.keys.get(s)) else p.steps.get(s).agent
  pure def declarationRefusals(p: Plan, c: Composition): Set[str] = if (c == noComposition) Set() else {
    val named = c.roleIds.keys().intersect(stepIds(p))
    val unknown = named.exists(s => not(c.roles.keys().contains(c.roleIds.get(s))))
    val known = named.filter(s => c.roles.keys().contains(c.roleIds.get(s)))
    val models = known.mapBy(s => c.roles.get(c.roleIds.get(s)).model)
    val checks = Set(
      ("canonical-binding", c.issues.keys().exists(i => c.issues.keys().exists(j => i != j and
        c.issues.get(i).view != -1 and c.issues.get(i).view == c.issues.get(j).view)) or
        taskIds(p).exists(t => taskIds(p).exists(u => t != u and original(p, c, t) == original(p, c, u))) or
        c.aliases.keys().exists(k => c.aliases.get(k) != k and taskIds(p).exists(t => original(p, c, t) == k))),
      ("role", unknown or known.exists(s => c.roles.get(c.roleIds.get(s)).kind != p.steps.get(s).role)),
      ("model", known.exists(s => not(c.models.contains(models.get(s))))),
      ("agent-model", known.exists(s => known.exists(u =>
        declaredAgent(p, c, s) == declaredAgent(p, c, u) and models.get(s) != models.get(u)))),
      ("experiment", not(Set(0, 1, 2).contains(c.experiment))),
      ("experiment-default", c.experiment == 1 and
        (taskIds(p).size() != 1 or not(taskIds(p).forall(t => defaultShaped(p, t, owner(p, t)))))),
      ("experiment-owner", c.experiment == 2 and
        (taskIds(p) != Set(0) or stepIds(p) != Set(0) or
          not(stepIds(p).forall(s => p.steps.get(s).role == Impl and p.steps.get(s).agent == 0))))
    )
    checks.filter(c => c._2).map(c => c._1)
  }
  // Every actor that a run names: the plan's agents and sub-owners, its keyed sessions, managers, denied actors,
  // takers, claimants, start producers and command senders. A fresh session takes an id above them all (R6), so
  // that it collides with no manager, claimant or taker that is not an initial agent of a step.
  pure def actorBound(p: Plan, c: Composition): int = {
    val planAgents = stepIds(p).fold(taskIds(p).fold(0, (n, j) => maxInt(n, p.tasks.get(j).subAgent)),
      (n, u) => maxInt(n, p.steps.get(u).agent))
    val sessions = c.sessions.keys().fold(planAgents, (n, k) => maxInt(n, c.sessions.get(k)))
    val managers = c.issues.keys().fold(sessions, (n, i) =>
      c.issues.get(i).denied.fold(maxInt(n, c.issues.get(i).manager), (m, a) => maxInt(m, a)))
    val takers = c.takeovers.fold(managers, (n, r) => maxInt(n, r.requester))
    val claimants = c.claims.fold(takers, (n, q) => maxInt(n, q.requester))
    val producers = c.starts.fold(claimants, (n, s) => maxInt(n, s.producer))
    c.commands.fold(producers, (n, m) => maxInt(n, m.actor)) + 1
  }
  // R29, R31: the child-boundary waits of `holds` whose child workflow has a task in the plan, as `blockedEvents`
  // reads them: (task, boundary, the child's sub-owner task).
  pure def holdViews(issues: int -> IssueDef, holds: Set[Boundary]): Set[(int, int, int)] =
    holds.filter(b => issues.keys().contains(b.child) and issues.get(b.child).view != -1)
      .map(b => (b.task, b.at, issues.get(b.child).view))
  pure def facts(r: Setup): Info = {
    val source = r.plan
    val p = composedPlan(source, r.composition)
    val ts = taskIds(p)
    val issueDefinitions = issueDefs(source, r.composition)
    val ss = stepIds(p)
    val ups = ts.mapBy(t => upstream(p, t).union(if (r.composition.refs == Set()) Set() else
      reach(ts, j => needsOf(p, j).intersect(ts).union(partsOf(p, j)), mergeInputs(p, t).intersect(ts))))
    val lastPos = ts.mapBy(t => positions(p, t).fold(-1, (n, g) => maxInt(n, g)))
    val tg = ss.mapBy(s => targets(p, s))
    val att = ts.mapBy(j => ss.filter(s => tg.get(s).contains(j)))
    val subs = ts.filter(t => p.tasks.get(t).sub)
    val addedParts = ts.filter(t => p.tasks.get(t).added)
    // The tasks that an added part brings in: itself and its parts not added in turn.
    val branches = ts.mapBy(u => {
      val branch = subtree(p, u)
      branch.filter(v => lineage(p, v).intersect(branch).exclude(Set(u)).forall(x => not(p.tasks.get(x).added)))
    })
    val nextWork = allNextWork(p, r.composition)
    val initial = initialTasks(p).exclude(nextWork).filter(t =>
      not(r.composition.unplanned.contains(sourceIssue(source, r.composition, t))))
    val holds = holdViews(issueDefinitions, r.composition.legacy)
    // The part that sub-owner j adds next where the tasks `present` are present (`resetTarget`), -1 for none.
    pure def toAdd(present, j) = nextPart(partsOf(p, j), addedParts, present)
    // Every set of tasks that a run can hold: the tasks at the start, and each part that a sub-owner adds.
    val presents = ts.fold(Set(initial), (seen, _) => seen.union(seen.map(s => subs.intersect(s)
      .filter(j => toAdd(s, j) != -1).map(j => s.union(branches.get(toAdd(s, j))))).flatten()))
    {
      name: p.name, text: r.text, bounds: r.bounds, reduce: r.reduce, twins: r.twins, drop: DROP,
      tasks: ts, steps: ss,
      taskOf: ss.mapBy(s => p.steps.get(s).task), roleOf: ss.mapBy(s => p.steps.get(s).role),
      assignedOf: ss.mapBy(s => declaredAgent(p, r.composition, s)), posOf: ss.mapBy(s => p.steps.get(s).pos),
      stepsOf: ts.mapBy(t => taskSteps(p, t)), implOf: ts.mapBy(t => implSteps(p, t)),
      positionsOf: ts.mapBy(t => positions(p, t)), ngroups: ts.mapBy(t => groups(p, t)),
      // Every group a task can be at: -1 before its start, one past its last at Last.
      groupAt: ts.map(t => to(-1, lastPos.get(t) + 1).map(g => (t, g))).flatten()
        .mapBy(k => group(p, k._1, k._2)),
      targetsOf: tg, attesters: att,
      attestedBy: ts.mapBy(t => taskSteps(p, t).map(s => tg.get(s)).flatten()),
      attesting: ss.filter(s => attestingStep(p, s)),
      needs: ts.mapBy(t => needsOf(p, t).intersect(ts)),
      parent: ts.mapBy(t => p.tasks.get(t).parent),
      parts: ts.mapBy(t => partsOf(p, t)), subtree: ts.mapBy(t => subtree(p, t)),
      upstream: ups, downstream: ts.mapBy(j => ts.filter(t => t != j and ups.get(t).contains(j))),
      tracked: ts.mapBy(t => ups.get(t).filter(j => holdsWork(p, j) and att.get(j) != Set())),
      sub: subs, added: addedParts, addBranch: branches, initial: initial,
      mergesBy: ts.filter(t => repositoryMerges(p, r.composition, t)), implTasks: ts.filter(t => implTask(p, t)),
      firstImpl: ts.mapBy(t => firstImpl(p, t)), lastImpl: ts.mapBy(t => lastImpl(p, t)),
      defaultShape: ts.filter(t => defaultShaped(p, t, issueDefinitions.get(sourceIssue(source, r.composition, t)).manager)),
      freshAgent: actorBound(p, r.composition),
      refusedAdds: if (not(isV40(r.text))) Set() else presents.map(s => subs.intersect(s)
        .filter(j => toAdd(s, j) != -1 and blockedEvents(restrict(repositoryPlan(p, r.composition),
          s.union(branches.get(toAdd(s, j)))), holds, repositoryContext(p, r.composition)) != Set())
        .map(j => (s, j))).flatten(),
      composition: r.composition,
      origins: ts.mapBy(t => original(source, r.composition, t)),
      issueOf: ts.mapBy(t => sourceIssue(source, r.composition, t)),
      repository: ts.mapBy(t => issueDefinitions.get(
        if (p.tasks.get(t).sub) childIssue(r.composition, t) else sourceIssue(source, r.composition, t)).repository),
      mergeNeeds: ts.mapBy(t => mergeInputs(p, t).intersect(ts)),
      // R29: the complete accepted composition, its child-boundary waits included, independently of any fault.
      badComposition: (r.composition.refs != Set() or holds != Set()) and
        (unresolved(source, r.composition, initial) != Set() or
          blockedEvents(restrict(repositoryPlan(p, r.composition), initial), holds, repositoryContext(p, r.composition)) != Set()),
      badKeys: r.composition.keys.keys().exists(s => r.composition.keys.keys().exists(u =>
        r.composition.keys.get(s)._1 != r.composition.keys.get(u)._1 and
        r.composition.sessions.get(r.composition.keys.get(s)) == r.composition.sessions.get(r.composition.keys.get(u)))),
      badDeclarations: declarationRefusals(source, r.composition) != Set(),
      ciTask: r.composition.ciChecks.keys().fold(ts.mapBy(t => t), (m, c) => m.put(c, r.composition.ciChecks.get(c))),
      ciOf: ts.mapBy(t => Set(t).union(r.composition.ciChecks.keys().filter(c => r.composition.ciChecks.get(c) == t))),
      nextWork: r.composition.nextWork,
      changeWeight: allNext(r.composition).intersect(ts).fold(1, (n, t) => maxInt(n, subtree(p, t).size())) + 1,
      ownerKeys: r.composition.ownerKeys
    }
  }

  // Override only the supplied keys, retaining runtime and metadata for dormant or removed slots.
  pure def overlay(before, after) = after.keys().fold(before, (m, k) => m.put(k, after.get(k)))
  pure def reservedPlan(r: Setup): Plan = r.proposals.foldl(r.plan, (p, v) =>
    p.with("tasks", overlay(v.plan.tasks, p.tasks)).with("steps", overlay(v.plan.steps, p.steps)))
  // Derive the accepted graph through the existing facts helper. Inactive map entries retain their last values:
  // heads on another task or on main may still name their commits, and a removed stopped task keeps its session.
  pure def extendFacts(before: Info, current: Info): Info = current
    .with("taskOf", overlay(before.taskOf, current.taskOf))
    .with("roleOf", overlay(before.roleOf, current.roleOf))
    .with("assignedOf", overlay(before.assignedOf, current.assignedOf))
    .with("posOf", overlay(before.posOf, current.posOf))
    .with("stepsOf", overlay(before.stepsOf, current.stepsOf))
    .with("implOf", overlay(before.implOf, current.implOf))
    .with("positionsOf", overlay(before.positionsOf, current.positionsOf))
    .with("ngroups", overlay(before.ngroups, current.ngroups))
    .with("groupAt", overlay(before.groupAt, current.groupAt))
    .with("targetsOf", overlay(before.targetsOf, current.targetsOf))
    .with("attesters", overlay(before.attesters, current.attesters))
    .with("attestedBy", overlay(before.attestedBy, current.attestedBy))
    .with("needs", overlay(before.needs, current.needs))
    .with("parent", overlay(before.parent, current.parent))
    .with("parts", overlay(before.parts, current.parts))
    .with("subtree", overlay(before.subtree, current.subtree))
    .with("upstream", overlay(before.upstream, current.upstream))
    .with("downstream", overlay(before.downstream, current.downstream))
    .with("tracked", overlay(before.tracked, current.tracked))
    .with("addBranch", overlay(before.addBranch, current.addBranch))
    .with("firstImpl", overlay(before.firstImpl, current.firstImpl))
    .with("lastImpl", overlay(before.lastImpl, current.lastImpl))
    .with("freshAgent", maxInt(before.freshAgent, current.freshAgent))
    .with("changeWeight", maxInt(before.changeWeight, current.changeWeight))
    .with("origins", overlay(before.origins, current.origins))
    .with("issueOf", overlay(before.issueOf, current.issueOf))
    .with("repository", overlay(before.repository, current.repository))
    .with("mergeNeeds", overlay(before.mergeNeeds, current.mergeNeeds))
    .with("ciTask", overlay(before.ciTask, current.ciTask))
    .with("ciOf", overlay(before.ciOf, current.ciOf))
  // The tasks of the next changes (`nextWork`) stay in the run's tasks across an accepted version, dormant until a
  // next change runs them: the version selects the owner's plan, not the issue's later generations.
  pure def keepNextWork(before: Info, current: Info): Info = {
    val roots = before.nextWork.keys().map(i => listSet(before.nextWork.get(i))).flatten()
    val dormant = roots.map(t => before.subtree.get(t)).flatten().exclude(current.tasks)
    val steps = before.steps.filter(s => dormant.contains(before.taskOf.get(s)))
    current.with("tasks", current.tasks.union(dormant)).with("steps", current.steps.union(steps))
      .with("attesting", current.attesting.union(before.attesting.intersect(steps)))
      .with("sub", current.sub.union(before.sub.intersect(dormant)))
      .with("added", current.added.union(before.added.intersect(dormant)))
      .with("mergesBy", current.mergesBy.union(before.mergesBy.intersect(dormant)))
      .with("implTasks", current.implTasks.union(before.implTasks.intersect(dormant)))
      .with("defaultShape", current.defaultShape.union(before.defaultShape.intersect(dormant)))
      .with("nextWork", before.nextWork).with("changeWeight", before.changeWeight)
      .with("ownerKeys", before.ownerKeys.union(current.ownerKeys))
  }

  // Resolve selected qualified needs and source-scoped keys before any graph/attestation refusal.
  // Repository projection requires canonical issue metadata, not the presence of every referenced task.
  pure def repositoriesDefined(p: Plan, c: Composition): bool = {
    val issues = issueDefs(p, c).keys()
    taskIds(p).forall(t => issues.contains(workIssue(p, c, t)))
  }
  // Only unqualified, issue-local needs retain the local-level form restriction.
  pure def planRefusals(p: Plan, c: Composition, text: str, present: Set[int]): Set[str] = {
    if (not(repositoriesDefined(p, c))) Set("needs-part") else {
      val ts = taskIds(p)
      val invalidLocal = ts.exists(t => p.tasks.get(t).needs.exists(j =>
        if (not(ts.contains(j))) true else p.tasks.get(j).parent != p.tasks.get(t).parent))
      val composed = repositoryPlan(composedPlan(p, c), c)
      val ctx = repositoryContext(composedPlan(p, c), c)
      val mergeWait = taskIds(composed).exists(j => mergesBy(composed, j) and attestersOf(composed, j).exists(s =>
        ancestors(composed, composed.steps.get(s).task).intersect(taskIds(composed)).exists(u =>
          needsOf(composed, u).contains(j) and not(taskAttests(composed, u, j)) and
            workRepository(composedPlan(p, c), c, u) == workRepository(composedPlan(p, c), c, j))))
      val whole = refusalsAt(composed, text, present).exclude(Set("needs-part", "merge-wait", "wait-cycle"))
        .union(addIf(invalidLocal, "needs-part"))
        .union(addIf(mergeWait, "merge-wait"))
        .union(addIf(isV40(text) and blockedEvents(restrict(composed, present), Set(), ctx) != Set(), "wait-cycle"))
      if (c.refs == Set()) whole else whole.exclude(Set("cycle", "merge-wait", "wait-cycle"))
    }
  }
  // R14, R29: missing work and cycles of the complete candidate composition, each with its qualified endpoints. The
  // waits include the child-boundary waits `holds` (legacy task waits and default-integration boundaries). The faults
  // composition-cycle and composition-holds read each issue alone, or no child boundary.
  pure def compositionRefusals(p: Plan, c: Composition, present: Set[int], drop: str, holds: Set[Boundary]): Set[Refusal] = {
    val unresolvedRefs = if (drop == "composition-resolves") Set() else unresolved(p, c, present)
    if (not(repositoriesDefined(p, c))) unresolvedRefs else {
      val composed = composedPlan(p, c)
      val whole = restrict(repositoryPlan(composed, c), present)
      val ctx = repositoryContext(composed, c)
      val views = if (drop == "composition-holds") Set() else holdViews(issueDefs(p, c), holds)
      val blocked = if (c.refs == Set() and views == Set()) Set() else if (drop == "composition-cycle")
        issueDefs(p, c).keys().map(i => blockedEvents(restrict(whole, present.filter(t => sourceIssue(p, c, t) == i)),
          views, ctx)).flatten()
        else blockedEvents(whole, views, ctx)
      val refEnds = c.refs.map(r => { reason: "cycle", from: original(p, c, r.from), to: resolveAlias(c, (r.issue, r.block)) })
      val holdEnds = holds.filter(b => views.exists(h => h._1 == b.task and h._2 == b.at))
        .map(b => { reason: "cycle", from: original(p, c, b.task), to: (b.child, -1) })
      // The endpoints whose own waits are blocked; every endpoint of the composition where none is.
      val onCycle = refEnds.filter(e => c.refs.exists(r => blocked.contains(("start", r.from)) and
        e.from == original(p, c, r.from))).union(holdEnds.filter(e => holds.exists(b => e.from == original(p, c, b.task) and
          (blocked.contains(("start", b.task)) or blocked.contains(("finish", b.task))))))
      unresolvedRefs.union(if (blocked == Set()) Set() else if (onCycle != Set()) onCycle else refEnds.union(holdEnds))
    }
  }
  pure def initialGraph(p: Plan, c: Composition): GraphState = {
    val issues = issueDefs(p, c)
    val origins = taskIds(p).mapBy(t => original(p, c, t))
    {
      input: c, origins: origins, issueOf: taskIds(p).mapBy(t => sourceIssue(p, c, t)),
      repository: taskIds(p).mapBy(t => issues.get(
        if (p.tasks.get(t).sub) childIssue(c, t) else sourceIssue(p, c, t)).repository),
      issues: issues, manager: issues.keys().mapBy(i => issues.get(i).manager),
      live: issues.keys().filter(i => issues.get(i).live and issues.get(i).manager != -1),
      fence: issues.keys().mapBy(_ => 0), acknowledged: Set(), takeovers: c.takeovers, claims: c.claims,
      starts: c.starts, executors: taskIds(p).mapBy(_ => Set()), gated: c.starts.map(s => s.task),
      bindings: taskIds(p).mapBy(t => sourceIssue(p, c, t)), dispositions: Map(), archives: Set(),
      archivesLeft: c.archives, tagNames: taskIds(p), filed: issues.keys().filter(i => issues.get(i).filed),
      ready: Set(), holds: c.legacy, legacyGate: if (DROP == "legacy-task-waits") c.legacy.map(b => b.child) else Set(),
      checks: issues.keys().map(i => issues.get(i).checks.map(k => (i, k))).flatten(),
      checkPasses: Set(), answers: Set(), refusals: Set(), revisions: taskIds(p).mapBy(_ => Set()),
      production: Set(), productionPasses: Set(),
      personMayClose: issues.keys().mapBy(i => (if (c.closes.keys().contains(i)) c.closes.get(i) else 0) +
        countIf(i == 0 and c.personClose)),
      closes: issues.keys().mapBy(i => if (c.initialClosed.keys().contains(i)) [c.initialClosed.get(i)] else []),
      acceptedRefs: c.refs, grants: Set(), authors: Map(), lossesLeft: c.losses, cutoversLeft: c.cutovers,
      definition: p, unplanned: c.unplanned, defaultIntegration: c.defaultIntegration,
      containment: issues.keys().mapBy(i => if (i == 0)
        (if (issues.get(i).parent == 0) -1 else issues.get(i).parent)
        else if (issues.get(i).view != -1)
          (if (taskIds(p).contains(issues.get(i).view)) sourceIssue(p, c, issues.get(i).view) else issues.get(i).parent)
        else if (issues.get(i).filed) issues.get(i).parent else -1),
      approvals: issues.keys().filter(i => not(issues.get(i).approved)), commands: c.commands,
      checkFails: Set(), productionFails: Set(), productionEnded: Set(), observationsLeft: c.observations,
      remindersLeft: c.reminders, requests: c.requests, parked: Set(), ownerBound: Set(),
      interrupted: Set(), interruptNotices: Set(), resumesLeft: c.resumes,
      defectNotices: Set(),
      runs: taskIds(p).mapBy(_ => 0), doneRuns: Set(), history: Set(),
      needs: taskIds(p).mapBy(_ => Map()), parts: taskIds(p).mapBy(_ => Map()), holdsRead: Map(),
      runRoots: Set(), commitRuns: Map(), merged: Set(), commissioned: issues.keys().mapBy(_ => Map())
    }
  }
  pure def authority(w: WorkflowState, t: int): int = w.graph.manager.get(w.graph.bindings.get(t))
  pure def managementIssue(w: WorkflowState, t: int): int =
    if (isSub(w, t)) childIssue(w.graph.input, t) else w.graph.bindings.get(t)
  pure def executionManager(w: WorkflowState, t: int): int = w.graph.manager.get(managementIssue(w, t))
  pure def repository(w: WorkflowState, t: int): int = w.graph.repository.get(t)
  pure def sameRepository(w: WorkflowState, t: int, h: Head): Head =
    h.filter(c => repository(w, task(w, commitStep(w, c))) == repository(w, t))
  pure def readHead(w: WorkflowState, t: int): Head = w.head.get(t).union(w.graph.revisions.get(t))
  pure def pastRun(w: WorkflowState, t: int, r: int): RunRecord =
    onlyElement(w.graph.history.filter(h => h.task == t and h.runId == r))
  pure def phaseAt(w: WorkflowState, t: int, r: int): Phase =
    if (r == w.graph.runs.get(t)) w.phase.get(t) else pastRun(w, t, r).phase
  pure def headAt(w: WorkflowState, t: int, r: int): Head =
    if (r == w.graph.runs.get(t)) readHead(w, t) else {
      val h = pastRun(w, t, r)
      h.head.union(h.revisions)
    }
  // A consumed Done input is immutable. An abandoned unfinished run has no Done claim: its wait follows the
  // replacement, but a report already reading that run retains its original stamp.
  pure def resolvedRun(w: WorkflowState, t: int, r: int): int =
    if (r == w.graph.runs.get(t) or phaseAt(w, t, r) == Done) r else w.graph.runs.get(t)
  pure def mergeBindings(a: RunBindings, b: RunBindings): RunBindings = b.keys().fold(a, (m, t) =>
    m.put(t, if (m.keys().contains(t)) maxInt(m.get(t), b.get(t)) else b.get(t)))
  pure def resolvedBindings(w: WorkflowState, refs: RunBindings): RunBindings =
    refs.keys().mapBy(t => resolvedRun(w, t, refs.get(t)))
  pure def inputsAt(w: WorkflowState, t: int, r: int): RunBindings =
    if (r == w.graph.runs.get(t)) mergeBindings(w.graph.needs.get(t), w.graph.parts.get(t))
    else mergeBindings(pastRun(w, t, r).needs, pastRun(w, t, r).parts)
  pure def expandBindings(w: WorkflowState, seed: RunBindings): RunBindings =
    w.graph.runs.keys().fold(seed, (seen, _) => seen.keys().fold(seen, (m, t) =>
      mergeBindings(m, inputsAt(w, t, resolvedRun(w, t, seen.get(t))))))
  // Reads include owned parts; external dependency checks leave the parts' Done check to subReport (R10).
  pure def inputBindings(w: WorkflowState, t: int): RunBindings =
    expandBindings(w, inputsAt(w, t, w.graph.runs.get(t)))
  pure def externalInputBindings(w: WorkflowState, t: int): RunBindings = {
    val refs = inputBindings(w, t)
    refs.keys().exclude(w.info.subtree.get(t)).mapBy(j => refs.get(j))
  }
  pure def readBindings(w: WorkflowState, refs: RunBindings): Head = refs.keys()
    .map(t => headAt(w, t, resolvedRun(w, t, refs.get(t)))).flatten()
  pure def inputRun(w: WorkflowState, t: int, j: int): int = {
    val refs = inputBindings(w, t)
    if (refs.keys().contains(j)) resolvedRun(w, j, refs.get(j)) else w.graph.runs.get(j)
  }
  pure def reportRun(w: WorkflowState, s: int, j: int): int =
    if (w.rep.get(s).runs.keys().contains(j)) w.rep.get(s).runs.get(j) else inputRun(w, task(w, s), j)
  pure def partRun(w: WorkflowState, t: int, j: int): int =
    if (w.graph.parts.get(t).keys().contains(j)) resolvedRun(w, j, w.graph.parts.get(t).get(j))
    else w.graph.runs.get(j)
  pure def mergesItself(w: WorkflowState, t: int): bool =
    w.graph.runRoots.contains(t) or w.info.mergesBy.contains(t)
  pure def receiveHead(w: WorkflowState, t: int, h: Head): WorkflowState = {
    val local = if (rule(w, "repository-subjects", false)) h else sameRepository(w, t, h)
    val needsOwnerPass = isSub(w, t) and Set(Last, Merging).contains(w.phase.get(t)) and
      not(h.subseteq(readHead(w, t))) and not(rule(w, "owner-ready-at-subject", false))
    w.with("head", w.head.setBy(t, prev => prev.union(local)))
      .with("phase", if (needsOwnerPass) w.phase.set(t, Run) else w.phase)
      .with("graph", w.graph.with("revisions", w.graph.revisions.setBy(t, prev =>
        prev.union(h.exclude(sameRepository(w, t, h))))))
  }
  pure def continuationInputs(w: WorkflowState, t: int): Set[int] =
    w.info.nextWork.keys().filter(i => i == mergeIssue(w, t) or
      (isSub(w, t) and ancestry(w.graph, i).contains(mergeIssue(w, t))))
      .map(i => listSet(w.info.nextWork.get(i))).flatten().intersect(w.present).exclude(Set(t))
  pure def workReady(w: WorkflowState, t: int): bool =
    Set(Last, Merging, Done).contains(w.phase.get(t)) and lastAtHead(w, t) and
      attestedAt(w, t, w.head.get(t)) and (w.phase.get(t) == Done or earlySatisfied(w, t))
  pure def pendingInput(w: WorkflowState, t: int): bool =
    continuationInputs(w, t).exists(n => not(workReady(w, n)))
  pure def effectiveHead(w: WorkflowState, t: int): Head = readHead(w, t).union(
    continuationInputs(w, t).filter(n => workReady(w, n)).map(n => readHead(w, n)).flatten())
  pure def childUnits(w: WorkflowState, i: int): Set[int] = {
    val view = w.graph.issues.get(i).view
    if (view == -1) ownTasks(w, i) else Set(view).union(continuationInputs(w, view))
  }
  // Only the completion monitor supplies exemptions, for units whose actual interruption still stands. Ordinary
  // readiness and close guards pass no exemption and retain their existing milestone law.
  pure def childReadyExcept(w: WorkflowState, i: int, exempt: Set[int]): bool = {
    val units = childUnits(w, i)
    if (units == Set()) w.graph.ready.contains(i) else units.exclude(exempt).forall(t => workReady(w, t))
  }
  pure def childReady(w: WorkflowState, i: int): bool = childReadyExcept(w, i, Set())
  pure def checksPass(w: WorkflowState): bool = w.graph.checks.subseteq(w.graph.checkPasses)
  // The issues that contain issue i, itself included, by the current containment (R30).
  pure def ancestry(g: GraphState, i: int): Set[int] = g.issues.keys().fold(Set(i), (seen, _) =>
    seen.union(seen.filter(j => g.containment.keys().contains(j) and g.containment.get(j) != -1)
      .map(j => g.containment.get(j))))
  pure def included(g: GraphState, i: int): bool = i != 0 and ancestry(g, i).contains(0)
  // R22, Design: each unbound child that the issue includes and that the owner did not drop or park holds the close
  // by its work's readiness; its agreed checks hold it in any case (`checks`).
  pure def includedReady(w: WorkflowState): bool = w.graph.issues.keys().filter(i =>
    w.graph.issues.get(i).view == -1 and included(w.graph, i) and not(w.graph.parked.contains(i)))
    .forall(i => childReady(w, i))
  pure def holdClear(w: WorkflowState, b: Boundary): bool =
    if (not(w.graph.holdsRead.keys().contains(b))) childReady(w, b.child)
    else w.graph.holdsRead.get(b).keys().forall(t => {
      val r = resolvedRun(w, t, w.graph.holdsRead.get(b).get(t))
      if (r == w.graph.runs.get(t)) workReady(w, t) else phaseAt(w, t, r) == Done
    })
  pure def boundaryClear(w: WorkflowState, t: int, boundary: int): bool =
    w.graph.holds.filter(b => b.task == t and b.at <= boundary).forall(b => holdClear(w, b) and
      (w.phase.get(t) == Wait or w.graph.holdsRead.keys().contains(b) or
        childUnits(w, b.child).map(j => effectiveHead(w, j)).flatten().subseteq(readHead(w, t)))) and
      (if (w.phase.get(t) == Wait) w.info.needs.get(t).forall(j => not(pendingInput(w, j))) else true)
  pure def consumeBoundary(w: WorkflowState, t: int, boundary: int): WorkflowState = {
    val unread = w.graph.holds.filter(b => b.task == t and b.at <= boundary and
      not(w.graph.holdsRead.keys().contains(b)) and childUnits(w, b.child) != Set())
    val reads = unread.fold(w.graph.holdsRead, (m, b) => m.put(b,
      expandBindings(w, childUnits(w, b.child).mapBy(j => w.graph.runs.get(j)))))
    val inputs = unread.fold(w.graph.needs.get(t), (m, b) => mergeBindings(m, reads.get(b)))
    w.with("graph", w.graph.with("holdsRead", reads).with("needs", w.graph.needs.set(t, inputs)))
  }
  // R30: a task's source requirements stay: its source issue's required approval, and the execution access of
  // whoever executes it. Neither a parent's approval, an adoption nor a subset claim stands in for them.
  pure def sourceApproved(w: WorkflowState, t: int): bool = not(w.graph.approvals.contains(w.graph.issueOf.get(t)))
  pure def deniedActor(w: WorkflowState, t: int, a: int): bool =
    w.graph.issues.get(w.graph.issueOf.get(t)).denied.contains(a)
  pure def executorsOf(w: WorkflowState, t: int): Set[int] =
    if (w.graph.executors.get(t) != Set()) w.graph.executors.get(t) else Set(executionManager(w, t))
  pure def accessAllowed(w: WorkflowState, t: int): bool = executorsOf(w, t).forall(a => not(deniedActor(w, t, a)))
  pure def reserved(w: WorkflowState, t: int): bool =
    w.graph.executors.get(t) != Set() or
      (not(w.graph.gated.contains(t)) and executionManager(w, t) != -1)
  pure def explicitStart(w: WorkflowState, t: int): bool =
    wOpenTask(w, t) and w.phase.get(t) == Wait and w.present.contains(t) and parentAllows(w, t) and needsAllow(w, t) and
      reserved(w, t) and boundaryClear(w, t, 0) and sourceApproved(w, t) and accessAllowed(w, t)
  pure def noBlanketWait(w: WorkflowState, t: int): bool =
    (not(rule(w, "affected-waits", false)) or isSub(w, t) or w.info.parent.get(t) != -1 or
      w.graph.issues.keys().filter(i => i != 0 and w.graph.issues.get(i).view != -1).forall(i => childReady(w, i))) and
    (w.versions.length() > 1 or w.graph.legacyGate.forall(i => childReady(w, i))) and
    (not(rule(w, "child-work-not-checks", false)) or w.info.needs.get(t).forall(j =>
      if (not(isSub(w, j))) true else w.graph.checks.filter(k =>
        w.graph.issues.get(k._1).view == j).subseteq(w.graph.checkPasses)))
  // The answer to each kind of request, before `answer` gives it a holder and a reason; `requestOf` takes them away.
  pure def takeoverAnswer(r: Takeover): Answer = { to: r.requester, subject: r.issue, holder: -1, reason: "",
    request: "takeover", fence: r.fence, parent: r.parent, tasks: Set(), command: "" }
  pure def claimAnswer(c: SubsetClaim): Answer = { to: c.requester, subject: -1, holder: -1, reason: "",
    request: "claim", fence: -1, parent: -1, tasks: c.tasks, command: "" }
  pure def startAnswer(s: QueuedStart): Answer = { to: s.producer, subject: s.task, holder: -1, reason: "",
    request: "start", fence: s.fence, parent: -1, tasks: Set(), command: "" }
  pure def commandAnswer(c: Command): Answer = { to: c.actor, subject: c.task, holder: -1, reason: "",
    request: "command", fence: c.fence, parent: -1, tasks: Set(), command: c.kind }
  pure def requestOf(a: Answer): Answer = a.with("holder", -1).with("reason", "")
  pure def answer(g: GraphState, request: Answer, holder: int, reason: str): GraphState =
    g.with("answers", g.answers.union(Set(request.with("holder", holder).with("reason", reason))))
  pure def unmergedImplementation(w: WorkflowState, t: int): bool = w.writes.keys().exists(s =>
    task(w, s) == t and roleOf(w, s) == Impl and w.writes.get(s) > 0 and
      not(w.mainSet.contains(commitAt(w, s, w.writes.get(s)))))
  pure def retainedCancellation(w: WorkflowState, t: int, d: Disposition): bool =
    d.kind == "cancel" and d.reason != "" and d.repository == repository(w, t) and
      d.head == w.head.get(t) and w.graph.archives.exists(a =>
        a.pushed and a.repository == d.repository and a.tag == d.tag and d.head.subseteq(a.head))
  pure def validTransfer(w: WorkflowState, t: int, d: Disposition): bool =
    if (d.kind != "transfer" or not(w.graph.issues.keys().contains(d.binding))) false
    else w.graph.issues.get(d.binding).accessible and w.graph.manager.get(d.binding) != -1 and
      d.binding != w.graph.issueOf.get(t)
  pure def accounted(w: WorkflowState, t: int): bool =
    if (not(w.graph.dispositions.keys().contains(t))) false else {
      val d = w.graph.dispositions.get(t)
      retainedCancellation(w, t, d) or
        (validTransfer(w, t, d) and w.graph.bindings.get(t) == d.binding)
    }

  // R1, R14: no execution starts from a refused plan. A run lets in the one refusal that its fault
  // (DROP) drops: each refusal of the approved text has one. v37's refusal of two joined steps with one key
  // (plan_form.qnt, `joined-key`) has none.
  pure val refusalFaults = Map("refuse-cycle" -> "cycle", "refuse-needs-part" -> "needs-part",
    "refuse-steps-and-owner" -> "steps-and-owner", "refuse-unattested" -> "unattested",
    "refuse-attester-keyed" -> "attester-keyed", "refuse-merge-wait" -> "merge-wait",
    "refuse-wait-cycle" -> "wait-cycle")
  // The cycle/needs probes allow each named plan's reasons without dropping a rule. Only `probe-keyed-as-written`
  // also drops `v-substitute`, so a keyed-attester plan runs as written, each step with the agent its key names.
  // Probe names are neither RULES entries nor cataloged faults.
  pure val refusalProbes: str -> Set[str] = Map(
    "probe-plain-cycle" -> Set("cycle", "wait-cycle"),
    "probe-refused-merge" -> Set("merge-wait", "wait-cycle"),
    "probe-needs-part" -> Set("needs-part", "wait-cycle"),
    "probe-keyed-as-written" -> Set("attester-keyed"))
  // R14's fault adds an unlisted missing-reviewer refusal only at admission, leaving plan_form's values unchanged.
  pure def admissionStepRefusals(p: Plan): Set[str] = addIf(DROP == "refusal-complete" and
    not(stepIds(p).exists(s => p.steps.get(s).role == Review)), "missing-reviewer")
  pure def admits(r: Setup): bool = {
    val allowed = if (refusalFaults.keys().contains(DROP)) Set(refusalFaults.get(DROP))
      else if (refusalProbes.keys().contains(DROP)) refusalProbes.get(DROP) else Set()
    val initial = initialTasks(r.plan).exclude(allNextWork(r.plan, r.composition))
    planRefusals(r.plan, r.composition, r.text, initial).exclude(if (r.composition.experiment == 2)
      Set("unattested", "attester-keyed") else Set()).union(admissionStepRefusals(r.plan)).subseteq(allowed) and
      (DROP == "declaration-admission" or declarationRefusals(r.plan, r.composition) == Set()) and
      compositionRefusals(r.plan, r.composition, initial, DROP, r.composition.legacy) == Set() and
      allNext(r.composition).subseteq(taskIds(r.plan)) and allNext(r.composition).forall(t => r.plan.tasks.get(t).parent == -1) and
      r.composition.nextWork.keys().forall(i => issueDefs(r.plan, r.composition).keys().contains(i)) and
      r.composition.requests.forall(q => issueDefs(r.plan, r.composition).keys().contains(q.issue)) and
      r.composition.initialClosed.keys().subseteq(issueDefs(r.plan, r.composition).keys()) and
      r.composition.initialClosed.keys().forall(i =>
        Set("person", "automatic").contains(r.composition.initialClosed.get(i)))
  }
  // Whether text `text` admits plan p as a plan of PLANS, whose setups drop DROP (workflow_test.qnt).
  pure def accepts(p: Plan, text: str): bool = admits(planSetup(p, text))
  pure def planSetup(p: Plan, text: str): Setup = {
    name: "", plan: p, text: text, reduce: REDUCE, twins: Set(), proposals: [], composition: noComposition,
    bounds: {
      k: K, ciFails: CI_FAILS, ciTasks: taskIds(p), cleanups: CLEANUPS, mergeRefusals: MERGE_REFUSALS,
      stops: STOPS, versions: VERSIONS, defects: DEFECTS, reviewCap: 3, hookEvery: 5
    }
  }
  // Every generation takes a cause from a finite input. A failed external report can create a late defect on each
  // bounded attempt, so reserve for every such report, not just the first. Removing a person's pending task spends
  // a version and may requeue the same obligation into one further genuine generation.
  pure def nextChanges(r: Setup, p: Plan, i: int): int = {
    val c = r.composition
    val candidates = r.proposals.foldl(Set(composedPlan(p, c)), (seen, v) =>
      seen.union(Set(composedPlan(v.plan, c.with("refs", v.refs)))))
    val late = candidates.map(candidate => stepIds(candidate).filter(s =>
      targets(candidate, s).exclude(Set(candidate.steps.get(s).task)).exists(t =>
        (if (candidate.tasks.get(t).sub) childIssue(c, t) else sourceIssue(candidate, c, t)) == i)))
      .flatten().size() * r.bounds.k
    late + r.bounds.defects + c.observations + c.requests.filter(q => q.issue == i).size() +
      (if (r.proposals != [] and c.requests.exists(q => q.issue == i and q.by == "person")) r.bounds.versions else 0)
  }
  pure def firstFree(ids: Set[int]): int = ids.fold(-1, (m, x) => maxInt(m, x)) + 1
  pure def ownerNext(c: Composition, i: int): List[int] = if (c.nextWork.keys().contains(i)) c.nextWork.get(i) else []
  // Stable slot offsets use issue ordering, not set iteration order.
  pure def slotOffset(counts: int -> int, i: int): int =
    counts.keys().filter(j => j < i).fold(0, (n, j) => n + counts.get(j))
  pure def defaultNextWork(p: Plan, c: Composition, counts: int -> int): Plan = {
    val t0 = firstFree(taskIds(p))
    val s0 = firstFree(stepIds(p))
    val a0 = actorBound(p, c)
    val issues = issueDefs(p, c)
    counts.keys().fold(p, (x, i) => range(0, counts.get(i)).foldl(x, (y, n) => {
      val g = slotOffset(counts, i) + n
      val t = t0 + g
      val s = s0 + 5 * g
      y.with("tasks", y.tasks.put(t, {
        parent: -1, sub: false, subAgent: -1, needs: Set(), merges: true,
        attests: Set(), hasAttests: false, added: false
      })).with("steps", y.steps
        .put(s, { task: t, role: Other, agent: a0 + 4 * g, pos: 0 })
        .put(s + 1, { task: t, role: Impl, agent: a0 + 4 * g + 1, pos: 1 })
        .put(s + 2, { task: t, role: Tester, agent: a0 + 4 * g + 2, pos: 2 })
        .put(s + 3, { task: t, role: Review, agent: a0 + 4 * g + 3, pos: 2 })
        .put(s + 4, { task: t, role: Other, agent: issues.get(i).manager, pos: 3 }))
    }))
  }
  // Every setup that init can pick: only one whose plan and text `refusals` accepts with its fault
  // dropped (`admits`), and only one that FOCUS selects.
  pure val planSetups: Set[Setup] = PLANS.indices().map(i => PLANS[i])
    .filter(p => FOCUS == Set() or FOCUS.contains(p.name))
    .map(p => TEXTS.map(text => planSetup(p, text))).flatten().filter(admits)
  pure val ownSetups: Set[Setup] = SETUPS.indices().map(i => SETUPS[i])
    .filter(r => (FOCUS == Set() or FOCUS.contains(r.name)) and admits(r))
  pure val setups: Set[Setup] = planSetups.union(ownSetups)
  // Init picks from SETUPS as often as from the plans of PLANS, however many plans there are, so that
  // random runs reach each fixture and each witness setup. TLC starts from every setup either way.
  action init = {
    nondet group = Set(planSetups, ownSetups).filter(g => g != Set()).oneOf()
    nondet r = group.oneOf()
    initSetup(r)
  }
  // A test starts a plan of PLANS with the one text of TEXTS that each test instance binds. It picks
  // nothing at random, so that `quint test` runs each test once.
  action initPlan(p) = all {
    TEXTS.size() == 1,
    initSetup(planSetup(p, onlyElement(TEXTS)))
  }
  // initSetup reads each value of its setup once. When TLC enumerates an action to build the initial states, it
  // evaluates each `val` of the action again at each reference, while it evaluates a `val` inside an expression
  // once. So the values live in these two pure definitions, and initSetup binds them through `nondet` over
  // one-element sets, which TLC evaluates as expressions.
  pure def setupPlan(r: Setup): { reserved: Plan, versioned: bool } = {
    val versioned = r.bounds.versions > 0 and r.proposals != []
    { reserved: if (versioned) reservedPlan(r) else r.plan, versioned: versioned }
  }
  pure def setupInitial(r: Setup, reserved: Plan, versioned: bool): WorkflowState = {
    val b = r.bounds
    val issues = issueDefs(reserved, r.composition).keys()
    // Only a genuinely absent plan gets original default work. A selected empty/all-cancelled plan does not.
    val absent = issues.mapBy(i => countIf(r.composition.unplanned.contains(i) and
      r.composition.requests.exists(q => q.issue == i) and
      not(taskIds(reserved).exists(t => sourceIssue(reserved, r.composition, t) == i))))
    val originals = defaultNextWork(reserved, r.composition, absent)
    val originalStart = firstFree(taskIds(reserved))
    val sources = issues.fold(r.composition.sources, (m, i) => range(0, absent.get(i)).foldl(m, (n, g) =>
      n.put(originalStart + slotOffset(absent, i) + g, i)))
    val baseComposition = r.composition.with("sources", sources)
    val generations = issues.mapBy(i =>
      maxInt(0, nextChanges(r.with("composition", baseComposition), originals, i) - ownerNext(baseComposition, i).length()))
    val slots = defaultNextWork(originals, baseComposition, generations)
    val dormant = taskIds(slots).exclude(taskIds(reserved))
    val dormantSteps = stepIds(slots).exclude(stepIds(reserved))
    val t0 = firstFree(taskIds(originals))
    val nextWork = issues.filter(i => generations.get(i) > 0 or ownerNext(baseComposition, i) != [])
      .mapBy(i => range(0, generations.get(i)).foldl(ownerNext(baseComposition, i), (l, g) =>
        l.append(t0 + slotOffset(generations, i) + g)))
    val withNext = r.with("composition", baseComposition.with("nextWork", nextWork).with("ownerKeys",
      baseComposition.ownerKeys.union(dormantSteps.filter(s => slots.steps.get(s).pos == 3))))
    val accepted = r.plan.with("tasks", dormant.fold(r.plan.tasks, (m, t) => m.put(t, slots.tasks.get(t))))
      .with("steps", dormantSteps.fold(r.plan.steps, (m, s) => m.put(s, slots.steps.get(s))))
    val i = if (slots == accepted) facts(withNext.with("plan", accepted))
      else extendFacts(facts(withNext.with("plan", slots)), facts(withNext.with("plan", accepted)))
    val ts = taskIds(slots)
    val ss = stepIds(slots)
    {
      info: i, graph: initialGraph(slots, withNext.composition)
        .with("definition", restrict(accepted, taskIds(accepted).exclude(allNextWork(accepted, withNext.composition))))
        .with("commissioned", issueDefs(slots, withNext.composition).keys().mapBy(j =>
          i.initial.filter(t => slots.tasks.get(t).sub and sourceIssue(slots, withNext.composition, t) == j).mapBy(_ => 0)))
        .with("tagNames", taskIds(slots).union(r.proposals.foldl(Set(), (names, p) =>
          names.union(p.dispositions.keys().map(t => p.dispositions.get(t).tag))))),
      phase: ts.mapBy(_ => Wait), pos: ts.mapBy(_ => -1),
      head: ts.mapBy(_ => Set()), startHead: ts.mapBy(_ => Set()), base: ts.mapBy(_ => Set()),
      sst: ss.mapBy(_ => Idle), rep: ss.mapBy(_ => noRep), writes: ss.mapBy(_ => 0),
      nfail: ss.mapBy(_ => 0), passes: Set(), mainSet: Set(),
      retros: ts.mapBy(_ => 0), merges: ts.mapBy(_ => 0), notices: Set(),
      offers: ts.mapBy(_ => Set()), waitOn: ts.mapBy(_ => Set()), early: ts.mapBy(_ => Set()),
      ci: i.ciTask.keys().mapBy(_ => "none"), fix: ts.mapBy(_ => noFix), fixedAt: Set(),
      left: {
        ciFails: ts.mapBy(t => if (b.ciTasks.contains(t)) b.ciFails else 0),
        cleanups: ss.mapBy(_ => b.cleanups), mergeRefusals: ts.mapBy(_ => b.mergeRefusals),
        stops: b.stops, versions: b.versions, defects: b.defects
      },
      defects: Set(), closed: r.composition.initialClosed.keys(), subst: ss.mapBy(_ => -1), probe: ts.mapBy(_ => Set()),
      present: i.initial,
      repairing: Set(), announce: Set(), paused: Set(), restarted: Set(),
      tookHead: false, joinedReturn: false, nextChanged: false,
      versionChanged: false, interruptionRecovered: false,
      recoveredDefects: Set(),
      sent: ts.mapBy(_ => noOffer), toTell: ts.mapBy(_ => noOffer), probeBack: ts.mapBy(_ => noProbe),
      versions: if (not(versioned)) [] else [{
        owner: 0, plan: r.plan, present: i.initial, dispositions: Map(), refs: r.composition.refs, fence: 0,
        releases: Set(), takes: Map(), afterNotice: Set()
      }].concat(r.proposals),
      slots: slots,
      measured: List(),
      returns: ts.mapBy(_ => 0), rounds: ts.mapBy(_ => 0), thresholds: Set(),
      generation: issueDefs(slots, withNext.composition).keys().mapBy(_ => 0),
      mergers: Set(), retroAgent: ts.mapBy(_ => -1), retroRunning: Set()
    }
  }
  action initSetup(r) = all {
    setups.contains(r),
    {
      nondet start = Set(setupPlan(r)).oneOf()
      all {
        taskIds(start.reserved).exclude(taskIds(r.plan)).size() <= 1,
        not(start.versioned) or taskIds(start.reserved).forall(t => {
          val parent = start.reserved.tasks.get(t).parent
          parent == -1 or (taskIds(start.reserved).contains(parent) and start.reserved.tasks.get(parent).sub)
        }),
        {
          nondet initial = Set(setupInitial(r, start.reserved, start.versioned)).oneOf()
          // An earlier personal close can already invalidate a selected route in the initial state. Preserve its
          // source cause and diagnose it now, rather than waiting for some unrelated first action to tell the owner.
          nondet diagnosed = Set(diagnose(initial)).oneOf()
          all {
            state' = diagnosed.with("measured", measure(diagnosed)),
            viol' = Set()
          }
        }
      }
    }
  }

  pure def task(w: WorkflowState, s: int): int = w.info.taskOf.get(s)
  pure def assigned(w: WorkflowState, s: int): int = w.info.assignedOf.get(s)
  pure def agent(w: WorkflowState, s: int): int =
    if (w.subst.get(s) == -1) assigned(w, s) else w.subst.get(s)
  pure def position(w: WorkflowState, s: int): int = w.info.posOf.get(s)
  pure def roleOf(w: WorkflowState, s: int): Role = w.info.roleOf.get(s)
  pure def grp(w: WorkflowState, t: int, g: int): Set[int] = w.info.groupAt.get((t, g))
  pure def stepsOf(w: WorkflowState, t: int): Set[int] = w.info.stepsOf.get(t)
  pure def tgt(w: WorkflowState, s: int): Set[int] = w.info.targetsOf.get(s)
  pure def nGroups(w: WorkflowState, t: int): int = w.info.ngroups.get(t)
  pure def lastGroup(w: WorkflowState, t: int): Set[int] = grp(w, t, nGroups(w, t) - 1)
  pure def firstOf(w: WorkflowState, t: int): int = w.info.firstImpl.get(t)
  pure def lastOf(w: WorkflowState, t: int): int = w.info.lastImpl.get(t)
  pure def isSub(w: WorkflowState, t: int): bool = w.info.sub.contains(t)
  pure def current(w, t) = if (w.probe.get(t) == Set()) grp(w, t, w.pos.get(t)) else w.probe.get(t)
  // The result of a CI check at its task's head: "none", "pass", "fail", "fail-noticed" (a failure that R7a told the
  // owner of) or "fail-returned" (a told failure for which the owner returned the task, `returnByOwner`); a write
  // resets it. `ci` holds one result for each check (R7a: a task has a check for each CI job that runs it); each
  // task's own check has the task's id, so a task with one check reads as before.
  pure def ciFailing(st: str): bool = st == "fail" or st == "fail-noticed"
  pure def checksOf(w: WorkflowState, t: int): Set[int] = w.info.ciOf.get(t)
  pure def ciTaskOf(w: WorkflowState, c: int): int = w.info.ciTask.get(c)
  // A task's CI at its head: "pass" when each of its checks passed, "fail" when one fails.
  pure def currentCi(w, t, res) = if (res == "fail") checksOf(w, t).exists(c => ciFailing(w.ci.get(c)))
    else checksOf(w, t).forall(c => w.ci.get(c) == res)
  pure def waitingDefects(w: WorkflowState): Set[Defect] = w.defects.filter(d => d.state == "waiting")
  pure def waitingIn(w: WorkflowState, i: int): Set[Defect] = waitingDefects(w).filter(d => d.issue == i)
  pure def issueClosed(w: WorkflowState, i: int): bool = w.closed.contains(i)
  pure def closeKind(w: WorkflowState, i: int): str =
    if (not(issueClosed(w, i))) "" else w.graph.closes.get(i)[w.graph.closes.get(i).length() - 1]
  // One canonical owner per task: a sub-owner view belongs once, to its child issue; its parent holds a run-bound reference.
  pure def ownTasks(w: WorkflowState, i: int): Set[int] =
    w.present.filter(t => mergeIssue(w, t) == i)
  pure def treeTasks(w: WorkflowState, i: int): Set[int] =
    w.present.filter(t => ancestry(w.graph, mergeIssue(w, t)).contains(i))
  pure def satisfiedPastView(w: WorkflowState, p: int, j: int): bool = {
    val v = w.graph.issues.get(j).view
    v != -1 and w.present.contains(v) and w.graph.commissioned.get(p).keys().contains(v) and
      resolvedRun(w, v, w.graph.commissioned.get(p).get(v)) < w.graph.runs.get(v)
  }
  pure def activeIssues(w: WorkflowState, i: int): Set[int] =
    w.graph.issues.keys().fold(Set(i), (seen, _) => seen.union(w.graph.issues.keys().filter(j =>
      seen.contains(w.graph.containment.get(j)) and not(satisfiedPastView(w, w.graph.containment.get(j), j)))))
  pure def commissionedRefs(w: WorkflowState, i: int): RunBindings = {
    val active = activeIssues(w, i)
    val own = active.map(j => ownTasks(w, j)).flatten().mapBy(t => w.graph.runs.get(t))
    val bound = active.fold(own, (m, j) => {
      val refs = w.graph.commissioned.get(j)
      refs.keys().filter(t => w.present.contains(t)).fold(m, (acc, t) =>
        acc.put(t, resolvedRun(w, t, refs.get(t))))
    })
    // A frozen view still commissions its recorded parts and their retained writes, not the child's later run.
    w.graph.runs.keys().fold(bound, (seen, _) => seen.keys().fold(seen, (m, t) => {
      val r = resolvedRun(w, t, seen.get(t))
      val parts = if (r == w.graph.runs.get(t)) w.graph.parts.get(t) else pastRun(w, t, r).parts
      mergeBindings(m, parts)
    }))
  }
  pure def addCommissioned(w: WorkflowState, added: Set[int]): int -> RunBindings =
    added.filter(t => isSub(w, t)).fold(w.graph.commissioned, (m, t) =>
      m.setBy(w.graph.issueOf.get(t), refs => refs.put(t, w.graph.runs.get(t))))
  pure def participating(w: WorkflowState): Set[int] = Set(0).union(w.graph.filed.filter(i => included(w.graph, i) and
    (w.graph.issues.get(i).view == -1 or w.present.contains(w.graph.issues.get(i).view))))
    .union(w.present.map(t => mergeIssue(w, t))).union(w.closed)
  pure def allClosed(w: WorkflowState): bool = participating(w).subseteq(w.closed)
  pure def wOpenTask(w: WorkflowState, t: int): bool = not(issueClosed(w, mergeIssue(w, t)))
  pure def newDefect(w: WorkflowState, i: int, kind: str, t: int, k: (int, int), by: str): Defect =
    { id: w.defects.size(), issue: if (rule(w, "cause-issue", false)) 0 else i,
      kind: kind, task: t, runId: if (t == -1) -1 else w.graph.runs.get(t), check: k, by: by, state: "waiting", at: -1,
      work: Map() }
  pure def addDefects(w: WorkflowState, kind: str, ts: Set[int]): WorkflowState =
    ts.fold(w, (x, t) => if (issueClosed(w, mergeIssue(w, t)))
      x.with("notices", x.notices.union(Set((-1, "failed-after-close"))))
      else x.with("defects", x.defects.union(Set(newDefect(x, mergeIssue(w, t), kind, t, (-1, -1), "role")))))
  pure def started(w, t) = Set(Run, Last, Merging).contains(w.phase.get(t))
  pure def openFix(w, t) = Set("wait", "run").contains(w.fix.get(t).st)
  pure def activeSteps(w) = w.info.steps.filter(s => w.sst.get(s) == Active)
  pure def tasksFixing(w) = w.info.tasks.filter(t => w.fix.get(t).st == "run")
  // R6: agent a does no step but those of `ignored`, and no fix.
  pure def freeExcept(w, a, ignored) = not(activeSteps(w).exists(s => agent(w, s) == a and not(ignored.contains(s)))) and
    not(tasksFixing(w).exists(t => agent(w, firstOf(w, t)) == a))
  pure def addIf(c, value) = if (c) Set(value) else Set()
  pure def recipients(w, j) = w.info.tasks.filter(t => if (not(started(w, t))) false else {
    val refs = inputBindings(w, t)
    if (refs.keys().contains(j)) resolvedRun(w, j, refs.get(j)) == w.graph.runs.get(j) else false
  })
  // MAX_RUNS bounds one step's pushes in one execution. Lifetime write counters never reset.
  pure val MAX_RUNS = 9
  pure def commitOf(s, n) = s * 10 + n
  pure def commitStride(w: WorkflowState): int = 10 * replacementWidth(w)
  pure def commitStep(w: WorkflowState, c: int): int = (c % commitStride(w)) / 10
  // A step first introduced later is absent from earlier snapshots.
  pure def recordedWrites(h: RunRecord, s: int): int =
    if (h.writes.keys().contains(s)) h.writes.get(s) else 0
  pure def writesBeforeRun(w: WorkflowState, s: int, r: int): int =
    if (r == 0) 0 else recordedWrites(pastRun(w, task(w, s), r - 1), s)
  pure def writesInRun(w: WorkflowState, s: int): int =
    w.writes.get(s) - writesBeforeRun(w, s, w.graph.runs.get(task(w, s)))
  pure def nextCommit(w: WorkflowState, s: int): int =
    w.graph.runs.get(task(w, s)) * commitStride(w) + commitOf(s, writesInRun(w, s) + 1)
  // Locate a lifetime write in its original execution, including writes retained after a later run starts.
  pure def commitAt(w: WorkflowState, s: int, n: int): int = {
    val r = w.graph.history.filter(h => h.task == task(w, s) and
      h.writes.keys().contains(s) and h.writes.get(s) >= n)
      .fold(w.graph.runs.get(task(w, s)), (a, h) => minInt(a, h.runId))
    r * commitStride(w) + commitOf(s, n - writesBeforeRun(w, s, r))
  }
  pure def behavior(w: WorkflowState, h: Head): Head = h.filter(c => roleOf(w, commitStep(w, c)) == Impl)
  pure def authored(w, a, h) = behavior(w, h.exclude(w.mainSet))
    .exists(c => w.graph.authors.get(c) == a)
  pure def requiredAt(w: WorkflowState, j: int, r: int): Set[int] =
    if (r != w.graph.runs.get(j)) pastRun(w, j, r).required else w.info.attesters.get(j).filter(s =>
      resolvedRun(w, j, reportRun(w, s, j)) == r)
  pure def passesAt(w: WorkflowState, j: int, r: int): Set[Pass] =
    if (r == w.graph.runs.get(j)) w.passes else pastRun(w, j, r).passes
  pure def implementationAt(w: WorkflowState, j: int, r: int): bool =
    if (r == w.graph.runs.get(j)) w.info.implTasks.contains(j) else pastRun(w, j, r).implementation
  // Declared attesters cannot disappear just because their reports still name an older execution.
  // R14 rejects an empty declaration; the independent certificate audit still detects that admission fault.
  pure def attestedRun(w: WorkflowState, j: int, r: int, h: Head): bool = {
    val required = requiredAt(w, j, r)
    val counted = passesAt(w, j, r).filter(v => v.target == j and v.runId == r and h.subseteq(v.rd) and
      not(authored(w, v.agent, v.rd))).map(v => v.step)
    (not(implementationAt(w, j, r)) or required != Set() or w.info.attesters.get(j) == Set() or
      w.info.composition.experiment == 2) and required.subseteq(counted)
  }
  pure def attestedAt(w, j, h) = attestedRun(w, j, w.graph.runs.get(j), h.union(w.graph.revisions.get(j)))
  // Bind actual input instances when their wait is consumed, not every later run of the same canonical task.
  pure def earlySatisfied(w, t) = {
    val refs = if (v40(w)) externalInputBindings(w, t) else w.early.get(t).mapBy(j => w.graph.runs.get(j))
    val inputs = if (v40(w)) refs.keys().filter(j => implementationAt(w, j, resolvedRun(w, j, refs.get(j))))
      else refs.keys()
    inputs.forall(j => {
      val r = resolvedRun(w, j, refs.get(j))
      attestedRun(w, j, r, headAt(w, j, r)) and headAt(w, j, r).subseteq(readHead(w, t))
    })
  }
  // Whether the milestone that task t's need of task j waits for is met: j's last pass, its work's readiness for a
  // consumer in another repository that does not attest it, or its own merge where j merges by itself.
  pure def needMet(w: WorkflowState, t: int, j: int): bool = Set(Last, Merging, Done).contains(w.phase.get(j)) and
    (if (repository(w, t) != repository(w, j) and not(w.info.attestedBy.get(t).contains(j))) workReady(w, j)
     else not(mergesItself(w, j)) or w.phase.get(j) == Done or w.info.attestedBy.get(t).contains(j))
  pure def needsAllow(w, t) = w.info.needs.get(t).forall(j => needMet(w, t, j))
  pure def parentAllows(w, t) = {
    val parent = w.info.parent.get(t)
    if (parent == -1 or w.graph.runRoots.contains(t)) true else w.phase.get(parent) == Run
  }
  pure def inputHead(w, j) = {
    // R24: an attesting-only prerequisite contributes its passed reads and pushes.
    if (w.info.implTasks.contains(j)) effectiveHead(w, j)
    else stepsOf(w, j).filter(s => w.info.attesting.contains(s) and w.rep.get(s).ok)
      .map(s => w.rep.get(s).rd).flatten().union(effectiveHead(w, j))
  }
  pure def lastAtHead(w, t) = isSub(w, t) or lastGroup(w, t).forall(s =>
    w.sst.get(s) == Reported and w.rep.get(s).ok and w.rep.get(s).rd == readHead(w, t))

  // Starting a group repins its base. Only that group and its successors are reset.
  pure def enter(w: WorkflowState, t: int, g: int): WorkflowState = {
    val suffix = stepsOf(w, t).filter(s => position(w, s) >= g)
    val ready = grp(w, t, g)
    w.with("phase", w.phase.set(t, if (g == nGroups(w, t)) Last else Run))
      .with("pos", w.pos.set(t, g)).with("base", w.base.set(t, readHead(w, t)))
      .with("sst", suffix.fold(w.sst, (m, s) => m.set(s, if (ready.contains(s)) Ready else Idle)))
      .with("rep", suffix.fold(w.rep, (m, s) => m.set(s, if (ready.contains(s))
        noRep.with("runs", tgt(w, s).mapBy(j => inputRun(w, t, j))) else noRep)))
      .with("probe", w.probe.set(t, Set()))
  }
  pure def stopOne(w: WorkflowState, t: int, kind: str): WorkflowState = {
    val ss = stepsOf(w, t)
    w.with("phase", w.phase.set(t, Stopped)).with("probe", w.probe.set(t, Set()))
      .with("sst", ss.fold(w.sst, (m, s) => m.set(s, Idle)))
      .with("fix", w.fix.set(t, noFix)).with("waitOn", w.waitOn.set(t, Set()))
      .with("paused", w.paused.exclude(Set(t)))
      .with("notices", w.notices.union(Set((t, kind))))
  }

  // The moves of `moves` that run to quiescence in a reduced run: those not in REDUCE_OUTSIDE.
  pure def inScope(moves: Set[(str, Args)]): Set[(str, Args)] = moves.filter(m => not(REDUCE_OUTSIDE.contains(m._1)))
  // In a reduced run, an agent's, the environment's or the owner's act waits while Legion can make a move
  // outside REDUCE_OUTSIDE. Legion's own actions carry no such guard: `step` offers one in REDUCE_OUTSIDE
  // only then (`enabledWork`), and a test fires them in an order that `step` allows.
  pure def othersMayAct(w) = not(w.info.reduce) or
    inScope(legionMoves(w).filter(m => moveOpen(w, m._1, m._2))) == Set()

  // R7, R8, R10, R24: start and pin the joined prerequisite head.
  pure def canStartTask(w, t) = wOpenTask(w, t) and w.phase.get(t) == Wait and
    rule(w, "part-parent", parentAllows(w, t)) and rule(w, "part-added", w.present.contains(t)) and
    rule(w, "start-needs", needsAllow(w, t)) and rule(w, "start-reservation", reserved(w, t)) and
    rule(w, "default-child-boundary", boundaryClear(w, t, 0)) and noBlanketWait(w, t) and
    rule(w, "source-approval", sourceApproved(w, t)) and rule(w, "execution-access", accessAllowed(w, t))
  action startTask(t) = all {
    canStartTask(state, t),
    {
      val w = state
      val parent = w.info.parent.get(t)
      val inherits = parent != -1 and not(w.graph.runRoots.contains(t))
      val inherited = if (inherits) w.startHead.get(parent).union(w.graph.revisions.get(parent)) else Set()
      val direct = w.info.needs.get(t).map(j => Set(j).union(continuationInputs(w, j))).flatten()
      val refs = expandBindings(w, mergeBindings(if (inherits) externalInputBindings(w, parent) else Map(),
        direct.mapBy(j => w.graph.runs.get(j))))
      val inputs = refs.keys().filter(j => implementationAt(w, j, resolvedRun(w, j, refs.get(j))))
      // R24: current attested inputs supply their actual heads; ordinary runs retain consumed Done inputs.
      val certified = inputs.filter(j => attestedRun(w, j, resolvedRun(w, j, refs.get(j)),
        headAt(w, j, resolvedRun(w, j, refs.get(j)))) and (v40(w) or not(w.repairing.contains(j))))
      val extra = if (v40Rule(w, "v-adopt-head")) readBindings(w, certified.mapBy(j => refs.get(j))) else Set()
      val h = w.info.needs.get(t).map(j => inputHead(w, j)).flatten()
        .union(sameRepository(w, t, w.mainSet)).union(inherited).union(readHead(w, t)).union(extra)
      val early = inputs.exclude(certified)
      val sub = isSub(w, t)
      val received = receiveHead(w, t, h)
      val executors = if (w.graph.executors.get(t) != Set()) w.graph.executors
        else w.graph.executors.set(t, Set(executionManager(w, t)))
      val seeded = consumeBoundary(received
        .with("graph", received.graph.with("executors", executors).with("needs", received.graph.needs.set(t, refs))), t, 0)
      val based = receiveHead(seeded, t, seeded.graph.holdsRead.keys().filter(b => b.task == t and b.at == 0)
        .map(b => readBindings(seeded, seeded.graph.holdsRead.get(b))).flatten())
      val startedFrom = based.with("startHead", if (sub) w.startHead.set(t, based.head.get(t)) else w.startHead)
        .with("early", w.early.set(t, early))
      val updated = if (sub) startedFrom.with("phase", w.phase.set(t, Run)) else enter(startedFrom, t, 0)
      recordStep(updated, "startTask", arg(t))
    }
  }

  // R6: a step with the key `owner` is done by the owner of its task. Its first attempt resolves the task's current
  // owner (`authority`), so that after a management handover the new owner does it; once bound (`ownerBound`), each
  // later run of the step keeps that agent, and no handover rebinds a current worker.
  pure def ownerKeyed(w: WorkflowState, s: int): bool =
    w.info.ownerKeys.contains(s) and not(w.graph.ownerBound.contains(s))
  pure def baseAgent(w: WorkflowState, s: int): int =
    if (ownerKeyed(w, s) and not(rule(w, "owner-key-current", false))) authority(w, task(w, s)) else agent(w, s)
  // The lifetime step domain includes removed version slots, so a plan edit cannot move replacement ranges.
  pure def replacementWidth(w: WorkflowState): int = w.subst.keys().fold(1, (n, u) => maxInt(n, u + 1))
  // A replacement above the ids of the first substitutes (`freshAgent + s`) and of lost sessions (`loseSession`).
  pure def resubstitute(w: WorkflowState, s: int): int =
    w.info.freshAgent + replacementWidth(w) *
      (w.graph.input.losses + (if (rule(w, "resubstitute-disjoint", false)) 1 else 2) + w.graph.lossesLeft) + s
  // R6, R7a, R24: acquisition uses the step's agent, including during fixes. An attesting step whose actual current
  // agent made a commit in an implementation step of the change that it judges gets a fresh agent, at every
  // acquisition: also where an earlier replacement, such as the fresh session of a lost one, wrote that commit. The
  // first replacement of an unreplaced agent keeps the id `freshAgent + s`. With resubstitute-current dropped, only an
  // unreplaced step's assigned agent is checked, as before.
  pure def proposedAgent(w, s) = {
    val t = task(w, s)
    val a = baseAgent(w, s)
    val checked = if (not(rule(w, "resubstitute-current", false))) a
      else if (w.subst.get(s) == -1) assigned(w, s) else -1
    val judges = v40Rule(w, "v-substitute") and tgt(w, s) != Set()
    if (not(judges and checked != -1 and authored(w, checked, w.base.get(t)))) a
    else if (w.subst.get(s) == -1 and a == assigned(w, s)) w.info.freshAgent + s
    else resubstitute(w, s)
  }
  // F-E: joined steps that share an agent run in turn; with that rule dropped in the approved text they run together,
  // and R6 still excludes other tasks' steps and fixes.
  pure def freeForStep(w, s, a) = freeExcept(w, a,
    if (v40(w) and rule(w, "v-serialize-joined", false)) current(w, task(w, s)).exclude(Set(s)) else Set())
  pure def canAcquire(w, s) = {
    val t = task(w, s)
    w.sst.get(s) == Ready and w.phase.get(t) == Run and not(w.paused.contains(t)) and
      rule(w, "agent-free", freeForStep(w, s, proposedAgent(w, s))) and
      rule(w, "fix-step-order", w.fix.get(t).st != "ended" and
        (not(openFix(w, t)) or roleOf(w, s) != Impl or w.probe.get(t).contains(s)))
  }
  action acquire(s) = all {
    canAcquire(state, s),
    {
      val w = state
      val a = proposedAgent(w, s)
      val replacing = a != agent(w, s)
      val updated = w.with("sst", w.sst.set(s, Active))
        .with("subst", if (replacing) w.subst.set(s, a) else w.subst)
        .with("graph", if (w.info.ownerKeys.contains(s)) w.graph.with("ownerBound", w.graph.ownerBound.union(Set(s)))
          else w.graph)
      recordStep(updated, "acquire", arg(s))
    }
  }

  // The targets of step s that are not done yet: its pass records a verdict on each.
  pure def liveTargets(w, s) = tgt(w, s).filter(j =>
    phaseAt(w, j, reportRun(w, s, j)) != Done and reportRun(w, s, j) == w.graph.runs.get(j))
  pure def passRecord(w: WorkflowState, s: int, j: int, h: Head): Pass =
    { step: s, stepRun: w.graph.runs.get(task(w, s)), target: j, runId: reportRun(w, s, j), rd: h, agent: agent(w, s) }
  // R7, R7a, R24, R26: report at the group's base plus this step's own push.
  pure def canPass(w: WorkflowState, s: int, pushes: bool): bool = {
    val t = task(w, s)
    val implementation = roleOf(w, s) == Impl
    val mayWrite = w.info.attesting.contains(s) and w.left.cleanups.get(s) > 0
    and {
      w.sst.get(s) == Active,
      if (implementation) pushes or w.probe.get(t).contains(s) else not(pushes) or mayWrite,
      not(pushes) or writesInRun(w, s) < MAX_RUNS,
      not(v40(w)) or rule(w, "v-cleanup-readonly", not(pushes) or not(w.probeBack.get(t).readOnly.contains(s)) or
        not(w.probe.get(t).contains(s))),
      rule(w, "fix-only-push", not(pushes) or w.fix.get(t).st != "run"),
      rule(w, "own-pass", liveTargets(w, s) == Set() or not(authored(w, agent(w, s), w.base.get(t))))
    }
  }
  action doPass(s, pushes) = all {
    canPass(state, s, pushes),
    {
      val w = state
      val t = task(w, s)
      val written = addIf(pushes, nextCommit(w, s))
      val rd = w.base.get(t).union(written)
      val live = liveTargets(w, s)
      val verdicts: Set[Pass] = live.map(j => passRecord(w, s, j, rd))
      val cleanup = pushes and w.info.attesting.contains(s)
      val updated = w.with("sst", w.sst.set(s, Reported))
        .with("rep", w.rep.set(s, noRep.with("runs", w.rep.get(s).runs).with("ok", true).with("rd", rd)))
        .with("graph", w.graph.with("authors", written.fold(w.graph.authors, (m, c) => m.put(c, agent(w, s))))
          .with("commitRuns", written.fold(w.graph.commitRuns, (m, c) => m.put(c, w.graph.runs.get(t)))))
        .with("head", w.head.setBy(t, h => h.union(written)))
        .with("writes", if (pushes) w.writes.setBy(s, n => n + 1) else w.writes)
        .with("passes", w.passes.filter(v => v.step != s or v.stepRun != w.graph.runs.get(t) or
          not(live.contains(v.target)) or v.runId != reportRun(w, s, v.target)).union(verdicts))
        .with("left", if (cleanup) w.left.with("cleanups", w.left.cleanups.setBy(s, n => n - 1)) else w.left)
        // R24: a task stays under rework until it passes its last implementation step again.
        .with("repairing", if (v40(w) and s == lastOf(w, t)) w.repairing.exclude(Set(t)) else w.repairing)
      recordStep(updated, "pass", arg(s).with("push", pushes))
    }
  }
  action pass(s, pushes) = all { othersMayAct(state), doPass(s, pushes) }

  // R7, R24: ordinary failures name earlier groups; attestation failures name targets.
  pure def failureTargets(w, s) = tgt(w, s).powerset()
  pure def returnChoices(w, s) = w.info.positionsOf.get(task(w, s)).union(Set(-1))
  pure def canFail(w, s, failedTargets, ret) =
    w.sst.get(s) == Active and w.nfail.get(s) < w.info.bounds.k and
    rule(w, "return-destination", if (tgt(w, s) != Set())
      ret == -1 and failedTargets != Set() and failedTargets.subseteq(tgt(w, s))
    else failedTargets == Set() and (ret == -1 or (ret < position(w, s) and
      w.info.positionsOf.get(task(w, s)).contains(ret))))
  // R24: in v37 a failed attestation returns its task to its last implementation step, which can come after the
  // failed step (finding 1, README.md, "Findings"; R7 returns a task only to an earlier step). The approved text's rule
  // `v3-return-together` (R7, R24; finding 8) names the last implementation step at or before the failed step's
  // group, and nowhere (-1) where there is none (a red test first, plan `stale`); `settle` decides together the
  // returns that land on one task.
  pure def ownReturn(w, s) = {
    val t = task(w, s)
    if (v40Rule(w, "v3-return-together"))
      w.info.implOf.get(t).map(u => position(w, u)).filter(g => g <= position(w, s)).fold(-1, (a, g) => maxInt(a, g))
    else implPos(w, lastOf(w, t))
  }
  // `fail` is Quint's built-in test operator.
  action doReportFailure(s, failedTargets, ret) = all {
    canFail(state, s, failedTargets, ret),
    {
      val w = state
      val t = task(w, s)
      val late = if (v40Rule(w, "v-late-defect")) failedTargets.filter(j =>
        phaseAt(w, j, reportRun(w, s, j)) == Done) else Set()
      val retired = failedTargets.exclude(late).filter(j => reportRun(w, s, j) != w.graph.runs.get(j))
      val failed = failedTargets.exclude(late).exclude(retired)
      // Finding 1 and the approved text's rule v3-return-together: a failure of its own task that returns nothing
      // (`ownReturn`) lets the task go on to its next group (`ok`, as a late defect does). The step loses its pass, and
      // the failure stays in `failed`, so that the step runs again after the task's implementation (`staleStep`): a
      // later attestation must pass.
      val goesOn = failed.contains(t) and ownReturn(w, s) == -1
      // R7, R24, the approved text's rule fail-records-verdicts: a report records its verdict for each target that it
      // attests and that is not done, at the head that it read, as a pass does (`doPass`): a failure on each target
      // that it fails, which loses the step's pass, and a pass on each other one. So a report that fails only targets
      // that are done, which counts as a pass of its step, passes its other targets too.
      val records = v40Rule(w, "fail-records-verdicts")
      val live = liveTargets(w, s)
      val verdicts: Set[Pass] = if (not(records)) Set() else
        live.exclude(failed).map(j => passRecord(w, s, j, w.base.get(t)))
      val judged = failed.union(if (records) live else Set())
      val reported = w.with("sst", w.sst.set(s, Reported))
        .with("rep", w.rep.set(s, { ok: goesOn or ((late != Set() or retired != Set()) and failed == Set()),
          failed: failed, ret: ret, rd: w.base.get(t), toFix: false, runs: w.rep.get(s).runs }))
        .with("nfail", w.nfail.setBy(s, n => n + 1))
        .with("passes", w.passes.filter(v => v.step != s or v.stepRun != w.graph.runs.get(t) or
          not(judged.contains(v.target)) or v.runId != reportRun(w, s, v.target)).union(verdicts))
        .with("notices", w.notices.union(late.map(j => (j, "late-defect"))))
      val noticed = addDefects(reported, "late", late)
      val stamped = noticed.with("defects", noticed.defects.map(d => if (not(w.defects.contains(d)) and d.kind == "late")
        d.with("runId", reportRun(w, s, d.task)) else d))
      recordStep(stamped, "fail", arg(s).with("targets", failedTargets).with("ret", ret))
    }
  }
  action reportFailure(s, failedTargets, ret) = all { othersMayAct(state), doReportFailure(s, failedTargets, ret) }

  pure def implPos(w: WorkflowState, s: int): int = if (s == -1) -1 else position(w, s)
  pure def localReturn(w, s) = {
    val t = task(w, s)
    val r = w.rep.get(s)
    val first = implPos(w, firstOf(w, t))
    if (r.ok or r.toFix) -1
    else if (r.failed.contains(t)) ownReturn(w, s)
    else if (r.failed != Set()) -1
    else if (r.ret >= 0) r.ret
    else if (first < position(w, s)) first else -1
  }
  pure def earliest(gs) = gs.filter(g => g >= 0).fold(-1, (a, g) => if (a == -1) g else minInt(a, g))
  pure def failedIn(w, t) = current(w, t).filter(s => w.sst.get(s) == Reported and not(w.rep.get(s).ok))
  pure def externalFailures(w, t) = failedIn(w, t).map(s => w.rep.get(s).failed).flatten().exclude(Set(t))
  pure def reportedGroup(w, t) = current(w, t).forall(s => w.sst.get(s) == Reported)
  pure def defaultBarrier(w, t) = w.info.defaultShape.contains(t) and w.pos.get(t) == 2 and
    current(w, t).map(s => roleOf(w, s)) == Set(Tester, Review)
  // R24/R25: concurrently open attesting groups at the same head share a return.
  pure def reportBatch(w, t) = {
    val ts = w.info.tasks
    if (externalFailures(w, t) == Set()) Set(t) else ts.fold(Set(t), (seen, _) => {
      val bad = seen.map(u => externalFailures(w, u)).flatten()
      seen.union(ts.filter(u => w.phase.get(u) == Run and not(w.paused.contains(u)) and
        w.base.get(u) == w.base.get(t) and current(w, u).exists(s => tgt(w, s).intersect(bad) != Set())))
    })
  }
  // R10: the part that a sub-owner adds next to its parts `parts`, of the added parts `added`, where the tasks
  // `present` are present: the first that is not present yet, -1 for none.
  pure def nextPart(parts: Set[int], added: Set[int], present: Set[int]): int =
    earliest(parts.exclude(present).intersect(added))
  // Re-read the actual complete composition: later generations and accepted edits need not have the initial
  // presence set captured by the diagnostic `refusedAdds` table.
  pure def addMakesCycle(w: WorkflowState, part: int): bool = {
    val present = w.present.union(w.info.addBranch.get(part))
    val c = w.graph.input.with("refs", w.graph.acceptedRefs)
    val plan = composedPlan(runtimePlan(w, present), c)
    blockedEvents(restrict(repositoryPlan(plan, c), present), holdViews(w.graph.issues, w.graph.holds),
      repositoryContext(plan, c)) != Set()
  }
  pure def resetTarget(w: WorkflowState, j: int, dest: int): WorkflowState = {
    // R7, R7a, the approved text's rule return-waits-fix: a return that lands on task j while a fix of j is open or
    // not acted on yet goes to the fix. Where the fix runs or waits at the step that the return names, the fix gets
    // the report (R7). A return to another step waits until the fix ended, and Legion acts on it with the fix
    // (`afterFix`, the first way, and a settle of a drained fix, `groupReturn`): the fix holds the earliest step that
    // the returns that wait send j to. The fix's own return, where it pushed or got a report, sends j to the step
    // after the fix, which comes first, so the returns share that rework (R24). j is under rework from now on (the
    // rule return-shares-rework), so that a later return shares it too. Without the rule, the return clears the fix.
    if (v40Rule(w, "return-waits-fix") and w.fix.get(j).st != "none")
      w.with("fix", w.fix.setBy(j, f => if (openFix(w, j) and dest == implPos(w, firstOf(w, j))) f.with("gotRep", true)
        else f.with("held", earliest(Set(f.held, dest)))))
        .with("repairing", w.repairing.union(Set(j)))
    else {
      // R7, R24, the approved text's rule v4-return-ends-replay (finding 9): a return that lands on task j while a
      // replay of its stale passes (`confirm`, j's `probe`) is open ends that replay. Each replayed step that has not
      // reported goes back to the report it had before the replay: `confirm` clears neither its `rep` nor its pass,
      // so once j has passed its last step again, `staleStep` takes the stale pass again and a replay runs the step
      // at the head that holds the rework. Without the rule, `enter` resets only the steps from `dest` on, so a
      // replayed step of an earlier group stays Ready outside j's group, and once j leaves Run no act starts it
      // (finding 9, README.md, "Findings"). The rule is here and not in `enter`, which `rejoin` and `afterFix` call
      // too: here its callers are a settle that returns j, whose failed report pays in `measure` for the replay it
      // ends, GitHub's refusal of a merge, which finds no replay open (a replay puts its task in Run), and the
      // owner's return (`returnByOwner`). The approved text's rule replay-ended-notice (R24): Legion tells the agent
      // of each step whose run it ends that the run ended and why, a notice of j's (`replay-ended`).
      val replayed = w.probe.get(j).filter(s => w.sst.get(s) != Reported)
      val ended = if (v40Rule(w, "v4-return-ends-replay"))
        w.with("sst", replayed.fold(w.sst, (m, s) => m.set(s, Reported)))
          .with("notices", w.notices.union(addIf(replayed != Set() and v40Rule(w, "replay-ended-notice"),
            (j, "replay-ended"))))
        else w
      val clean = ended.with("waitOn", w.waitOn.set(j, Set())).with("paused", w.paused.exclude(Set(j)))
        .with("fix", w.fix.set(j, noFix)).with("repairing", w.repairing.union(Set(j)))
      if (isSub(w, j)) {
        val part = nextPart(w.info.parts.get(j), w.info.added, w.present)
        // R10, R14, the approved text's rule add-wait-cycle: Legion reads the waits at each part that a sub-owner adds,
        // and refuses a part that makes a cycle of waits with the actual selected work. The plan stays as it
        // was: R10 names no report of a refused part, and R16 answers a refused version to the one who gave it, so
        // Legion tells the sub-owner (`part-refused`), and the return finds no part to add: j stops, as where its
        // sub-owner has no part left to add, and its owner is told.
        val refused = part != -1 and v40Rule(w, "add-wait-cycle") and addMakesCycle(w, part)
        if (part == -1) stopOne(clean, j, "no-return")
        else if (refused) stopOne(clean.with("notices", clean.notices.union(Set((j, "part-refused")))), j, "no-return")
        else clean.with("phase", clean.phase.set(j, Run))
          .with("present", clean.present.union(w.info.addBranch.get(part)))
          .with("graph", clean.graph.with("commissioned", addCommissioned(clean, w.info.addBranch.get(part))))
      } else if (dest == -1) stopOne(clean, j, "no-return")
      else enter(clean, j, dest)
    }
  }
  // Whether `resetTarget(w, j, dest)` is a return of j, which R7 counts: it is not where the return goes to j's fix
  // (counted when Legion acts on the fix's end, `afterFix`) or where j has no step or part to go back to (a stop).
  pure def resetCounts(w: WorkflowState, j: int, dest: int): bool =
    if (v40Rule(w, "return-waits-fix") and w.fix.get(j).st != "none") false
    else if (isSub(w, j)) {
      val part = nextPart(w.info.parts.get(j), w.info.added, w.present)
      part != -1 and not(v40Rule(w, "add-wait-cycle") and addMakesCycle(w, part))
    } else dest != -1
  pure def tellFailure(w: WorkflowState, j: int): WorkflowState = {
    val told = addIf(recipients(w, j) != Set(), (j, "attestation-failed"))
    w.with("notices", w.notices.union(told)).with("announce", w.announce.union(Set(j)))
  }
  pure def currentOrEarlierAttester(w, u, j) =
    stepsOf(w, u).exists(s => tgt(w, s).contains(j) and position(w, s) <= w.pos.get(u))
  pure def scheduleRechecks(before: WorkflowState, after: WorkflowState, returned: Set[int]): WorkflowState = {
    after.with("waitOn", before.info.tasks.fold(after.waitOn, (m, u) => {
      val affected = returned.filter(j => j != u and currentOrEarlierAttester(before, u, j))
      if (started(after, u)) m.setBy(u, js => js.union(affected)) else m
    }))
  }
  pure def acceptableSettlement(w, t) = {
    val failed = failedIn(w, t)
    val first = implPos(w, firstOf(w, t))
    val f = w.fix.get(t)
    // A drained fix that pushed, took a report, holds a step or failed returns or stops t at its settle, so a report
    // at the head before the fix starts no next group there; requiring a common head would leave that drain with no
    // act. Any other drained settle goes on to the next group and needs the common head.
    val drainReturns = f.st == "drain" and (f.pushed or f.gotRep or f.held >= 0 or fixFailed(w, f))
    f.st != "ended" and (not(openFix(w, t)) or failed == Set() or
      (first >= 0 and failed.forall(s => localReturn(w, s) == first))) and
      rule(w, "default-common-head", not(defaultBarrier(w, t)) or failed != Set() or drainReturns or
        w.probe.get(t) != Set() or current(w, t).forall(s => w.rep.get(s).rd == readHead(w, t)))
  }

  // R25: every group of t's batch reported, and each may settle.
  pure def batchSettles(w, t) = {
    val batch = reportBatch(w, t)
    rule(w, "group-reported", batch.forall(u => reportedGroup(w, u))) and batch.forall(u => acceptableSettlement(w, u))
  }
  // R7, R7a, R24, R25: act on all reports once, at the group barrier.
  pure def canSettle(w, t) = w.phase.get(t) == Run and not(isSub(w, t)) and
    not(w.paused.contains(t)) and (not(openFix(w, t)) or not(w.fix.get(t).gotRep)) and batchSettles(w, t) and
    rule(w, "default-child-boundary", failedIn(w, t) != Set() or w.probe.get(t) != Set() or
      boundaryClear(w, t, w.pos.get(t) + 1))
  // R7, R24, rerun-failure-goes-on: a failed replay with no earlier implementation step counts as a return to
  // the step after the replay's group. The report goes with it; the failed step runs again after the last step
  // passed again (`staleStep`). -1 where no replay failure advances the task.
  pure def replayOnward(before: WorkflowState, t: int): int =
    if (before.probe.get(t) != Set() and v40Rule(before, "rerun-failure-goes-on") and
        current(before, t).exists(s => before.rep.get(s).failed.contains(t))) before.pos.get(t) + 1
    else -1
  // The destination of t's own group: `settleGroup` applies it and `settle` combines it with external returns.
  // Failed reports and drained fixes keep priority. Only when none names a step, no unhandled failure remains
  // and no external return pauses t does a failed replay advance it (`replayOnward`). -1 for no destination,
  // including a group whose failures an open fix takes.
  // A fix's own failed verdict, which the rule fix-failure keeps (R7a's first way: "That step is the fix").
  pure def fixFailed(w: WorkflowState, f: Fix): bool = f.failed and not(rule(w, "fix-failure", false))
  // R7, R7a's first way: a failed fix whose report names no step leaves no earlier step to return to, with or
  // without new commits, so the task stops once no other step runs: in `afterFix` where its group reported, and in
  // the settle of the drained fix where it did not.
  pure def fixStops(w: WorkflowState, f: Fix): bool = fixFailed(w, f) and f.ret < 0
  pure def groupReturn(before: WorkflowState, t: int, returned: Set[int]): int = {
    val failed = failedIn(before, t).filter(s => not(before.rep.get(s).toFix))
    val f = before.fix.get(t)
    val resume = implPos(before, firstOf(before, t)) + 1
    val drained = f.st == "drain"
    val named = earliest(failed.map(s => localReturn(before, s)).union(addIf(drained and (f.pushed or f.gotRep), resume))
      .union(addIf(drained, f.held)).union(addIf(drained and fixFailed(before, f), f.ret)))
    if (failed != Set() and openFix(before, t)) -1
    else if (drained and fixStops(before, f)) -1
    else if (named >= 0 or failed != Set() or externalFailures(before, t).intersect(returned) != Set()) named
    else replayOnward(before, t)
  }
  // R7a, R24, the approved text's rule return-shares-rework: each return of task t, to step `dest`, marks t as under
  // rework until it passes its last implementation step again, so that a later return shares it: a return by a
  // settle of its own group, by a step of another task (`resetTarget`), and a fix's first or second way, each of which
  // counts as one return (`afterFix`). A return to a step after the last implementation step, or of a task with
  // none, marks nothing: the task does not pass that step again.
  pure def rework(w: WorkflowState, t: int, dest: int): WorkflowState =
    if (v40Rule(w, "return-shares-rework") and dest >= 0 and dest <= implPos(w, lastOf(w, t)))
      w.with("repairing", w.repairing.union(Set(t))) else w
  pure def settleGroup(before: WorkflowState, after: WorkflowState, t: int, returned: Set[int]): WorkflowState = {
    val failed = failedIn(before, t).filter(s => not(before.rep.get(s).toFix))
    val f = before.fix.get(t)
    val drained = f.st == "drain"
    val dest = groupReturn(before, t, returned)
    val cleared = if (drained) after.with("fix", after.fix.set(t, noFix)) else after
    val unhandled = failed.exists(s => {
      val r = before.rep.get(s)
      localReturn(before, s) == -1 and (r.failed == Set() or r.failed.contains(t))
    }) or (drained and fixStops(before, f))
    val waiting = externalFailures(before, t).intersect(returned)
    if (failed != Set() and openFix(before, t)) {
      after.with("fix", after.fix.setBy(t, f => f.with("gotRep", true)))
        .with("rep", failed.fold(after.rep, (m, s) => m.setBy(s, r => r.with("toFix", true))))
    } else if (dest >= 0) {
      val rewound = rework(enter(cleared, t, dest), t, dest)
      if (failed.exists(s => before.rep.get(s).failed.contains(t)))
        tellFailure(rewound.with("repairing", rewound.repairing.union(Set(t))), t)
      else rewound
    } else if (unhandled or (failed != Set() and waiting == Set())) stopOne(cleared, t, "no-return")
    else if (waiting != Set()) cleared.with("paused", cleared.paused.union(Set(t)))
      .with("waitOn", cleared.waitOn.setBy(t, js => js.union(waiting))).with("probe", cleared.probe.set(t, Set()))
    else if (before.probe.get(t) != Set()) {
      // No return from this replay: restore where it found t. With rerun-failure-goes-on dropped, a failed replay
      // comes here too, and the same step can run again at the same head.
      val back = before.probeBack.get(t)
      cleared.with("phase", cleared.phase.set(t, back.phase)).with("pos", cleared.pos.set(t, back.pos))
        .with("base", cleared.base.set(t, back.base)).with("probe", cleared.probe.set(t, Set()))
    } else {
      val updated = enter(cleared, t, before.pos.get(t) + 1)
      if (current(before, t).contains(lastOf(before, t)))
        updated.with("repairing", updated.repairing.exclude(Set(t))) else updated
    }
  }
  // R25: a review report that requests changes of task u, among the reports of a return.
  pure def requestsChanges(w: WorkflowState, ss: Set[int], u: int): bool = ss.exists(s => roleOf(w, s) == Review and
    not(w.rep.get(s).ok) and (w.rep.get(s).failed.contains(u) or (task(w, s) == u and w.rep.get(s).failed == Set())))
  // The effect of a move that can return tasks, and the tasks that it returns and the review rounds among them
  // (R7, R25): `countReturns` counts them, and the monitor `returnAccounting` reads them from the approved text.
  type Outcome = { next: WorkflowState, returned: Set[int], rounds: Set[int] }
  pure def settleOutcome(w: WorkflowState, t: int): Outcome = {
    val batch = reportBatch(w, t)
    val bad = batch.map(u => externalFailures(w, u)).flatten()
    val returned = bad.filter(j => w.phase.get(j) != Wait and w.phase.get(j) != Stopped and
      rule(w, "preserve-done", w.phase.get(j) != Done) and
      batch.exists(u => failedIn(w, u).exists(s => w.rep.get(s).failed.contains(j) and
        reportRun(w, s, j) == w.graph.runs.get(j))))
    val advanced = batch.fold(w, (x, u) => settleGroup(w, x, u, returned))
    val own = batch.filter(u => {
      val failed = failedIn(w, u).filter(s => not(w.rep.get(s).toFix))
      not(failed != Set() and openFix(w, u)) and groupReturn(w, u, returned) >= 0
    })
    val reset = returned.fold((advanced, Set()), (acc, j) => {
      val x = acc._1
      val first = firstOf(w, j)
      // R7, R24, v3-return-together: combine this external return with the destination that j's own group
      // applied above, including a failed replay's next step. No step has run there yet. Reset the whole suffix
      // from the earliest destination, so that none is Ready before its earlier steps pass again.
      val ownDest = if (v40Rule(w, "v3-return-together") and batch.contains(j)) groupReturn(w, j, returned) else -1
      val dest = earliest(Set(implPos(w, lastOf(w, j)), ownDest))
      val held = first >= 0 and first == lastOf(w, j) and openFix(w, j)
      // An already queued return shares its rework; a fix at the destination gets the report.
      val updated = if (w.repairing.contains(j)) x
        else if (held) x.with("fix", x.fix.setBy(j, f => f.with("gotRep", true)))
          .with("repairing", x.repairing.union(Set(j)))
        else resetTarget(x, j, dest)
      val counts = not(w.repairing.contains(j)) and not(held) and resetCounts(x, j, dest)
      (tellFailure(updated, j), if (counts) acc._2.union(Set(j)) else acc._2)
    })
    val captured = returned.union(batch).fold(reset._1, (x, j) => {
      val reports = batch.map(u => failedIn(w, u).filter(s => requestsChanges(w, Set(s), j)).map(s =>
        passRecord(w, s, j, w.rep.get(s).rd))).flatten()
      if (x.fix.get(j).st == "none" or rule(w, "deferred-review", false)) x
      else x.with("fix", x.fix.setBy(j, f => f.with("reviews", f.reviews.union(reports))))
    })
    val updated = scheduleRechecks(w, captured, returned)
    val joined = batch.exists(u => current(w, u).size() > 1 and failedIn(w, u) != Set() and
      (updated.phase.get(u) != Run or updated.pos.get(u) != w.pos.get(u) or updated.paused.contains(u) or
        updated.fix.get(u).gotRep))
    val counted = own.union(reset._2)
    {
      next: updated.with("joinedReturn", joined), returned: counted,
      rounds: counted.filter(u => batch.exists(v => requestsChanges(w, failedIn(w, v), u)) or
        (w.fix.get(u).st == "drain" and w.fix.get(u).reviews != Set()))
    }
  }
  // R7: Legion counts the returns of each task, once for a return that several reports make together (R24, R25),
  // and the review rounds among them (R25: a return where a report requests changes). At the counts that the
  // deployment sets it tells the owner (`review_round_cap`) and prompts the agents (a hook): `thresholds`. It stops no
  // task for a count. With return-counts dropped no count changes; with returns-never-stop dropped the hook's count
  // stops the task.
  pure def countReturns(o: Outcome): WorkflowState = {
    val w = o.next
    val b = w.info.bounds
    if (rule(w, "return-counts", false)) w else o.returned.fold(w, (x, t) => {
      val n = x.returns.get(t) + 1
      val round = o.rounds.contains(t)
      val r = x.rounds.get(t) + countIf(round)
      val hook = b.hookEvery > 0 and n % b.hookEvery == 0
      val cap = round and b.reviewCap > 0 and r == b.reviewCap
      val counted = x.with("returns", x.returns.set(t, n)).with("rounds", x.rounds.set(t, r))
        .with("thresholds", x.thresholds.union(addIf(hook, (t, "hook", n))).union(addIf(cap, (t, "review-cap", r))))
      if (hook and rule(x, "returns-never-stop", false)) stopOne(counted, t, "no-return") else counted
    })
  }
  action settle(t) = all {
    canSettle(state, t),
    recordStep(countReturns(settleOutcome(if (failedIn(state, t) == Set() and state.probe.get(t) == Set())
      consumeBoundary(state, t, state.pos.get(t) + 1) else state, t)), "settle", arg(t))
  }

  pure def rejoinGroup(w, t) = earliest(stepsOf(w, t)
    .filter(s => tgt(w, s).intersect(w.waitOn.get(t)) != Set()).map(s => position(w, s)))
  // R24: a failed attestation waits for the returned work before replay.
  pure def canRejoin(w, t) = started(w, t) and w.waitOn.get(t) != Set() and
    w.fix.get(t).st == "none" and
    (w.paused.contains(t) or w.phase.get(t) != Run or current(w, t).forall(s => w.sst.get(s) == Ready)) and
    rule(w, "rejoin-repaired", w.waitOn.get(t).forall(j => not(w.repairing.contains(j))))
  action rejoin(t) = all {
    canRejoin(state, t),
    {
      val w = state
      val h = readHead(w, t).union(w.waitOn.get(t).map(j => readHead(w, j)).flatten())
      val dest = minInt(w.pos.get(t), rejoinGroup(w, t))
      val updated = receiveHead(w, t, h)
        .with("paused", w.paused.exclude(Set(t))).with("waitOn", w.waitOn.set(t, Set()))
      recordStep(enter(updated, t, dest), "rejoin", arg(t))
    }
  }

  // A step that reads its task's own head: a step of the last group, or an attester of the default steps
  // (`barrier`: whether task t is at their barrier, `defaultBarrier`, read once for all of t's steps).
  pure def readsOwnHead(w, t, s, barrier) = position(w, s) == nGroups(w, t) - 1 or
    (barrier and w.info.attesting.contains(s))
  // The steps that hold a stale pass: a recorded pass on a target not done yet, at a read that does not hold
  // the target's head. Each caller of `staleStep` reads it once for the state and passes it down.
  pure def stepsWithStalePass(w: WorkflowState): Set[int] = w.passes
    .filter(v => v.stepRun == w.graph.runs.get(task(w, v.step)) and
      phaseAt(w, v.target, v.runId) != Done and
      not(headAt(w, v.target, resolvedRun(w, v.target, v.runId)).subseteq(v.rd))).map(v => v.step)
    .union(w.info.steps.filter(s => w.sst.get(s) == Reported and w.rep.get(s).runs.keys().exists(j =>
      resolvedRun(w, j, w.rep.get(s).runs.get(j)) != w.rep.get(s).runs.get(j))))
  // F-A (fixes.go stale/confirmations): a reported step s of task t that must run again: its pass is stale, or its
  // failure returned t to a later implementation step whose repair is done (v37's return, finding 1), or returned
  // nothing, before t's implementation steps (v3-return-together). A replayed step that a return sent back to its
  // report (v4-return-ends-replay, `resetTarget`) is one with a stale pass. `withStalePass` is
  // `stepsWithStalePass(w)` and `barrier` is `defaultBarrier(w, t)`.
  pure def staleStep(w, t, s, withStalePass, barrier) = {
    val r = w.rep.get(s)
    // model.go fixed: after an own return, an earlier attester rereads the repair. A failure that returned nothing
    // keeps t in `failed` and is `ok` (`doReportFailure`); in v37 an `ok` report fails nothing.
    val returnedEarlier = r.failed.contains(t) and
      position(w, s) < implPos(w, lastOf(w, t)) and not(w.repairing.contains(t))
    w.sst.get(s) == Reported and (returnedEarlier or (r.ok and (
      (readsOwnHead(w, t, s, barrier) and not(readHead(w, t).subseteq(r.rd))) or withStalePass.contains(s)
    )))
  }
  // F-A: replay only the affected step slots.
  pure def staleSteps(w, t) = {
    val withStalePass = stepsWithStalePass(w)
    val barrier = defaultBarrier(w, t)
    stepsOf(w, t).filter(s => staleStep(w, t, s, withStalePass, barrier))
  }
  pure def confirmGroups(w, t) = staleSteps(w, t).map(s => position(w, s))
  // Every condition of `confirm` but its group.
  pure def confirmReady(w, t) = v40Rule(w, "v-confirm-stale") and
    w.probe.get(t) == Set() and w.waitOn.get(t) == Set() and w.fix.get(t).st == "none" and
    (Set(Last, Merging).contains(w.phase.get(t)) or (
      w.phase.get(t) == Run and defaultBarrier(w, t) and reportedGroup(w, t) and failedIn(w, t) == Set()
    ))
  pure def canConfirm(w, t, g) = confirmReady(w, t) and confirmGroups(w, t).contains(g)
  action confirm(t, g) = all {
    canConfirm(state, t, g),
    {
      val w = state
      val selected = staleSteps(w, t).intersect(grp(w, t, g))
      val refs = selected.map(s => tgt(w, s)).flatten().mapBy(j => inputRun(w, t, j))
      val h = readBindings(w, refs).union(readHead(w, t))
      val readOnly = selected.filter(s => behavior(w, h.exclude(w.rep.get(s).rd)) == Set())
      val back = { phase: w.phase.get(t), pos: w.pos.get(t), base: w.base.get(t), readOnly: readOnly }
      val updated = receiveHead(w, t, h).with("base", w.base.set(t, h))
        .with("phase", w.phase.set(t, Run)).with("pos", w.pos.set(t, g))
        .with("probe", w.probe.set(t, selected)).with("probeBack", w.probeBack.set(t, back))
        .with("sst", selected.fold(w.sst, (m, s) => m.set(s, Ready)))
        .with("rep", selected.fold(w.rep, (m, s) =>
          m.set(s, w.rep.get(s).with("runs", tgt(w, s).mapBy(j => inputRun(w, t, j))))))
      recordStep(updated, "confirm", arg(t).with("ret", g))
    }
  }

  // R24: the approved text tells every newly attested head (v-notify-head); in v37 only a repeat attestation triggers
  // an offer.
  pure def canTellAttested(w, j) = not(issueClosed(w, mergeIssue(w, j))) and (
    if (v40Rule(w, "v-notify-head")) w.toTell.get(j).known
    else w.announce.contains(j) and not(w.repairing.contains(j)) and attestedAt(w, j, w.head.get(j))
  )
  action tellAttested(j) = all {
    canTellAttested(state, j),
    {
      val w = state
      val at = if (v40Rule(w, "v-notify-head")) w.toTell.get(j).head else w.head.get(j)
      val updated = w.with("offers", recipients(w, j).fold(w.offers, (m, u) => m.setBy(u, h => h.union(at))))
        .with("announce", w.announce.exclude(Set(j)))
        .with("sent", if (v40Rule(w, "v-notify-head")) w.sent.setBy(j, prev =>
          { known: true, head: prev.head.union(at) }) else w.sent)
        .with("toTell", w.toTell.set(j, noOffer))
      recordStep(updated, "tellAttested", arg(j))
    }
  }

  // R24: taking an offer is the agent's choice; it does not repin a running group.
  pure def offeredHead(w: WorkflowState, t: int): Head = w.offers.get(t).union(
    w.graph.holds.filter(b => b.task == t and b.at <= nextBoundary(w, t) and
      not(w.graph.holdsRead.keys().contains(b)) and childReady(w, b.child))
      .map(b => childUnits(w, b.child).map(j => effectiveHead(w, j)).flatten()).flatten().exclude(readHead(w, t)))
  pure def canTakeHead(w, u) = rule(w, "take-offer", started(w, u) and offeredHead(w, u) != Set())
  action doTakeHead(u) = all {
    canTakeHead(state, u),
    recordStep(receiveHead(state, u, offeredHead(state, u))
      .with("offers", state.offers.set(u, Set())), "takeHead", arg(u))
  }
  action takeHead(u) = all { othersMayAct(state), doTakeHead(u) }

  pure def targetsDone(w, t) = stepsOf(w, t).forall(s => tgt(w, s).exclude(Set(t))
    .forall(j => phaseAt(w, j, reportRun(w, s, j)) == Done))
  pure def finishChecks(w, t) = mergerStarts(w, t) and
    (if (v40(w)) rule(w, "v-adopt-head", earlySatisfied(w, t)) else earlySatisfied(w, t)) and
    (not(v40(w)) or rule(w, "v-confirm-stale", staleSteps(w, t) == Set())) and
    (not(v40(w)) or rule(w, "v-targets-done", targetsDone(w, t))) and
    rule(w, "no-open-fix", w.fix.get(t).st == "none") and rule(w, "current-ci", currentCi(w, t, "pass"))

  pure def priorRetros(w: WorkflowState, t: int): int = w.graph.history.filter(h =>
    h.task == t and h.runId < w.graph.runs.get(t)).fold(0, (n, h) => maxInt(n, h.retros))
  // R7, R12, R13, R24: the finished branch either is Done or starts merge and retro. The approved text's rule
  // merger-at-attested (R13): the last step of a task that merges by itself starts the merger and the retro once each
  // step that attests the task has a current pass at its head, and the merge waits for the finish (`canMerge`). Without
  // the rule, and for a task that merges with another, the move waits for the finish.
  pure def mergerStarts(w, t) = rule(w, "last-at-head", lastAtHead(w, t)) and
    rule(w, "all-attesters", attestedAt(w, t, w.head.get(t)))
  pure def canLastDone(w, t) = w.phase.get(t) == Last and w.waitOn.get(t) == Set() and
    rule(w, "default-child-boundary", boundaryClear(w, t, nGroups(w, t) + 1)) and
    (if (v40Rule(w, "merger-at-attested") and rule(w, "separate-merge", mergesItself(w, t))) mergerStarts(w, t)
    else finishChecks(w, t))
  // R13 and the Design, "The retro and the merge": the agent of the task's last implementation step does the retro, in
  // its session: its actual current agent, after a fresh agent replaced a lost session or a substitute. Where the
  // task has no implementation step, the owner of the task does it. With retro-agent dropped, the step's assigned agent.
  pure def retroBy(w: WorkflowState, t: int): int = {
    val last = lastOf(w, t)
    if (last == -1) authority(w, t) else if (rule(w, "retro-agent", false)) assigned(w, last) else agent(w, last)
  }
  action lastDone(t) = all {
    canLastDone(state, t),
    {
      val w = consumeBoundary(state, t, nGroups(state, t) + 1)
      val merging = rule(w, "separate-merge", mergesItself(w, t))
      // Finding 2 (README.md, "Findings") and the approved text's rule v2-retro-once (R13): a task's retro starts once,
      // so a later pass of its last step, after GitHub refused its merge, starts the merger alone. The retro runs
      // beside the merge and holds neither the merge nor the close (`retroRunning`, `endRetro`).
      val retro = merging and not(rule(w, "merge-retro", false)) and
        (not(v40(w)) or rule(w, "v2-retro-once", w.retros.get(t) == priorRetros(w, t)))
      val updated = w.with("phase", w.phase.set(t, if (merging) Merging else Done))
        .with("retros", if (retro) w.retros.setBy(t, n => n + 1) else w.retros)
        .with("retroAgent", if (retro) w.retroAgent.set(t, retroBy(w, t)) else w.retroAgent)
        .with("retroRunning", if (retro) w.retroRunning.union(Set(t)) else w.retroRunning)
      recordStep(updated, "lastDone", arg(t))
    }
  }

  // R7, R12, R13: merge the checked branch, after its prerequisites are Done.
  pure def canMerge(w, t) = w.phase.get(t) == Merging and w.waitOn.get(t) == Set() and
    rule(w, "merge-needs", w.info.mergeNeeds.get(t).intersect(w.present)
      .forall(j => phaseAt(w, j, inputRun(w, t, j)) == Done)) and
      finishChecks(w, t) and
    rule(w, "default-child-boundary", boundaryClear(w, t, nGroups(w, t) + 1))
  // The issue whose merge a task's merge is: its child issue for a sub-owner task, else its source issue.
  pure def mergeIssue(w: WorkflowState, t: int): int = if (isSub(w, t)) childIssue(w.graph.input, t) else w.graph.issueOf.get(t)
  pure def localHeadAt(w: WorkflowState, t: int, r: int): Head =
    if (r == w.graph.runs.get(t)) w.head.get(t) else pastRun(w, t, r).head
  pure def mergeRecord(w: WorkflowState, t: int): MergeRecord = {
    val h = w.head.get(t)
    val added = h.exclude(w.mainSet)
    val refs = expandBindings(w, mergeBindings(w.graph.needs.get(t), w.graph.parts.get(t)))
      .put(t, w.graph.runs.get(t))
    val readUnits = refs.keys().filter(j => repository(w, j) == repository(w, t) and
      localHeadAt(w, j, resolvedRun(w, j, refs.get(j))).subseteq(h))
      .map(j => (j, resolvedRun(w, j, refs.get(j))))
    val writtenUnits = h.map(c => (task(w, commitStep(w, c)), w.graph.commitRuns.get(c)))
    val units = readUnits.union(writtenUnits)
    val retained = w.graph.history.filter(r => r.phase == Done and units.exists(u => u._1 == r.task) and
      r.head.subseteq(h) and repository(w, r.task) == repository(w, t)).map(r => (r.task, r.runId))
    val sources = Set(mergeIssue(w, t), w.graph.origins.get(t)._1)
      .union(readUnits.map(u => mergeIssue(w, u._1)))
      .union(added.filter(c => roleOf(w, commitStep(w, c)) == Impl).map(c => mergeIssue(w, task(w, commitStep(w, c)))))
    val subjects = sources.map(i => ancestry(w.graph, i)).flatten()
    { task: t, runId: w.graph.runs.get(t), head: h, added: added, units: units.union(retained), subjects: subjects,
      requiring: subjects.filter(i => w.graph.issues.get(i).production) }
  }
  pure def deliveredBy(d: Defect, e: MergeRecord): bool =
    Set("next", "run").contains(d.state) and e.subjects.contains(d.issue) and
      d.work.keys().exists(t => e.units.contains((t, d.work.get(t))))
  pure def looksFor(w: WorkflowState, i: int): Set[int] = w.graph.merged.filter(e => e.requiring.contains(i))
    .map(e => e.task).intersect(w.graph.production)
  pure def lookIssues(w: WorkflowState, t: int): Set[int] =
    w.graph.merged.filter(e => e.task == t).map(e => e.requiring).flatten()
  // R13: after a merge, Legion opens the production check of the project, where the issue has one; no task waits for
  // it. The merger's step stays open until it ends (`endMerger`). With production-look dropped, no look opens.
  action doMerge(t) = all {
    canMerge(state, t),
    {
      val event = mergeRecord(state, t)
      val looks = if (event.requiring != Set() and not(rule(state, "production-look", false))) Set(t) else Set()
      val delivered = state.defects.filter(d => openRequest(d) and deliveredBy(d, event))
      val credits = delivered.filter(d => d.by == "person").fold(state.graph.personMayClose,
        (m, d) => m.setBy(d.issue, n => n - 1))
      val merged = state.with("phase", state.phase.set(t, Done)).with("merges", state.merges.setBy(t, n => n + 1))
        .with("mainSet", state.mainSet.union(state.head.get(t))).with("mergers", state.mergers.union(Set(t)))
        .with("graph", state.graph.with("production", state.graph.production.union(looks)).with("personMayClose", credits)
          .with("merged", state.graph.merged.union(Set(event))))
      recordStep(merged.with("defects", state.defects.map(d => if (delivered.contains(d))
        d.with("state", "delivered") else d)), "merge", arg(t))
    }
  }
  action merge(t) = all { othersMayAct(state), doMerge(t) }

  // R13: a refusal by GitHub is not a defect reported by the retro.
  pure def canRefuseMerge(w, t) = w.phase.get(t) == Merging and w.left.mergeRefusals.get(t) > 0
  // R13, R23 and the Design: the merger returns the task for a cause that stays. Where it returns the task, its report
  // carries each defect that a role reported of the task and that waits: the returned work takes it, and it never also
  // starts the next change (`returned`). With defect-exclusive dropped, the defect still waits.
  pure def refuseOutcome(w: WorkflowState, t: int): Outcome = {
    val dest = implPos(w, firstOf(w, t))
    val x = w.with("left", w.left.with("mergeRefusals", w.left.mergeRefusals.setBy(t, n => n - 1)))
    val lands = (v40Rule(w, "return-waits-fix") and w.fix.get(t).st != "none") or resetCounts(x, t, dest)
    val carried = waitingDefects(w).filter(d => d.kind == "role" and d.task == t)
    val y = if (not(lands) or rule(w, "defect-exclusive", false)) x
      else x.with("defects", w.defects.map(d => if (carried.contains(d)) d.with("state", "returned").with("at", t) else d))
    { next: resetTarget(y, t, dest), returned: if (resetCounts(x, t, dest)) Set(t) else Set(), rounds: Set() }
  }
  action doRefuseMerge(t) = all {
    canRefuseMerge(state, t),
    recordStep(countReturns(refuseOutcome(state, t)), "refuseMerge", arg(t))
  }
  action refuseMerge(t) = all { othersMayAct(state), doRefuseMerge(t) }

  // R10: the sub-owner reports the union of the parts' work.
  pure def canSubReport(w, t) = actionOn(w, "action-subReport") and isSub(w, t) and w.phase.get(t) == Run and
    rule(w, "parts-done", w.info.parts.get(t).intersect(w.present).forall(u =>
      phaseAt(w, u, partRun(w, t, u)) == Done)) and
    rule(w, "default-child-boundary", boundaryClear(w, t, nGroups(w, t))) and
    rule(w, "subworkflow-selected", not(w.graph.unplanned.contains(childIssue(w.graph.input, t))))
  action doSubReport(t) = all {
    canSubReport(state, t),
    {
      val w = consumeBoundary(state, t, nGroups(state, t))
      val parts = w.info.parts.get(t).intersect(w.present).mapBy(u => partRun(w, t, u))
      val refs = expandBindings(w, mergeBindings(w.graph.needs.get(t), parts))
      val h = readBindings(w, refs).union(readHead(w, t))
      val received = receiveHead(w, t, h)
      val subject = received.with("phase", w.phase.set(t, Last))
        .with("repairing", w.repairing.exclude(Set(t)))
        .with("graph", received.graph.with("parts", w.graph.parts.set(t, parts)))
      recordStep(subject, "subReport", arg(t))
    }
  }
  action subReport(t) = all { othersMayAct(state), doSubReport(t) }

  // R7, R7a: one environment result for each CI check at each head, except for the no-commit fix retry. `c` is the
  // check; a task's own check has the task's id. While a fix of the task runs or waits, Legion gives its agent each
  // failure at the head of the task at once (the fix gets the check, and the check has its fix at this head): with
  // fix-delivers dropped, a later failure is left to no fix.
  pure def canCiReport(w, c, res) = w.info.ciTask.keys().contains(c) and started(w, ciTaskOf(w, c)) and
    w.ci.get(c) == "none" and (res == "pass" or (res == "fail" and w.left.ciFails.get(ciTaskOf(w, c)) > 0))
  action doCiReport(c, res) = all {
    canCiReport(state, c, res),
    {
      val w = state
      val t = ciTaskOf(w, c)
      val delivers = res == "fail" and openFix(w, t) and not(w.fixedAt.contains(c)) and not(rule(w, "fix-delivers", false))
      val updated = w.with("ci", w.ci.set(c, res))
        .with("left", if (res == "fail") w.left.with("ciFails", w.left.ciFails.setBy(t, n => n - 1)) else w.left)
        .with("fix", if (delivers) w.fix.setBy(t, f => f.with("checks", f.checks.union(Set(c)))) else w.fix)
        .with("fixedAt", if (delivers) w.fixedAt.union(Set(c)) else w.fixedAt)
      recordStep(updated, "ciReport", arg(c).with("res", res))
    }
  }
  action ciReport(c, res) = all { othersMayAct(state), doCiReport(c, res) }

  pure def pendingStep(w, s) = Set(Ready, Active).contains(w.sst.get(s))
  pure def fixEligible(w, t) = {
    val first = firstOf(w, t)
    if (first == -1) false else
      w.probe.get(t) == Set() and Set(Run, Last).contains(w.phase.get(t)) and
        (w.phase.get(t) == Last or stepsOf(w, t).exists(s => position(w, s) > position(w, first) and pendingStep(w, s)) or
          (w.pos.get(t) == nGroups(w, t) - 1 and reportedGroup(w, t) and failedIn(w, t) == Set())) and
        not(w.info.implOf.get(t).exists(s => pendingStep(w, s)))
  }
  // R7a: the failing checks of task t that may get a fix at this head: at most one fix for each check at each head.
  pure def fixable(w: WorkflowState, t: int): Set[int] = checksOf(w, t).filter(c =>
    ciFailing(w.ci.get(c)) and rule(w, "fix-once", not(w.fixedAt.contains(c))))
  // R6, R7a: reserve these failing checks at this head and tell the implementation agent.
  pure def canStartFix(w, t) = {
    val first = firstOf(w, t)
    if (first == -1) false else fixable(w, t) != Set() and
      w.fix.get(t).st == "none" and writesInRun(w, first) < MAX_RUNS and
      rule(w, "fix-eligible", fixEligible(w, t))
  }
  action startFix(t) = all {
    canStartFix(state, t),
    {
      val w = state
      val at = w.head.get(t)
      val checks = fixable(w, t)
      recordStep(w.with("fix", w.fix.set(t, noFix.with("st", "wait").with("from", at).with("checks", checks)))
        .with("fixedAt", w.fixedAt.union(checks))
        .with("notices", w.notices.union(Set((t, "told")))), "startFix", arg(t))
    }
  }

  // R6, R7a: a waiting fix uses the session of the first implementation step.
  pure def canRunFix(w, t) = w.fix.get(t).st == "wait" and
    rule(w, "agent-free", freeExcept(w, agent(w, firstOf(w, t)), Set()))
  action runFix(t) = all {
    canRunFix(state, t),
    recordStep(state.with("fix", state.fix.setBy(t, f => f.with("st", "run"))), "runFix", arg(t))
  }

  // R7a: the end of a fix, with its commit where it pushed one.
  pure def fixEnded(w: WorkflowState, t: int, pushes: bool): WorkflowState = {
    val first = firstOf(w, t)
    val written = addIf(pushes, nextCommit(w, first))
    w.with("fix", w.fix.setBy(t, f => f.with("st", "ended").with("pushed", pushes)))
      .with("graph", w.graph.with("authors", written.fold(w.graph.authors, (m, c) => m.put(c, agent(w, first))))
        .with("commitRuns", written.fold(w.graph.commitRuns, (m, c) => m.put(c, w.graph.runs.get(t)))))
      .with("head", w.head.setBy(t, h => h.union(written)))
      .with("writes", if (pushes) w.writes.setBy(first, n => n + 1) else w.writes)
  }
  // R7a: a fix may write or ask CI to run its checks once more with no write.
  pure def canEndFix(w, t, pushes) = w.fix.get(t).st == "run" and
    (not(pushes) or writesInRun(w, firstOf(w, t)) < MAX_RUNS)
  action doEndFix(t, pushes) = all {
    canEndFix(state, t, pushes),
    {
      val w = state
      val ended = fixEnded(w, t, pushes)
      val f = w.fix.get(t)
      recordStep(ended.with("ci", if (pushes) w.ci else f.checks.fold(w.ci, (m, c) => m.set(c, "none"))),
        "endFix", arg(t).with("push", pushes))
    }
  }
  action endFix(t, pushes) = all { othersMayAct(state), doEndFix(t, pushes) }
  // R7, R7a: the fix itself reports that it failed, as a failed step does: with or without a commit, naming an
  // earlier step of the task (`ret`) or none. It counts against the failed reports of its step (`k`).
  pure def canFailFix(w, t, pushes, ret) = {
    val first = firstOf(w, t)
    w.fix.get(t).st == "run" and w.nfail.get(first) < w.info.bounds.k and
      (not(pushes) or writesInRun(w, first) < MAX_RUNS) and
      (ret == -1 or (ret < position(w, first) and w.info.positionsOf.get(t).contains(ret)))
  }
  action doFailFix(t, pushes, ret) = all {
    canFailFix(state, t, pushes, ret),
    {
      val w = state
      val first = firstOf(w, t)
      val ended = fixEnded(w, t, pushes)
      recordStep(ended.with("fix", ended.fix.setBy(t, f => f.with("failed", true).with("ret", ret)))
        .with("nfail", w.nfail.setBy(first, n => n + 1)), "failFix", arg(t).with("push", pushes).with("ret", ret))
    }
  }
  action failFix(t, pushes, ret) = all { othersMayAct(state), doFailFix(t, pushes, ret) }

  // R7a: drain active steps, then apply the first applicable return rule. A return that waits for the fix (the rule
  // return-waits-fix, `held`) is one of the first way's returns, and each act of the first or the second way is a
  // return of the task (the rule return-shares-rework, `rework`). The first way includes the fix's own failure
  // (`fixFailed`): the task returns to the earliest step that the failed reports name, or to the earlier of that step
  // and the step after the fix where the fix made new commits; a failure that names no step stops the task (R7).
  pure def canAfterFix(w, t) = w.fix.get(t).st == "ended" and
    rule(w, "fix-drained", not(activeSteps(w).exists(s => task(w, s) == t)))
  pure def afterFixOutcome(w: WorkflowState, t: int): Outcome = {
    val f = w.fix.get(t)
    val first = firstOf(w, t)
    val after = implPos(w, first) + 1
    val failedFix = fixFailed(w, f)
    val failures = failedIn(w, t).filter(s => not(w.rep.get(s).toFix))
    val locals = failures.map(s => localReturn(w, s))
    val dest = earliest(locals.union(addIf(f.pushed or f.gotRep, after)).union(Set(f.held))
      .union(addIf(failedFix, f.ret)))
    val cannotReturn = failures.exists(s => localReturn(w, s) < 0 and w.rep.get(s).failed == Set()) or fixStops(w, f)
    val fixRead = f.from.union(addIf(f.pushed, commitAt(w, first, w.writes.get(first))))
    val resumed = w.with("fix", w.fix.set(t, noFix))
      .with("repairing", if (first == lastOf(w, t)) w.repairing.exclude(Set(t)) else w.repairing)
    val cleared = if (f.pushed or f.gotRep) resumed
      .with("rep", resumed.rep.set(first, noRep.with("ok", true).with("rd", fixRead))) else resumed
    val fixReturn = if (dest >= 0) rework(enter(cleared, t, dest), t, dest) else cleared
    val ownFailed = failures.exists(s => w.rep.get(s).failed.contains(t))
    val stops = cannotReturn and reportedGroup(w, t)
    // External failures or incomplete groups still reach their report barrier.
    val drains = not(stops) and (externalFailures(w, t) != Set() or
      ((failures != Set() or failedFix) and not(reportedGroup(w, t))))
    val updated = if (stops) stopOne(cleared, t, "no-return")
      else if (drains) cleared.with("fix", w.fix.set(t, f.with("st", "drain")))
      else if (ownFailed) tellFailure(fixReturn.with("repairing", fixReturn.repairing.union(Set(t))), t)
      else fixReturn
    val returns = not(stops) and not(drains) and dest >= 0
    {
      next: updated, returned: if (returns) Set(t) else Set(),
      rounds: if (returns and (f.reviews != Set() or requestsChanges(w, failedIn(w, t), t))) Set(t) else Set()
    }
  }
  action afterFix(t) = all {
    canAfterFix(state, t),
    recordStep(countReturns(afterFixOutcome(state, t)), "afterFix", arg(t))
  }

  // R7a: when no fix can start for a failing check, tell the owner once for each check at each head.
  pure def noticeable(w: WorkflowState, t: int): Set[int] = checksOf(w, t).filter(c =>
    ciFailing(w.ci.get(c)) and rule(w, "ci-notice-once", w.ci.get(c) != "fail-noticed"))
  pure def canCiNotice(w, t) = started(w, t) and noticeable(w, t) != Set() and
    not(openFix(w, t)) and not(canStartFix(w, t))
  action ciNotice(t) = all {
    canCiNotice(state, t),
    {
      val w = state
      val told = w.with("notices", w.notices.union(Set((t, "told"))))
        .with("ci", noticeable(w, t).fold(w.ci, (m, c) => m.set(c, "fail-noticed")))
      // Finding 6 (README.md, "Findings") and the approved text's rule v2-ci-stop (R7a): before the retro and the merge
      // (`atMerge`), where no fix can start because the task has no implementation step, no step can make the CI pass
      // it waits for, so Legion stops the task and tells its owner. During the retro and the merge the merger decides
      // (R13): GitHub's refusal and the merger's return (`refuseMerge`), and the owner's acts (`rerunCi`).
      val stops = v40Rule(w, "v2-ci-stop") and firstOf(w, t) == -1 and not(atMerge(w, t))
      recordStep(if (stops) stopOne(told, t, "no-return") else told, "ciNotice", arg(t))
    }
  }
  // Whether task t is at its merge: in Merging, or in a replay of a stale pass that the task's merge waits for.
  pure def atMerge(w, t) = w.phase.get(t) == Merging or
    (w.probe.get(t) != Set() and w.probeBack.get(t).phase == Merging)

  // R7a, R2, the decision of the root's architect (dispatch://INFRA-6542/comment/6c23f196-ba13-4712-8dfa-e57b02328147):
  // in the approved text, after R7a's notice of a failed check that no fix takes (`fail-noticed`), the told owner of
  // the task acts, as a fair agent: it runs that job again at the same head, or it returns the task to the last
  // implementation step it has reached. DROP = "action-owner-ci" takes both acts out. v37 keeps finding 6's wait.
  pure def ownerMayAct(w, t) = v40(w) and actionOn(w, "action-owner-ci") and started(w, t) and
    checksOf(w, t).exists(c => w.ci.get(c) == "fail-noticed") and w.fix.get(t).st == "none"
  // A new run of the check's job at the same head: a new CI result there, which counts against the CI failures of the
  // run's bounds as every CI result does. `c` is the check.
  pure def canRerunCi(w, c, res) = w.info.ciTask.keys().contains(c) and ownerMayAct(w, ciTaskOf(w, c)) and
    w.ci.get(c) == "fail-noticed" and (res == "pass" or (res == "fail" and w.left.ciFails.get(ciTaskOf(w, c)) > 0))
  action doRerunCi(c, res) = all {
    canRerunCi(state, c, res),
    {
      val w = state
      val t = ciTaskOf(w, c)
      val updated = w.with("ci", w.ci.set(c, res))
        .with("left", if (res == "fail") w.left.with("ciFails", w.left.ciFails.setBy(t, n => n - 1)) else w.left)
      recordStep(updated, "rerunCi", arg(c).with("res", res))
    }
  }
  action rerunCi(c, res) = all { othersMayAct(state), doRerunCi(c, res) }
  // A return goes back, not forward: the last implementation step at or before the task's current position, as R24
  // returns a task for a failure of its own step. Until the task has reached an implementation step, this act is not
  // offered; the owner's new run of the job stays offered. The return counts once and shares any rework under way
  // (R7, R24). The owner has acted on each told failure (`fail-returned`), until the task's head changes.
  pure def ownerReturn(w, t) = w.info.implOf.get(t).map(s => position(w, s))
    .filter(g => g <= w.pos.get(t)).fold(-1, (a, g) => maxInt(a, g))
  pure def canReturnByOwner(w, t) = ownerMayAct(w, t) and ownerReturn(w, t) != -1
  pure def ownerReturnOutcome(w: WorkflowState, t: int): Outcome = {
    val acted = w.with("ci", checksOf(w, t).filter(c => w.ci.get(c) == "fail-noticed")
      .fold(w.ci, (m, c) => m.set(c, "fail-returned")))
    if (w.repairing.contains(t)) { next: acted, returned: Set(), rounds: Set() }
    else {
      next: resetTarget(acted, t, ownerReturn(w, t)),
      returned: if (resetCounts(acted, t, ownerReturn(w, t))) Set(t) else Set(), rounds: Set()
    }
  }
  action doReturnByOwner(t) = all {
    canReturnByOwner(state, t),
    recordStep(countReturns(ownerReturnOutcome(state, t)), "returnByOwner", arg(t))
  }
  action returnByOwner(t) = all { othersMayAct(state), doReturnByOwner(t) }

  // R16: stop a task and end its unfinished descendants' work without changing sessions.
  pure def canStop(w, t) = w.left.stops > 0 and w.present.contains(t) and
    w.phase.get(t) != Stopped and rule(w, "preserve-done", w.phase.get(t) != Done)
  pure def stopTree(w: WorkflowState, t: int): WorkflowState = w.info.subtree.get(t).intersect(w.present)
    .filter(u => u == t or w.phase.get(u) != Done).fold(w, (x, u) => stopOne(x, u, "stopped"))
  action doStop(t) = all {
    canStop(state, t),
    recordStep(stopTree(state, t).with("left", state.left.with("stops", state.left.stops - 1)), "stop", arg(t))
  }
  action stop(t) = all { othersMayAct(state), doStop(t) }
  // R30, v-workflow-handover: a management command that Legion delivers late acts only for the current managing
  // authority of its task at the current management fence. A stale one names the holder and changes nothing else,
  // also where an earlier manager holds the work again (the fence moved on). With management-fence dropped, it acts.
  pure def commandAllowed(w: WorkflowState, c: Command): bool = rule(w, "management-fence",
    c.fence == w.graph.fence.get(w.graph.bindings.get(c.task)) and c.actor == authority(w, c.task))
  pure def commandStops(w: WorkflowState, c: Command): bool = c.kind == "stop" and w.present.contains(c.task) and
    w.phase.get(c.task) != Stopped and w.phase.get(c.task) != Done
  action command(c: Command): bool = all {
    state.graph.commands.contains(c),
    {
      val w = state
      val pending = w.with("graph", w.graph.with("commands", w.graph.commands.exclude(Set(c))))
      val reason = if (not(commandAllowed(w, c))) "stale-management" else "not-stoppable"
      val updated = if (commandAllowed(w, c) and commandStops(w, c)) stopTree(pending, c.task)
        else if (rule(w, "refusal-answers", false)) pending
        else pending.with("graph", answer(pending.graph, commandAnswer(c), authority(w, c.task), reason))
      applyStep(updated, "command", arg(c.task).with("ret", c.actor).with("targets", Set(c.fence)).with("res", c.kind))
    }
  }

  // The Design's existing owner act, with the told owner fair as in R7a: a later valid R16 version supplies original
  // independent repair work and withdraws its role-defect reports. afterNotice reserves that input for its cause;
  // it cannot be spent early as an unsolicited/invalid proposal, or interrupted instead of delivering the repair.
  // Optional versions (afterNotice empty) retain their ordinary delivery and refusal behavior.
  pure def ownerRepairReady(w: WorkflowState): bool = {
    val p = w.versions[1]
    if (p.afterNotice == Set()) true else {
      val added = taskIds(p.plan).exclude(taskIds(w.versions[0].plan)).intersect(p.present.exclude(w.present))
      val original = added.exclude(allNextWork(w.slots, w.graph.input))
      val noticed = p.afterNotice == p.takes.keys() and p.afterNotice.forall(id =>
        if (not(p.takes.keys().contains(id))) false else {
          val repair = p.takes.get(id)
          original.contains(repair) and w.defects.exists(d =>
            d.id == id and d.kind == "role" and d.state == "waiting" and
            w.notices.contains((d.task, "told")) and authority(w, d.task) == p.owner and
            w.graph.issueOf.keys().contains(repair) and mergeIssue(w, repair) == d.issue)
        })
      if (not(v40(w) and actionOn(w, "action-owner-defect") and noticed)) false else versionRefusals(w) == Set()
    }
  }
  // R14/R16: proposals edit the actual accepted plan and its presence, using one extra reserved slot. Candidates
  // must retain the parent of every retained descendant, including dormant R10 parts. A surviving task's dangling
  // needs or attests is refused at delivery, not silently trimmed. Text-only versions have no representation here.
  pure def canProposeVersion(w: WorkflowState): bool = {
    if (not(v40(w)) or w.left.versions == 0 or w.versions.length() <= 1) false
    else {
      val p = w.versions[1]
      val ts = taskIds(p.plan)
      (w.present.exists(t => w.phase.get(t) != Wait) or w.graph.unplanned != Set() or w.defects.exists(openRequest)) and
        versionShape(w.slots, p.plan) and ownerRepairReady(w) and
        p.present.subseteq(ts) and initialTasks(p.plan).subseteq(p.present) and
        w.present.intersect(ts).subseteq(p.present) and ts.exclude(taskIds(w.versions[0].plan)).subseteq(p.present) and
        p.present.filter(t => w.graph.unplanned.contains(w.graph.issueOf.get(t)))
          .forall(t => authority(w, t) == p.owner)
    }
  }
  // A task's definition includes its steps, not only its task record. Compare both step membership and the
  // complete StepDef values so a newly reserved step, a removed step or a changed definition is authorized as
  // a change of that step's task. The same semantic diff observes actual accepted transitions in the monitors.
  pure def changedTasks(before: Plan, after: Plan): Set[int] = taskIds(before).filter(t => {
    if (not(taskIds(after).contains(t))) true
    else if (before.tasks.get(t) != after.tasks.get(t)) true
    else {
      val oldSteps = taskSteps(before, t)
      val newSteps = taskSteps(after, t)
      if (oldSteps != newSteps) true else oldSteps.exists(s => before.steps.get(s) != after.steps.get(s))
    }
  })
  pure def referencesPresent(p: Plan): bool = taskIds(p).forall(t => {
    val d = p.tasks.get(t)
    d.needs.subseteq(taskIds(p)) and (not(d.hasAttests) or d.attests.subseteq(taskIds(p))) and
      (if (d.parent == -1) true else if (not(taskIds(p).contains(d.parent))) false else p.tasks.get(d.parent).sub)
  })
  pure def parentsPresent(p: Plan, present: Set[int]): bool =
    present.forall(t => p.tasks.get(t).parent == -1 or present.contains(p.tasks.get(t).parent))
  pure def transferred(w: WorkflowState, p: Proposal): Set[int] =
    w.present.filter(t => w.graph.bindings.get(t) != w.graph.issueOf.get(t) or
      (if (not(p.dispositions.keys().contains(t))) false else validTransfer(w, t, p.dispositions.get(t))))
  pure def runtimePlan(w: WorkflowState, present: Set[int]): Plan = {
    val active = restrict(w.slots, present.exclude(taskIds(w.graph.definition)))
    w.graph.definition.with("tasks", overlay(w.graph.definition.tasks, active.tasks))
      .with("steps", overlay(w.graph.definition.steps, active.steps))
  }
  pure def executionPlan(w: WorkflowState, p: Proposal): Plan = {
    val retained = restrict(runtimePlan(w, w.present), transferred(w, p))
    p.plan.with("tasks", overlay(retained.tasks, p.plan.tasks)).with("steps", overlay(retained.steps, p.plan.steps))
  }
  // The child-boundary waits that a version keeps: each wait it does not replace (`releases`). With
  // legacy-explicit-replace dropped, every accepted version drops each legacy wait, named or not.
  pure def keptHolds(w: WorkflowState, p: Proposal): Set[Boundary] =
    if (rule(w, "legacy-explicit-replace", false)) w.graph.holds.exclude(w.graph.input.legacy)
    else w.graph.holds.exclude(p.releases)
  pure def versionRefusals(w: WorkflowState): Set[str] = {
    val before = w.versions[0].plan
    val proposal = w.versions[1]
    val after = proposal.plan
    val changed = changedTasks(before, after).union(
      w.versions[0].refs.exclude(proposal.refs).union(proposal.refs.exclude(w.versions[0].refs)).map(r => r.from))
      .union(w.present.exclude(proposal.present))
    val additions = taskIds(after).exclude(taskIds(before)).union(proposal.present.exclude(w.present))
    val editable = changed.forall(t => Set(Wait, Stopped).contains(w.phase.get(t)))
    val owned = changed.forall(t => authority(w, t) == proposal.owner) and
      additions.forall(t => authority(w, t) == proposal.owner)
    // R30: a version is the plan of the authority at the fence at which its owner wrote it.
    val fenced = changed.union(additions).forall(t => w.graph.fence.get(w.graph.bindings.get(t)) == proposal.fence)
    val beforeView = composedPlan(runtimePlan(w, w.present), w.graph.input.with("refs", w.graph.acceptedRefs))
    val afterView = composedPlan(executionPlan(w, proposal), w.graph.input.with("refs", proposal.refs))
    val doneTarget = stepIds(afterView).exists(s => {
      val previous = if (stepIds(beforeView).contains(s)) targets(beforeView, s) else Set()
      targets(afterView, s).exclude(previous).exists(t => w.phase.get(t) == Done)
    })
    val cycleFault = rule(w, "version-wait-cycle", false) or
      (taskIds(after).exclude(taskIds(before)) != Set() and rule(w, "version-add-wait-cycle", false))
    val removed = w.present.exclude(proposal.present)
    val disposed = removed.forall(t =>
      if (not(proposal.dispositions.keys().contains(t))) rule(w, "disposition-required", false)
      else {
        val d = proposal.dispositions.get(t)
        if (d.kind == "cancel") rule(w, "disposition-retention",
          d.reason != "" and d.repository == repository(w, t) and
            (not(unmergedImplementation(w, t)) or retainedCancellation(w, t, d)))
        else rule(w, "disposition-transfer", validTransfer(w, t, d))
      })
    val executable = executionPlan(w, proposal)
    val selected = proposal.present.union(transferred(w, proposal))
    // R31: an explicit canonical selection replaces only the compatibility waits that it names. Its declared
    // dependencies may be empty; complete reference and event-wait validation still applies below.
    val released = proposal.releases.forall(b =>
      w.graph.holds.contains(b) and w.graph.input.legacy.contains(b) and selected.contains(b.task) and
        taskIds(afterView).contains(b.task) and w.graph.issues.keys().contains(b.child) and
        (not(rule(w, "legacy-part-specific", false)) or
          afterView.tasks.get(b.task).needs.contains(w.graph.issues.get(b.child).view)))
    // Design, "When an issue is done": the owner withdraws a waiting defect where a task that this version selects
    // takes it. A person's request ends only by that person's close.
    val withdrawn = proposal.takes.keys().forall(i => w.defects.exists(d => d.id == i and d.state == "waiting" and
      not(d.kind == "request" and d.by == "person")) and proposal.present.exclude(w.present).contains(proposal.takes.get(i)))
    planRefusals(executable, w.graph.input.with("refs", proposal.refs), w.info.text, selected)
      .exclude(if (cycleFault) Set("wait-cycle") else Set())
      .union(if (rule(w, "declaration-admission", false)) Set() else declarationRefusals(executable, w.graph.input))
      .union(compositionRefusals(executable, w.graph.input.with("refs", proposal.refs), selected, w.info.drop,
        keptHolds(w, proposal)).map(r => r.reason))
      .union(addIf(not(disposed), "version-disposition"))
      .union(addIf(not(rule(w, "version-task-editable", editable)), "version-task"))
      .union(addIf(not(rule(w, "version-task-owner", owned)), "version-owner"))
      .union(addIf(not(rule(w, "management-fence", fenced)), "version-stale"))
      .union(addIf(not(rule(w, "version-references", referencesPresent(executable) and parentsPresent(executable, selected))),
        "version-reference"))
      .union(addIf(not(rule(w, "attests-not-done", not(doneTarget))), "attests-done"))
      .union(addIf(w.info.composition.experiment == 1 and (changed != Set() or additions != Set()), "experiment-plan"))
      .union(addIf(not(released), "version-release")).union(addIf(not(withdrawn), "version-withdrawal"))
  }
  // The restart effect shared by the unchanged-plan restart and an accepted edit of a stopped task. It does not
  // spend a second version or change an agent's session.
  pure def restartTasks(w: WorkflowState, roots: Set[int]): WorkflowState = {
    val affected = roots.map(t => w.info.subtree.get(t).intersect(w.present)
      .filter(u => u == t or w.phase.get(u) == Stopped)).flatten()
    val steps = affected.map(u => stepsOf(w, u)).flatten()
    w.with("phase", affected.fold(w.phase, (m, u) => m.set(u, Wait)))
      .with("pos", affected.fold(w.pos, (m, u) => m.set(u, -1)))
      .with("offers", affected.fold(w.offers, (m, u) => m.set(u, Set())))
      .with("passes", w.passes.filter(v => not(steps.contains(v.step)) or
        v.stepRun != w.graph.runs.get(task(w, v.step)) or phaseAt(w, v.target, v.runId) == Done))
      .with("restarted", w.restarted.union(affected))
      .with("graph", w.graph.with("needs", affected.fold(w.graph.needs, (m, t) => m.set(t, Map())))
        .with("parts", affected.fold(w.graph.parts, (m, t) => m.set(t, Map())))
        .with("holdsRead", w.graph.holdsRead.keys().filter(b => not(affected.contains(b.task)))
          .mapBy(b => w.graph.holdsRead.get(b))))
  }
  action doProposeVersion = all {
    canProposeVersion(state),
    {
      val w = state
      val proposal = w.versions[1]
      nondet refused = Set(versionRefusals(w) != Set()).oneOf()
      val accepted = if (refused) w.versions[0] else proposal
      val delivered = w.with("versions", [accepted].concat(w.versions.tail().tail()))
        .with("left", w.left.with("versions", w.left.versions - 1))
      // A refusal changes only delivery bookkeeping, its budget, its measure and the proposing owner's notice.
      // Do not normalize or capture runtime state on this path: no accepted task or running agent changed.
      if (refused) {
        val endpoints = compositionRefusals(proposal.plan, w.graph.input.with("refs", proposal.refs),
          proposal.present, w.info.drop, keptHolds(w, proposal))
        val told = delivered.with("notices", w.notices.union(Set((proposal.owner, "version-refused"))))
        val noted = if (endpoints == Set()) told else told.with("graph",
          told.graph.with("refusals", told.graph.refusals.union(endpoints)))
        // R29: an interrupted or refused registration activates none of its changes. With refusal-atomic dropped, a
        // refused version still records its dispositions.
        applyStep(if (not(rule(w, "refusal-atomic", false))) noted else noted.with("graph", noted.graph.with(
          "dispositions", proposal.dispositions.keys().fold(noted.graph.dispositions,
            (m, t) => m.put(t, proposal.dispositions.get(t))))), "proposeVersion", arg(proposal.owner))
      }
      else {
        val holds = keptHolds(w, proposal)
        val r: Setup = {
          name: "", plan: executionPlan(w, proposal), text: w.info.text, bounds: w.info.bounds,
          reduce: w.info.reduce, twins: w.info.twins, proposals: [],
          composition: w.graph.input.with("refs", proposal.refs).with("legacy", holds)
        }
        val stopped = changedTasks(w.versions[0].plan, proposal.plan)
          .union(w.versions[0].refs.exclude(proposal.refs).union(proposal.refs.exclude(w.versions[0].refs)).map(r => r.from))
          .intersect(proposal.present)
          .union(taskIds(proposal.plan).exclude(taskIds(w.versions[0].plan)))
          .filter(t => w.phase.get(t) == Stopped)
        val removed = w.present.exclude(proposal.present)
        val dispositions = proposal.dispositions.keys().intersect(removed).fold(w.graph.dispositions,
          (m, t) => m.put(t, proposal.dispositions.get(t)))
        val bindings = removed.intersect(dispositions.keys()).filter(t =>
          dispositions.get(t).kind == "transfer").fold(w.graph.bindings,
            (m, t) => m.set(t, dispositions.get(t).binding))
        val selected = proposal.present.union(transferred(w, proposal))
        val views = holdViews(w.graph.issues, holds)
        val acceptedFacts = keepNextWork(w.info, extendFacts(w.info, facts(r)))
          .with("badComposition", (proposal.refs != Set() or views != Set()) and
            (unresolved(r.plan, r.composition, selected) != Set() or
              blockedEvents(restrict(repositoryPlan(composedPlan(r.plan, r.composition), r.composition), selected),
                views, repositoryContext(composedPlan(r.plan, r.composition), r.composition)) != Set()))
        val applied = delivered.with("info", acceptedFacts)
          .with("present", proposal.present.union(transferred(w, proposal)))
          .with("defects", w.defects.map(d =>
            if (proposal.takes.keys().contains(d.id)) d.with("state", "taken").with("at", proposal.takes.get(d.id))
            else if (d.state == "next" and d.kind == "request" and
              removed.contains(nextTask(w, d.issue, d.at)) and not(rule(w, "request-requeue", false)))
              d.with("state", if (d.by == "person") "waiting" else "gone").with("at", -1).with("work", Map())
            else if (d.kind == "request" and d.state == "run") d.with("work",
              selected.filter(t => ancestry(w.graph, mergeIssue(w, t)).contains(d.issue)).mapBy(t => w.graph.runs.get(t)))
            else d))
          .with("graph", w.graph.with("dispositions", dispositions).with("bindings", bindings)
            .with("definition", r.plan).with("acceptedRefs", proposal.refs).with("holds", holds)
            .with("defaultIntegration", w.graph.defaultIntegration and
              changedTasks(w.versions[0].plan, proposal.plan) == Set() and
              taskIds(proposal.plan) == taskIds(w.versions[0].plan) and proposal.present == w.present)
            .with("unplanned", w.graph.unplanned.exclude(selected.map(t => w.graph.issueOf.get(t))
              .filter(i => w.graph.manager.get(i) == proposal.owner)))
            .with("commissioned", w.graph.commissioned.keys().mapBy(j => {
              val prev = w.graph.commissioned.get(j)
              selected.filter(t => r.plan.tasks.get(t).sub and w.graph.issueOf.get(t) == j).mapBy(t =>
                if (prev.keys().contains(t)) prev.get(t) else w.graph.runs.get(t))
            })))
          .with("versionChanged", w.versionChanged or (WITNESS_FLAGS and
            (changedTasks(w.versions[0].plan, proposal.plan) != Set() or
              taskIds(proposal.plan).exclude(taskIds(w.versions[0].plan)) != Set() or proposal.present != w.present or
              proposal.refs != w.graph.acceptedRefs)))
        recordStep(restartTasks(applied, stopped), "proposeVersion", arg(proposal.owner))
      }
    }
  }
  action proposeVersion = all { othersMayAct(state), doProposeVersion }
  pure def canInterruptVersion(w: WorkflowState): bool = if (not(canProposeVersion(w))) false else
    w.versions[1].afterNotice == Set() and (w.graph.acceptedRefs != Set() or w.versions[1].refs != Set())
  action interruptVersion = all {
    canInterruptVersion(state),
    {
      val w = state
      val delivered = w.with("versions", [w.versions[0]].concat(w.versions.tail().tail()))
        .with("left", w.left.with("versions", w.left.versions - 1))
        .with("notices", w.notices.union(Set((w.versions[1].owner, "version-interrupted"))))
      applyStep(delivered, "interruptVersion", arg(-1))
    }
  }

  // R16: a later plan version restarts a stopped task at its first group. DROP = "action-restart" turns the
  // restart off, the control of `restartable`.
  pure def canRestart(w, t) = actionOn(w, "action-restart") and w.left.versions > 0 and
    rule(w, "restart-stopped", w.phase.get(t) == Stopped)
  action doRestart(t) = all {
    canRestart(state, t),
    {
      val w = state
      val updated = restartTasks(w, Set(t)).with("left", w.left.with("versions", w.left.versions - 1))
      recordStep(updated, "restart", arg(t))
    }
  }
  action restart(t) = all { othersMayAct(state), doRestart(t) }

  // R22, R23: a merger or retro reports a defect without returning the task. The defect waits, with its identity, and
  // its owner is told.
  pure def canReportDefect(w, t) = not(issueClosed(w, mergeIssue(w, t))) and w.left.defects > 0 and
    rule(w, "defect-after-last", Set(Merging, Done).contains(w.phase.get(t)))
  action doReportDefect(t) = all {
    canReportDefect(state, t),
    recordStep(addDefects(state, "role", Set(t)).with("left", state.left.with("defects", state.left.defects - 1))
      .with("notices", state.notices.union(if (rule(state, "defect-notice", false)) Set() else Set((t, "told")))),
      "reportDefect", arg(t))
  }
  action reportDefect(t) = all { othersMayAct(state), doReportDefect(t) }
  // R13, R23 and the Design: the retro ends on its own; neither the merge nor the close waits for it. A finding of the
  // retro is a defect of the open issue (`finding`, which spends the run's defects); after the close it goes to the
  // project's controller and reopens nothing (R23: "A retro that ends after its issue closed sends its findings").
  // A retro end with no finding after the close is no move here: it changes only `retroRunning`, which neither `close`
  // nor `manualClose` reads, so `endRetro(t, false)` taken before the close reaches the same state. A request that
  // restarts the closed issue's work ends the retro with its run (`ordinaryRun`).
  pure def canEndRetro(w: WorkflowState, t: int, finding: bool): bool = w.retroRunning.contains(t) and
    (if (issueClosed(w, mergeIssue(w, t))) finding and w.left.defects > 0 else not(finding) or w.left.defects > 0)
  action endRetro(t, finding) = all {
    canEndRetro(state, t, finding),
    {
      val w = state
      val ended = w.with("retroRunning", w.retroRunning.exclude(Set(t)))
        .with("left", if (finding) w.left.with("defects", w.left.defects - 1) else w.left)
      val updated = if (not(finding)) ended
        else if (issueClosed(w, mergeIssue(w, t))) ended.with("notices", ended.notices.union(
          if (rule(w, "retro-findings-notice", false)) Set() else Set((-1, "retro-findings"))))
        else addDefects(ended, "role", Set(t)).with("notices",
          ended.notices.union(if (rule(w, "defect-notice", false)) Set() else Set((t, "told"))))
      applyStep(updated, "endRetro", arg(t).with("push", finding))
    }
  }

  // R16: retention is prepared by the assigned worker, before the atomic selection.
  pure def canArchive(w, t, tag) = w.graph.archivesLeft > 0 and w.present.contains(t) and
    w.graph.tagNames.contains(tag) and unmergedImplementation(w, t) and w.graph.archives.forall(a =>
      a.repository != repository(w, t) or a.tag != tag or a.head == w.head.get(t))
  action archive(t, tag, remote) = all {
    canArchive(state, t, tag),
    {
      val a: Archive = { repository: repository(state, t), tag: tag, head: state.head.get(t), pushed: remote }
      val archives = if (rule(state, "retention-immutable", false)) Set(a) else state.graph.archives.union(Set(a))
      recordStep(state.with("graph", state.graph.with("archives", archives)
        .with("archivesLeft", state.graph.archivesLeft - 1)), "archive", arg(t).with("ret", tag).with("push", remote))
    }
  }
  // R30: acknowledgement is from the current holder, at the current management fence, of a request at that fence.
  // An earlier holder's acknowledgement, or one for a later fence, authorizes no handover.
  pure def acked(w: WorkflowState, i: int, requester: int): bool = w.graph.acknowledged.exists(a =>
    a.issue == i and a.requester == requester and
      rule(w, "ack-current", a.fence == w.graph.fence.get(i) and a.holder == w.graph.manager.get(i)))
  pure def currentAck(w: WorkflowState, i: int, requester: int): Ack =
    { issue: i, requester: requester, fence: w.graph.fence.get(i), holder: w.graph.manager.get(i) }
  pure def canAcknowledge(w, i, requester) = w.graph.live.contains(i) and w.graph.manager.get(i) != -1 and
    w.graph.takeovers.exists(r => r.issue == i and r.requester == requester and r.fence == w.graph.fence.get(i)) and
    not(w.graph.acknowledged.contains(currentAck(w, i, requester)))
  action acknowledge(i, requester) = all {
    canAcknowledge(state, i, requester),
    recordStep(state.with("graph", state.graph.with("acknowledged",
      state.graph.acknowledged.union(Set(currentAck(state, i, requester))))), "acknowledge", arg(i).with("ret", requester))
  }
  pure def takeoverAllowed(w: WorkflowState, r: Takeover): bool =
    rule(w, "management-fence", r.fence == w.graph.fence.get(r.issue)) and
      rule(w, "handover-ack", not(w.graph.live.contains(r.issue)) or acked(w, r.issue, r.requester))
  // R29, R30: a requested parent must be accessible, inside the supported composition and acyclic. A selected
  // workflow retains its source definition and work records. Only its current containment changes.
  pure def reparentRefusal(w: WorkflowState, r: Takeover): str = {
    val g = w.graph
    if (r.parent == -1) ""
    else if (not(g.issues.keys().contains(r.parent)) or not(g.issues.get(r.parent).accessible) or
      (r.parent != 0 and not(included(g, r.parent)))) "parent-unsupported"
    else if (r.parent == r.issue or ancestry(g, r.parent).contains(r.issue)) "containment-cycle"
    else if (compositionRefusals(runtimePlan(w, w.present), g.input.with("refs", g.acceptedRefs), w.present, "",
      g.holds.union(if (r.parent == 0) defaultHolds(w, r.issue) else Set())) != Set()) "composition-invalid"
    else ""
  }
  // R31, Design: an ordinary child without an explicit binding is an input of the default integration task's next
  // unsatisfied boundary; an explicit owner plan gets no guessed wait.
  pure def nextBoundary(w, t) = if (w.phase.get(t) == Wait) 0 else
    if (w.phase.get(t) == Run) w.pos.get(t) + 1 else nGroups(w, t) + 1
  pure def defaultTasks(w: WorkflowState): Set[int] = w.info.defaultShape.intersect(w.present).filter(t =>
    w.info.parent.get(t) == -1 and w.phase.get(t) != Done and w.phase.get(t) != Stopped)
  pure def defaultHolds(w: WorkflowState, i: int): Set[Boundary] = if (w.present.size() != 1 or
    not(w.graph.defaultIntegration or rule(w, "explicit-child-scope", false))) Set() else defaultTasks(w).map(t =>
    { task: t, child: i, at: nextBoundary(w, t) })
  // Child issue i becomes included work of the root: filed, contained by it, and held at the default boundary.
  pure def includeChild(w: WorkflowState, i: int): WorkflowState = w.with("graph", w.graph
    .with("filed", w.graph.filed.union(Set(i))).with("containment", w.graph.containment.set(i, 0))
    .with("holds", w.graph.holds.union(defaultHolds(w, i))))
  // The reservation and management fence commit together. Interruption before this action commits nothing.
  action takeover(r: Takeover): bool = all {
    state.graph.takeovers.contains(r),
    {
      val w = state
      val i = r.issue
      val holder = w.graph.manager.get(i)
      val pending = w.graph.with("takeovers", w.graph.takeovers.exclude(Set(r)))
      val containment = if (rule(w, "reparent-supported", false)) "" else reparentRefusal(w, r)
      val reason = if (not(takeoverAllowed(w, r)))
        (if (r.fence != w.graph.fence.get(i)) "stale-management" else "acknowledgement-required")
        else containment
      val accepted = reason == ""
      val graph = if (not(accepted))
        (if (rule(w, "refusal-answers", false)) pending else answer(pending, takeoverAnswer(r), holder, reason))
        else pending.with("manager", pending.manager.set(i, r.requester))
          .with("fence", pending.fence.setBy(i, n => n + 1)).with("live", pending.live.union(Set(i)))
          .with("grants", pending.grants.union(Set((i, r.requester))))
      val changed = w.with("graph", graph)
      val moved = if (not(accepted) or r.parent == -1) changed
        else if (r.parent == 0) includeChild(changed, i)
        else changed.with("graph", changed.graph.with("containment", changed.graph.containment.set(i, r.parent)))
      val updated = if (accepted and rule(w, "handover-preserves", false))
        w.present.filter(t => w.graph.issueOf.get(t) == i and w.phase.get(t) == Run and not(isSub(w, t)))
          .fold(moved, (x, t) => enter(x, t, w.pos.get(t)))
        else moved
      applyStep(updated, "takeover", takeoverArgs(r))
    }
  }
  pure def claimReady(w, t) = w.present.contains(t) and w.phase.get(t) == Wait and
    parentAllows(w, t) and needsAllow(w, t) and boundaryClear(w, t, 0)
  pure def claimAllowed(w: WorkflowState, c: SubsetClaim): bool = c.tasks != Set() and c.tasks.subseteq(w.info.tasks) and
    c.tasks.forall(t => claimReady(w, t) and
      rule(w, "claim-exclusive", w.graph.executors.get(t) == Set()) and
      rule(w, "execution-access", not(deniedActor(w, t, c.requester))))
  action claim(c: SubsetClaim): bool = all {
    state.graph.claims.contains(c),
    {
      val w = state
      val pending = w.graph.with("claims", w.graph.claims.exclude(Set(c)))
      val allowed = claimAllowed(w, c)
      val taken = c.tasks.filter(t => w.graph.executors.get(t) != Set())
      val holder = taken.map(t => w.graph.executors.get(t)).flatten().fold(-1, (a, n) => maxInt(a, n))
      val reason = if (taken != Set()) "task-held"
        else if (c.tasks.exists(t => deniedActor(w, t, c.requester))) "access-denied" else "task-not-ready"
      val graph = if (not(allowed))
        (if (rule(w, "refusal-answers", false)) pending else answer(pending, claimAnswer(c), holder, reason))
        else pending.with("executors", c.tasks.fold(pending.executors,
          (m, t) => m.setBy(t, holders => holders.union(Set(c.requester)))))
          .with("grants", pending.grants.union(c.tasks.map(t => (t, c.requester))))
      val updated = w.with("graph", graph)
      val selected = if (allowed and rule(w, "claim-source", false))
        updated.with("info", updated.info.with("tasks", c.tasks)).with("present", c.tasks)
          .with("graph", graph.with("definition", restrict(w.graph.definition, c.tasks))) else updated
      applyStep(selected, "claim", arg(c.requester).with("targets", c.tasks))
    }
  }
  pure def admissionAllowed(w: WorkflowState, s: QueuedStart): bool =
    rule(w, "management-fence", s.fence == w.graph.fence.get(managementIssue(w, s.task))) and
    rule(w, "canonical-admission", w.graph.executors.get(s.task) == Set()) and
    rule(w, "execution-access", not(deniedActor(w, s.task, s.producer)))
  action admit(s: QueuedStart): bool = all {
    state.graph.starts.contains(s),
    {
      val w = state
      val remaining = w.graph.starts.exclude(Set(s))
      val pending = w.graph.with("starts", remaining).with("gated",
        if (remaining.exists(q => q.task == s.task)) w.graph.gated else w.graph.gated.exclude(Set(s.task)))
      val holders = pending.executors.get(s.task)
      val holder = holders.fold(-1, (a, n) => maxInt(a, n))
      val reason = if (deniedActor(w, s.task, s.producer)) "access-denied" else "start-fenced"
      val graph = if (not(admissionAllowed(w, s)))
        (if (rule(w, "refusal-answers", false)) pending else answer(pending, startAnswer(s), holder, reason))
        else pending.with("executors", pending.executors.set(s.task, holders.union(Set(s.producer))))
      applyStep(w.with("graph", graph), "admit",
        arg(s.task).with("ret", s.producer).with("targets", Set(s.fence)))
    }
  }
  // R30, v-partial-work-claim: the source's required approval arrives (or a valid explicit approved-basis event).
  pure def canApproveSource(w: WorkflowState, i: int): bool = w.graph.approvals.contains(i)
  action approveSource(i) = all {
    canApproveSource(state, i),
    applyStep(state.with("graph", state.graph.with("approvals", state.graph.approvals.exclude(Set(i)))),
      "approveSource", arg(i))
  }
  pure def canFileChild(w, i) = i != 0 and w.graph.issues.get(i).view == -1 and not(w.graph.filed.contains(i))
  action fileChild(i) = all {
    canFileChild(state, i),
    {
      val w = state
      val filed = includeChild(w, i)
      val updated = if (rule(w, "child-file-preserves", false))
        defaultTasks(w).filter(t => w.phase.get(t) == Run).fold(filed, (x, t) => enter(x, t, w.pos.get(t))) else filed
      applyStep(updated, "fileChild", arg(i))
    }
  }
  pure def canReadyChild(w, i) = included(w.graph, i) and w.graph.issues.get(i).view == -1 and
    childUnits(w, i) == Set() and not(w.graph.ready.contains(i)) and not(w.graph.parked.contains(i))
  action readyChild(i) = all {
    canReadyChild(state, i),
    applyStep(state.with("graph", state.graph.with("ready", state.graph.ready.union(Set(i)))), "readyChild", arg(i))
  }
  // Design, "When an issue is done": a child that the owner drops or parks releases its execution hold, not its agreed
  // verification, which stays required until an approved verification change. With park-keeps-verification dropped,
  // the child's checks go with it.
  pure def canParkChild(w: WorkflowState, i: int): bool = w.graph.input.parkable.contains(i) and
    included(w.graph, i) and w.graph.issues.get(i).view == -1 and not(w.graph.parked.contains(i))
  action parkChild(i) = all {
    canParkChild(state, i),
    {
      val g = state.graph
      val parked = g.with("parked", g.parked.union(Set(i))).with("holds", g.holds.filter(b => b.child != i))
      applyStep(state.with("graph", if (rule(state, "park-keeps-verification", false))
        parked.with("checks", g.checks.filter(k => k._1 != i)) else parked), "parkChild", arg(i))
    }
  }
  // Design: a child's next change invalidates its work's readiness. It holds the dependent work whose inputs it
  // invalidates: each boundary that a task still waits at for the child, not unrelated parent work. With
  // invalidation-scoped dropped, it holds every parent task at its next boundary.
  pure def canInvalidateChild(w: WorkflowState, i: int): bool =
    not(issueClosed(w, i)) and w.graph.ready.contains(i) and w.graph.observationsLeft > 0
  action invalidateChild(i) = all {
    canInvalidateChild(state, i),
    {
      val w = state
      val blanket: Set[Boundary] = if (not(rule(w, "invalidation-scoped", false))) Set()
        else w.present.filter(t => w.phase.get(t) != Done and w.phase.get(t) != Stopped)
          .map(t => { task: t, child: i, at: nextBoundary(w, t) })
      applyStep(w.with("graph", w.graph.with("ready", w.graph.ready.exclude(Set(i)))
        .with("observationsLeft", w.graph.observationsLeft - 1).with("holds", w.graph.holds.union(blanket))),
        "invalidateChild", arg(i))
    }
  }
  // R22: the authoritative state of an agreed check, as Dispatch computes it: "pass", "fail", or "pending" where a
  // valid pass no longer stands. A failure or an invalidation removes a formerly valid pass (with
  // evidence-invalidates dropped, it keeps it). After a merge, a failed check starts the next change of the same issue
  // and its owner is told at once (`check-failure-next`). A pass makes a waiting failure's cause disappear. After the
  // close, a failure tells the project's controller and reopens nothing (`post-close-notifies`).
  // Retained canonical work, not merely selected slots: a no-write merge is still a merge, and a producer's work
  // can reach main in a containing/consumer merge. A sibling's merge is outside this issue's subtree.
  pure def mergedIn(w: WorkflowState, i: int): bool =
    w.graph.merged.exists(e => e.subjects.contains(i)) or w.graph.origins.keys().exists(t =>
    (rule(w, "request-classification", false) or
      ancestry(w.graph, mergeIssue(w, t)).contains(i)) and
      (w.merges.get(t) > 0 or w.mainSet.exists(c => roleOf(w, commitStep(w, c)) == Impl and task(w, commitStep(w, c)) == t)))
  // A no-observation look retains one credit from its observation budget. Only a later pass or fail of a check of
  // the same issue spends that credit, reopening the actual merged subject without creating a production pass.
  pure def endedProductionLooks(w: WorkflowState, i: int): Set[int] =
    w.graph.production.intersect(w.graph.productionEnded).filter(t =>
      w.merges.get(t) > 0 and lookIssues(w, t).contains(i))
  pure def canCheckEvidence(w: WorkflowState, i: int, k: int, res: str): bool = w.graph.checks.contains((i, k)) and
    (if (issueClosed(w, i)) (res == "fail" and w.graph.observationsLeft > 0) or
      (res == "pass" and not(w.graph.checkPasses.contains((i, k))))
    else if (res == "pass") not(w.graph.checkPasses.contains((i, k))) or endedProductionLooks(w, i) != Set()
    else if (res == "fail") (if (w.graph.checkFails.contains((i, k))) endedProductionLooks(w, i) != Set()
      else w.graph.observationsLeft > 0)
    else res == "pending" and w.graph.observationsLeft > 0 and
      (w.graph.checkPasses.contains((i, k)) or w.graph.checkFails.contains((i, k))))
  pure def afterClose(w: WorkflowState, i: int): WorkflowState = if (rule(w, "post-close-notifies", false))
    w.with("closed", w.closed.exclude(Set(i))) else w.with("notices", w.notices.union(Set((-1, "failed-after-close"))))
  action checkEvidence(i, k, res) = all {
    canCheckEvidence(state, i, k, res),
    {
      val w = state
      val g = w.graph
      val key = (i, k)
      val updated = if (res == "pass")
        w.with("graph", g.with("checkPasses", g.checkPasses.union(Set(key))).with("checkFails", g.checkFails.exclude(Set(key))))
          .with("defects", w.defects.map(d => if (d.state == "waiting" and d.kind == "check" and d.check == key)
            d.with("state", "gone") else d))
        else {
          val repeated = res == "fail" and not(issueClosed(w, i)) and g.checkFails.contains(key)
          val observed = w.with("graph", g.with("observationsLeft", g.observationsLeft - (if (repeated) 0 else 1))
            .with("checkPasses", if (rule(w, "evidence-invalidates", false)) g.checkPasses else g.checkPasses.exclude(Set(key)))
            .with("checkFails", if (res == "fail") g.checkFails.union(Set(key)) else g.checkFails.exclude(Set(key))))
          val queued = res == "fail" and mergedIn(w, i) and not(rule(w, "check-failure-next", false)) and
            not(waitingDefects(w).exists(d => d.kind == "check" and d.check == key))
          if (issueClosed(w, i)) afterClose(observed, i)
          else if (not(queued)) observed
          else observed.with("defects", observed.defects.union(Set(newDefect(observed, i, "check", -1, key, "dispatch"))))
            .with("notices", observed.notices.union(Set((i, "check-failed"))))
        }
      val reopened = if (issueClosed(w, i) or res == "pending" or rule(w, "production-reopen", false)) Set()
        else endedProductionLooks(w, i)
      applyStep(updated.with("graph", updated.graph.with("productionEnded", g.productionEnded.exclude(reopened))),
        "checkEvidence", arg(i).with("ret", k).with("res", res))
    }
  }
  // R13, R22 and the Design: a production look that a merge opened passes, fails or ends with no observation.
  // An unobserved look accepts no verdict until a later check result reopens it. A failed look can still pass again,
  // removing its next-change cause. When a look ends, Legion tells the owner which checks have no pass.
  // An automatic close has passed every look, so no production verdict follows it. Only a person's close can leave
  // an unfinished look whose failure tells the controller. Authoritative check failures after either close use checkEvidence.
  pure def canProductionEvidence(w: WorkflowState, t: int, res: str): bool = {
    val targets = lookIssues(w, t)
    val allClosedTargets = targets != Set() and targets.forall(i => issueClosed(w, i))
    w.graph.production.contains(t) and
      not(w.graph.productionPasses.contains(t)) and not(w.graph.productionEnded.contains(t)) and
      (if (allClosedTargets) res == "fail" and w.graph.observationsLeft > 0 and not(w.graph.productionFails.contains(t))
      else if (res == "pass") true
      else w.graph.observationsLeft > 0 and not(w.graph.productionFails.contains(t)) and Set("fail", "none").contains(res))
  }
  action productionEvidence(t, res) = all {
    canProductionEvidence(state, t, res),
    {
      val w = state
      val g = w.graph
      val targets = lookIssues(w, t)
      val openTargets = targets.filter(i => not(issueClosed(w, i)))
      val closedTargets = targets.filter(i => issueClosed(w, i))
      val pending = if (rule(w, "production-pending-notice", false)) Set() else targets.filter(i =>
        not(g.checks.filter(k => ancestry(g, k._1).contains(i)).subseteq(g.checkPasses)))
        .map(i => (i, "checks-pending"))
      val updated = if (res == "pass")
        w.with("graph", g.with("productionPasses", g.productionPasses.union(Set(t)))
          .with("productionFails", g.productionFails.exclude(Set(t))).with("productionEnded", g.productionEnded.exclude(Set(t))))
          .with("defects", w.defects.map(d => if (d.state == "waiting" and d.kind == "production" and d.task == t)
            d.with("state", "gone") else d))
          .with("notices", w.notices.union(pending))
        else {
          val observed = w.with("graph", g.with("observationsLeft", g.observationsLeft - 1)
            .with("productionFails", if (res == "fail") g.productionFails.union(Set(t)) else g.productionFails)
            .with("productionEnded", if (res == "none") g.productionEnded.union(Set(t)) else g.productionEnded.exclude(Set(t))))
          if (res == "none") observed.with("notices", observed.notices.union(pending))
          else {
            val afterClosed = closedTargets.fold(observed, (x, i) => afterClose(x, i))
            val queued = if (rule(w, "check-failure-next", false)) afterClosed
              else openTargets.fold(afterClosed, (x, i) =>
                x.with("defects", x.defects.union(Set(newDefect(x, i, "production", t, (-1, -1), "role"))))
                  .with("notices", x.notices.union(Set((i, "production-failed")))))
            queued.with("notices", queued.notices.union(pending))
          }
        }
      applyStep(updated, "productionEvidence", arg(t).with("res", res))
    }
  }
  // R22, Design: Legion tells the owner again at its periodic turn while a check has no pass.
  pure def canRemind(w: WorkflowState): bool = w.graph.remindersLeft > 0 and w.graph.issues.keys().exists(i =>
    not(issueClosed(w, i)) and ownTasks(w, i).forall(t => w.phase.get(t) == Done) and
      (not(w.graph.checks.filter(k => k._1 == i).subseteq(w.graph.checkPasses)) or
        looksFor(w, i).exclude(w.graph.productionPasses) != Set()))
  action remind = all {
    canRemind(state),
    recordStep(state.with("graph", state.graph.with("remindersLeft", state.graph.remindersLeft - 1))
      .with("notices", state.notices.union(Set((0, "reminder")))), "remind", arg(-1))
  }
  pure def openRequest(d: Defect): bool =
    d.kind == "request" and Set("waiting", "next", "run").contains(d.state)
  pure def personOwed(w: WorkflowState, i: int): bool = w.defects.exists(d =>
    openRequest(d) and d.by == "person" and activeIssues(w, i).contains(d.issue))
  action manualClose(i) = all {
    state.graph.personMayClose.get(i) > 0,
    not(issueClosed(state, i)),
    {
      val w = state
      val g = w.graph.with("closes", w.graph.closes.setBy(i, events => events.append("person")))
        .with("personMayClose", w.graph.personMayClose.setBy(i, n => n - 1))
      val evidence = if (rule(w, "manual-no-pass", false)) g.with("checkPasses", g.checks) else g
      applyStep(w.with("closed", w.closed.union(Set(i))).with("graph", evidence)
        .with("defects", w.defects.map(d => if (d.issue == i and openRequest(d) and d.by == "person")
          d.with("state", "gone") else d)), "manualClose", arg(i))
    }
  }
  // R22 and the root architect's reading (R2, External interruption). A person's manual close interrupts each canonical
  // unit whose selected delivery or readiness wait it actually made invalid, and no unit for its parentage alone: the
  // issues that a person's close holds closed now (a request that reopens one ends its close).
  pure def personClosed(w: WorkflowState): Set[int] = w.closed.filter(i => closeKind(w, i) == "person")
  // R10, R12, R24: what takes task t's work in its own repository, in the selected plan: its sub-owner's task, and
  // each task that needs it. A consumer in another repository reads a revision and carries no commit (R28).
  pure def carriers(w: WorkflowState, t: int): Set[int] = w.present.filter(j => repository(w, j) == repository(w, t) and
    (w.info.needs.get(j).contains(t) or (j == w.info.parent.get(t) and not(w.graph.runRoots.contains(t)))))
  // The selected routes of task t's work to a real merge: the tasks whose own merge holds it, t itself where it merges
  // by itself, else each such task that a chain of carriers reaches.
  pure def deliveryRoutes(w: WorkflowState, t: int): Set[int] = w.present.fold(Set(t), (seen, _) =>
    seen.union(seen.filter(u => not(mergesItself(w, u))).map(u => carriers(w, u)).flatten()))
    .filter(u => mergesItself(w, u))
  // Work that is not delivered: a task that is not done, or a done task with implementation commits that reached no
  // merge. A milestone met is evidence, not delivery.
  pure def undelivered(w: WorkflowState, t: int): bool =
    not(w.phase.get(t) == Done and behavior(w, w.head.get(t)).subseteq(w.mainSet))
  // The unresolved waits of task t: each need whose milestone its start still waits for, and each task whose merge
  // its own merge still waits for (R12).
  pure def startWaits(w: WorkflowState, t: int): Set[int] =
    if (w.phase.get(t) != Wait) Set() else w.info.needs.get(t).filter(j => not(needMet(w, t, j)))
  pure def mergeWaits(w: WorkflowState, t: int): Set[int] = if (w.phase.get(t) == Done or not(mergesItself(w, t))) Set()
    else w.info.mergeNeeds.get(t).intersect(w.present).filter(j => phaseAt(w, j, inputRun(w, t, j)) != Done)
  // The interruptions of unit t's wait on task j that the close made unreachable: j is unfinished work of a closed
  // issue, which no act of its own follows (the closed issue's task and its merge), or j stands interrupted in `held`
  // for a cause that keeps it from that milestone (j's own causes).
  pure def waitCauses(w: WorkflowState, stopped: Set[int], t: int, j: int, held: Set[Interruption]): Set[Interruption] =
    if (stopped.contains(j)) Set({ unit: t, issue: mergeIssue(w, j), merge: j })
    else held.filter(x => x.unit == j).map(x => x.with("unit", t))
  // The external interruptions that the state holds, an audit independent of Legion's own diagnosis (`diagnose`):
  // - Delivery: work not delivered whose every selected route to a real merge is closed or has an unreachable wait,
  //   with a personal close among the causes; finished work included, and work of the person-closed issue itself,
  //   such as its own task or a sub-owner's task and its parts, whose only route was that issue's merge. An open
  //   merge carrier with an unreachable prerequisite is not a usable route. Its actual wait causes also explain the
  //   producer's interruption.
  // - Needs: an unresolved wait whose target milestone the close made unreachable: a start that waits for unfinished
  //   work of a person-closed issue, or for a task that can never start; a merge that waits for such work, or for
  //   the merge of a task that can never merge. A need is interrupted neither because it is unmet nor because its
  //   target's own delivery is: a milestone that the target can still reach without a replan stays usable (R28).
  // Which issue owns the work, or its ancestry, interrupts nothing by itself.
  pure def interruptions(w: WorkflowState): Set[Interruption] = {
    val closedBy = personClosed(w)
    if (closedBy == Set()) Set() else {
      val open = w.present.filter(t => wOpenTask(w, t))
      val stopped = w.present.filter(j => not(wOpenTask(w, j)) and closedBy.contains(mergeIssue(w, j)))
      val none: Set[Interruption] = Set()
      // Each round adds the waits on a task that the last round found unable to start (`_1`) or to merge (`_2`).
      val waits = w.present.fold((none, none), (found, _) => (
        open.map(t => startWaits(w, t).map(j => waitCauses(w, stopped, t, j,
          if (repository(w, t) == repository(w, j) and not(w.info.attestedBy.get(t).contains(j)) and mergesItself(w, j))
            found._1.union(found._2) else found._1)).flatten()).flatten(),
        open.map(t => mergeWaits(w, t).map(j => waitCauses(w, stopped, t, j,
          if (mergesItself(w, j)) found._1.union(found._2) else found._1)).flatten()).flatten()
      ))
      val waitInterruptions = waits._1.union(waits._2)
      val waitUnits = waitInterruptions.map(x => x.unit)
      val delivery = open.union(stopped).filter(t => undelivered(w, t)).map(t => {
        val routes = deliveryRoutes(w, t)
        if (routes == Set() or routes.exists(d => wOpenTask(w, d) and not(waitUnits.contains(d)))) Set()
        else routes.map(d => {
          val closed = if (closedBy.contains(mergeIssue(w, d)))
            Set({ unit: t, issue: mergeIssue(w, d), merge: d }) else Set()
          closed.union(waitInterruptions.filter(x => x.unit == d).map(x => x.with("unit", t)))
        }).flatten()
      }).flatten()
      delivery.union(waitInterruptions)
    }
  }
  // Completion excludes only interrupted obligations, not an unrelated unit's waiting defect or person's request.
  // An open issue reaches this endpoint holding an interrupted unit of its own, or one it commissions at its current
  // run, with every other close obligation met. The diagnosis does not read who commissions a unit.
  // Audit ordinary close guards without their faults; keep defect-exemption faults observable here.
  // externalInterruption checks that exception independently of this predicate and its implementation helper.
  pure def closedOrInterrupted(w: WorkflowState): bool = {
    val units = interruptions(w).map(x => x.unit)
    val exemptionFaults = Set("defect-exemption-standing", "defect-exemption-scope", "defect-exemption-cached")
    val closeState = if (exemptionFaults.contains(w.info.drop)) w else approved(w)
    participating(w).forall(i => issueClosed(w, i) or
      (ownTasks(w, i).union(commissionedRefs(w, i).keys()).intersect(units) != Set() and
        closeEligible(closeState, i, units)))
  }
  // After each act Legion holds interrupted exactly the units of `interruptions`, while their route or wait stays
  // invalid, a resume included, and tells each one's managing owner, once for each closed issue and merge, which
  // closed issue and which merge prevent its delivery. The diagnosis changes nothing else: the unit keeps its state,
  // work and references, is not closed or delivered, and gets no pass. The faults: interruption-scope also holds
  // each open unit under a person-closed issue, by its parentage alone; interruption-stands ends the diagnosis at a
  // resume; interruption-notice tells no owner; interruption-open closes an issue whose interrupted work finished, as
  // if it were delivered.
  pure def diagnose(w: WorkflowState): WorkflowState = {
    val byParentage = if (not(rule(w, "interruption-scope", false))) Set() else
      w.present.filter(t => wOpenTask(w, t) and undelivered(w, t)).map(t => personClosed(w).filter(c =>
        c != mergeIssue(w, t) and ancestry(w.graph, mergeIssue(w, t)).contains(c))
        .map(c => { unit: t, issue: c, merge: -1 })).flatten()
    val resumed = w.graph.resumesLeft < w.graph.input.resumes
    val held = if (rule(w, "interruption-stands", false) and resumed) Set() else interruptions(w).union(byParentage)
    val fresh = held.filter(x => not(w.graph.interruptNotices.exists(n =>
      n.to == executionManager(w, x.unit) and n.unit == x.unit and n.issue == x.issue and n.merge == x.merge)))
    val told = if (rule(w, "interruption-notice", false)) w.graph.interruptNotices
      else w.graph.interruptNotices.union(fresh.map(x =>
        { to: executionManager(w, x.unit), unit: x.unit, issue: x.issue, merge: x.merge }))
    val diagnosed = w.with("graph", w.graph.with("interrupted", held).with("interruptNotices", told))
    val finished = if (not(rule(w, "interruption-open", false))) Set() else held.map(x => mergeIssue(w, x.unit))
      .filter(i => not(issueClosed(w, i)) and ownTasks(w, i).forall(t => w.phase.get(t) == Done))
    finished.fold(diagnosed, (x, i) => x.with("closed", x.closed.union(Set(i)))
      .with("graph", x.graph.with("closes", x.graph.closes.setBy(i, events => events.append("automatic")))))
  }
  // R6, R17: Legion resumes the agents of issue i's workflow in their own sessions, as after a relaunched pod. The
  // plan, the execution and the routes stay as they were, so a resume repairs no route.
  pure def canResume(w: WorkflowState, i: int): bool =
    w.graph.resumesLeft > 0 and not(issueClosed(w, i)) and ownTasks(w, i) != Set()
  action resumeAgents(i) = all {
    canResume(state, i),
    applyStep(state.with("graph", state.graph.with("resumesLeft", state.graph.resumesLeft - 1)), "resumeAgents",
      arg(i))
  }
  // The Design of version 44: Legion hands a labelled child of a tree that left the workflow, including an earlier
  // or automatic close of a containing issue, over as a root of its own. Only its containment changes: its plan,
  // execution state and evidence stay, it starts no execution, and the next diagnosis judges its route again
  // (`diagnose`), so the handover neither repairs a route through a merge that is gone nor waits for one. With
  // handover-selection dropped, the handover starts the child's tree again as a new run.
  pure def canHandOver(w: WorkflowState, i: int): bool =
    i != 0 and w.graph.issues.get(i).labelled and not(issueClosed(w, i)) and
      ancestry(w.graph, i).exclude(Set(i)).exists(c => issueClosed(w, c))
  action handOver(i) = all {
    canHandOver(state, i),
    {
      val w = state
      val detached = w.with("graph", w.graph.with("containment", w.graph.containment.set(i, -1)))
      applyStep(if (rule(w, "handover-selection", false)) ordinaryRun(detached, treeTasks(w, i)) else detached,
        "handOver", arg(i))
    }
  }
  pure def requestArgs(r: Request): Args = arg(r.issue).with("res", r.by).with("push", r.labelled)
    .with("ret", r.id).with("parent", if (r.active) 1 else 0)
  pure def requestParent(w: WorkflowState, r: Request): int =
    if (not(rule(w, "request-routing", false)) and w.graph.containment.get(r.issue) != -1 and
      not(r.active) and r.labelled) -1 else w.graph.containment.get(r.issue)
  pure def canRequestNewWork(w: WorkflowState, r: Request): bool =
    w.graph.requests.contains(r) and issueClosed(w, r.issue) and
      (w.graph.containment.get(r.issue) == -1 or r.active or r.labelled)
  pure def runRecord(w: WorkflowState, t: int): RunRecord = {
    task: t, runId: w.graph.runs.get(t), phase: w.phase.get(t), pos: w.pos.get(t),
    head: w.head.get(t), revisions: w.graph.revisions.get(t), start: w.startHead.get(t), base: w.base.get(t),
    states: stepsOf(w, t).mapBy(s => w.sst.get(s)), reports: stepsOf(w, t).mapBy(s => w.rep.get(s)),
    agents: stepsOf(w, t).mapBy(s => agent(w, s)), passes: w.passes.filter(p =>
      (p.target == t and p.runId == w.graph.runs.get(t)) or
        (stepsOf(w, t).contains(p.step) and p.stepRun == w.graph.runs.get(t))),
    required: requiredAt(w, t, w.graph.runs.get(t)), implementation: w.info.implTasks.contains(t),
    needs: w.graph.needs.get(t), parts: w.graph.parts.get(t),
    holds: w.graph.holdsRead.keys().filter(b => b.task == t).mapBy(b => w.graph.holdsRead.get(b)),
    fix: w.fix.get(t), writes: stepsOf(w, t).mapBy(s => w.writes.get(s)),
    failures: stepsOf(w, t).mapBy(s => w.nfail.get(s)), merges: w.merges.get(t), retros: w.retros.get(t),
    merger: w.mergers.contains(t), retroRunning: w.retroRunning.contains(t)
  }
  pure def ordinaryRun(w: WorkflowState, scope: Set[int]): WorkflowState = scope.fold(w, (x, t) => {
    val ss = stepsOf(w, t)
    x.with("phase", x.phase.set(t, Wait)).with("pos", x.pos.set(t, -1))
      .with("sst", ss.fold(x.sst, (m, s) => m.set(s, Idle))).with("rep", ss.fold(x.rep, (m, s) => m.set(s, noRep)))
      .with("fix", x.fix.set(t, noFix)).with("waitOn", x.waitOn.set(t, Set())).with("probe", x.probe.set(t, Set()))
      .with("offers", x.offers.set(t, Set())).with("paused", x.paused.exclude(Set(t)))
      .with("repairing", x.repairing.exclude(Set(t))).with("mergers", x.mergers.exclude(Set(t)))
      .with("retroRunning", x.retroRunning.exclude(Set(t)))
      .with("sent", x.sent.set(t, noOffer)).with("toTell", x.toTell.set(t, noOffer))
      .with("graph", x.graph.with("runs", x.graph.runs.setBy(t, n => n + 1))
        .with("history", x.graph.history.union(Set(runRecord(w, t))))
        .with("needs", x.graph.needs.set(t, Map())).with("parts", x.graph.parts.set(t, Map()))
        .with("holdsRead", x.graph.holdsRead.keys().filter(b => b.task != t).mapBy(b => x.graph.holdsRead.get(b)))
        .with("doneRuns", x.graph.doneRuns.union(addIf(w.phase.get(t) == Done, (t, w.graph.runs.get(t))))))
  })
  action requestNewWork(r: Request): bool = all {
    canRequestNewWork(state, r),
    {
      val w = state
      val merged = mergedIn(w, r.issue)
      val absent = w.graph.input.sources.keys().filter(t => w.graph.issueOf.get(t) == r.issue and
        w.graph.unplanned.contains(r.issue))
      val selected = w.with("present", w.present.union(absent))
      val scope = treeTasks(selected, r.issue)
      val reset = if (merged) selected else ordinaryRun(selected, scope)
      val view = w.graph.issues.get(r.issue).view
      val roots = if (view != -1 and scope.contains(view)) Set(view) else Set()
      val reopened = if (merged) Set(r.issue) else scope.map(t => mergeIssue(w, t)).union(Set(r.issue))
      val routed = reset.with("closed", w.closed.exclude(reopened))
        .with("graph", reset.graph.with("requests", w.graph.requests.exclude(Set(r)))
          .with("personMayClose", w.graph.personMayClose.setBy(r.issue, n => n + countIf(r.by == "person")))
          .with("containment", w.graph.containment.set(r.issue, requestParent(w, r)))
          .with("unplanned", w.graph.unplanned.exclude(Set(r.issue)))
          .with("runRoots", if (merged) w.graph.runRoots else w.graph.runRoots.exclude(scope).union(roots))
          .with("commissioned", if (merged) reset.graph.commissioned else
            addCommissioned(reset, absent).keys().mapBy(j => {
              val prev = addCommissioned(reset, absent).get(j)
              if (not(reopened.contains(j))) prev
              else prev.keys().mapBy(t => if (scope.contains(t)) reset.graph.runs.get(t) else prev.get(t))
            })))
      val d = newDefect(routed, r.issue, "request", -1, (-1, -1), r.by)
        .with("state", if (merged) "waiting" else "run")
        .with("work", if (merged) Map() else scope.mapBy(t => reset.graph.runs.get(t)))
      val updated = routed.with("defects", routed.defects.union(Set(d)))
        .with("notices", w.notices.union(Set((r.issue, "new-work"))))
      applyStep(if (not(rule(w, "run-history", false))) updated
        else updated.with("writes", scope.map(t => stepsOf(w, t)).flatten().fold(w.writes, (m, s) => m.set(s, 0))),
        "requestNewWork", requestArgs(r))
    }
  }

  // R6/R17: losing a session replaces current assignments, never past commit authors.
  pure def canLoseSession(w, s) = w.graph.lossesLeft > 0 and
    (w.writes.get(s) > 0 or w.sst.get(s) == Active)
  action loseSession(s) = all {
    canLoseSession(state, s),
    {
      val w = state
      val previous = agent(w, s)
      val affected = w.info.steps.filter(u => agent(w, u) == previous)
      val fresh = w.info.freshAgent + replacementWidth(w) * (w.graph.lossesLeft + 1)
      val authors = if (not(rule(w, "session-authorship", false))) w.graph.authors else
        w.graph.authors.keys().mapBy(c => if (w.graph.authors.get(c) == previous) fresh else w.graph.authors.get(c))
      val changed = w.with("subst", affected.fold(w.subst, (m, u) => m.set(u, fresh)))
        .with("sst", affected.fold(w.sst, (m, u) => if (w.sst.get(u) == Active) m.set(u, Ready) else m))
        .with("fix", w.info.tasks.filter(t => firstOf(w, t) != -1 and affected.contains(firstOf(w, t)) and
          w.fix.get(t).st == "run").fold(w.fix, (m, t) => m.setBy(t, f => f.with("st", "wait"))))
        .with("graph", w.graph.with("authors", authors).with("lossesLeft", w.graph.lossesLeft - 1))
      val told = if (rule(w, "lost-session-notice", false)) changed else
        changed.with("notices", changed.notices.union(affected.map(u => (task(w, u), "session-lost"))))
      applyStep(told, "loseSession", arg(s))
    }
  }
  // R20/R31: a release/canonical-form conversion preserves the selected execution.
  action canonicalize = all {
    state.graph.cutoversLeft > 0,
    {
      val w = state
      val converted = w.with("graph", w.graph.with("cutoversLeft", w.graph.cutoversLeft - 1))
      val updated = if (rule(w, "cutover-preserves", false))
        w.present.filter(t => w.phase.get(t) == Run and not(isSub(w, t)))
          .fold(converted, (x, t) => enter(x, t, w.pos.get(t))) else converted
      applyStep(updated, "canonicalize", arg(-1))
    }
  }
  pure def allDone(w) = w.present.forall(t => w.phase.get(t) == Done)
  pure def allCiPass(w) = w.present.forall(t => currentCi(w, t, "pass"))

  // R22 and the Design: the merger of a merged task ends its step, or an hour passes after the merge with the merger's
  // step still open. Only the next change waits for it; nothing else reads it, so it is offered only while a cause of
  // the next change waits with every task done.
  pure def canEndMerger(w: WorkflowState, t: int): bool = w.mergers.contains(t) and
    w.graph.issues.keys().exists(i => ownTasks(w, i).contains(t) and waitingIn(w, i) != Set() and
      ownTasks(w, i).forall(u => w.phase.get(u) == Done))
  action endMerger(t) = all {
    canEndMerger(state, t),
    applyStep(state.with("mergers", state.mergers.exclude(Set(t))), "endMerger", arg(t))
  }
  pure def nextTask(w: WorkflowState, i: int, g: int): int =
    if (not(w.info.nextWork.keys().contains(i))) -1
    else if (g < 0 or g >= w.info.nextWork.get(i).length()) -1 else w.info.nextWork.get(i)[g]
  pure def canNextChange(w: WorkflowState, i: int): bool = {
    val n = nextTask(w, i, w.generation.get(i))
    if (n == -1) false else
      not(issueClosed(w, i)) and waitingIn(w, i) != Set() and not(w.present.contains(n)) and needsAllow(w, n) and
        boundaryClear(w, n, 0) and
        rule(w, "next-change-done", mergedIn(w, i) and ownTasks(w, i).forall(t => w.phase.get(t) == Done) and
          w.mergers.intersect(ownTasks(w, i)) == Set()) and
        (not(rule(w, "issue-continuation", false)) or allDone(w))
  }
  action nextChange(i) = all {
    canNextChange(state, i),
    {
      val w = state
      val n = nextTask(w, i, w.generation.get(i))
      val g = w.generation.get(i) + 1
      val cap = w.info.bounds.reviewCap
      val taken = w.with("defects", w.defects.map(d => if (d.state == "waiting" and d.issue == i)
        d.with("state", "next").with("at", w.generation.get(i))
          .with("work", w.info.addBranch.get(n).mapBy(t => w.graph.runs.get(t))) else d))
        .with("generation", w.generation.set(i, g)).with("notices", w.notices.union(Set((i, "next-change"))))
        .with("thresholds", if (cap > 0 and g % cap == 0 and not(rule(w, "return-counts", false)))
          w.thresholds.union(Set((i, "next-change", g))) else w.thresholds)
      recordStep(if (rule(w, "next-change-work", false)) taken else
        taken.with("present", w.present.union(w.info.addBranch.get(n)))
          .with("graph", taken.graph.with("commissioned", addCommissioned(taken, w.info.addBranch.get(n)))),
        "nextChange", arg(i))
    }
  }
  // The Design: a next change ends with no merge where its cause is gone before it opened a pull request, which it
  // opens when its task starts: a check or a production look that passes again.
  pure def causeGone(w: WorkflowState, d: Defect): bool =
    (d.kind == "check" and w.graph.checkPasses.contains(d.check)) or
      (d.kind == "production" and w.graph.productionPasses.contains(d.task))
  pure def canEndNextChange(w: WorkflowState, i: int): bool = w.generation.get(i) > 0 and {
    val n = nextTask(w, i, w.generation.get(i) - 1)
    val causes = w.defects.filter(d => d.issue == i and d.state == "next" and d.at == w.generation.get(i) - 1)
    w.present.contains(n) and w.phase.get(n) == Wait and causes != Set() and causes.forall(d => causeGone(w, d))
  }
  action endNextChange(i) = all {
    canEndNextChange(state, i),
    {
      val w = state
      val n = nextTask(w, i, w.generation.get(i) - 1)
      val branch = w.info.addBranch.get(n)
      recordStep(w.with("present", w.present.exclude(branch))
        .with("graph", w.graph.with("commissioned", w.graph.commissioned.keys().mapBy(j => {
          val prev = w.graph.commissioned.get(j)
          prev.keys().exclude(branch).mapBy(t => prev.get(t))
        })))
        .with("defects", w.defects.map(d => if (d.issue == i and d.state == "next" and
          d.at == w.generation.get(i) - 1) d.with("state", "gone") else d))
        .with("notices", w.notices.union(Set((i, "next-change-ended")))), "endNextChange", arg(i))
    }
  }

  // Only the exact current execution's role defect shares a current interruption. History is not a standing route
  // failure, and a defect of another task/run is not part of this unit. Kind is checked before any task lookup.
  pure def completionDefectExempt(w: WorkflowState, omitted: Set[int], d: Defect): bool =
    if (d.kind != "role") false
    // Fault-only surrogate for a cached classification bit cleared by a resume; no normal state stores that bit.
    else if (rule(w, "defect-exemption-cached", false) and w.graph.resumesLeft < w.graph.input.resumes) false
    else if (rule(w, "defect-exemption-scope", false)) {
      if (omitted == Set() or not(w.graph.runs.keys().contains(d.task))) false
      else d.runId == w.graph.runs.get(d.task)
    }
    else if (not(omitted.contains(d.task) or (rule(w, "defect-exemption-standing", false) and
      w.graph.interruptNotices.exists(n => n.unit == d.task)))) false
    else d.runId == w.graph.runs.get(d.task)

  // R22: a merge closes a task, not the issue. The close waits for every agreed check, the included children's
  // verification and work, and each production look of an actual merge; no defect or other cause of a next change
  // waits. A failed or invalidated check has no pass.
  // One law for ordinary closure and Completion's interruption exception. Only the latter passes exemptions, and
  // only for current interrupted executions. Only a role defect of an omitted task's current run shares that
  // exemption. Every other in-scope defect, personal request, agreed check and production look still counts.
  pure def closeEligible(w: WorkflowState, i: int, exempt: Set[int]): bool = {
    val refs = commissionedRefs(w, i)
    val omitted = exempt.intersect(refs.keys()).filter(t => refs.get(t) == w.graph.runs.get(t))
    val active = activeIssues(w, i)
    val includedIssues = w.graph.issues.keys().filter(j => ancestry(w.graph, j).contains(i))
    participating(w).contains(i) and not(w.graph.unplanned.contains(i)) and not(issueClosed(w, i)) and
      rule(w, "close-done", refs.keys().exclude(omitted).forall(t => phaseAt(w, t, refs.get(t)) == Done) and
        // R16 checks removed work at registration; this guard checks selected and commissioned executions.
        w.writes.keys().filter(s => w.present.contains(task(w, s)) or refs.keys().contains(task(w, s))).forall(s => {
          val t = task(w, s)
          val owned = active.contains(mergeIssue(w, t))
          val past = refs.keys().contains(t) and refs.get(t) < w.graph.runs.get(t)
          val n = if (owned) w.writes.get(s) else if (past) recordedWrites(pastRun(w, t, refs.get(t)), s) else 0
          omitted.contains(t) or not(owned or past) or roleOf(w, s) != Impl or n == 0 or
            w.mainSet.contains(commitAt(w, s, n)) or accounted(w, t)
        })) and
      rule(w, "close-ci", refs.keys().exclude(omitted).forall(t =>
        refs.get(t) != w.graph.runs.get(t) or currentCi(w, t, "pass"))) and
      rule(w, "close-no-defect", waitingDefects(w).forall(d =>
        not(active.contains(d.issue)) or (exempt != Set() and completionDefectExempt(w, omitted, d)))) and
      rule(w, "request-obligation", not(personOwed(w, i))) and
      rule(w, "close-agreed", w.graph.checks.filter(k => k._1 == i).subseteq(w.graph.checkPasses) or
        (rule(w, "cancellation-no-pass", false) and w.graph.dispositions != Map())) and
      rule(w, "close-included", w.graph.checks.filter(k => k._1 != i and includedIssues.contains(k._1))
        .subseteq(w.graph.checkPasses) and includedIssues.filter(j => j != 0 and w.graph.issues.get(j).view == -1 and
          not(w.graph.parked.contains(j))).forall(j => childReadyExcept(w, j, exempt))) and
      rule(w, "close-production", includedIssues.forall(j => looksFor(w, j).subseteq(w.graph.productionPasses)))
  }
  pure def canClose(w: WorkflowState, i: int): bool = closeEligible(w, i,
    if (rule(w, "close-defect-exemption", false)) interruptions(w).map(x => x.unit) else Set())
  action close(i) = all {
    canClose(state, i),
    recordStep(state.with("closed", state.closed.union(Set(i)))
      .with("graph", state.graph.with("closes", state.graph.closes.setBy(i, events => events.append("automatic")))), "close", arg(i))
  }

  // The move `name` with argument `id`, when `on` holds.
  pure def offerAction(name, id, on) = addIf(on, (name, arg(id)))
  pure def takeoverArgs(r: Takeover): Args =
    arg(r.issue).with("ret", r.requester).with("targets", Set(r.fence)).with("parent", r.parent)
  // R28-R31 share the ordinary task action selector.
  pure def graphMoves(w: WorkflowState): Set[(str, Args)] = if (w.graph.input == noComposition) Set() else {
    val g = w.graph
    val takeovers = g.takeovers.map(r => ("takeover", takeoverArgs(r)))
    val acknowledgements = g.takeovers.filter(r => canAcknowledge(w, r.issue, r.requester))
      .map(r => ("acknowledge", arg(r.issue).with("ret", r.requester)))
    val claims = g.claims.map(c => ("claim", arg(c.requester).with("targets", c.tasks)))
    val starts = g.starts.map(s => ("admit", arg(s.task).with("ret", s.producer).with("targets", Set(s.fence))))
    val commands = g.commands.map(c => ("command",
      arg(c.task).with("ret", c.actor).with("targets", Set(c.fence)).with("res", c.kind)))
    val children = g.issues.keys().map(i =>
      offerAction("fileChild", i, canFileChild(w, i)).union(offerAction("readyChild", i, canReadyChild(w, i)))
        .union(offerAction("parkChild", i, canParkChild(w, i))).union(offerAction("invalidateChild", i, canInvalidateChild(w, i)))
        .union(offerAction("approveSource", i, canApproveSource(w, i)))).flatten()
    val evidence = g.checks.map(k => Set("pass", "fail", "pending").filter(res => canCheckEvidence(w, k._1, k._2, res))
      .map(res => ("checkEvidence", arg(k._1).with("ret", k._2).with("res", res)))).flatten()
    val looks = g.production.map(t => Set("pass", "fail", "none").filter(res => canProductionEvidence(w, t, res))
      .map(res => ("productionEvidence", arg(t).with("res", res)))).flatten()
    val archives = if (g.archivesLeft == 0) Set() else w.info.tasks.map(t =>
      g.tagNames.filter(tag => canArchive(w, t, tag)).map(tag =>
        Set(false, true).map(remote => ("archive", arg(t).with("ret", tag).with("push", remote)))).flatten()).flatten()
    takeovers.union(acknowledgements).union(claims).union(starts).union(commands).union(children).union(evidence)
      .union(looks).union(archives)
      .union(g.issues.keys().filter(i => g.personMayClose.get(i) > 0 and not(issueClosed(w, i)))
        .map(i => ("manualClose", arg(i))))
      .union(w.info.steps.filter(s => canLoseSession(w, s)).map(s => ("loseSession", arg(s))))
      .union(offerAction("canonicalize", -1, g.cutoversLeft > 0))
      .union(g.issues.keys().filter(i => canResume(w, i)).map(i => ("resumeAgents", arg(i))))
      .union(g.requests.filter(r => canRequestNewWork(w, r)).map(r => ("requestNewWork", requestArgs(r))))
  }
  // Enabled argument tuples, drawn from by `step`. Legion's actions: startTask,
  // acquire, settle, rejoin, tellAttested, confirm, lastDone, startFix, runFix,
  // afterFix, ciNotice, nextChange, endNextChange, close, handOver and remind.
  pure def legionMoves(w: WorkflowState): Set[(str, Args)] = {
    val tasks = w.info.tasks.map(t => Set(
      offerAction("startTask", t, canStartTask(w, t)),
      offerAction("settle", t, canSettle(w, t)),
      offerAction("rejoin", t, canRejoin(w, t)),
      offerAction("tellAttested", t, canTellAttested(w, t)),
      offerAction("lastDone", t, canLastDone(w, t)),
      offerAction("startFix", t, canStartFix(w, t)),
      offerAction("runFix", t, canRunFix(w, t)),
      offerAction("afterFix", t, canAfterFix(w, t)),
      offerAction("ciNotice", t, canCiNotice(w, t)),
      if (confirmReady(w, t)) confirmGroups(w, t).map(g => ("confirm", arg(t).with("ret", g))) else Set()
    ).flatten()).flatten()
    val acquires = w.info.steps.filter(s => canAcquire(w, s)).map(s => ("acquire", arg(s)))
    val issues = w.graph.issues.keys().map(i =>
      offerAction("nextChange", i, canNextChange(w, i)).union(offerAction("endNextChange", i, canEndNextChange(w, i)))
        .union(offerAction("close", i, canClose(w, i))).union(offerAction("handOver", i, canHandOver(w, i)))).flatten()
    tasks.union(acquires).union(issues).union(offerAction("remind", -1, canRemind(w)))
  }
  // The agents', the environment's and the owner's actions: pass, fail, takeHead, endFix, failFix, subReport, ciReport,
  // merge, endMerger, endRetro, refuseMerge, reportDefect, stop, restart, proposeVersion, rerunCi and returnByOwner.
  pure def otherMoves(w: WorkflowState): Set[(str, Args)] = {
    val tasks = w.info.tasks.map(t => Set(
      offerAction("takeHead", t, canTakeHead(w, t)),
      offerAction("merge", t, canMerge(w, t)),
      offerAction("endMerger", t, canEndMerger(w, t)),
      Set(false, true).filter(b => canEndRetro(w, t, b)).map(b => ("endRetro", arg(t).with("push", b))),
      offerAction("refuseMerge", t, canRefuseMerge(w, t)),
      offerAction("subReport", t, canSubReport(w, t)),
      offerAction("stop", t, canStop(w, t)),
      offerAction("restart", t, canRestart(w, t)),
      offerAction("reportDefect", t, canReportDefect(w, t)),
      Set(false, true).filter(b => canEndFix(w, t, b)).map(b => ("endFix", arg(t).with("push", b))),
      if (w.fix.get(t).st != "run") Set() else Set(false, true).map(b =>
        w.info.positionsOf.get(t).union(Set(-1)).filter(g => canFailFix(w, t, b, g))
          .map(g => ("failFix", arg(t).with("push", b).with("ret", g)))).flatten(),
      offerAction("returnByOwner", t, canReturnByOwner(w, t))
    ).flatten()).flatten()
    val checks = w.info.ciTask.keys().map(c => Set("pass", "fail").filter(res => canCiReport(w, c, res))
      .map(res => ("ciReport", arg(c).with("res", res))).union(Set("pass", "fail").filter(res => canRerunCi(w, c, res))
        .map(res => ("rerunCi", arg(c).with("res", res))))).flatten()
    val steps = w.info.steps.map(s => {
      val reports = if (w.sst.get(s) != Active) Set() else
        Set(false, true).filter(b => canPass(w, s, b)).map(b => ("pass", arg(s).with("push", b)))
      val failures = if (w.sst.get(s) != Active or w.nfail.get(s) >= w.info.bounds.k) Set() else
        failureTargets(w, s).map(js => returnChoices(w, s).filter(g => canFail(w, s, js, g))
          .map(g => ("fail", arg(s).with("targets", js).with("ret", g)))).flatten()
      reports.union(failures)
    }).flatten()
    tasks.union(checks).union(steps).union(offerAction("proposeVersion", -1, canProposeVersion(w))).union(graphMoves(w))
      .union(offerAction("interruptVersion", -1, canInterruptVersion(w)))
  }
  // A CI pass of a task that the run's bounds give no CI failure is not reported while its task runs, unless
  // nothing else can happen: nothing reads it there, and a later write resets it. The pass that came while the
  // task ran is the one it holds when its last step passes (recordStep), or it comes later. This is the reduction
  // R1 (README.md, "Reductions"); DROP = "reduction-r1" turns it off, for its witness (gen/deadends.ts).
  pure def ciPassOnly(w: WorkflowState, t: int): bool = actionOn(w, "reduction-r1") and
    (w.info.bounds.ciFails == 0 or not(w.info.bounds.ciTasks.contains(t)))
  // After the close only these acts remain: a failed agreed check, an unfinished production look after a person's
  // close, a retro that ends with findings, and a request for new work (R22, R23). Failures tell the controller.
  pure val POST_CLOSE: Set[str] = Set("checkEvidence", "productionEvidence", "endRetro", "requestNewWork")
  pure val NON_PROGRESS: Set[str] = Set("endRetro", "manualClose")
  // With the reduction, Legion's moves outside REDUCE_OUTSIDE run first. An early CI pass is offered when no
  // substantive work remains. A retro's end neither blocks that pass nor makes completion possible on its own.
  pure def moveIssue(w: WorkflowState, label: str, a: Args): int =
    if (Set("nextChange", "endNextChange", "close", "manualClose", "checkEvidence", "requestNewWork",
      "takeover", "acknowledge", "fileChild", "readyChild", "parkChild", "invalidateChild", "approveSource",
      "resumeAgents", "handOver").contains(label)) a.id
    else if (Set("pass", "fail", "acquire", "loseSession").contains(label)) mergeIssue(w, task(w, a.id))
    else if (Set("ciReport", "rerunCi").contains(label)) mergeIssue(w, ciTaskOf(w, a.id))
    else if (w.graph.origins.keys().contains(a.id) and not(Set("claim", "proposeVersion", "interruptVersion").contains(label)))
      mergeIssue(w, a.id)
    else 0
  // R16: delivery of the owner's later version acts on its edited or added units, not always on root issue 0.
  // Retaining a closed issue's unchanged definitions changes no lifecycle of that issue. No edit of a closed issue
  // follows its close, while the owner of an open child can select integration work over its retained original work.
  pure def versionOpen(w: WorkflowState): bool = {
    if (w.versions.length() < 2) not(issueClosed(w, 0)) else {
      val p = w.versions[1]
      val changed = changedTasks(w.versions[0].plan, p.plan)
        .union(w.graph.acceptedRefs.exclude(p.refs).union(p.refs.exclude(w.graph.acceptedRefs)).map(r => r.from))
        .union(taskIds(p.plan).exclude(taskIds(w.versions[0].plan))).union(p.present.exclude(w.present))
        .union(w.present.exclude(p.present))
      if (changed == Set()) w.graph.manager.keys().exists(i =>
        w.graph.manager.get(i) == p.owner and not(issueClosed(w, i)))
      else changed.forall(t => not(issueClosed(w, w.graph.bindings.get(t))))
    }
  }
  pure def moveOpen(w: WorkflowState, label: str, a: Args): bool =
    if (not(rule(w, "issue-close-scope", false)) and Set("proposeVersion", "interruptVersion").contains(label))
      versionOpen(w)
    else not(issueClosed(w, if (rule(w, "issue-close-scope", false)) 0 else moveIssue(w, label, a))) or POST_CLOSE.contains(label)
  pure def enabledWork(w: WorkflowState): Set[(str, Args)] = {
    val legion = legionMoves(w).filter(m => moveOpen(w, m._1, m._2))
    val other = otherMoves(w).filter(m => moveOpen(w, m._1, m._2))
    if (not(w.info.reduce)) legion.union(other) else {
      val first = inScope(legion)
      if (first != Set()) first else {
        val moves = legion.union(other)
        val early = moves.filter(m => m._1 == "ciReport" and w.phase.get(ciTaskOf(w, m._2.id)) == Run and
          ciPassOnly(w, ciTaskOf(w, m._2.id)))
        if (moves.filter(m => not(NON_PROGRESS.contains(m._1))) != early) moves.exclude(early) else moves
      }
    }
  }
  // Only workflow progress counts: a retro's end is nonblocking, and a person's manual close is outside the guarantee.
  pure def workEnabled(w) = enabledWork(w).exists(m => not(NON_PROGRESS.contains(m._1)))
  pure def stoppedAndTold(w) = w.present.exists(t => wOpenTask(w, t) and w.phase.get(t) == Stopped and
    (w.notices.contains((t, "stopped")) or w.notices.contains((t, "no-return"))))
  action step = {
    val choices = enabledWork(state)
    all {
      choices != Set(),
      {
        nondet move = choices.oneOf()
        val a = move._2
        any {
          all { move._1 == "startTask", startTask(a.id) },
          all { move._1 == "acquire", acquire(a.id) },
          all { move._1 == "pass", doPass(a.id, a.push) },
          all { move._1 == "fail", doReportFailure(a.id, a.targets, a.ret) },
          all { move._1 == "settle", settle(a.id) },
          all { move._1 == "rejoin", rejoin(a.id) },
          all { move._1 == "tellAttested", tellAttested(a.id) },
          all { move._1 == "confirm", confirm(a.id, a.ret) },
          all { move._1 == "takeHead", doTakeHead(a.id) },
          all { move._1 == "lastDone", lastDone(a.id) },
          all { move._1 == "merge", doMerge(a.id) },
          all { move._1 == "refuseMerge", doRefuseMerge(a.id) },
          all { move._1 == "subReport", doSubReport(a.id) },
          all { move._1 == "ciReport", doCiReport(a.id, a.res) },
          all { move._1 == "startFix", startFix(a.id) },
          all { move._1 == "runFix", runFix(a.id) },
          all { move._1 == "endFix", doEndFix(a.id, a.push) },
          all { move._1 == "failFix", doFailFix(a.id, a.push, a.ret) },
          all { move._1 == "afterFix", afterFix(a.id) },
          all { move._1 == "ciNotice", ciNotice(a.id) },
          all { move._1 == "stop", doStop(a.id) },
          all { move._1 == "restart", doRestart(a.id) },
          all { move._1 == "proposeVersion", doProposeVersion },
          all { move._1 == "interruptVersion", interruptVersion },
          all { move._1 == "rerunCi", doRerunCi(a.id, a.res) },
          all { move._1 == "returnByOwner", doReturnByOwner(a.id) },
          all { move._1 == "reportDefect", doReportDefect(a.id) },
          all { move._1 == "endRetro", endRetro(a.id, a.push) },
          all { move._1 == "endMerger", endMerger(a.id) },
          all { move._1 == "nextChange", nextChange(a.id) },
          all { move._1 == "endNextChange", endNextChange(a.id) },
          all { move._1 == "remind", remind },
          all { move._1 == "close", close(a.id) },
          all { move._1 == "archive", archive(a.id, a.ret, a.push) },
          all { move._1 == "acknowledge", acknowledge(a.id, a.ret) },
          all { move._1 == "takeover", takeover({ issue: a.id, requester: a.ret, fence: onlyElement(a.targets),
            parent: a.parent }) },
          all { move._1 == "claim", claim({ requester: a.id, tasks: a.targets }) },
          all { move._1 == "admit", admit({ task: a.id, producer: a.ret, fence: onlyElement(a.targets) }) },
          all { move._1 == "command", command({ kind: a.res, task: a.id, actor: a.ret, fence: onlyElement(a.targets) }) },
          all { move._1 == "fileChild", fileChild(a.id) },
          all { move._1 == "readyChild", readyChild(a.id) },
          all { move._1 == "parkChild", parkChild(a.id) },
          all { move._1 == "invalidateChild", invalidateChild(a.id) },
          all { move._1 == "approveSource", approveSource(a.id) },
          all { move._1 == "checkEvidence", checkEvidence(a.id, a.ret, a.res) },
          all { move._1 == "productionEvidence", productionEvidence(a.id, a.res) },
          all { move._1 == "requestNewWork", requestNewWork({
            id: a.ret, issue: a.id, by: a.res, labelled: a.push, active: a.parent == 1 }) },
          all { move._1 == "manualClose", manualClose(a.id) },
          all { move._1 == "loseSession", loseSession(a.id) },
          all { move._1 == "canonicalize", canonicalize },
          all { move._1 == "resumeAgents", resumeAgents(a.id) },
          all { move._1 == "handOver", handOver(a.id) }
        }
      }
    }
  }

  // Issue R2 Attestation: audit the recorded passes, not the decision guard.
  pure def certificateRun(w, t, r, work) = {
    if (w.info.composition.experiment == 2) true else {
      val rev = if (r == w.graph.runs.get(t)) w.graph.revisions.get(t) else pastRun(w, t, r).revisions
      val covering = passesAt(w, t, r).filter(v => v.target == t and v.runId == r and work.union(rev).subseteq(v.rd))
      val own = behavior(w, work).filter(c => task(w, commitStep(w, c)) == t)
      requiredAt(w, t, r).forall(s => covering.exists(v => v.step == s)) and
        covering.exists(v => not(own.exists(c => w.graph.authors.get(c) == v.agent)))
    }
  }
  // Issue R2 Agents: count the actual occupied sessions, including fix attempts.
  pure def distinctAgents(w) = {
    val active = activeSteps(w)
    val fixes = tasksFixing(w)
    val agents = active.map(s => agent(w, s)).union(fixes.map(t => agent(w, firstOf(w, t))))
    agents.size() == active.size() + fixes.size()
  }
  // Issue R2 Order: what lets a task start: it is present, its parent runs, what it needs allows it, and its source's
  // approval and its executor's access stand (R30).
  pure def mayStart(w, t) = wOpenTask(w, t) and w.present.contains(t) and parentAllows(w, t) and needsAllow(w, t) and
    reserved(w, t) and boundaryClear(w, t, 0) and sourceApproved(w, t) and accessAllowed(w, t)
  pure def allowedReady(before: WorkflowState, after: WorkflowState, s: int): bool = {
    val t = task(after, s)
    val earlier = stepsOf(after, t).filter(u => position(after, u) < position(after, s))
    val fixStep = firstOf(after, t)
    after.phase.get(t) == Run and position(after, s) == after.pos.get(t) and
      (before.phase.get(t) != Wait or mayStart(before, t)) and
      (after.probe.get(t).contains(s) and before.sst.get(s) == Reported or
        (not(defaultBarrier(before, t)) or position(after, s) != before.pos.get(t) + 1 or
          grp(before, t, before.pos.get(t)).forall(u => before.rep.get(u).rd == before.head.get(t))) and
        earlier.forall(u => after.rep.get(u).ok or (u == fixStep and before.fix.get(t).st == "ended")))
  }
  // The completion measure: a list of naturals, compared in order (`lexLess`), that every step makes smaller.
  // Each entry is a budget or a count of work left; an act that moves work back (a return, a replay, a restart)
  // is paid by an entry above the ones it raises.
  pure def countIf(c: bool): int = if (c) 1 else 0
  pure def sumTasks(w: WorkflowState, f: int => int): int = w.info.tasks.fold(0, (n, t) => n + f(t))
  pure def sumSteps(w: WorkflowState, f: int => int): int = w.info.steps.fold(0, (n, s) => n + f(s))
  pure def sstRank(st: SState): int = match st { | Idle => 0 | Ready => 2 | Active => 1 | Reported => 0 }
  // Work left in a task: a later group is less work; a ready step is more than an active one, which is
  // more than an idle or a reported one. Every step of the task counts, not only those of its current
  // group: a return to a later group (one of a target, or one that ends a replay) can leave a step of an
  // earlier group ready or active, and its report is still to come.
  pure val GROUP_WEIGHT = 16
  pure def taskRank(w: WorkflowState, t: int): int = {
    val g = nGroups(w, t)
    val stepRank = stepsOf(w, t).fold(0, (n, s) => n + sstRank(w.sst.get(s)))
    val phaseRank = match w.phase.get(t) {
      | Done => 0
      | Stopped => 0
      | Merging => 1
      | Last => 2
      | Run => 3 + (g - 1 - w.pos.get(t)) * GROUP_WEIGHT
      | Wait => 4 + g * GROUP_WEIGHT
    }
    phaseRank + stepRank
  }
  // A failed report of the current group not acted on yet: 3 while it waits for its group's settle,
  // 2 once handed to a fix, 1 while its task pauses for a returned target. A failure of its own task that lets the
  // task go on (`doReportFailure`, `goesOn`) counts too: the settle of a replay's group returns the task with it (the
  // rule rerun-failure-goes-on). So does a fix's own failed verdict (`failFix`), until Legion acts on the fix: its
  // return can leave the failed check at the same head.
  pure def pendingFailure(w: WorkflowState, s: int): int = {
    val r = w.rep.get(s)
    val t = task(w, s)
    if (w.sst.get(s) != Reported or (r.ok and not(r.failed.contains(t))) or not(current(w, t).contains(s))) 0
    else if (w.paused.contains(t)) 1
    else if (r.toFix) 2 else 3
  }
  pure def fixRank(st: str): int =
    if (st == "wait") 8 else if (st == "run") 6 else if (st == "ended") 4 else if (st == "drain") 2 else 0
  // A step whose pass is stale, or whose pass will be: it is still to report, on a base that does not
  // hold its task's head (a step of the last group or the default steps' attesters) or a live
  // target's head. A step that its task will still run (an idle step of a waiting task, or of a later
  // group of a running one) counts as it will once ready: its group's start reads its task's head, which
  // only grows, so a start or a group's advance does not raise the count. A step left ready or active
  // outside its task's current group (`taskRank`) reports on whatever base its task then holds, the empty
  // one past the last group: it counts as stale. Only the approved text runs a stale step again (`confirm`), so
  // only it counts it. Step s is of task t; `withStalePass`, `cur` and `barrier` are
  // `stepsWithStalePass(w)`, `current(w, t)` and `defaultBarrier(w, t)`, which `staleWork` reads once.
  pure def willBeStale(w: WorkflowState, t: int, s: int, withStalePass: Set[int], cur: Set[int],
      barrier: bool): bool = {
    val pending = pendingStep(w, s)
    val toRun = w.sst.get(s) == Idle and Set(Wait, Run).contains(w.phase.get(t))
    val leftBehind = pending and not(cur.contains(s))
    val base = if (toRun) readHead(w, t) else w.base.get(t)
    staleStep(w, t, s, withStalePass, barrier) or leftBehind or ((toRun or pending) and (
      // A step to run reads its task's head: its base holds its own head.
      (not(toRun) and readsOwnHead(w, t, s, barrier) and not(readHead(w, t).subseteq(base))) or
      tgt(w, s).exists(j => phaseAt(w, j, reportRun(w, s, j)) != Done and
        not(headAt(w, j, resolvedRun(w, j, reportRun(w, s, j))).subseteq(base)))))
  }
  // The approved text's count for the steps of task t (`measure`): 3 for each step whose pass is or will be stale,
  // and 1 for each other step that a replay (`confirm`) has still to report. What all of t's steps read is
  // read here, once.
  pure def staleWork(w: WorkflowState, t: int, withStalePass: Set[int]): int = {
    val cur = current(w, t)
    val barrier = defaultBarrier(w, t)
    val probe = w.probe.get(t)
    stepsOf(w, t).fold(0, (n, s) => n + (if (willBeStale(w, t, s, withStalePass, cur, barrier)) 3
      else countIf(probe.contains(s) and pendingStep(w, s))))
  }
  pure def sumChecks(w: WorkflowState, f: int => int): int = w.info.ciTask.keys().fold(0, (n, c) => n + f(c))
  pure def measure(w: WorkflowState): List[int] = {
    // Already written commits plus each step's remaining capacity in its current execution.
    // A request resets that capacity only after decreasing the earlier request-input term.
    val nc = w.writes.keys().fold(0, (n, s) => n + w.writes.get(s) + MAX_RUNS - writesInRun(w, s))
    val g = w.graph
    // A takeover request weighs more than every acknowledgement that its acceptance can make stale.
    val requestWeight = g.input.takeovers.size() + 1
    [
      // The environment's and the owner's inputs still to come. An observation of evidence weighs two: it can take a
      // pass or a readiness away. An unobserved look retains one of those units until a later check result reopens it.
      // A resume and the handover of a labelled child that is not a root yet each count one.
      g.unplanned.size() + g.lossesLeft + g.cutoversLeft + g.resumesLeft + g.archivesLeft +
        g.issues.keys().filter(i => g.issues.get(i).labelled and g.containment.get(i) != -1).size() +
        requestWeight * g.takeovers.size() -
        g.takeovers.filter(r => r.fence == g.fence.get(r.issue) and
          g.acknowledged.contains(currentAck(w, r.issue, r.requester))).size() +
        g.claims.size() + g.starts.size() + g.commands.size() + g.approvals.size() + 2 * g.observationsLeft +
        g.productionEnded.size() +
        g.remindersLeft + 2 * g.requests.size() + g.input.parkable.exclude(g.parked).size() +
        g.issues.keys().filter(i => i != 0 and g.issues.get(i).view == -1)
          .fold(0, (n, i) => n + countIf(not(g.filed.contains(i))) + countIf(not(g.ready.contains(i)))) +
        g.checks.exclude(g.checkPasses).size() + g.personMayClose.keys().fold(0, (n, i) => n + g.personMayClose.get(i)),
      w.left.versions,
      w.left.stops,
      sumTasks(w, t => w.left.mergeRefusals.get(t)),
      w.left.defects,
      sumTasks(w, t => w.left.ciFails.get(t)),
      // A failed CI result at a task's head, or a fix of it, that Legion or the owner has still to act on: only a
      // failed CI result raises it, and each return that a fix brings, or the owner's acts on a task's last failing
      // check (`rerunCi`, `returnByOwner`), lower it.
      sumTasks(w, t => countIf(w.fix.get(t).st != "none" or currentCi(w, t, "fail"))),
      // The checks that are failing: only a failed CI result raises it, and that result first lowers the CI failures
      // left. The owner's acts on a told failure lower it, also while another check of the task still fails.
      sumChecks(w, c => countIf(ciFailing(w.ci.get(c)))),
      sumSteps(w, s => w.info.bounds.k - w.nfail.get(s)),
      sumSteps(w, s => pendingFailure(w, s)) + sumTasks(w, t => countIf(w.fix.get(t).failed)),
      w.repairing.size(),
      sumTasks(w, t => w.waitOn.get(t).size()),
      sumTasks(w, t => nc - readHead(w, t).size()) + nc - w.mainSet.size(),
      // Summed by task, each step once (`stepsOf`): what a task's steps read is read once for the task.
      if (not(v40(w))) 0 else {
        val withStalePass = stepsWithStalePass(w)
        sumTasks(w, t => staleWork(w, t, withStalePass) + countIf(w.probe.get(t) != Set()))
      },
      sumTasks(w, t => fixRank(w.fix.get(t).st)) + sumChecks(w, c =>
        10 * countIf(ciFailing(w.ci.get(c)) and not(w.fixedAt.contains(c))) +
          countIf(w.ci.get(c) == "fail") + countIf(w.ci.get(c) == "none")),
      sumTasks(w, t => taskRank(w, t)),
      g.production.exclude(g.productionPasses).size(),
      // One cause pays for the entire new workflow branch. A one-task continuation retains the old weight of two.
      w.info.changeWeight * waitingDefects(w).size() + w.present.filter(t => w.phase.get(t) == Wait).size(),
      w.retroRunning.size() + w.mergers.size(),
      w.announce.size() + sumTasks(w, t => countIf(w.toTell.get(t).known)),
      sumTasks(w, t => countIf(offeredHead(w, t) != Set())),
      w.graph.issues.keys().exclude(w.closed).size()
    ]
  }
  pure def lexLess(a: List[int], b: List[int]): bool =
    a.indices().exists(i => a[i] < b[i] and a.indices().forall(j => j < i implies a[j] == b[j]))
  // Observe the accepted state after delivery, not the refusal guard or the pending proposal.
  pure def acceptedVersion(before: WorkflowState, after: WorkflowState, label: str): bool =
    if (label != "proposeVersion") false else before.versions[0] != after.versions[0]
  pure def deliveredEdits(before: WorkflowState, after: WorkflowState): Set[int] =
    changedTasks(before.versions[0].plan, after.versions[0].plan).union(
      before.versions[0].refs.exclude(after.versions[0].refs)
        .union(after.versions[0].refs.exclude(before.versions[0].refs)).map(r => r.from))
      .union(before.present.exclude(after.present))
  // Recovery history is observational only, including in whole-state preservation audits.
  pure def withoutRecoveryWitness(w: WorkflowState): WorkflowState = w.with("recoveredDefects", Set())
  // Transition audits read effects, independently of the named rules that permit them.
  pure def sameExecution(before: WorkflowState, after: WorkflowState): bool =
    withoutRecoveryWitness(after.with("graph", before.graph).with("measured", before.measured)) ==
      withoutRecoveryWitness(before)
  // A refused request names the requester, the subject's current holder and a reason (R30: "A competing request names
  // its holder or unmet condition and changes nothing"), in a new answer of the step that names the request the step
  // consumed from the inputs: a refusal like an earlier one has an answer of its own.
  pure def consumedRequests(before: WorkflowState, after: WorkflowState): Set[Answer] =
    before.graph.takeovers.exclude(after.graph.takeovers).map(r => takeoverAnswer(r))
      .union(before.graph.claims.exclude(after.graph.claims).map(c => claimAnswer(c)))
      .union(before.graph.starts.exclude(after.graph.starts).map(s => startAnswer(s)))
      .union(before.graph.commands.exclude(after.graph.commands).map(c => commandAnswer(c)))
  pure def answersTo(before: WorkflowState, after: WorkflowState, recipient: int): Set[Answer] =
    after.graph.answers.exclude(before.graph.answers).filter(a => a.to == recipient and a.reason != "" and
      consumedRequests(before, after).contains(requestOf(a)))
  pure def answered(before: WorkflowState, after: WorkflowState, recipient: int, holder: int): bool =
    answersTo(before, after, recipient).exists(a => a.holder == holder)
  // R29, R30: a containment change is a child's inclusion, an explicitly requested, supported, acyclic reparent, or the
  // Design of version 44's handover of a labelled child, as a root of its own, once a person closed the issue that
  // contained it. Canonical source ownership and execution records do not depend on current containment.
  pure def containmentBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = {
    val g = after.graph
    g.containment.keys().exists(i => g.containment.get(i) != before.graph.containment.get(i) and {
      val parent = g.containment.get(i)
      val filed = label == "fileChild" and i == a.id and parent == 0 and not(before.graph.filed.contains(i))
      val requested = label == "requestNewWork" and i == a.id and parent == -1 and
        before.closed.contains(i) and a.push and a.parent == 0
      val handed = label == "handOver" and i == a.id and parent == -1 and before.graph.issues.get(i).labelled and
        not(before.closed.contains(i)) and ancestry(before.graph, i).exclude(Set(i))
          .exists(c => before.closed.contains(c))
      not(filed or requested or handed) and (label != "takeover" or i != a.id or parent != a.parent or
        not(g.issues.keys().contains(parent)) or not(g.issues.get(parent).accessible) or
        (parent != 0 and not(included(before.graph, parent))) or ancestry(before.graph, parent).contains(i) or
        compositionRefusals(runtimePlan(after, after.present), g.input.with("refs", g.acceptedRefs), after.present, "", g.holds) != Set())
    })
  }
  pure def managementBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = {
    val moved = before.graph.manager.keys().filter(i =>
      before.graph.manager.get(i) != after.graph.manager.get(i) or
        before.graph.fence.get(i) != after.graph.fence.get(i))
    val reparents = after.graph.containment != before.graph.containment
    val refused = label == "takeover" and moved == Set()
    // R30: a stale management command changes nothing but its delivery and its answer.
    val staleCommand = label == "command" and
      (a.targets != Set(before.graph.fence.get(before.graph.bindings.get(a.id))) or a.ret != authority(before, a.id))
    or {
      // Exactly the current holder's acknowledgement, at the fence the handover advances, authorizes it.
      moved.exists(i => label != "takeover" or after.graph.fence.get(i) != before.graph.fence.get(i) + 1 or
        (before.graph.live.contains(i) and not(before.graph.acknowledged.contains({
          issue: i, requester: after.graph.manager.get(i), fence: before.graph.fence.get(i),
          holder: before.graph.manager.get(i)
        })))),
      Set("takeover", "canonicalize").contains(label) and not(sameExecution(before, after)),
      // The Design of version 44: the handover of a labelled child keeps its selected plan, identity, execution state
      // and evidence and starts no execution, duplicate or default: only its containment changes, with the diagnosis
      // that judges its route again.
      label == "handOver" and (not(sameExecution(before, after)) or after.graph
        .with("containment", before.graph.containment).with("interrupted", before.graph.interrupted)
        .with("interruptNotices", before.graph.interruptNotices) != before.graph),
      label == "takeover" and after.graph.with("manager", before.graph.manager).with("fence", before.graph.fence)
        .with("live", before.graph.live).with("takeovers", before.graph.takeovers).with("answers", before.graph.answers)
        .with("grants", before.graph.grants).with("containment", before.graph.containment)
        .with("filed", if (reparents) before.graph.filed else after.graph.filed)
        .with("holds", if (reparents) before.graph.holds else after.graph.holds)
        .with("interruptNotices", before.graph.interruptNotices) != before.graph,
      label == "takeover" and reparents and moved == Set(),
      containmentBroken(before, after, label, a),
      label == "canonicalize" and after.graph.with("cutoversLeft", before.graph.cutoversLeft) != before.graph,
      label == "takeover" and moved != Set() and a.targets != Set(before.graph.fence.get(a.id)),
      label == "admit" and before.graph.executors.get(a.id) != after.graph.executors.get(a.id) and
        a.targets != Set(before.graph.fence.get(managementIssue(before, a.id))),
      staleCommand and not(sameExecution(before, after)),
      staleCommand and after.graph.with("commands", before.graph.commands).with("answers", before.graph.answers) !=
        before.graph,
      // A refused request names its holder or unmet condition.
      refused and not(answered(before, after, a.ret, before.graph.manager.get(a.id))),
      label == "claim" and a.targets.forall(t => after.graph.executors.get(t) == before.graph.executors.get(t)) and
        answersTo(before, after, a.id) == Set(),
      label == "admit" and after.graph.executors.get(a.id) == before.graph.executors.get(a.id) and
        not(answered(before, after, a.ret, before.graph.executors.get(a.id).fold(-1, (m, n) => maxInt(m, n)))),
      label == "command" and sameExecution(before, after) and
        not(answered(before, after, a.ret, authority(before, a.id))),
      // R30: a plan of an earlier management fence acts on no task.
      acceptedVersion(before, after, label) and deliveredEdits(before, after)
        .union(taskIds(after.versions[0].plan).exclude(taskIds(before.versions[0].plan)))
        .union(after.present.exclude(before.present))
        .exists(t => before.graph.fence.get(before.graph.bindings.get(t)) != after.versions[0].fence),
      // R30: no executor without execution access to the source's work.
      after.graph.executors.keys().exists(t => after.graph.executors.get(t).exclude(before.graph.executors.get(t))
        .exists(x => deniedActor(after, t, x))),
      // R6, R30: an owner-keyed step's first attempt is the task's current owner's (or a fresh agent where that owner
      // wrote the judged change); a later handover rebinds no bound step.
      label == "acquire" and before.info.ownerKeys.contains(a.id) and not(before.graph.ownerBound.contains(a.id)) and {
        val owner = authority(before, task(before, a.id))
        agent(after, a.id) != owner and not(tgt(before, a.id) != Set() and
          authored(before, owner, before.base.get(task(before, a.id))))
      },
      before.graph.ownerBound.exists(s => agent(after, s) != agent(before, s) and label != "loseSession" and
        not(label == "acquire" and a.id == s and authored(before, agent(before, s), before.base.get(task(before, s)))))
    }
  }
  pure def progressBoundary(w: WorkflowState, t: int): int =
    if (w.phase.get(t) == Wait) -1 else if (w.phase.get(t) == Run) w.pos.get(t)
    else if (w.phase.get(t) == Stopped) -1 else nGroups(w, t) + 1
  // R31, Design: child-boundary waits change only where the rules make them: a filed or newly included unbound child
  // holds the default integration task's next boundary, a dropped or parked child releases its own, and an explicit
  // accepted selection replaces the legacy waits it names. No wait is passed while its child is not ready.
  pure def childBoundaryBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = {
    val added = after.graph.holds.exclude(before.graph.holds)
    val removed = before.graph.holds.exclude(after.graph.holds)
    val validRelease = if (label != "proposeVersion" or before.versions.length() < 2) false else {
      val p = before.versions[1]
      p.releases != Set() and p.releases.forall(b => before.graph.holds.contains(b) and
        before.graph.input.legacy.contains(b) and p.present.contains(b.task)) and
        versionRefusals(before).exclude(Set("version-release")) == Set()
    }
    or {
      validRelease and not(acceptedVersion(before, after, label)),
      // Explicit needs are consumed at start, not at every later boundary of an already bound execution.
      // A continuation's work milestone suffices; requiring its merge would confuse readiness with completion.
      before.present.exists(t => before.phase.get(t) == Wait and after.phase.get(t) == Run and
        before.info.needs.get(t).exists(j => (isSub(before, j) and not(needMet(before, t, j))) or
          before.info.nextWork.keys().exists(i =>
          (i == mergeIssue(before, j) or (isSub(before, j) and ancestry(before.graph, i).contains(mergeIssue(before, j)))) and
            listSet(before.info.nextWork.get(i)).intersect(before.present).exists(n =>
              n != j and not(before.info.subtree.get(n).contains(t)) and not(workReady(before, n)))))),
      label == "fileChild" and not(sameExecution(before, after)),
      added.exists(b => not(Set("fileChild", "takeover").contains(label)) or b.child != a.id or
        not(before.graph.defaultIntegration) or before.present.size() != 1 or
        not(before.info.defaultShape.contains(b.task)) or b.at != nextBoundary(before, b.task)),
      removed.exists(b => not((label == "parkChild" and b.child == a.id) or
        (acceptedVersion(before, after, label) and after.versions[0].releases.contains(b) and
          before.graph.input.legacy.contains(b)))),
      before.graph.holds.exists(b => not(childReady(before, b.child)) and not(before.graph.parked.contains(b.child)) and
        progressBoundary(after, b.task) > progressBoundary(before, b.task) and
        progressBoundary(after, b.task) >= b.at)
    }
  }
  pure def approved(w: WorkflowState): WorkflowState = w.with("info", w.info.with("drop", ""))
  pure def returnOutcome(w: WorkflowState, label: str, id: int): Outcome =
    if (label == "settle") settleOutcome(w, id) else if (label == "afterFix") afterFixOutcome(w, id)
    else if (label == "refuseMerge") refuseOutcome(w, id) else if (label == "returnByOwner") ownerReturnOutcome(w, id)
    else { next: w, returned: Set(), rounds: Set() }
  // R7, R25 and the Design: each return of a task counts once, a review round where a report of it requests changes,
  // and each next change once; at the deployment's counts the owner is told and the agents prompted; a count stops
  // no task. The returns that the approved text makes at this act are the expectation, whatever rule the run drops.
  pure def returnBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = {
    val expected = returnOutcome(approved(before), label, a.id)
    val b = after.info.bounds
    val ts = after.info.tasks.intersect(before.returns.keys())
    or {
      // Audit the causal reports directly, not settleOutcome/afterFixOutcome: a review that fails a target whose
      // return waits at a fix must survive that report barrier, including a report joining already queued rework.
      label == "settle" and reportBatch(before, a.id).exists(u => failedIn(before, u).exists(s =>
        roleOf(before, s) == Review and before.rep.get(s).failed.exists(t =>
          before.fix.get(t).st != "none" and after.fix.get(t).st != "none" and
          not(after.fix.get(t).reviews.contains({
            step: s, stepRun: before.graph.runs.get(task(before, s)), target: t, runId: reportRun(before, s, t),
            rd: before.rep.get(s).rd, agent: agent(before, s)
          }))))),
      before.fix.keys().exists(t => {
        val f = before.fix.get(t)
        val settling = (label == "afterFix" and a.id == t) or
          (label == "settle" and f.st == "drain" and reportBatch(before, a.id).contains(t))
        (after.fix.get(t).st != "none" and not(f.reviews.subseteq(after.fix.get(t).reviews))) or
          (settling and f.reviews != Set() and after.fix.get(t).st == "none" and after.phase.get(t) != Stopped and
            (after.returns.get(t) != before.returns.get(t) + 1 or after.rounds.get(t) != before.rounds.get(t) + 1))
      }),
      ts.exists(t => after.returns.get(t) != before.returns.get(t) + countIf(expected.returned.contains(t)) or
        after.rounds.get(t) != before.rounds.get(t) +
          countIf(expected.returned.contains(t) and expected.rounds.contains(t)) or
        (b.hookEvery > 0 and 1.to(after.returns.get(t)).exists(n =>
          n % b.hookEvery == 0 and not(after.thresholds.contains((t, "hook", n))))) or
        (b.reviewCap > 0 and after.rounds.get(t) >= b.reviewCap and
          not(after.thresholds.contains((t, "review-cap", b.reviewCap)))) or
        (expected.returned.contains(t) and after.phase.get(t) == Stopped)),
      after.generation.keys().exists(i => after.generation.get(i) != before.generation.get(i) +
        countIf(label == "nextChange" and a.id == i)),
      b.reviewCap > 0 and after.generation.keys().exists(i => 1.to(after.generation.get(i)).exists(g =>
        g % b.reviewCap == 0 and not(after.thresholds.contains((i, "next-change", g)))))
    }
  }
  // R22 and the Design: the next change runs new work of the same issue once no task runs and each merger ended,
  // takes every waiting cause, and returns no done work.
  pure def nextChangeOk(before: WorkflowState, after: WorkflowState, i: int): bool = {
    val n = nextTask(before, i, before.generation.get(i))
    and {
      actualMerged(before, i), ownTasks(before, i).forall(t => before.phase.get(t) == Done),
      before.mergers.intersect(ownTasks(before, i)) == Set(), waitingIn(before, i) != Set(), n != -1,
      after.present == before.present.union(before.info.addBranch.get(n)), after.phase.get(n) == Wait, not(before.present.contains(n)),
      before.info.tasks.forall(t => after.phase.get(t) == before.phase.get(t)),
      after.graph.issueOf.get(n) == i, after.graph.origins.get(n)._1 == i,
      waitingIn(after, i) == Set(), after.graph.origins == before.graph.origins,
      waitingDefects(before).filter(d => d.issue != i).subseteq(waitingDefects(after)),
      before.defects.filter(d => d.state == "waiting" and d.issue == i).forall(d =>
        after.defects.contains(d.with("state", "next").with("at", before.generation.get(i))
          .with("work", before.info.addBranch.get(n).mapBy(t => before.graph.runs.get(t)))))
    }
  }
  // R22, R23 and the Design: a defect keeps its identity, and changes state only by its own act: a return carries it
  // (`returned`), a selected task takes it (`taken`), a next change takes it (`next`), or its cause disappears
  // (`gone`). So it never gets both a return and a next change.
  pure def defectsBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = {
    val ids = before.defects.map(d => d.id)
    or {
      before.defects.exists(d => not(after.defects.exists(e => e.id == d.id and e.issue == d.issue and
        e.kind == d.kind and e.task == d.task and e.runId == d.runId and e.check == d.check and e.by == d.by))),
      before.defects.exists(d => after.defects.exists(e => e.id == d.id and e.state != d.state and not(or {
        d.state == "waiting" and e.state == "returned" and label == "refuseMerge" and d.task == a.id,
        d.state == "waiting" and e.state == "taken" and acceptedVersion(before, after, label) and
          after.versions[0].takes.keys().contains(d.id) and after.present.exclude(before.present).contains(e.at),
        d.state == "waiting" and e.state == "next" and label == "nextChange" and d.issue == a.id and
          e.at == before.generation.get(d.issue),
        d.state == "waiting" and e.state == "gone" and causeGone(after, d),
        d.state == "next" and e.state == "gone" and label == "endNextChange" and d.issue == a.id and causeGone(after, d),
        openRequest(d) and e.state == "gone" and d.by == "person" and label == "manualClose" and d.issue == a.id,
        d.kind == "request" and d.state == "next" and acceptedVersion(before, after, label) and
          before.present.exclude(after.present).contains(nextTask(before, d.issue, d.at)) and
          e.state == (if (d.by == "person") "waiting" else "gone"),
        openRequest(d) and e.state == "delivered" and label == "merge" and
          after.graph.merged.exclude(before.graph.merged).exists(m => m.task == a.id and deliveredBy(d, m))
      }))),
      label == "refuseMerge" and after.phase.get(a.id) != Stopped and waitingDefects(before).exists(d =>
        d.kind == "role" and d.task == a.id and after.defects.exists(e => e.id == d.id and e.state == "waiting")),
      after.defects.exists(e => not(ids.contains(e.id)) and
        (e.state != "waiting" and not(label == "requestNewWork" and e.state == "run") or
          (if (e.kind == "check") e.issue != e.check._1
           else if (e.kind == "request") e.issue != a.id
           else if (e.kind == "production") not(lookIssues(before, e.task).contains(e.issue))
           else e.issue != mergeIssue(before, e.task)) or
          (e.kind == "late" and e.runId != reportRun(before, a.id, e.task)))),
      label == "proposeVersion" and acceptedVersion(before, after, label) and before.defects.exists(d =>
        d.kind == "request" and d.state == "next" and
          before.present.exclude(after.present).contains(nextTask(before, d.issue, d.at)) and
          not(after.defects.exists(e => e.id == d.id and e.state == (if (d.by == "person") "waiting" else "gone")))),
      label == "manualClose" and before.defects.exists(d => d.issue == a.id and openRequest(d) and d.by == "person" and
        not(after.defects.exists(e => e.id == d.id and e.state == "gone"))),
      label == "merge" and before.defects.exists(d => openRequest(d) and
        after.graph.merged.exclude(before.graph.merged).exists(m => m.task == a.id and deliveredBy(d, m)) and
        not(after.defects.exists(e => e.id == d.id and e.state == "delivered")))
    }
  }
  // Independent provenance audit: retained canonical units and actual merge/commit records determine classification.
  pure def actualMerged(w: WorkflowState, i: int): bool = {
    val units = w.graph.origins.keys().filter(t => ancestry(w.graph, mergeIssue(w, t)).contains(i))
    w.graph.merged.exists(e => e.subjects.contains(i)) or units.exists(t => w.merges.get(t) > 0) or
      w.mainSet.exists(c => roleOf(w, commitStep(w, c)) == Impl and units.contains(task(w, commitStep(w, c))))
  }
  pure def requestScope(w: WorkflowState, i: int): Set[int] =
    w.present.union(w.graph.input.sources.keys().filter(t => w.graph.issueOf.get(t) == i and
      w.graph.unplanned.contains(i))).filter(t => ancestry(w.graph, mergeIssue(w, t)).contains(i))
  pure def requestBroken(before: WorkflowState, after: WorkflowState, a: Args): bool = {
    val scope = requestScope(before, a.id)
    val merged = actualMerged(before, a.id)
    val requested = before.graph.requests.filter(r => requestArgs(r) == a)
    val parent = before.graph.containment.get(a.id)
    val expectedParent = if (parent != -1 and a.parent == 0 and a.push) -1 else parent
    val reopened = if (merged) Set(a.id) else scope.map(t => mergeIssue(before, t)).union(Set(a.id))
    or {
      requested.size() != 1, not(before.closed.contains(a.id)), after.closed.contains(a.id),
      after.graph.requests != before.graph.requests.exclude(requested),
      after.closed != before.closed.exclude(reopened), after.graph.closes != before.graph.closes,
      after.graph.containment.get(a.id) != expectedParent,
      before.graph.containment.keys().exclude(Set(a.id)).exists(i =>
        before.graph.containment.get(i) != after.graph.containment.get(i)),
      after.writes != before.writes, after.head != before.head, after.mainSet != before.mainSet,
      after.graph.authors != before.graph.authors, after.passes != before.passes,
      after.merges != before.merges, after.retros != before.retros, after.nfail != before.nfail,
      after.graph.origins != before.graph.origins, after.graph.dispositions != before.graph.dispositions,
      after.graph.archives != before.graph.archives, after.generation != before.generation,
      after.info != before.info, after.graph.definition != before.graph.definition,
      before.phase.keys().exists(t => after.graph.runs.get(t) != before.graph.runs.get(t) +
        countIf(not(merged) and scope.contains(t))),
      before.phase.keys().exclude(if (merged) Set() else scope).exists(t => before.phase.get(t) != after.phase.get(t)),
      not(merged) and scope.exists(t => after.phase.get(t) != Wait or after.pos.get(t) != -1),
      after.defects.exclude(before.defects).size() != 1 or after.defects.exclude(before.defects).exists(d =>
        d.kind != "request" or d.issue != a.id or d.by != a.res or d.state != (if (merged) "waiting" else "run") or
        d.work != (if (merged) Map() else scope.mapBy(t => after.graph.runs.get(t)))),
      not(merged) and before.graph.commissioned.keys().exclude(reopened).exists(j =>
        before.graph.commissioned.get(j) != after.graph.commissioned.get(j)),
      not(merged) and scope.exists(t => not(after.graph.history.exists(h =>
        h.task == t and h.runId == before.graph.runs.get(t) and h.phase == before.phase.get(t) and
        h.pos == before.pos.get(t) and h.head == before.head.get(t) and
        h.revisions == before.graph.revisions.get(t) and h.start == before.startHead.get(t) and
        h.base == before.base.get(t) and h.fix == before.fix.get(t) and
        h.required == requiredAt(before, t, before.graph.runs.get(t)) and
        h.implementation == before.info.implTasks.contains(t) and
        h.needs == before.graph.needs.get(t) and h.parts == before.graph.parts.get(t) and
        h.holds == before.graph.holdsRead.keys().filter(b => b.task == t).mapBy(b => before.graph.holdsRead.get(b)) and
        h.states == stepsOf(before, t).mapBy(s => before.sst.get(s)) and
        h.reports == stepsOf(before, t).mapBy(s => before.rep.get(s)) and
        h.agents == stepsOf(before, t).mapBy(s => agent(before, s)) and
        h.writes == stepsOf(before, t).mapBy(s => before.writes.get(s)) and
        h.failures == stepsOf(before, t).mapBy(s => before.nfail.get(s)) and
        h.merges == before.merges.get(t) and h.retros == before.retros.get(t) and
        h.merger == before.mergers.contains(t) and h.retroRunning == before.retroRunning.contains(t) and
        h.passes == before.passes.filter(p => (p.target == t and p.runId == before.graph.runs.get(t)) or
          (stepsOf(before, t).contains(p.step) and p.stepRun == before.graph.runs.get(t))))))
    }
  }
  pure def runBoundary(before: WorkflowState, after: WorkflowState, label: str, a: Args, t: int): bool =
    label == "requestNewWork" and before.closed.contains(a.id) and not(actualMerged(before, a.id)) and
      requestScope(before, a.id).contains(t) and after.graph.runs.get(t) == before.graph.runs.get(t) + 1 and
      after.graph.history.exists(h => h.task == t and h.runId == before.graph.runs.get(t) and h.phase == before.phase.get(t)) and
      (before.phase.get(t) != Done or after.graph.doneRuns.contains((t, before.graph.runs.get(t))))
  // R13, R22, R23 and the Design: agreed checks keep their scope. A production look opens at an actual merge of an
  // issue that has one. A later check result reopens only that issue's unobserved merged looks, creating no pass.
  // Failed evidence, the close, the next change and the defects keep their lifecycle. After the close a failure
  // tells the controller, and only a request for new work on merged work reopens the issue.
  pure def verificationBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = {
    val merged = after.info.tasks.filter(t => after.merges.get(t) > before.merges.get(t))
    val expectedMerges = merged.map(t => mergeRecord(before, t))
    val looks = expectedMerges.filter(e => e.requiring != Set()).map(e => e.task)
    val key = (a.id, a.ret)
    // Audit actual effects, without canCheckEvidence, canProductionEvidence or the planted reopening rule.
    val reopened = if (label == "checkEvidence" and not(issueClosed(before, a.id)) and Set("pass", "fail").contains(a.res))
      before.graph.productionEnded.filter(t => before.graph.production.contains(t) and before.merges.get(t) > 0 and
        before.graph.merged.exists(e => e.task == t and e.requiring.contains(a.id))) else Set()
    val ended = if (label == "productionEvidence" and a.res == "none") Set(a.id) else Set()
    or {
      before.graph.checks != after.graph.checks,
      after.graph.closes.keys().exists(i => after.graph.closes.get(i) !=
        (if (label == "close" and a.id == i) before.graph.closes.get(i).append("automatic")
        else if (label == "manualClose" and a.id == i) before.graph.closes.get(i).append("person")
        else before.graph.closes.get(i))),
      after.graph.personMayClose.keys().exists(i => after.graph.personMayClose.get(i) !=
        before.graph.personMayClose.get(i) + countIf(label == "requestNewWork" and a.id == i and a.res == "person") -
          countIf(label == "manualClose" and a.id == i) -
          before.defects.filter(d => d.issue == i and d.by == "person" and openRequest(d) and
            after.defects.exists(e => e.id == d.id and e.state == "delivered")).size()),
      not(before.graph.merged.subseteq(after.graph.merged)),
      after.graph.merged.exclude(before.graph.merged) != expectedMerges,
      not(before.graph.production.subseteq(after.graph.production)),
      after.graph.production.exclude(before.graph.production) != looks,
      after.graph.productionEnded != before.graph.productionEnded.exclude(reopened).union(ended),
      label == "checkEvidence" and after.graph.productionPasses != before.graph.productionPasses,
      label == "productionEvidence" and (not(before.graph.production.contains(a.id)) or
        before.merges.get(a.id) == 0 or before.graph.productionEnded.contains(a.id) or
        before.graph.productionPasses.contains(a.id)),
      label == "checkEvidence" and a.res != "pass" and after.graph.checkPasses.contains(key),
      label == "checkEvidence" and a.res == "fail" and not(issueClosed(before, a.id)) and actualMerged(before, a.id) and
        not(after.notices.contains((a.id, "check-failed")) and
          waitingDefects(after).exists(d => d.kind == "check" and d.check == key)),
      label == "productionEvidence" and a.res == "fail" and lookIssues(before, a.id).exists(i =>
        not(issueClosed(before, i)) and not(after.notices.contains((i, "production-failed")) and
          waitingDefects(after).exists(d => d.kind == "production" and d.task == a.id and d.issue == i))),
      before.closed.exclude(after.closed) != Set() and label != "requestNewWork",
      label == "requestNewWork" and requestBroken(before, after, a),
      label == "checkEvidence" and issueClosed(before, a.id) and a.res == "fail" and
        not(after.notices.contains((-1, "failed-after-close"))),
      label == "productionEvidence" and a.res == "fail" and lookIssues(before, a.id).exists(i => issueClosed(before, i)) and
        not(after.notices.contains((-1, "failed-after-close"))),
      label == "checkEvidence" and issueClosed(before, a.id) and a.res == "fail" and after.defects != before.defects,
      label == "nextChange" and not(nextChangeOk(before, after, a.id)),
      after.graph.issues.keys().exists(i => {
        val n = nextTask(after, i, after.generation.get(i))
        if (n == -1) false else actualMerged(after, i) and not(issueClosed(after, i)) and waitingIn(after, i) != Set() and
          not(after.present.contains(n)) and needsAllow(after, n) and boundaryClear(after, n, 0) and
          ownTasks(after, i).forall(t => after.phase.get(t) == Done) and
          after.mergers.intersect(ownTasks(after, i)) == Set() and
          not(legionMoves(after).contains(("nextChange", arg(i))))
      }),
      defectsBroken(before, after, label, a)
    }
  }
  // R13 and the Design: the retro's agent is the actual current agent of the last implementation step, or the task's
  // owner where it has none.
  pure def expectedRetroAgent(w: WorkflowState, t: int): int =
    if (lastOf(w, t) == -1) authority(w, t) else agent(w, lastOf(w, t))
  // Independent scope audit: derive the expected exemption from current routes, commissioned executions and the
  // defect record itself, not closeEligible or completionDefectExempt's guards (and never from notice history).
  pure def defectExemptionBroken(w: WorkflowState): bool = {
    val waiting = waitingDefects(w)
    if (waiting == Set()) false else {
      val units = interruptions(w).map(x => x.unit)
      participating(w).exclude(w.closed).exists(i => {
        val refs = commissionedRefs(w, i)
        val active = activeIssues(w, i)
        val omitted = refs.keys().filter(t => units.contains(t) and refs.get(t) == w.graph.runs.get(t))
        waiting.filter(d => active.contains(d.issue)).exists(d => {
          val expected = if (d.kind != "role") false
            else if (not(units.contains(d.task))) false
            else if (not(refs.keys().contains(d.task))) false
            else refs.get(d.task) == w.graph.runs.get(d.task) and d.runId == w.graph.runs.get(d.task)
          completionDefectExempt(w, omitted, d) != expected
        })
      })
    }
  }

  // R2's External interruption, from its words. After each act Legion holds interrupted exactly the units whose
  // selected delivery or readiness wait a person's close made invalid (`interruptions`), none for its parentage alone,
  // and for as long as the route stays invalid, a resume included; each one's managing owner was told which closed
  // issue and which merge prevent its delivery; an interrupted unit is not closed, but by a person's own close of it;
  // and a resume changes nothing but its own budget, so it repairs no route.
  pure def interruptionBroken(before: WorkflowState, after: WorkflowState, label: str, a: Args): bool = or {
    after.graph.interrupted != interruptions(after),
    defectExemptionBroken(after),
    after.graph.interrupted.exists(x => not(after.graph.interruptNotices.exists(n =>
      n.to == executionManager(after, x.unit) and n.unit == x.unit and n.issue == x.issue and n.merge == x.merge))),
    not(before.graph.interruptNotices.subseteq(after.graph.interruptNotices)),
    after.graph.interruptNotices.exclude(before.graph.interruptNotices)
      .exists(n => n.to != executionManager(after, n.unit)),
    before.graph.interrupted.exists(x => {
      val i = mergeIssue(before, x.unit)
      after.closed.contains(i) and not(before.closed.contains(i)) and not(label == "manualClose" and a.id == i)
    }),
    label == "resumeAgents" and (not(sameExecution(before, after)) or
      after.graph.with("resumesLeft", before.graph.resumesLeft) != before.graph)
  }
  // Independent notice oracle. Fresh role reports must name the issue's owner in the recording move; any role
  // defect still waiting needs its own receipt. A previous defect's generic "told" marker cannot satisfy this.
  pure def defectNoticeBroken(before: WorkflowState, after: WorkflowState): bool = {
    val previous = before.defects.map(d => d.id)
    val reported = after.defects.filter(d => d.by == "role")
    reported.filter(d => not(previous.contains(d.id))).exists(d =>
      not(after.graph.defectNotices.contains({ defect: d.id, to: before.graph.manager.get(d.issue) }))) or
        reported.filter(d => d.state == "waiting").exists(d =>
          not(after.graph.defectNotices.exists(n => n.defect == d.id)))
  }

  pure def broken(before: WorkflowState, after: WorkflowState, label: str, args: Args): Set[str] = {
    val ts = after.info.tasks
    val ss = after.info.steps
    val finished = ts.filter(t => before.phase.get(t) != Done and after.phase.get(t) == Done)
    val merged = ts.filter(t => after.merges.get(t) > before.merges.get(t))
    val newMain = after.mainSet.exclude(before.mainSet)
    val mergedUnits = behavior(after, newMain).map(c => (task(after, commitStep(after, c)), after.graph.commitRuns.get(c)))
    val overbroadWait = ts.exists(t => explicitStart(after, t) and not(canStartTask(after, t)))
    val checks = Set(
      ("attestedDone", finished.exists(t => after.info.implTasks.contains(t) and
        not(certificateRun(after, t, after.graph.runs.get(t), after.head.get(t))))),
      // Audit declared final-group reports, not completion guards or target-attestation certificates.
      // Step-free owners owe no step report; a sub-owner with declared steps owes every final joined member.
      ("lastStepPass", finished.exists(t => if (stepsOf(after, t) == Set()) false else
        lastGroup(after, t).exists(s => not(after.sst.get(s) == Reported and after.rep.get(s).ok and
          readHead(after, t).subseteq(after.rep.get(s).rd))))),
      ("attestedMerge", mergedUnits.exists(k => {
        val work = after.mainSet.filter(c => task(after, commitStep(after, c)) == k._1 and after.graph.commitRuns.get(c) == k._2)
        not(certificateRun(after, k._1, k._2, work))
      })),
      ("noOwnPass", after.passes.exclude(before.passes).exists(v => behavior(before, v.rd.exclude(before.mainSet))
        .exists(c => before.graph.authors.get(c) == v.agent))),
      ("oneStepPerAgent", not(distinctAgents(after))),
      ("onlyAllowedStarts", after.info.badDeclarations or
        (if (not(acceptedVersion(before, after, label))) false else before.info.tasks.exists(t =>
          before.phase.get(t) == Done and after.info.attesters.get(t).exclude(before.info.attesters.get(t)) != Set())) or
        (label == "startFix" and not(fixEligible(before, args.id))) or
        (label == "afterFix" and activeSteps(before).exists(s => task(before, s) == args.id)) or ss.exists(s => {
        val t = task(before, s)
        val acquired = before.sst.get(s) == Ready and after.sst.get(s) == Active
        val invalidFix = before.fix.get(t).st == "ended" or (openFix(before, t) and
          roleOf(before, s) == Impl and not(before.probe.get(t).contains(s)))
        (acquired and invalidFix) or (after.sst.get(s) == Ready and
          (before.sst.get(s) != Ready or label == "startTask") and not(allowedReady(before, after, s)))
      })),
      ("startOrder", ts.exists(t => before.phase.get(t) == Wait and after.phase.get(t) == Run and
        not(mayStart(before, t)))),
      ("mergeOrder", merged.exists(t => not(mergesItself(after, t)) or
        not(after.info.mergeNeeds.get(t).intersect(before.present)
          .forall(j => phaseAt(before, j, inputRun(before, t, j)) == Done)) or
        newMain != before.head.get(t).exclude(before.mainSet) or
        not(newMain.forall(c => after.info.subtree.get(t).union(after.info.upstream.get(t))
          .union(inputBindings(before, t).keys()).contains(task(after, commitStep(after, c)))))
      ) or finished.exists(t => mergesItself(after, t) and not(merged.contains(t)))),
      ("doneStays", not(before.graph.doneRuns.subseteq(after.graph.doneRuns)) or
        not(before.graph.history.subseteq(after.graph.history)) or before.phase.keys().exists(t =>
          (before.graph.runs.get(t) != after.graph.runs.get(t) or
            (before.phase.get(t) == Done and after.phase.get(t) != Done)) and
              not(runBoundary(before, after, label, args, t)))),
      // Removed steps retain their writes and role metadata. Every close audits each step that wrote in its scope,
      // including a person's close and steps of removed tasks or closed issues. A person's close does not lose a head
      // that is still retained on a task that was not removed, whether its issue is open or a person closed it: the
      // head waits for a real merge, replacement or R16 disposition. An automatic close still claims accounted work.
      // Keep the head in the audit: the exception checks its actual retention, and hides neither removal nor erasure.
      ("noLostWork", before.writes.keys().exists(s => after.writes.get(s) < before.writes.get(s)) or
        after.closed.exclude(before.closed).exists(i => {
          val active = activeIssues(after, i)
          val refs = commissionedRefs(after, i)
          after.writes.keys().filter(s => after.info.drop != "control-filter-removed" or after.info.steps.contains(s)).exists(s => {
            val t = task(after, s)
            val owned = active.contains(mergeIssue(after, t))
            val past = refs.keys().contains(t) and refs.get(t) < after.graph.runs.get(t)
            val n = if (owned) after.writes.get(s) else if (past) recordedWrites(pastRun(after, t, refs.get(t)), s) else 0
            val retained = closeKind(after, i) == "person" and after.present.contains(t) and
              (wOpenTask(after, t) or closeKind(after, mergeIssue(after, t)) == "person") and
              n > 0 and after.head.get(t).contains(commitAt(after, s, n))
            (owned or past) and not(retained) and roleOf(after, s) == Impl and n > 0 and
              not(after.mainSet.contains(commitAt(after, s, n))) and not(accounted(after, t))
          })
        })),
      // R7a: one fix for each check at each head, and each failure at the head goes to the fix that runs or waits.
      ("oneFixPerHead", (label == "startFix" and after.fix.get(args.id).checks.intersect(before.fixedAt) != Set()) or
        (label == "ciReport" and args.res == "fail" and openFix(before, ciTaskOf(before, args.id)) and
          not(before.fixedAt.contains(args.id)) and not(after.fix.get(ciTaskOf(before, args.id)).checks.contains(args.id)))),
      ("fixAlone", not(Set("endFix", "failFix").contains(label)) and ss.exists(s => after.writes.get(s) > before.writes.get(s) and
        before.fix.get(task(before, s)).st == "run")),
      ("oneRetroPerMerge", merged.exists(t => after.retros.get(t) - priorRetros(after, t) != after.merges.get(t)) or
        (label == "reportDefect" and before.phase != after.phase) or
        ts.exists(t => after.retros.get(t) > before.retros.get(t) and
          (after.retroAgent.get(t) != expectedRetroAgent(before, t) or not(after.retroRunning.contains(t))))),
      ("closeOnlyWhenDone", after.closed.exclude(before.closed).exists(i => closeKind(after, i) != "person" and {
        val issues = after.graph.issues.keys().filter(j => ancestry(after.graph, j).contains(i))
        val active = activeIssues(after, i)
        val refs = commissionedRefs(after, i)
        not(refs.keys().forall(t => phaseAt(after, t, refs.get(t)) == Done and
          (refs.get(t) != after.graph.runs.get(t) or currentCi(after, t, "pass")))) or
          after.defects.exists(d => active.contains(d.issue) and
            (d.state == "waiting" or (openRequest(d) and d.by == "person"))) or
          not(after.graph.checks.filter(k => issues.contains(k._1)).subseteq(after.graph.checkPasses)) or
          after.graph.checkFails.exists(k => issues.contains(k._1)) or
          issues.exists(j => j != 0 and after.graph.issues.get(j).view == -1 and not(after.graph.parked.contains(j)) and
            not(childReady(after, j))) or
          issues.exists(j => not(looksFor(after, j).subseteq(after.graph.productionPasses)))
      }) or (label != "checkEvidence" and after.graph.checkPasses != before.graph.checkPasses)),
      ("versionEditable", if (not(acceptedVersion(before, after, label))) false else
        deliveredEdits(before, after).exists(t => not(Set(Wait, Stopped).contains(before.phase.get(t))))),
      ("versionOwned", if (not(acceptedVersion(before, after, label))) false else {
        val old = before.versions[0].plan
        val now = after.versions[0]
        deliveredEdits(before, after).exists(t => authority(before, t) != now.owner) or
          taskIds(now.plan).exclude(taskIds(old)).union(after.present.exclude(before.present))
            .exists(t => authority(before, t) != now.owner)
      }),
      ("versionReferences", if (not(acceptedVersion(before, after, label))) false else
        not(referencesPresent(after.graph.definition) and parentsPresent(after.graph.definition, after.present))),
      ("identity", after.graph.executors.keys().exists(t => after.graph.executors.get(t).size() > 1 or
        after.graph.executors.get(t).contains(-1)) or after.graph.origins != before.graph.origins or after.info.badKeys or
        (label == "startTask" and before.graph.gated.contains(args.id) and before.graph.executors.get(args.id) == Set()) or
        before.graph.authors.keys().exists(c => before.graph.authors.get(c) != after.graph.authors.get(c)) or
        after.graph.commitRuns.keys().exists(c => after.graph.commitRuns.get(c) != c / commitStride(after)) or
        after.graph.origins.keys().exists(t => after.graph.origins.keys().exists(u =>
          t != u and after.graph.origins.get(t) == after.graph.origins.get(u))) or
        after.graph.input.aliases.keys().exists(k => after.graph.input.aliases.get(k) != k and
          after.graph.origins.keys().exists(t => after.graph.origins.get(t) == k)) or
        after.graph.issues.keys().exists(i => after.graph.issues.keys().exists(j => i != j and
          after.graph.issues.get(i).view != -1 and after.graph.issues.get(i).view == after.graph.issues.get(j).view)) or
        (label == "loseSession" and before.info.steps.filter(s => agent(before, s) == agent(before, args.id))
          .exists(s => not(after.notices.contains((task(before, s), "session-lost")))))),
      ("composedWaits", after.info.badComposition or overbroadWait or
        after.head.keys().exists(t => sameRepository(after, t, after.head.get(t)) != after.head.get(t)) or
        // R29: an interrupted or refused registration activates none of its changes.
        (label == "proposeVersion" and not(acceptedVersion(before, after, label)) and
          withoutRecoveryWitness(after.with("versions", before.versions).with("left", before.left)
            .with("notices", before.notices).with("graph", after.graph.with("refusals", before.graph.refusals))
            .with("measured", before.measured)) != withoutRecoveryWitness(before)) or
        (label == "interruptVersion" and withoutRecoveryWitness(after.with("versions", before.versions)
          .with("left", before.left).with("notices", before.notices).with("measured", before.measured)) !=
            withoutRecoveryWitness(before))),
      ("handoverAndClaims", managementBroken(before, after, label, args) or
        (label == "claim" and (before.info != after.info or before.present != after.present or
          before.graph.manager != after.graph.manager or before.graph.checks != after.graph.checks or
          before.graph.definition != after.graph.definition)) or
        after.graph.executors.keys().exists(t => after.graph.executors.get(t).size() > 1)),
      ("childWaitsAndReadiness", childBoundaryBroken(before, after, label, args) or
        (label == "subReport" and before.graph.unplanned.contains(childIssue(before.graph.input, args.id))) or
        before.info.sub.exists(t => Set(Last, Merging).contains(before.phase.get(t)) and
          readHead(before, t) != readHead(after, t) and Set(Last, Merging).contains(after.phase.get(t)) and label != "subReport") or
        overbroadWait),
      ("returnAccounting", returnBroken(before, after, label, args)),
      ("verificationLifecycle", verificationBroken(before, after, label, args)),
      ("defectNotice", defectNoticeBroken(before, after)),
      ("dispositionRetained", not(before.graph.archives.subseteq(after.graph.archives)) or
        before.graph.dispositions.keys().exists(t => not(after.graph.dispositions.keys().contains(t)) or
          before.graph.dispositions.get(t) != after.graph.dispositions.get(t))),
      ("externalInterruption", interruptionBroken(before, after, label, args)),
      // Every step makes the completion measure smaller: each state stores its own (`measured`).
      ("measure", not(lexLess(after.measured, before.measured)))
    )
    checks.filter(c => c._2).map(c => c._1)
  }
  // A certificate is captured when it becomes current, not when its notice is
  // delivered. A later write can otherwise hide a certificate before tell runs.
  // R24: each time a task is attested at a new head, Legion tells that head, also while a fix of the task is open, it
  // waits or it is under rework.
  pure def captureCertificates(before: WorkflowState, updated: WorkflowState): WorkflowState = {
    if (not(v40Rule(updated, "v-notify-head")) or (before.passes == updated.passes and
        before.head == updated.head and before.graph.revisions == updated.graph.revisions))
      updated
    else {
      val fresh = updated.info.tasks.filter(j =>
        Set(Run, Last, Merging, Done).contains(updated.phase.get(j)) and updated.info.attesters.get(j) != Set() and
        attestedAt(updated, j, updated.head.get(j)))
      updated.with("toTell", fresh.fold(updated.toTell, (m, j) => {
        val sent = updated.sent.get(j)
        val h = readHead(updated, j)
        if (sent.known and h.subseteq(sent.head)) m
        else m.setBy(j, queued => { known: true, head: queued.head.union(h) })
      }))
    }
  }
  // Superseded CI results and fix reservations cannot become current again:
  // each branch's commit set only grows. Retain snapshots only while a guard,
  // a repair, or a report can still read them.
  pure def normalize(before: WorkflowState, w: WorkflowState): WorkflowState = {
    val ts = w.info.tasks
    val ss = w.info.steps
    val liveGroup = ts.filter(t => w.phase.get(t) == Run and not(isSub(w, t)))
    val dormant = ts.filter(t => Set(Wait, Stopped).contains(w.phase.get(t)))
    val sameHead = ts.filter(t => readHead(before, t) == readHead(w, t))
    w.with("ci", w.info.ciTask.keys().mapBy(c => if (sameHead.contains(ciTaskOf(w, c))) w.ci.get(c) else "none"))
      .with("fixedAt", w.fixedAt.filter(c => sameHead.contains(ciTaskOf(w, c))))
      .with("base", ts.mapBy(t => if (liveGroup.contains(t)) w.base.get(t) else Set()))
      .with("probeBack", ts.mapBy(t => if (w.probe.get(t) == Set()) noProbe else w.probeBack.get(t)))
      .with("rep", ss.mapBy(s => {
        val t = task(w, s)
        val keepRead = position(w, s) == nGroups(w, t) - 1 or (w.info.attesting.contains(s) and
          (v40(w) or not(w.info.implTasks.contains(t)) or position(w, s) == w.pos.get(t)))
        if (dormant.contains(t)) noRep
        else if (keepRead) w.rep.get(s) else w.rep.get(s).with("rd", Set())
      }))
  }
  // normalize intentionally projects fixed-plan maps onto their domains. Version slots have a larger lifetime
  // domain: preserve inactive entries and fix reservations without changing normalization on accepted tasks.
  pure def retainSlots(candidate: WorkflowState, normalized: WorkflowState): WorkflowState =
    if (candidate.info.tasks == candidate.phase.keys() and
        candidate.info.steps == candidate.rep.keys()) normalized else normalized
      .with("ci", overlay(candidate.ci, normalized.ci))
      .with("base", overlay(candidate.base, normalized.base))
      .with("probeBack", overlay(candidate.probeBack, normalized.probeBack))
      .with("rep", overlay(candidate.rep, normalized.rep))
      .with("fixedAt", normalized.fixedAt.union(candidate.fixedAt.filter(c =>
        not(candidate.info.tasks.contains(ciTaskOf(candidate, c))))))
  pure def stalePass(w) = w.passes.exists(v => not(readHead(w, v.target).subseteq(v.rd)))
  pure def agentWait(w) = w.info.steps.exists(s => w.sst.get(s) == Ready and
    not(w.paused.contains(task(w, s))) and not(freeExcept(w, proposedAgent(w, s), Set())))
  action recordStep(candidate, label, args) = {
    val captured = captureCertificates(state, candidate)
    val normal = retainSlots(captured, normalize(state, captured)).with("tookHead", WITNESS_FLAGS and label == "takeHead")
      .with("nextChanged", WITNESS_FLAGS and label == "nextChange")
      .with("joinedReturn", WITNESS_FLAGS and label == "settle" and captured.joinedReturn)
    // With the reduction, a task whose last step just passed, at an unchanged head, holds the CI pass that may
    // have come while it ran (ciPassOnly), or none.
    val arrived = if (not(normal.info.reduce)) Set() else normal.info.tasks
      .filter(t => normal.phase.get(t) == Last and state.phase.get(t) != Last and
        checksOf(normal, t).forall(c => normal.ci.get(c) == "none") and
        readHead(normal, t) == readHead(state, t) and ciPassOnly(normal, t))
    // A step with no such task picks nothing at random, so that `quint test` runs each test once.
    if (arrived == Set()) applyStep(normal, label, args) else {
      nondet passed = arrived.powerset().oneOf()
      applyStep(normal.with("ci", passed.fold(normal.ci, (m, t) => checksOf(normal, t).fold(m, (n, c) => n.set(c, "pass")))),
        label, args)
    }
  }
  // No act of the workflow follows the close: `step` offers only the acts of POST_CLOSE (`enabledWork`), and a
  // test's other act after it is refused. Legion diagnoses the external interruptions of the state reached
  // (`diagnose`). The state reached stores its own measure (`measured`), the one measure each step computes.
  action applyStep(updated, label, args) = {
    val previous = state.defects.map(d => d.id)
    val reported = updated.defects.filter(d => d.by == "role" and not(previous.contains(d.id)))
    val told = if (reported == Set() or rule(updated, "defect-notice", false)) updated else
      updated.with("graph", updated.graph.with("defectNotices", updated.graph.defectNotices.union(
        reported.map(d => { defect: d.id, to: updated.graph.manager.get(d.issue) }))))
    val diagnosed = diagnose(told)
    val recovered = WITNESS_FLAGS and (state.interruptionRecovered or
      (acceptedVersion(state, diagnosed, label) and state.graph.interrupted.exists(x =>
        diagnosed.present.contains(x.unit) and wOpenTask(diagnosed, x.unit) and
          state.graph.interruptNotices.exists(n => n.unit == x.unit and n.issue == x.issue and n.merge == x.merge) and
          not(diagnosed.graph.interrupted.exists(y => y.unit == x.unit)))))
    val recoveredDefects = if (not(WITNESS_FLAGS) or not(acceptedVersion(state, diagnosed, label)))
      state.recoveredDefects else {
        val beforeUnits = interruptions(state).map(x => x.unit)
        val afterUnits = interruptions(diagnosed).map(x => x.unit)
        state.recoveredDefects.union(state.defects.filter(d =>
          d.kind == "role" and d.state == "waiting" and beforeUnits.contains(d.task) and
          diagnosed.versions[0].owner == executionManager(state, d.task) and
          d.runId == state.graph.runs.get(d.task) and diagnosed.present.contains(d.task) and
          wOpenTask(diagnosed, d.task) and not(afterUnits.contains(d.task)) and
          state.graph.defectNotices.exists(n => n.defect == d.id) and
          state.graph.interruptNotices.exists(n => n.unit == d.task)).map(d => d.id))
      }
    val observed = diagnosed.with("interruptionRecovered", recovered).with("recoveredDefects", recoveredDefects)
    val after = observed.with("measured", measure(observed))
    all {
      moveOpen(state, label, args),
      state' = after,
      viol' = viol.union(broken(state, after, label, args))
    }
  }

  // INFRA-6542 R2: Attestation
  invariant attestedDone = not(viol.contains("attestedDone"))
  invariant attestedMerge = not(viol.contains("attestedMerge"))
  invariant noOwnPass = not(viol.contains("noOwnPass"))
  // R7/R24: every declared final-group member passed at the task's current head and graph revisions.
  invariant lastStepPass = not(viol.contains("lastStepPass"))
  // INFRA-6542 R2: Agents
  invariant oneStepPerAgent = not(viol.contains("oneStepPerAgent"))
  invariant onlyAllowedStarts = not(viol.contains("onlyAllowedStarts"))
  // INFRA-6542 R2: Order
  invariant startOrder = not(viol.contains("startOrder"))
  invariant mergeOrder = not(viol.contains("mergeOrder"))
  invariant doneStays = not(viol.contains("doneStays"))
  // INFRA-6542 R2: Work
  invariant noLostWork = not(viol.contains("noLostWork"))
  // INFRA-6542 R2: Fixes
  invariant oneFixPerHead = not(viol.contains("oneFixPerHead"))
  invariant fixAlone = not(viol.contains("fixAlone"))
  // INFRA-6542 R2: Retro and close
  invariant oneRetroPerMerge = not(viol.contains("oneRetroPerMerge"))
  invariant closeOnlyWhenDone = not(viol.contains("closeOnlyWhenDone"))
  // R14/R16: separate, consumer-visible checks of accepted versions, including changes and removals.
  invariant versionEditable = not(viol.contains("versionEditable"))
  invariant versionOwned = not(viol.contains("versionOwned"))
  invariant versionReferences = not(viol.contains("versionReferences"))
  // R2: canonical units, complete composed waits, assignments and scoped child boundaries.
  invariant identity = not(viol.contains("identity"))
  invariant composedWaits = not(viol.contains("composedWaits"))
  invariant handoverAndClaims = not(viol.contains("handoverAndClaims"))
  invariant childWaitsAndReadiness = not(viol.contains("childWaitsAndReadiness"))
  invariant dispositionRetained = not(viol.contains("dispositionRetained"))
  // R2: External interruption.
  invariant externalInterruption = not(viol.contains("externalInterruption"))
  // R7, R25 and the Design: each return and next change counted once, with the deployment's notices, and no stop for
  // a count. R13, R22, R23 and the Design: agreed-check scope, production looks, failed evidence, the close, the next
  // change and the defects' lifecycle.
  invariant returnAccounting = not(viol.contains("returnAccounting"))
  invariant verificationLifecycle = not(viol.contains("verificationLifecycle"))
  // R2, Defect notice: reported role defects are noticed in their recording move, interrupted or not.
  invariant defectNotice = not(viol.contains("defectNotice"))
  // INFRA-6542 R2: Completion. State predicates, evaluated in every state including init. A unit in an external
  // interruption is outside Completion for as long as the interruption stands, and only that unit: an open issue is
  // at an end of its own only where it holds an interrupted unit and every other ordinary close obligation holds
  // (`closedOrInterrupted` and `closeEligible`). No state is stuck with no notice, and an interrupted unit counts as
  // told only through its interruption's notice.
  invariant completion = closedOrInterrupted(state) or stoppedAndTold(state) or workEnabled(state)
  invariant noSilentStuck = allClosed(state) or workEnabled(state) or
    ((state.notices != Set() or state.graph.interruptNotices != Set()) and interruptions(state).forall(x =>
      state.graph.interruptNotices.exists(n => n.to == executionManager(state, x.unit) and
        n.unit == x.unit and n.issue == x.issue and n.merge == x.merge)))
  // The owner's restart of each stopped task is among the moves offered, before the reduction picks the ones
  // `step` may take now (`enabledWork`), so that a reduced run that defers it keeps the property.
  invariant restartable = state.left.versions > 0 implies
    state.present.filter(t => wOpenTask(state, t) and state.phase.get(t) == Stopped)
      .forall(t => otherMoves(state).contains(("restart", arg(t))))
  // The twins: a property that v37 breaks on some plan (README.md, "Findings"), checked only on the setups
  // that name it (examples.qnt, FIXTURES), where it holds. A fault that breaks the property breaks
  // its twin on its fixture.
  def onFixtures(name: str, holds: bool): bool = not(state.info.twins.contains(name)) or holds
  invariant completionOnFixtures = onFixtures("completion", completion)
  invariant onlyAllowedStartsOnFixtures = onFixtures("onlyAllowedStarts", onlyAllowedStarts)
  invariant oneRetroPerMergeOnFixtures = onFixtures("oneRetroPerMerge", oneRetroPerMerge)
  invariant attestedMergeOnFixtures = onFixtures("attestedMerge", attestedMerge)
  // INFRA-6542 R2: Completion, as a safety property. `broken` records "measure" when a step does not make
  // the completion measure smaller (`measure`): a cycle of steps, or a step that changes nothing, breaks
  // it. Where it holds every run is finite and ends where nothing is enabled, with no fairness assumption;
  // where `completion` holds too, a run that cannot go on ends closed or stopped with its owner told.
  invariant measureDecreases = not(viol.contains("measure"))

  // The witnesses are plain definitions. Check `not(<witness>)` as an invariant and require a violation.
  // An invariant-only run does not require a witness to be reached.
  val didMerge = state.info.tasks.exists(t => state.merges.get(t) > 0)
  val didReturnAfterAttestation = state.announce != Set()
  val didFix = state.info.tasks.exists(t => state.fix.get(t).st == "ended" and state.fix.get(t).pushed)
  val didFixNoCommit = state.info.tasks.exists(t => state.fix.get(t).st == "ended" and not(state.fix.get(t).pushed) and
    not(state.fix.get(t).failed))
  val didStalePass = stalePass(state)
  val didSubReport = state.present.exists(t => isSub(state, t) and Set(Last, Merging, Done).contains(state.phase.get(t)))
  val didAddPart = state.present.exists(t => state.info.added.contains(t))
  val didStopAndRestart = state.restarted != Set()
  val didRestartedDone = state.restarted.exists(t => state.phase.get(t) == Done)
  val didClose = issueClosed(state, 0) and state.graph.closes.get(0).length() >
    (if (state.graph.input.initialClosed.keys().contains(0)) 1 else 0)
  val didNoticeFailed = state.notices.exists(n => n._2 == "attestation-failed")
  val didTakeHead = state.tookHead
  val didAgentWait = agentWait(state)
  val didRetro = state.info.tasks.exists(t => state.retros.get(t) > 0)
  val didMergeRefused = state.info.tasks.exists(t => state.left.mergeRefusals.get(t) < state.info.bounds.mergeRefusals)
  val didDefect = state.left.defects < state.info.bounds.defects
  val didDefectNotice = state.defects.exists(d => d.by == "role" and d.kind == "role" and
    state.graph.defectNotices.contains({ defect: d.id, to: state.graph.manager.get(d.issue) }))
  val didNextChange = state.nextChanged
  val didStopNoReturn = state.present.exists(t => state.phase.get(t) == Stopped and state.notices.contains((t, "no-return")))
  val didEarlyStart = state.present.exists(t => started(state, t) and state.early.get(t) != Set())
  val didJoinedReturn = state.joinedReturn
  val didSubstitute = state.info.steps.exists(s => state.subst.get(s) != -1)
  val didConfirm = state.info.tasks.exists(t => state.probe.get(t) != Set() and
    state.probe.get(t).forall(s => state.sst.get(s) == Reported and state.rep.get(s).ok))
  val didLateDefect = state.notices.exists(n => n._2 == "late-defect")
  val didVersion = state.versionChanged
  val didCancellation = issueClosed(state, 0) and closeKind(state, 0) == "automatic" and
    state.graph.dispositions.keys().exists(t => retainedCancellation(state, t, state.graph.dispositions.get(t)))
  val didDispositionRefused = state.notices.exists(n => n._2 == "version-refused") and
    state.writes.keys().exists(s => state.writes.get(s) > 0 and not(accounted(state, task(state, s))))
  val didQualifiedNeed = state.graph.acceptedRefs.exists(r =>
    state.info.tasks.contains(r.from) and started(state, r.from))
  val didCompositionRefused = state.graph.refusals != Set()
  val didHandover = state.graph.fence.keys().exists(i => state.graph.fence.get(i) > 0)
  val didSubsetClaim = state.graph.input.claims.exists(c => c.tasks.exists(t =>
    state.graph.grants.contains((t, c.requester)) and state.phase.get(t) == Done))
  val didCanonicalAdmission = state.graph.answers.exists(a => a.reason == "start-fenced") and
    state.graph.executors.keys().exists(t => state.graph.executors.get(t).size() == 1 and started(state, t))
  val didChildBoundary = state.graph.holds.exists(b => not(childReady(state, b.child)) and
    not(boundaryClear(state, b.task, b.at)))
  val didReadyBeforeVerification = state.graph.issues.keys().exists(i => i != 0 and
    state.graph.issues.get(i).view != -1 and childReady(state, i) and
    not(state.graph.checks.filter(k => k._1 == i).subseteq(state.graph.checkPasses)) and
    state.info.tasks.exists(t => state.info.needs.get(t).contains(state.graph.issues.get(i).view) and started(state, t)))
  val didLegacyScoped = state.graph.input.legacy != Set() and state.info.tasks.exists(t =>
    state.graph.input.legacy.forall(b => b.task != t) and started(state, t))
  val didCanonicalPart = state.info.tasks.exists(t => state.info.parent.get(t) != -1 and
    state.graph.issueOf.get(t) == childIssue(state.graph.input, state.info.parent.get(t)) and started(state, t))
  val didManualClose = didClose and closeKind(state, 0) == "person"
  val didSessionReplacement = state.graph.lossesLeft < state.graph.input.losses
  val didCanonicalize = state.graph.cutoversLeft < state.graph.input.cutovers
  val didOwnerOnly = state.info.composition.experiment == 2 and issueClosed(state, 0)
  val didTransfer = state.graph.dispositions.keys().exists(t =>
    validTransfer(state, t, state.graph.dispositions.get(t)) and state.present.contains(t) and
      state.graph.bindings.get(t) == state.graph.dispositions.get(t).binding)
  // External interruption: a unit that a person's close interrupted, whose managing owner was told, stands interrupted
  // no longer after a later version of its owner that selects a valid route.
  val didInterruptionRecovery = state.interruptionRecovered
  val didOwnDefectRecovery = state.defects.exists(d => state.recoveredDefects.contains(d.id) and
    d.kind == "role" and d.state == "next" and issueClosed(state, d.issue) and closeKind(state, d.issue) == "automatic" and
    state.present.contains(d.task) and phaseAt(state, d.task, d.runId) == Done and
    behavior(state, headAt(state, d.task, d.runId)).subseteq(state.mainSet) and
    d.work.keys().exists(t => state.graph.merged.exists(e =>
      e.task == t and e.units.contains((t, d.work.get(t))) and e.added != Set())))
}
