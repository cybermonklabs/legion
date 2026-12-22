#!/usr/bin/env bun
import { checkCapturedWorkflow } from "./lib/staging-workflow-evidence";

try {
  const args = process.argv.slice(2);
  const runDir = args[args.indexOf("--run-dir") + 1];
  const caseName = args[args.indexOf("--case") + 1];
  if (
    args.length !== 4 ||
    ![args[0], args[2]].includes("--run-dir") ||
    ![args[0], args[2]].includes("--case") ||
    !runDir ||
    runDir.startsWith("--") ||
    !caseName ||
    caseName.startsWith("--")
  ) {
    throw new Error("usage: bun staging-workflow-read.ts --run-dir DIR --case NAME");
  }
  const issue = await checkCapturedWorkflow(runDir, caseName);
  console.log(`${issue}: ${caseName} captured evidence passed`);
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
}
