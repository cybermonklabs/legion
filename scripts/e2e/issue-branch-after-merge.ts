// The driver of issue-branch-after-merge.sh's completions: one run of the `legion` tool's
// `handoff_complete` as the shipped plugin makes it, against the run's own daemon and Dispatch. The
// plugin's own daemon client (`createLegionDaemonClient`, stating the contract this checkout's
// pi-legion speaks, computed as owner-steps-client.ts computes it) runs the phase op itself
// (`executePhaseOp`), with `handoffReport` the real `paneHandoffReport` on the session's envoy.json
// by the pane's own rule (`sessionConfigFile("omp", …)`) and `branchHead` the real
// `findPushedBranchHead`, as packages/pi-legion/extensions/legion.ts composes them. So the report
// reads the issue's record from the daemon, the handoff record from Dispatch over HTTP with this
// session's own credential, and the workspace `LEGION_WORKSPACE` names with PATH's jj. It names
// itself as a script does (`DISPATCH_CLIENT_USER_AGENT`), not as the pi-legion that makes the same
// call in a pane. Nothing of the report is computed here.
//
//   ISSUE_BRANCH_AFTER_MERGE_REQUEST='<json>' LEGION_ISSUE=<KEY> LEGION_WORKSPACE=<workspace> \
//     DISPATCH_HOST=omp DISPATCH_SESSION_ID=<session> DISPATCH_URL=<dispatch-url> \
//     DISPATCH_TOKEN=<token> bun scripts/e2e/issue-branch-after-merge.ts
//
// The request is `{ daemon, claim, summary }`: `daemon` the daemon's base URL; `claim` the
// `ClaimCapability` of the session that completes (session id, secret, tree, issue, role, claim
// token, generation), as owner-steps-client.ts passes it; and `summary` the completion's summary.
//
// Its one line of standard output is JSON: `report`, what the real reporter answered, or null
// where it threw, with `reportError` its message; and the daemon's answer, `"ok":true` with
// `answer`, or `"ok":false` with the `error` class, `status`, `code` and `message` of what the
// client threw, a refusal of the reporter among them. It exits 0 for either, and 2, before anything
// is asked, for a request it cannot read or no `DISPATCH_SESSION_ID`.

import { resolve } from "node:path";
import { daemonContract } from "../../packages/contracts/src/daemon-contract";
import { DISPATCH_CLIENT_USER_AGENT } from "../../packages/envoy-client/src/dispatch-http";
import { sessionConfigFile } from "../../packages/envoy-client/src/session-settings";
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
    request.claim === null ||
    typeof request.claim !== "object"
  ) {
    refuse("ISSUE_BRANCH_AFTER_MERGE_REQUEST names no daemon, claim and summary");
  }
  return request as Request;
}

const request = readRequest(process.env.ISSUE_BRANCH_AFTER_MERGE_REQUEST);
const session = process.env.DISPATCH_SESSION_ID;
if (session === undefined || session === "") {
  refuse("DISPATCH_SESSION_ID names the session this completion is made as, and it is not set");
}

// The contract this checkout's pi-legion speaks, counted from its own directory, as
// owner-steps-client.ts counts it; its build is the one `read_build` would answer.
const piLegion = resolve(import.meta.dir, "../../packages/pi-legion");
const daemon = createLegionDaemonClient(request.daemon, {
  pluginContract: daemonContract(manifest, piLegion),
});

// What the real reporter answered, or the message it threw, kept as it passes: the phase op asks
// it once on each attempt, and the last attempt's is the one printed.
const observed: { report: HandoffReport | null; error: string | null } = {
  report: null,
  error: null,
};
const handoffReport: HandoffReporter = async (phase, role, pullRequest) => {
  try {
    const report = await paneHandoffReport(
      sessionConfigFile("omp", process.env),
      process.env,
      process.cwd(),
      session,
      DISPATCH_CLIENT_USER_AGENT
    )(phase, role, pullRequest);
    observed.report = report;
    observed.error = null;
    return report;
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
      build: pluginBuildOf(manifest, piLegion),
      handoffReport,
      branchHead: () => findPushedBranchHead({ env: process.env }),
    },
    { op: "handoff_complete", summary: request.summary }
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
