// The driver of issue-branch-after-merge.sh's completions: one run of the `legion` tool's
// `handoff_complete` as the shipped plugin makes it, against the run's own daemon. The plugin's
// own daemon client (`createLegionDaemonClient`, stating the contract this checkout's pi-legion
// speaks, computed as owner-steps-client.ts computes it) runs the phase op itself
// (`executePhaseOp`), with `env` the session's own environment, `handoffReport` the real
// `paneHandoffReport` and `branchHead` the real `findPushedBranchHead` for the step, as
// packages/pi-legion/extensions/legion.ts composes them. So the completion reads the issue's
// record from the daemon and the workspace `LEGION_WORKSPACE` names with PATH's jj, and takes its
// commit from the head the report names. Nothing of the completion is computed here.
//
//   ISSUE_BRANCH_AFTER_MERGE_REQUEST='<json>' LEGION_ISSUE=<KEY> LEGION_WORKSPACE=<workspace> \
//     bun scripts/e2e/issue-branch-after-merge.ts
//
// The request is `{ daemon, claim, summary, report }`: `daemon` the daemon's base URL; `claim`
// the `ClaimCapability` of the session that completes (session id, secret, tree, issue, role,
// claim token, generation), as owner-steps-client.ts passes it; `summary` the completion's
// summary; and `report` its handoff report, the text of one JSON object.
//
// Its one line of standard output is JSON: `report`, the completion fields the real reporter
// answered (`commit` and `report`), or null where it threw, with `reportError` its message; and
// the daemon's answer, `"ok":true` with `answer`, or `"ok":false` with the `error` class,
// `status`, `code` and `message` of what the client threw, a refusal of the reporter among them.
// It exits 0 for either, and 2, before anything is asked, for a request it cannot read.

import { resolve } from "node:path";
import manifest from "../../packages/pi-legion/package.json";
import { createLegionDaemonClient } from "../../packages/pi-shared/src/daemon-client";
import {
  findPushedBranchHead,
  type HandoffReport,
  type HandoffReporter,
  paneHandoffReport,
} from "../../packages/pi-shared/src/handoff-record";
import {
  type ClaimCapability,
  executePhaseOp,
  pluginBuildOf,
} from "../../packages/pi-shared/src/legion-phase-ops";

interface Request {
  readonly daemon: string;
  readonly claim: ClaimCapability;
  readonly summary: string;
  readonly report: string;
}

function refuse(why: string): never {
  console.error(`issue-branch-after-merge: ${why}`);
  process.exit(2);
}

function readRequest(raw: string | undefined): Request {
  if (raw === undefined || raw === "") refuse("ISSUE_BRANCH_AFTER_MERGE_REQUEST is unset");
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch (error) {
    refuse(`ISSUE_BRANCH_AFTER_MERGE_REQUEST is no JSON: ${String(error)}`);
  }
  const request = parsed as Partial<Request> | null;
  if (
    request === null ||
    typeof request !== "object" ||
    typeof request.daemon !== "string" ||
    typeof request.summary !== "string" ||
    typeof request.report !== "string" ||
    request.claim === null ||
    typeof request.claim !== "object"
  ) {
    refuse("ISSUE_BRANCH_AFTER_MERGE_REQUEST names no daemon, claim, summary and report");
  }
  return request as Request;
}

const request = readRequest(process.env.ISSUE_BRANCH_AFTER_MERGE_REQUEST);

// The build this checkout's pi-legion is, its contract counted from its own directory, as
// owner-steps-client.ts counts it; it is the one `read_build` would answer.
const piLegion = resolve(import.meta.dir, "../../packages/pi-legion");
const build = pluginBuildOf(manifest, piLegion);
const daemon = createLegionDaemonClient(request.daemon, { pluginContract: build.pluginContract });

// What the real reporter answered, or the message it threw, kept as it passes: the phase op asks
// it once on each attempt, and the last attempt's is the one printed.
const observed: { report: HandoffReport | null; error: string | null } = {
  report: null,
  error: null,
};
const reporter = paneHandoffReport(process.env);
const handoffReport: HandoffReporter = async (issue, role, report) => {
  try {
    const built = await reporter(issue, role, report);
    observed.report = built;
    observed.error = null;
    return built;
  } catch (error) {
    observed.report = null;
    observed.error = error instanceof Error ? error.message : String(error);
    throw error;
  }
};

try {
  const answer = await executePhaseOp(
    {
      daemon,
      claim: request.claim,
      build,
      env: process.env,
      handoffReport,
      branchHead: (step) => findPushedBranchHead({ env: process.env, step }),
    },
    { op: "handoff_complete", summary: request.summary, report: request.report }
  );
  console.log(
    JSON.stringify({
      report: observed.report,
      reportError: observed.error,
      ok: true,
      answer: answer ?? null,
    })
  );
} catch (error) {
  const thrown = error as { name?: string; status?: number; code?: string; message?: string };
  console.log(
    JSON.stringify({
      report: observed.report,
      reportError: observed.error,
      ok: false,
      error: thrown?.name ?? typeof error,
      status: thrown?.status ?? null,
      code: thrown?.code ?? null,
      message: thrown?.message ?? String(error),
    })
  );
}
