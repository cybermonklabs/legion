import Cores.Workflow.ProgressJoinedHeadWalk

namespace Workflow
open JHWalk

set_option maxHeartbeats 4000000 in
example (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := t }) :
    KeepsJHR { s, effects := [], «at» := t } (pullRequestEvent s t p) := by
  ok_unfold [Workflow.pullRequestEvent]
  repeat' kj_step
  trace_state
  all_goals sorry

end Workflow
