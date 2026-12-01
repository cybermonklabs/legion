# Non-conflict stall-notice model

This is the R4 model of the daemon's other actionable pull-request stalls, not a second Go model.
It imports `Record`, the standing phase and owner policy from [the conflict core](../stall-notice/stall_notice.qnt).
The [conflict model](../stall-notice/README.md) remains a separate manifest leg. This entry has a five-minute fast-check budget and a separate deep check.
Envoy's notifications to sessions outside Legion are outside this model's scope.

## Files and implementation

| File | What it states |
| --- | --- |
| `stall_notice_stalls.qnt` | Source observations, elapsed bounds, current debt, historical episodes, delivery, recipients and immutable receipts. |
| `stall_notice_stalls_checks.qnt` | CI/deep safety, receipt witnesses and stable-suffix temporal instances. |
| `stall_notice_stalls_test.qnt` | 99 cause/phase histories and 26 targeted ordered histories. |
| `stall_notice_stalls_replay.qnt` | Trace sources consumed by the actual daemon's delivery and read replays. |
| `stall_notice_stalls_ci_replay.qnt` | One fixed-seed batch containing every fast delivery/read history, with an explicit case label. |
| `stall_notice_r4_profile.qnt` | Each independent safety scenario, for reproducible state counts. |
| `faults/` | 28 planted faults of the shared R4 protocol, never an alternate expected Go transition model. |

`publishProgress` and `progressArrives` state Envoy's accepted partial check progress and workflow `checkProgress`.
`observe`, `clock`, `secondNull`, `partialRead` and `wholeRead` state `check_start.go`, `merge_state_stall.go` and daemon `stall_notice.go`.
`queueRead`, `queueMerged` and `queueUnmerged` state `merge_queue_removal.go`.
`tell`, `launch`, `ready`, `move`, `deliver` and `endRetired` state workflow `stall_notice.go`, daemon `stall_notice.go`, `StallNoticeAt`, `StallNoticeEnded` and the outbox terminal callbacks.
`readObservesClose` applies the reader's actual lifecycle fact; startup/handoff acquisition uses the durable row that `readIssuesAtStart` or `handOff` creates.
The missing-check replays first apply a real head, boot or reopen observation and compare the producer's actual row, arming record and 883-second deadline; no replay creates that read itself.
`appMismatch`, `appRecheck` and `matchingApp` retain an unresolved App-specific context's run basis across distinct successor rows, then cancel it only when the required App's authoritative run appears.
`acceptForwards` is independent of owner availability: a live owner can receive no confirmed forward, leaving the same notice row owed.
The replay probe catalogue names every action's production fence or explicit environment/scheduler boundary; an injected unknown action and an empty-source control must fail.

## Claims

“Told” means delivery to a live addressed session, not a queued row.
Actionable rows cancel when their cause, head, open life or generation ends; accepted historical close/acquisition warnings retain their episode after recovery.
In `awaiting_children`, actionable debt stays unassigned until return; it is not immediate architect delivery. Historical warnings still address the architect.
Every row below belongs to the deep phase/hold domain. Deep retains all 125 committed ordered histories; fast selects twenty of them.
The fast exhaustive and temporal checks use the smaller domains listed under “Premises, differences and finite bounds”; they do not exhaustively establish every phase row.

| Phase | Cause | Who is told | By what | When | How many times | Who is not told | Properties | Witnesses |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| admitted | checks-failed | architect | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| awaiting_children | checks-failed | nobody during the wait; returning standing owner | held stall role_message | accepted partial progress, sibling may run forever; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| planning | checks-failed | planner | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| implementing | checks-failed | implementer | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| testing | checks-failed | tester | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| reviewing | checks-failed | reviewer | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| accepting | checks-failed | architect | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| retro | checks-failed | implementer | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| merging | checks-failed | merger | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| held at a standing phase | checks-failed | standing phase owner | held stall role_message | accepted partial progress, sibling may run forever | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksFailed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksFailed` |
| admitted | checks-missing | architect | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| awaiting_children | checks-missing | nobody during the wait; returning standing owner | held stall role_message | whole current-open-life read eligible at 883 s; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| planning | checks-missing | planner | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| implementing | checks-missing | implementer | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| testing | checks-missing | tester | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| reviewing | checks-missing | reviewer | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| accepting | checks-missing | architect | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| retro | checks-missing | implementer | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| merging | checks-missing | merger | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| held at a standing phase | checks-missing | standing phase owner | held stall role_message | whole current-open-life read eligible at 883 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ChecksMissing`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessChecksMissing` |
| admitted | mergeable-null | architect | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| awaiting_children | mergeable-null | nobody during the wait; returning standing owner | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| planning | mergeable-null | planner | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| implementing | mergeable-null | implementer | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| testing | mergeable-null | tester | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| reviewing | mergeable-null | reviewer | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| accepting | mergeable-null | architect | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| retro | mergeable-null | implementer | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| merging | mergeable-null | merger | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| held at a standing phase | mergeable-null | standing phase owner | held stall role_message | two actual null reads ≥90 s apart, or one null aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Null`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessNull` |
| admitted | merge-state-unread | architect | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| awaiting_children | merge-state-unread | nobody during the wait; returning standing owner | held stall role_message | first failed known-head read aged 1800 s; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| planning | merge-state-unread | planner | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| implementing | merge-state-unread | implementer | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| testing | merge-state-unread | tester | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| reviewing | merge-state-unread | reviewer | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| accepting | merge-state-unread | architect | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| retro | merge-state-unread | implementer | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| merging | merge-state-unread | merger | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| held at a standing phase | merge-state-unread | standing phase owner | held stall role_message | first failed known-head read aged 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Unread`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessUnread` |
| admitted | merge-evidence-incomplete | architect | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| awaiting_children | merge-evidence-incomplete | nobody during the wait; returning standing owner | held stall role_message | computed answer with required evidence absent for 1800 s; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| planning | merge-evidence-incomplete | planner | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| implementing | merge-evidence-incomplete | implementer | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| testing | merge-evidence-incomplete | tester | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| reviewing | merge-evidence-incomplete | reviewer | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| accepting | merge-evidence-incomplete | architect | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| retro | merge-evidence-incomplete | implementer | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| merging | merge-evidence-incomplete | merger | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| held at a standing phase | merge-evidence-incomplete | standing phase owner | held stall role_message | computed answer with required evidence absent for 1800 s | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Incomplete`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessIncomplete` |
| admitted | behind | architect | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| awaiting_children | behind | nobody during the wait; returning standing owner | held stall role_message | standing current-head approval and observed BEHIND; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| planning | behind | planner | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| implementing | behind | implementer | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| testing | behind | tester | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| reviewing | behind | reviewer | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| accepting | behind | architect | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| retro | behind | implementer | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| merging | behind | merger | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| held at a standing phase | behind | standing phase owner | held stall role_message | standing current-head approval and observed BEHIND | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Behind`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessBehind` |
| admitted | draft | architect | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| awaiting_children | draft | nobody during the wait; returning standing owner | held stall role_message | standing current-head approval and observed DRAFT; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| planning | draft | planner | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| implementing | draft | implementer | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| testing | draft | tester | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| reviewing | draft | reviewer | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| accepting | draft | architect | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| retro | draft | implementer | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| merging | draft | merger | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| held at a standing phase | draft | standing phase owner | held stall role_message | standing current-head approval and observed DRAFT | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4Draft`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDraft` |
| admitted | review-requested | architect | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| awaiting_children | review-requested | nobody during the wait; returning standing owner | held stall role_message | standing current-head approval and complete BLOCKED with positive request count; retain unassigned until ReturnFromChildren | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | architect fallback during awaiting_children; previous owner | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| planning | review-requested | planner | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| implementing | review-requested | implementer | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| testing | review-requested | tester | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| reviewing | review-requested | reviewer | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| accepting | review-requested | architect | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| retro | review-requested | implementer | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| merging | review-requested | merger | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| held at a standing phase | review-requested | standing phase owner | held stall role_message | standing current-head approval and complete BLOCKED with positive request count | once per cause/detail, head and continuous episode; again at a later launch of its credited owner | other phase workers; stale head or resolved actionable debt | `r4ReviewRequested`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessReviewRequested` |
| admitted | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| awaiting_children | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| planning | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| implementing | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| testing | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| reviewing | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| accepting | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| retro | dequeued | nobody | original merge_queue_removal; held fallback after terminal attempt | not standing merging: no removal is owed | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| merging | dequeued | merger only | original merge_queue_removal; held fallback after terminal attempt | observed dequeue; queue read succeeds or five attempts finish | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| held at a standing phase | dequeued | merger only | original merge_queue_removal; held fallback after terminal attempt | observed dequeue; queue read succeeds or five attempts finish | once per source event/row, including a replacement merger; no replay after receipt | architect and all non-merger workers; a merged/head-moved removal | `r4Dequeued`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessDequeued` |
| admitted | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| awaiting_children | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| planning | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| implementing | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| testing | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| reviewing | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| accepting | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| retro | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| merging | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| held at a standing phase | closed-unmerged | owning architect | historical Notice | accepted close webhook or matching lifecycle read | once per accepted close episode | phase worker; later recovery does not retract queued history | `r4Closed`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessClosed` |
| admitted | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| awaiting_children | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| planning | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| implementing | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| testing | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| reviewing | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| accepting | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| retro | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| merging | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |
| held at a standing phase | acquisition-unavailable | owning architect | historical Notice | startup/handoff acquisition first failure aged 1800 s | once per coalesced acquisition; no invented head | phase worker; later recovery does not retract queued history | `r4Acquisition`, `r4Owner`, `r4Once`, `r4Evidence`, `r4Told` | `r4WitnessAcquisition` |

| Property | Kind | Claim | Evidence |
| --- | --- | --- | --- |
| `r4ChecksFailed` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessChecksFailed` |
| `r4ChecksMissing` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessChecksMissing` |
| `r4Null` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessNull` |
| `r4Unread` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessUnread` |
| `r4Incomplete` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessIncomplete` |
| `r4Behind` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessBehind` |
| `r4Draft` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessDraft` |
| `r4ReviewRequested` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessReviewRequested` |
| `r4Dequeued` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessDequeued` |
| `r4Closed` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessClosed` |
| `r4Acquisition` | hold | The R4 delivery, evidence, episode, phase and cancellation claims for this cause. | `r4WitnessAcquisition` |
| `r4Owner` | hold | Held debt names the standing owner; historical warnings name the owning architect. | `r4WitnessChecksFailed` |
| `r4Once` | hold | Immutable receipts reject repeat delivery in one launch and a second owner for one episode. | `r4WitnessChecksFailed` |
| `r4Evidence` | hold | No actionable row without its observation, full required evidence and elapsed bound; obsolete entries cancel. | `r4WitnessChecksFailed` |
| `r4Delivery` | hold | An applicable row to a live addressed role is confirmed on an unpaused run when the holder accepts it; an unconfirmed forward keeps the row without crediting a receipt. | `r4WitnessChecksFailed` |
| `r4ParentWait` | hold | Awaiting-children retains actionable debt with no assigned recipient. | `r4WitnessChecksFailed` |
| `r4PartialNotSettled` | hold | A failed context beside a running sibling creates no settlement. | `r4WitnessChecksFailed` |
| `r4ReceiptNotQueue` | hold | A queued row is not a receipt. | `r4WitnessChecksFailed` |
| `r4Ready` | hold | Every eligible unqueued episode remains owed. | `r4WitnessChecksFailed` |
| `r4Told` | hold, temporal | Every stable cause eventually reaches its named recipient under the R4 fairness premises. | `r4WitnessChecksFailed` |
| `r4WithoutPublish` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutEvents` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutReads` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutClock` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutBounds` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutDelivery` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutOwner` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutResume` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4WithoutParent` | violate, temporal | Removing only this named R4 fairness premise admits an untold trace. | `r4Told` |
| `r4EngineAgrees` | hold, Go | Quint histories project to actual workflow facts, records, rows and fences. | `r4EngineAgrees` |
| `r4DeliveryAgrees` | hold, Go | Actual durable delivery and terminal callbacks agree with the Quint trace. | `r4DeliveryAgrees` |
| `r4ReadsAgree` | hold, Go | Actual source-created read debt and exact clock boundaries agree with the Quint trace. | `r4ReadsAgree` |
| `r4ReadmeNamesEveryClaim` | hold, Go | Every phase/cause row and registered property has valid evidence; row/property mutations must fail. | `r4ReadmeNamesEveryClaim` |
| `r4AppReadDebt` | hold | Each unresolved same-basis App read still owes a distinct delayed successor. | `r4WitnessAppRechecked` |
| `r4WithoutAcceptance` | violate, temporal | A live owner and fair outbox can remain untold if forwards never obtain confirmation. | `r4WitnessRetriedForward` |
| `r4ModelControls` | hold, Go | Omitting the actual check-start enqueue fails both workflow and read replays; unchanged sources pass. | `r4ModelControls` |

## Premises, differences and finite bounds


`stall_notice_stalls.qnt` reuses the conflict model’s `Record`, `ownerOf`, `roleFor` and phase names.
The modules in `stall_notice_stalls_checks.qnt` check R4 independently.
The separate `stall-notice` manifest entry retains every conflict claim, witness, fault and control.

`r4Told` assumes a stable actionable cause (for dequeue, standing merging), subject to each premise below.
Every removal retains the other nine premises.

| Premise | What is eventually supplied | Removal control |
| --- | --- | --- |
| Progress publication | A failed required check's accepted partial progress is published. | `r4WithoutPublish` |
| Source observation | An event or read observes the cause and lifecycle. | `r4WithoutEvents` |
| Owed reads | Queue reads and complete evidence eventually answer. | `r4WithoutReads` |
| Clock | The elapsed-bound regions advance. | `r4WithoutClock` |
| Bounds | Eligible due work is applied. | `r4WithoutBounds` |
| Outbox | A runnable row is scheduled. | `r4WithoutDelivery` |
| Forward acceptance | After a finite failure prefix, scheduled forwards to the live addressed owner can obtain confirmation. The suffix fixes this availability once supplied; it is not implied by a live owner. | `r4WithoutAcceptance` |
| Owner | The addressed standing owner eventually remains live. | `r4WithoutOwner` |
| Resume | The project eventually resumes. | `r4WithoutResume` |
| Parent return | An awaiting-children parent eventually returns. | `r4WithoutParent` |

Receipt timeouts, holder refusals and denied publishes retain the same row and credit no receipt.
The accepted suffix proves receipt after those failures, not reliable transport from owner presence alone.
An unseen dequeue or invisible close/reopen interval has no universal detector.
A command refusal is the acting merger’s own command result, not an invented daemon Notice.

The clock regions are below 90 s, 90–882 s, 883–1799 s and at least 1800 s.
They preserve comparison order, not a wall-clock delivery guarantee.
The Go replay materializes exact boundaries.
Required-check absence needs a complete read; partial progress never proves absence and never settles a running sibling.
A computed repair ends actionable debt; historical warnings remain history after recovery.
A dequeue receipt ends its event, so later launches do not replay an already-heard removal.
No-head acquisition retains its original failure interval over restart and addresses only the architect;
this is the failed-start/handoff part of INFRA-3164’s ladder requirement.

The R4 temporal instance checks a stable-key suffix. Deep enumerates every cause and standing phase both held and unheld (awaiting-children has no separate hold), with one head/open-life/episode, complete evidence, one possible addressed-session retirement, initially unconfirmed forwards and an explicit parent return.
CI checks every cause in testing (merging for dequeue), plus failed checks in awaiting-children, without the additional held-owner cross product.
It does not claim liveness through arbitrary repeated head changes, repairs or holds.
`liveFrozen` is part of the conclusion, so adding a key-changing prefix action to the temporal step fails rather than making the stable-key premise false.
Full R4 safety keeps the bounded repair, generation, head, restart, hold and phase-change interleavings.
`r4WithoutOwner` removes eventual persistent owner availability; ordinary weak fairness of a bounded launch action would not imply that premise.

Deep additionally permits one bounded phase move and one daemon restart in
`liveStep`, including while a row waits for its recipient. CI keeps its smaller
stable-suffix graph. Both still freeze the head/open-life/episode key, so R4
does not need the conflict model's paired current-head formula. The extra
prefix actions are optional and bounded; they add no fairness premise. The
sampled faults need no TLC-specific `faults[].timeout` override.

The profile's `receiptAfterMoveRestart` requires a launched tester, a real move
to reviewing, a daemon restart and a receipt to the reviewer. Merely setting
the move flag in a phase that stays unchanged cannot satisfy it. With the
pinned Quint on `PATH`, the CI control must fail with no observation; the
deep probe must reach one:

```sh
quint run tests/models/stall-notice-stalls/stall_notice_r4_profile.qnt \
  --main=stall_notice_r4_ci_live --observation=receiptAfterMoveRestart \
  --backend=rust --seed=0x6565 --max-samples=5000 --max-steps=80 --n-threads=1
quint run tests/models/stall-notice-stalls/stall_notice_r4_profile.qnt \
  --main=stall_notice_r4_deep_live --observation=receiptAfterMoveRestart \
  --backend=rust --seed=0x6565 --max-samples=5000 --max-steps=80 --n-threads=1
```

Dequeue first queues the original `MergeQueueRemoval`, not a `StallNotice` entry.
A terminal merger attempt converts that row atomically into held-stall debt for a replacement merger.
A successful unmerged read tells the removal even if GitHub has since re-enqueued the pull request; a merged read ends the removal.
`awaiting_children` retains other actionable debt without assigning an owner until the parent returns.
Close/acquisition warnings instead use the architect's historical `Notice` row, retain the same episode through a terminal architect, and do not replay after a receipt.
This differs from ordinary held-stall debt, which replays on later launches while its cause still stands.
The active-entry replay projection excludes obsolete generation records; those raw records can remain stored but cannot deliver.

The fast safety graph is a union of six small scenarios, not a cross product of causes with unrelated lifecycle changes.
The standing scenario contains every cause; the parent, repair and failed-forward scenarios use failed checks, and the incomplete-read and App scenarios use missing checks.
Every scenario retains observation, elapsed bounds, row scheduling, owner replacement and project resume.
Deep retains the original thirteen scenarios and every cause/phase/held standing combination.
It adds no unbounded-state claim.

| Checks | CI | Deep |
| --- | --- | --- |
| All twenty safety claims, including parent wait, receipt and delivery fences | Six-scenario union | Full thirteen-scenario union |
| All eleven cause receipt witnesses, retried-forward witness and repeated-App-read witness | Fixed-seed simulation, TLC on a sampled miss | Simulation at a seed the runner draws per run, TLC on a sampled miss |
| All twenty-eight planted faults | Twenty-six sampled checks and two exhaustive checks must fail their named claim | The same twenty-eight faults at the larger bounds |
| `r4Told` and all ten premise-removal controls | Stable testing/merging/parent suffix | Every phase/hold suffix plus bounded phase move and restart |
| Ordered Quint histories, generated once as the engine replay's trace source | Twenty selected histories, one run each | All 125 histories, one run each |
| Engine Go replay | Twenty named histories, including every cause, parent wait, successor source and held-forward cases | Full existing history catalogue |
| Delivery and read Go replays | Twenty-one complete named histories from one fixed-seed batch; truncation and missing-case controls run before replay | Original 120 sampled histories plus ten fixed histories |
| Real same-basis App-recheck regression, probe catalogue and README claims check | Included | Included |
| Source-omission Go controls (`r4ModelControls`) | Not selected | Every omission must fail, then unchanged source must pass |

Detailed phase reassignment, head change, issue-generation change, restart, approval, context repair, recurring-episode and hold-change interleavings stay in deep.
They also retain their committed ordered histories; removing their CI scenario does not remove a property, witness, planted fault or premise control.
Every fast batch names its required histories. Empty output, a short history, an unknown label or a missing label is an error, not a passing sample.
The delivery/read selector first truncates one history, then omits `checks-failed`, and requires the respective diagnostics.
The engine selector similarly requires all twenty named histories.
The manifest does not rerun the same Quint unit file separately with the simulator's sample budget: the engine replay's fixed-seed `quint test` command checks those assertions while it produces the exact trace files to apply to Go.
The two faults that missed at 300 samples, `r4-null-before-90` and `r4-terminal-drops-acquisition-unavailable`, use exhaustive checking rather than treating a missed sample as evidence.
These are finite coverage checks, not an equivalence proof for arbitrary interleavings.

The manifest records per-kind TLC guards, rather than property-specific timeouts.
CI uses 30 seconds for safety, violation and fault checks and 45 seconds for temporal checks and witness fallback.
Deep uses one minute for safety/violation checks and two minutes for temporal, witness and fault checks.
Those guards are separate from the five-minute whole-fast-check budget.
Each entry's transpile to TLA+ (`quint compile --target=tlaplus`) has `timeouts.transpile: 2m` at ci and at deep, about four times the slowest measured: 15.8 to 28.4 s per entry on GitHub's runners (runs [46590748250](https://github.com/cybermonklabs/legion/actions/runs/46590748250) and [46582859485](https://github.com/cybermonklabs/legion/actions/runs/46582859485)), about 21 s per planted fault on the 4-vCPU ci leg (run [46646751357](https://github.com/cybermonklabs/legion/actions/runs/46646751357)), and this model's ci transpile crossing the 30-second check bound it then shared under load (run [46645826555](https://github.com/cybermonklabs/legion/actions/runs/46645826555)).
The validator counts each deep TLC run at its guard and each transpile at that bound: 2,100 s of the job's 21,000 s.
Timing on the GitHub ARM runner, including Go compilation and without saved model verdicts, is reported in the accompanying measurement report; a Python-runner timing is not evidence that the pending Go runner meets its limit.
Original and held-fallback dequeue rows retain separate per-row tags, including when two source episodes overlap;
a global fallback flag cannot represent those independent rows.

## Running the checks

The manifest selects the fast and deep checks above. Its per-kind timeout and whole-check limit fields target the Go models runner.
Until that runner supports this entry, timing with the Python runner uses a temporary manifest adapter: it rewrites the entry into the fields that runner knows, removing the metadata, limit and `postgres` fields, expanding each per-kind timeout into the existing per-property syntax, and naming the deep simulation a seed, which the Go runner draws per run and the Python runner requires at every depth.
The formulas, modules, selected depths, histories and the fast check's seed are unchanged by that adapter.
The timing report states which runner was measured.

With the pinned Quint on `PATH` and `LEGION_TEST_PG_DSN` set, run one Go command at a time:

```sh
(cd packages/daemon && MODELS_DEPTH=ci GOMAXPROCS=4 go test -count=1 -p 1 -parallel=4 \
  -run '^(TestStallR4AgreesWithTheModel|TestStallR4ProbeCatalogue|TestStallR4ReadmeNamesEveryClaim|TestReview3FollowupOverlappingSameBasisRows)$' ./internal/workflow/)
(cd packages/daemon && MODELS_DEPTH=ci GOMAXPROCS=4 go test -count=1 -p 1 -parallel=4 \
  -run '^(TestStallR4DeliveryAgreesWithTheModel|TestStallR4ReadsAgreeWithTheModel)$' ./internal/daemon/)
(cd packages/daemon && MODELS_DEPTH=deep GOMAXPROCS=4 go test -count=1 -p 1 -parallel=4 \
  -run '^TestStallR4ModelControls$' ./internal/workflow/)
```

The engine reads committed Quint test traces, not a hand-written expected transition system.
Only the scripted `quint test` trace producer uses the TypeScript evaluator. Sampled histories, sampled planted faults and simulator traces remain on Rust; TLC still decides exhaustive and temporal checks.
The fast delivery/read replays take one history per explicit batch label; deep retains sampled Quint histories plus fixed histories for terminal retry, dequeue fallback and incomplete evidence.
The acquisition probe waits for the real source-created row; deleting that source action must fail before its deadline can be tested.
The deep check-start omission control runs both real replays with only `armCheckStart`'s enqueue removed, requires their producer/deadline assertion to fail, then requires the unchanged source to pass. The actual App-recheck executor must leave one distinct successor at its backoff, retain `context:run-ID` basis and apply the later matching-App answer.
Each planted fault must violate its named property; each premise-dropping control retains all other premises.
CI simulation samples 300 traces of 40 steps from the exact exhaustive module; deep samples 3,000 of 400.
CI TLC uses one worker and a 1 GiB heap: its 2,930-state safety graph and 3,960-state temporal graph do not need two workers. This lets the runner use four independent check slots on the four-CPU ARM runner. Deep keeps four workers/12 GiB and the per-kind guards stated above.
The separate deep job has 350 minutes; this finite model does not claim arbitrary unbounded interleavings.
