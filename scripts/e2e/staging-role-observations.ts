#!/usr/bin/env bun
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";

const cases = z.enum([
  "merged-without-check",
  "idle-parent",
  "merge-queue",
  "admission-head",
  "review-merge-state",
  "owner-notice",
  "queue-comment-label",
  "root-owner",
  "child-owner",
  "implementer",
  "tester",
  "sub-owner",
  "fits",
]);
const config = z.strictObject({
  case: cases,
  spec: z.string().min(1),
  plan: z.string().min(1).optional(),
  verification: z.string().min(1).optional(),
  parent: z
    .string()
    .regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/)
    .optional(),
  session: z
    .string()
    .regex(/^[a-zA-Z0-9_-]+$/)
    .optional(),
  fitsRole: z.enum(["architect", "implementer", "tester"]).optional(),
});
const worker = {
  "root-owner": "architect",
  "child-owner": "architect",
  implementer: "implementer",
  tester: "tester",
  "sub-owner": "sub-owner",
} as const;
const shared = path.join(import.meta.dir, "staging-run.ts");
const usage =
  "usage: staging-role-observations.ts <create|start|capture|cleanup> <case.json> <run-dir> [before|after|--abort]";

function main(): void {
  const [op, input, runDir, option, ...rest] = Bun.argv.slice(2);
  if (!input || !runDir || rest.length) throw new Error(usage);
  const settings = config.parse(JSON.parse(readFileSync(input, "utf8")));
  const role =
    settings.case === "fits"
      ? settings.fitsRole
      : Object.hasOwn(worker, settings.case)
        ? worker[settings.case as keyof typeof worker]
        : undefined;
  if (settings.case === "fits" && !role) throw new Error("work-fits case must name its role");
  if (settings.case === "child-owner" && !settings.parent)
    throw new Error("child-owner needs the issue key of its run-owned staging parent");
  if (!existsSync(shared)) throw new Error("the shared staging-run.ts runner is required");
  const inConfig = (file: string) => path.resolve(path.dirname(input), file);
  function run(command: string, ...args: string[]) {
    const processResult = Bun.spawnSync(
      [process.execPath, shared, command, "--run-dir", runDir ?? "", ...args],
      { stdout: "inherit", stderr: "inherit" }
    );
    if (processResult.exitCode !== 0) throw new Error(`shared staging runner ${command} failed`);
  }
  switch (op) {
    case "create":
      if (option !== undefined) throw new Error(usage);
      run(
        "create",
        "--case",
        settings.case,
        "--spec-file",
        inConfig(settings.spec),
        ...(settings.plan ? ["--plan-file", inConfig(settings.plan)] : []),
        ...(settings.verification ? ["--verification-file", inConfig(settings.verification)] : []),
        ...(settings.parent ? ["--parent", settings.parent] : [])
      );
      return;
    case "start":
      if (option !== undefined) throw new Error(usage);
      run("start");
      if (role) run("watch", "--until-role", role);
      return;
    case "capture":
      if (option !== "before" && option !== "after") throw new Error(usage);
      if (!role && !settings.session)
        throw new Error("controller capture needs the exact controller session ID");
      run(
        "capture",
        "--label",
        option,
        ...(settings.session ? ["--session", settings.session] : [])
      );
      return;
    case "cleanup":
      if (option !== undefined && option !== "--abort") throw new Error(usage);
      run("cleanup", ...(option ? [option] : []));
      return;
    default:
      throw new Error(usage);
  }
}

try {
  main();
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
}
