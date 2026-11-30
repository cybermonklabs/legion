# A refused completion

When `handoff_complete` refuses, quote its answer verbatim to the architect. Then use its code:

| Code | Action |
| --- | --- |
| `HANDOFF_STALE_GENERATION`, `HANDOFF_NO_RUN` | Push nothing more. End the turn without completing. If the task returns with work and handoff done, complete in that turn without redoing the work. |
| `HANDOFF_STALE_ENTRY` | End the turn. The daemon sends the new entry. Follow its task at its head, with its own handoff. |
| `HANDOFF_HEAD_MERGED_FORWARD` | Follow `skill://legion-worker/references/conflicts-and-rewrites.md#the-daemons-ask`. Read the merge before completing at the new head. |
| `HANDOFF_NOT_CURRENT_PHASE` | Report it. Do not retry that completion. |
| `HANDOFF_ALREADY_RECORDED` | Keep the first answer. |

## Decisions that hold a phase

End each waiting turn with `WAITING` and the decision or evidence needed.

| Role and condition | Wait for |
| --- | --- |
| Planner whose plan needs an open decision | The decision before completing the plan |
| Reviewer missing half the review, a required check at the head, or a whole-suite check's rewrite | The missing report, result or architect's corrected check |
| Retro that reported a defect | The architect's answer under `skill://legion-retro` |
| Pushing role whose second push still missed the pull request's commit | The architect's decision |

Send other decisions outside your authority to the owning architect with observations, attempted actions and the decision needed.
Continue work they do not block.
Ask a person only for their authority, taste, risk appetite or something only they can provide.
Fix faults at their cause. Do not add a gate, check or job as a substitute.
