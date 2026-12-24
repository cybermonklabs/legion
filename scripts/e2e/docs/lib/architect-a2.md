# Architect A2 fixture and judge

Run `bash scripts/e2e/engine-cases.sh architect-a2 --source CHECKOUT` with the inputs the [single-node rig](../single-node-acceptance.md#inputs) takes.
These two are required, and the run fails without them:

- The review App, another App than the implement App: `SINGLE_NODE_REVIEW_APP_ID=<review-app-id>` and `SINGLE_NODE_REVIEW_APP_SECRET=<broker-secret-name>`, the name of the App's `github-app` secret in the secrets broker.

- The Bun release `.bun-version` pins, both first on `PATH` and as `MISE_BUN_VERSION=<pinned-bun-version>`.
  [`lib/subreaper.sh`](subreaper.md) runs the script again through `python3`, and where that `python3` is mise's shim, mise puts its global Bun first on `PATH` unless `MISE_BUN_VERSION` names another.
  The run refuses that Bun by name.

Use a short private `TMPDIR`: the daemon binds `state/worker-stream.sock` inside a run directory below it, and the full Unix socket path must fit in 107 bytes on Linux.
Use `SINGLE_NODE_EVIDENCE_DIR` for a longer evidence path.
[`lib/architect-a2.sh`](../../lib/architect-a2.sh) holds the fixture's steps; [`single-node-acceptance.sh`](../single-node-acceptance.md) runs them for the `architect-a2` scenario.

## Setup

Dispatch reads GitHub through a throwaway App and a loopback stand-in, [`lib/github-read-standin.ts`](../../lib/github-read-standin.ts), which serves only reads of the test repository.
The implementer and the merger use their own GitHub credentials for real writes, and the existing relay delivers the signed pull request events to the listener.
The operator sets the rig project's default mode with `dispatch project-update --project KEY --default-mode a2`, and sets `main` as the repository's protected base with `PUT /api/v2/repositories/{owner}/{repo}/protected-bases`.
A source without these operations fails here, as `origin/main` before the A2 engine does.

The issue has an approved spec, a plan with one task for an implementer and a tester, and an approved Verification document with one `after_merge` check.
The check's paragraph is one physical line, since Dispatch refuses a soft line break in a stored document.
Before the issue starts, the fixture installs an audit trigger in the daemon's store ([`lib/architect-a2-audit.sql`](../../lib/architect-a2-audit.sql)).
For each launch of a claim with a request ID, it records `starting` when the launch row has no receipt and `running` when the receipt is set.
The audit keeps these rows after the daemon removes the launch rows.

The fixture writes a fresh marker to the implementer role file on a runner-owned overlay branch, `legion/<KEY>.overlay`, at each run.
It refuses to make the branch when that marker is already on `main`, and it checks the marker is absent at the tested merge commit.
Role prompts come only from the default branch, so the marker must not reach the implementer: the judge refuses an implementer report that contains it.
The case changes only a scratch Dispatch project and runner-owned branches of the test repository, aside from the fixture's real merge into `main`.

## The run

After the start, the driver waits until [`a2-mode-probe`](../engine-cases.md#a2-mode-probe) reads mode `a2` for the issue from `legion state`, and fails on any other mode.
While the issue runs, it samples the issue's requested claims from `legion state --json` every two seconds into `state-samples.jsonl`.
Each sample keeps the request ID, run epoch, mode epoch, attempt and attempt state.

The deployment's instructions ask the architect for this order: an implementer, a tester after the implementer's credited report, then the delivery set, a retro and a merger after the tester's credited pass.
After the protected merge, the architect requests verified close once while the `after_merge` check is pending, and saves Dispatch's answer to `$LEGION_E2E_RUN/architect-a2-close-pending.json`.
The merger merges with its role's merge steps and waits for `pull_request.finalized`.
It then holds the check until the driver releases it.

The driver releases the check when the saved answer is a refusal for `close_basis_unmet` at or after the merge's `pull_request.finalized` event.
The close basis at that revision must not hold and must name `after_merge`.
The driver then sends the merger a targeted Dispatch message, and the merger records the check with `dispatch result` and reports once.
The driver then waits for `done`, and reads the work record, the issue's events, the attempt audit, the results and GitHub.

## The judge

[`lib/architect-a2.jq`](../../lib/architect-a2.jq) reads Dispatch's work record and issue events, the `legion state` samples, the attempt audit and the saved close answer.
It reads each event's `payload` as the engine payload, and unwraps an event whose `payload` holds Dispatch's event envelope.
It passes only when all of these hold:

- One A2 request each for the implementer, the tester, the retro and the merger.
  Each request is held by a session of its own, and has one `work.session_requested` at the issue's epochs.

- One credited report per request, on the request's attempt and by its session.
  There are as many distinct attempts as credited reports.

- The tester is requested after the implementer's credited report.
  The tester's credited report is a `pass` by another session than the implementer's.
  The retro and the merger are requested after that pass.

- A delivery set binds the implementer's pull request, and that pull request merges once, protected, after the merger request.
  The merger's credited report names the merged commit and comes after the merge.

- The saved close refusal comes between the merge and the merger's report, and no decision of the record holds it.

- One verified close decision comes after the delivery set.
  One `issue.closed` by the custodian comes after the merger's report, on a close basis that holds, with no status change after it.

- The implementer's request is based on the overlay branch, and its report holds no overlay marker.

- `legion state` shows each request's attempt at the issue's run epoch.
  The audit shows `starting` before `running` for each credited attempt.

The driver also reads the merged pull request, its `gate` check, the recorded `after_merge` result and the fixture file at the result's tested commit.
Before it trusts the judge, it runs the judge on a copy of the events without `issue.closed` and requires the judge to fail for the close.

Read the output and the scratch evidence before you count a failure as the agents' failure: a source without the A2 engine cannot give these records.
