#!/usr/bin/env bun
import { readFileSync } from "node:fs";
import { checkOwnWork, type OwnWorkEvidence } from "./staging-own-work-check";

if (import.meta.main) {
  try {
    const [command, file, ...rest] = Bun.argv.slice(2);
    if (command !== "verify" || !file || rest.length)
      throw new Error("usage: bun scripts/e2e/staging-own-work.ts verify <evidence.json>");
    const evidence = JSON.parse(readFileSync(file, "utf8")) as OwnWorkEvidence;
    checkOwnWork(evidence);
    console.log(`${evidence.kind}: ${evidence.issue} at ${evidence.head}`);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
