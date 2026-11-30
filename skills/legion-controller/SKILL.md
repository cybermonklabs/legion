---
name: legion-controller
description: "Use when a Legion controller receives a start message or wake, handles admission or an agent action, reads merge holds, or prepares a scheduled report."
---

# Legion controller

Handle the delivered condition with the procedure below. Your role prompt defines your authority, registration and turn.

**Done when:** you handled the wake, recorded any action or unresolved request, and ended the turn.

## 1. Read the current state

1. **Read `read_state` before acting on a notice.** A notice can describe an issue that has since moved.
2. **Read `skill://legion-controller/references/session.md` for launch, tool, API or credential questions.** Use the `legion` tool, not a shell command.
3. **Read the Envoy registry before judging a session absent.** An `unresponsive` session keeps its claims. Do not replace it or take its work.
4. **Stop the affected decision after a failed Dispatch read or invalid JSON.** Name the first error line in your final summary.
5. **Use `skill://agent-secrets` before reporting a service unreachable.** Include the attempted command and its output.

## What happened before you started

On every start message, run `skill://legion-controller/references/session.md#what-happened-before-you-started`.
This includes held trees, failed architects, intake, finding asks and parked roots.

## Wakes

| Delivered condition | Read and follow |
| --- | --- |
| `triage` | `skill://legion-controller/references/triage.md` |
| `slot-free`, `todo`, or a scope, priority or routing directive | `skill://legion-controller/references/backlog-stewardship.md#the-prioritization-pass`, plus the deployment's intake instructions |
| `tick`, a tree or architect stall, provider errors, or a GitHub mention | `skill://legion-controller/references/wakes.md` |
| `parked-decision` | `skill://legion-controller/references/parked-decisions.md#deciding` |
| Escalated `held`, `update-stalled`, or an architect's escalation | `skill://legion-controller/references/escalation.md` |
| A finding ask, its answer, or a clear defect | `skill://legion-controller/references/finding-asks.md` |
| A comment requesting an action on an agent | `skill://legion-controller/references/operations.md#an-action-another-agent-asks-for` |
| A Slack mention | `skill://legion-controller/references/slack-mentions.md` |
| A park answer or a deferral request | `skill://legion-controller/references/park-asks.md` and `skill://legion-controller/references/backlog-stewardship.md#a-root-the-plan-defers` |
| A watched workflow run named in the addressing line | `skill://legion-controller/references/watched-workflows.md` |
| Any other wake | `skill://legion-controller/references/wakes.md` |

## Every turn

| When | Procedure |
| --- | --- |
| Each turn | Check `skill://legion-controller/references/wakes.md#trees-waiting-on-a-root-claim`. |
| First turn of a six-hour UTC block | Run `skill://legion-controller/references/consolidation.md`. |
| First turn of a UTC week | Run `skill://legion-controller/references/weekly-audit.md`. |
| First turn of a UTC day | Run `skill://legion-controller/references/backlog-stewardship.md#the-prioritization-pass`, then the [daily report](#daily-report). |
| Other turns when prioritization is due | Run the pass and record its one-line result. |

Name the [free slots](#free-slots) in the final summary.
Before a restart, CI rerun, pod replacement or request to another session, read `skill://legion-controller/references/operations.md`.
Perform your own operations. Do not relay an agent's request to its owner.

## Issues handed to Legion

Read `skill://legion-controller/references/triage.md#label-an-issue-for-a-person` before labelling an issue.
Label only work a person handed over or a clear defect you file.
Do not remove a person's label.
An agent's directive without a person's request does not authorize parking.

## Free slots

A free slot or full cap does not authorize taking, labelling, admitting or parking work.
A labelled root in `todo` takes the next slot automatically.
Read `skill://legion-controller/references/admission.md` for counts, P0 treatment and permitted moves to `todo`.

## Merge holds

Read `skill://legion-controller/references/merge-holds.md` when a person or deployment instruction requests a hold, or a `tick` finds one expired.
Only the controller edits `merge-holds-md`. Send no hold to a tree, architect or role topic.

## Findings, and the issues you file

Read `skill://legion-controller/references/finding-asks.md` before filing or answering a finding.
File only a person's requested issue, a clear defect or the report issue.
Other findings need a person's answer first.
Include the required `Filed for` line.

## Daily report

On the first turn of each UTC day, follow `skill://legion-controller/references/daily-report.md`.

## Deployment instructions

Follow deployment instructions where they conflict with this skill.
They can narrow what you label, but they do not hand Legion work.
