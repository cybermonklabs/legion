# Lines of the fallback census as fallback-census.sh hands them to fallback-census-judge.sh: the
# line store.TransactScoped writes for each committed fact (its type, `shared` or `exclusive` for
# the scope its first attempt asked for, its fallbacks' reasons, comma-separated, or `-`, and the
# reason it began exclusive, or `-`), after the package whose test binary wrote it. One string a
# line; run with jq -n -r. facts writes lines without the last field, which the judge reads as `-`.

# $n facts of $type in $package that began $began and took the fallbacks $reasons.
def facts($package; $type; $began; $reasons; $n):
  range($n) | [$package, $type, $began, $reasons] | join("\t");

# $n facts of $type in $package that began exclusive for the reason $start, with no fallback.
def started($package; $type; $start; $n):
  range($n) | [$package, $type, "exclusive", "-", $start] | join("\t");

# A census that passes: 323 facts of 25 types from the four packages. Every type the spec makes
# exclusive began exclusive. ClaimReady fell back on 3 of 63 (4.8%), DispatchIssue on 2 of 52
# (3.8%) and GateRegistered on 1 of 9 (fewer than 20). SignOff's one `placement` retry ran again
# under the same scope, so it did not fall back. PullRequestOpened's 8 `unrecorded` fallbacks and
# the `condition` fallbacks of BasePush and the synchronize, close and dequeue facts are R2's, which
# the judge leaves out.
def healthy:
  facts("./internal/daemon"; "ClaimReady"; "shared"; "-"; 60),
  facts("./internal/daemon"; "ClaimReady"; "shared"; "fence"; 3),
  facts("./internal/daemon"; "ListenerWake"; "shared"; "-"; 30),
  facts("./internal/daemon"; "PullRequestOpened"; "shared"; "-"; 10),
  facts("./internal/daemon"; "PullRequestOpened"; "shared"; "unrecorded"; 8),
  facts("./internal/daemon"; "BasePush"; "shared"; "-"; 5),
  facts("./internal/daemon"; "BasePush"; "shared"; "condition"; 4),
  facts("./internal/daemon"; "DaemonBooted"; "exclusive"; "-"; 20),
  facts("./internal/daemon"; "ChildAdoption"; "exclusive"; "-"; 2),
  facts("./internal/daemon"; "Handover"; "exclusive"; "-"; 3),
  facts("./internal/daemon"; "ReparentRead"; "exclusive"; "-"; 1),
  facts("./internal/daemon"; "ProjectResumed"; "exclusive"; "-"; 1),
  facts("./internal/workflow"; "SignOff"; "shared"; "-"; 40),
  facts("./internal/workflow"; "SignOff"; "shared"; "placement"; 1),
  facts("./internal/workflow"; "PullRequestSynchronized"; "shared"; "-"; 10),
  facts("./internal/workflow"; "PullRequestSynchronized"; "shared"; "condition"; 2),
  facts("./internal/workflow"; "PullRequestClosed"; "shared"; "-"; 5),
  facts("./internal/workflow"; "PullRequestClosed"; "shared"; "condition"; 1),
  facts("./internal/workflow"; "PullRequestDequeued"; "shared"; "-"; 2),
  facts("./internal/workflow"; "PullRequestDequeued"; "shared"; "condition"; 1),
  facts("./internal/admit"; "OwedPass"; "exclusive"; "-"; 12),
  facts("./internal/admit"; "ControllerTick"; "exclusive"; "-"; 9),
  facts("./internal/admit"; "DispatchConsumerPosition"; "exclusive"; "-"; 3),
  facts("./internal/admit"; "SignalDeadline"; "exclusive"; "-"; 2),
  facts("./internal/admit"; "P0BoundChanged"; "exclusive"; "-"; 1),
  facts("./internal/admit"; "RankDecisionRead"; "exclusive"; "-"; 4),
  facts("./internal/admit"; "RankExpired"; "exclusive"; "-"; 2),
  facts("./internal/admit"; "EntrySweep"; "exclusive"; "-"; 3),
  facts("./internal/admit"; "LingerDeadline"; "exclusive"; "-"; 2),
  facts("./internal/admit"; "TaskConfirmed"; "shared"; "-"; 15),
  facts("./internal/api"; "DispatchIssue"; "shared"; "-"; 50),
  facts("./internal/api"; "DispatchIssue"; "shared"; "needs exclusive"; 2),
  facts("./internal/api"; "GateRegistered"; "shared"; "-"; 8),
  facts("./internal/api"; "GateRegistered"; "shared"; "fence"; 1);

# HandoffComplete, a type the healthy census lacks, in ./internal/daemon: $plain facts that began
# shared and did not fall back, and $n that took the fallbacks $reasons.
def handoffs($plain; $reasons; $n):
  facts("./internal/daemon"; "HandoffComplete"; "shared"; "-"; $plain),
  facts("./internal/daemon"; "HandoffComplete"; "shared"; $reasons; $n);
