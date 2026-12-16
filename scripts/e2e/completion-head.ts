// A retained claim can complete a phase its issue has left, so only the daemon's
// claim-scoped record can select the handoff this report reads.

import { resolve } from "node:path";
import { daemonContract } from "../../packages/contracts/src/daemon-contract";
import type { LegionRole } from "../../packages/contracts/src/legion-roles";
import { DISPATCH_CLIENT_USER_AGENT } from "../../packages/envoy-client/src/dispatch-http";
import { sessionConfigFile } from "../../packages/envoy-client/src/session-settings";
import manifest from "../../packages/pi-legion/package.json";
import { createLegionDaemonClient } from "../../packages/pi-shared/src/daemon-client";
import { paneHandoffReport, stepCopy } from "../../packages/pi-shared/src/handoff-record";

function refuse(why: string): never {
  console.error(`completion-head: ${why}`);
  process.exit(2);
}

const [base, claim, role] = process.argv.slice(2);
if (base === undefined || claim === undefined || role === undefined) {
  refuse("usage: bun scripts/e2e/completion-head.ts <daemon-url> <claim-token> <role>");
}
const session = process.env.DISPATCH_SESSION_ID;
if (session === undefined || session === "") {
  refuse("DISPATCH_SESSION_ID names the session this report is made as, and it is not set");
}
const issue = process.env.LEGION_ISSUE;
if (issue === undefined || issue === "") {
  refuse("LEGION_ISSUE names the issue whose record is read, and it is not set");
}

const daemon = createLegionDaemonClient(base, {
  pluginContract: daemonContract(manifest, resolve(import.meta.dir, "../../packages/pi-legion")),
});
const report = paneHandoffReport(
  sessionConfigFile("omp", process.env),
  process.env,
  process.cwd(),
  session,
  DISPATCH_CLIENT_USER_AGENT
);

try {
  const record = await daemon.record(issue, { claim });
  if (record === undefined) throw new Error(`The daemon has no record for ${issue}`);
  console.log(
    JSON.stringify(
      await report(
        record.tasks === undefined
          ? record
          : { ...record, step: stepCopy(process.env, record, claim) },
        role as LegionRole
      )
    )
  );
} catch (error) {
  console.error(`completion-head: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(1);
}
