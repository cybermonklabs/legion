import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { daemonContract } from "../../packages/contracts/src/daemon-contract";
import type { LegionRole } from "../../packages/contracts/src/legion-roles";
import manifest from "../../packages/pi-legion/package.json";
import { createLegionDaemonClient } from "../../packages/pi-shared/src/daemon-client";
import { paneHandoffReport, stepCopy } from "../../packages/pi-shared/src/handoff-record";

function refuse(why: string): never {
  console.error(`completion-head: ${why}`);
  process.exit(2);
}

const [base, claim, role, reportFile] = process.argv.slice(2);
if (base === undefined || claim === undefined || role === undefined || reportFile === undefined) {
  refuse(
    "usage: bun scripts/e2e/completion-head.ts <daemon-url> <claim-token> <role> <report-file>"
  );
}
const issue = process.env.LEGION_ISSUE;
if (issue === undefined || issue === "") {
  refuse("LEGION_ISSUE names the issue whose record is read, and it is not set");
}
const tokenFile = process.env.LEGION_E2E_DAEMON_TOKEN_FILE;
if (tokenFile === undefined || tokenFile === "") {
  refuse("LEGION_E2E_DAEMON_TOKEN_FILE names the daemon's operator_token_file, and it is not set");
}
const operator = { claimToken: "", secret: readFileSync(tokenFile, "utf8").trim() };

const root = process.env.LEGION_E2E_CHECKOUT_ROOT || resolve(import.meta.dir, "../..");
const daemon = createLegionDaemonClient(base, {
  pluginContract: daemonContract(manifest, resolve(root, "packages/pi-legion")),
});
const report = paneHandoffReport(process.env);

try {
  const record = await daemon.record(issue, { reader: operator, claim });
  if (record === undefined) throw new Error(`The daemon has no record for ${issue}`);
  console.log(
    JSON.stringify(
      await report(
        record.tasks === undefined
          ? record
          : { ...record, step: stepCopy(process.env, record, claim) },
        role as LegionRole,
        readFileSync(reportFile, "utf8")
      )
    )
  );
} catch (error) {
  console.error(`completion-head: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(1);
}
