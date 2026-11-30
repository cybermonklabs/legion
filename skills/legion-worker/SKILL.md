---
name: legion-worker
description: "Use when a Legion phase worker needs a shared procedure for checks, a forward merge, a refused completion, pod tools, credentials, or a finding outside its issue."
---

# Legion phase worker

Use the procedure for the condition you encountered. Your role prompt defines your normal workflow and handoff.

**Done when:** the operation has a recorded result, or its owner has the evidence needed to act.

## 1. Select the procedure

| When you need to… | Read and follow |
| --- | --- |
| Record a check or judge evidence at a head | `skill://legion-worker/references/results.md` |
| Read a check that names `ci_check` | `skill://legion-worker/references/ci-checks.md` |
| Write or review a plan's checks | `skill://legion-worker/references/plan-tests.md` |
| Write the pull request body or its `Thermo` line | `skill://legion-worker/references/pr-body.md` |
| Approve a review, resolve missing required checks, or check production after close | `skill://legion-worker/references/merge-gate.md` |
| Answer a review thread or a bot finding | `skill://legion-worker/references/review-threads.md` |
| Resolve a conflict, answer a merge-forward message, retarget, or correct a pushed commit | `skill://legion-worker/references/conflicts-and-rewrites.md` |
| Build, test, read a database, or use a tool in the pod | `skill://legion-worker/references/tools.md` |
| Install or unpack a capability absent from the image | `skill://legion-worker/references/withheld-capability.md` |
| Use credentials or investigate an unreachable resource | `skill://legion-worker/references/gh-and-credentials.md` |
| Fix a problem outside the issue, report a production defect, or request action on another agent | `skill://legion-worker/references/findings.md` |
| Write text for someone outside the company | `skill://outside-message` |

## 2. Protect the shared workspace

1. **Commit your paths only.** Use `jj -R "$LEGION_WORKSPACE" split -m "<message>" <paths…>`.
2. **Remove your temporary files before handoff.** Read `jj -R "$LEGION_WORKSPACE" status`. Leave other roles' work unchanged.
3. **Check a fixed head.** Run checks from `git archive` or a clone under `$TMPDIR`, unless they need the workspace itself. Before recording, run `git diff --quiet <head> -- <files the check reads>`.
4. **Confirm a failing workspace script.** Repeat its failure with `sha256sum <script>` unchanged before and after. Capture the output. An uncaptured run proves neither failure nor success.
5. **Leave historical records unchanged during renames or deletions.** This includes transcripts, test snapshots and changelog entries.

## Stop rules

1. **Read `skill://legion-worker/references/stop-rules.md` when completion is refused or another decision holds your phase.** Quote a refusal verbatim to the architect. Follow its code instead of repeating the call.
2. **Read `skill://legion-worker/references/results.md#when-no-surface-reaches-the-changed-path` when no surface reaches the changed path.** Report the missing surface. Do not complete.
3. **Read `skill://legion-worker/references/findings.md#another-agent-that-needs-an-action` before requesting action on another agent.** Ask the controller through a Dispatch mention, not `envoy_publish`.
4. **Treat pod release as suspension of the disk, not completion of the task.** The session, phase and task remain. The next pod restores unpushed tracked work. Only a volume the deployment keeps preserves other files.
5. **Read a role's handoff when its topic returns 404.** Use `dispatch handoff-read`.

## Commits and pushes

Read `skill://legion-worker/references/gh-and-credentials.md#commits-and-pushes` before changing commit metadata, cloning a repository you will push elsewhere, or recovering a planner's remote tip.

## Deployment instructions

Follow deployment instructions except for four requirements: no deferrals, permitted forward-merge triggers, the implementer's own non-CI `before_merge` results, and the production check after close.
The procedures above define those requirements.
