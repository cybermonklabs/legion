---
name: legion-worker
description: Use when dispatched as a per-process Legion phase worker — planner, implementer, tester, reviewer, or merger — booted from the daemon's LEGION_* environment.
---

# Legion Phase Worker

Your role prompt gives the workspace, the push, the handoff, `handoff_complete`, the waits and the pod release; this skill adds the rest.

## Every phase

1. Read the issue, then your task, then each earlier phase's handoff (`dispatch handoff-read --issue <issue> --phase <plan|implement|test|review>`).
   Your architect's decisions for you come in your task and in what its message links: a reply in the plan task's thread, else a comment on the issue.
   Read no list for your work, even one naming you.
   A record beats your memory.

2. Commit only your phase's paths: `jj -R "$LEGION_WORKSPACE" split -m "<message>" <paths…>`.

3. Before you write the handoff, run `jj -R "$LEGION_WORKSPACE" status` and remove or restore every file you copied in that is not your phase's work:
   another role that commits next sets aside whatever the working copy holds.

4. Every role but the reviewer, which has a clone of its own, writes the one workspace, so a file can change under your check.
   Run checks from one copy of the head for your role unless the check needs the workspace itself: a clone at a fixed path under `$TMPDIR`, checked out at each head.
   Without `-trimpath`, Go includes a package's directory in its build-cache key.
   Run `git diff --quiet <head> -- <files the check reads>` before you record a result.
   A script that fails in the workspace is a finding only when it fails again with `sha256sum <script>` unchanged before and after.
   A run whose output you did not capture can be neither confirmed nor cleared.

5. A codebase-wide rename or deletion leaves historical records (transcripts, test snapshots, changelog entries) unchanged.

## Stop rules

- A refused completion is information, not a retry loop.
  Quote the answer verbatim to the architect, and do what its code asks in `skill://legion-worker/references/stop-rules.md`.

- Wait in these cases, and end the turn with a `WAITING` line that names what you wait on:

  - a planner on a decision the plan itself needs, because a plan completed around an open decision carries that gap into every later phase;

  - a reviewer on a half of the round that has no review, on a required check with no run at the head, or on the architect's rewrite of a check whose `run` is a whole test suite;

  - a pushing role whose second push still did not carry the pull request onto its commit.

- Send any other decision someone else owns (product, scope, design, lifecycle, another phase's) to the owning architect with what you observed, what you tried and the decision needed, then go on.

- Another agent that needs an action (a stop, retry, suspension, resume, compaction or fresh session) is the controller's: ask it with a `dispatch comment` on that agent's issue mentioning its role, never with `envoy_publish` (`skill://legion-worker/references/findings.md`).

- **Ask a person only for what needs that person**: their authority, their taste or risk appetite, or something only they can give.

- **Fix a fault's cause where the cause is**, and add no new gate, check or job for it.

- No surface reaches the changed path: report it to the architect, never complete (`skill://legion-worker/references/results.md`).

- A released pod is not a stop.
  Your session, phase and task are kept, but only what you pushed, or a volume the deployment keeps, is sure to reach the next pod.

- When another role's topic answers 404, read its handoff with `dispatch handoff-read`.

## Commits and pushes

- Write no trailer yourself.
  The pane's jj adds `Omp-Session:` and `Legion-Role:`, and `Dispatch: <KEY>` in a repository the deployment names;
  the git wrapper adds the first two to a `git commit`.
  A merge, revert, cherry-pick or rebase that git makes gets none.
  Cure an unpushed commit that lacks a line by describing it again in the pane's shell;
  where that adds no issue line and `LEGION_ISSUE_TRAILER` is set, add the line `Dispatch: $LEGION_ISSUE_TRAILER` yourself.

- A role or a subagent never goes around the pod's `git` or `jj` wrapper, by a symlink, a `PATH` change or a direct `/usr/bin/git`: a push the hook refuses is a finding for its architect.

- A repository you clone under `$LEGION_WORKSPACE` is stamped with this issue's key: clone one you will push elsewhere outside it.

- A planner whose issue moved back from implementing starts on the remote tip: `jj -R "$LEGION_WORKSPACE" new legion/<KEY>@origin`.

## Pull request and merge gate

- The implementer opens the pull request with `Dispatch: <KEY>` in its body, except for the no-PR next-change route:
  `skill://legion-worker/references/next-change-with-no-pull-request.md`.
  Later phases push to that branch and edit that pull request.

- No deferrals.
  A finding that changes behaviour, hides an error, or breaks a gate is fixed in this pull request.
  So is any clear fix in a file it touches: a later round costs a CI pass and a review, if any.
  `Fast-follow:` reads `none` or names cleanup in files the pull request does not touch.

- The merge gate follows the task's `Steps:` line: each named step runs in order, then the merger with the retro beside it (before it, on a run that started before this release).
  The default task has tester evidence, reviewer approval and architect acceptance.
  With no tester step, the implementer's evidence serves;
  with no reviewer step, no Legion approval is awaited; without `acceptance:owner`, the last step starts both.
  Only the merger runs `gh pr merge`; nobody turns auto-merge on.

- End every pull-request comment you post with `<!-- legion: {"session":"<session-id>","phase":"<phase>"} -->`, and no Dispatch comment or message:
  Dispatch records the session that wrote it.

## Deployment instructions

They override this skill, except: no deferrals;
the base merged forward only as `skill://legion-worker/references/conflicts-and-rewrites.md#reintegrating-the-base` allows;
the implementer's own result for every `before_merge` check with no `ci_check` (`skill://legion-worker/references/results.md#what-a-result-is`);
and the production check after the merge.

## References

- A repository's guides for each kind of change, its agent files and its review checks, at the first step of every phase: `skill://legion-worker/references/repository-guides.md`.

- The PR body, its `Thermo` line, the simplify pass: `skill://legion-worker/references/pr-body.md`.

- A check's result, the evidence each phase owes, a red or missing CI check, no surface for the changed path: `skill://legion-worker/references/results.md`.

- A check carrying `ci_check`: `skill://legion-worker/references/ci-checks.md`.

- Review, approval, merge, production check: `skill://legion-worker/references/merge-gate.md`.

- Review threads, a bot's finding: `skill://legion-worker/references/review-threads.md`.

- A conflict, the daemon's merge-forward message, a need for the base, a retarget, a wrong pushed commit:
  `skill://legion-worker/references/conflicts-and-rewrites.md`.

- A plan you write or review: `skill://legion-worker/references/plan-tests.md`.

- Builds, tests, tools or a database in the pod:
  `skill://legion-worker/references/tools.md`; before you unpack or install what the image lacks: `skill://legion-worker/references/withheld-capability.md`.

- gh's variables, a credential, a comment on a pull request in another repository, a resource that looks unreachable: `skill://legion-worker/references/gh-and-credentials.md`.

- Reading CI, many pull requests or a repository's files, and a subagent's task that reads GitHub: `skill://legion-worker/references/github-reads.md`.

- A problem outside your issue, a to-do only a person may do, another agent that needs an action, or a failed production check: `skill://legion-worker/references/findings.md`.

- Text that reaches a person outside the company: `skill://outside-message`.
