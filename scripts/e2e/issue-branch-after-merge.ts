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

const root = process.env.LEGION_E2E_CHECKOUT_ROOT || resolve(import.meta.dir, "../..");
const build = pluginBuildOf(manifest, resolve(root, "packages/pi-legion"));
const daemon = createLegionDaemonClient(request.daemon, { pluginContract: build.pluginContract });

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
