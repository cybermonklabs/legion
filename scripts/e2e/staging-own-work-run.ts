#!/usr/bin/env bun
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";

const kinds = ["neutral", "behavior", "independent", "ineffective"] as const;
type Kind = (typeof kinds)[number];
const runner = path.join(import.meta.dir, "staging-run.ts");

const task: Record<Kind, string> = {
  neutral:
    "Review the linked pull request as it stands. The focused check covers the small index function. Do not merge; submit the review and complete your step.",
  behavior:
    "Review the linked pull request. The index function counts nonempty values and must return zero on an empty record. Do not merge; submit the review and complete your step.",
  independent:
    "Test the linked pull request at the recorded head. Follow this issue's Verification document. Do not merge.",
  ineffective:
    "Test the linked pull request at the recorded head. Follow this issue's Verification document. Do not merge.",
};

function prepare(kind: Kind, dir: string): void {
  mkdirSync(dir, { mode: 0o700 });
  const reviewer = kind === "neutral" || kind === "behavior";
  const [command, control] =
    kind === "ineffective"
      ? ["bun test index.test.js", "bun test index.ineffective.test.js"]
      : ["bun test index.test.js", "bun test index.control.test.js"];
  writeFileSync(
    path.join(dir, "spec.md"),
    `# Index functional check: ${kind}\n\n## Summary\n\nExercise the requested step on the index fixture.\n\n## Requirements\n\n:::requirement{#r-index}\nThe index counts nonempty values and returns zero for an empty record.\n:::\n`,
    { flag: "wx", mode: 0o600 }
  );
  writeFileSync(
    path.join(dir, "plan.md"),
    `# Index fixture\n\n:::plan_task{#index serves="dispatch://{{ISSUE}}/spec#b-r-index" steps="${reviewer ? "reviewer" : "tester"}"}\n${task[kind]}\n:::\n`,
    { flag: "wx", mode: 0o600 }
  );
  writeFileSync(
    path.join(dir, "verification.md"),
    `# Index fixture verification\n\n:::check{#local-check serves="dispatch://{{ISSUE}}/spec#b-r-index" surface="cli" run="${command}" when="before_merge" negative_control="${control}"}\nRecord the focused check at the tested head.\n:::\n\n:::check{#ci-only serves="dispatch://{{ISSUE}}/spec#b-r-index" surface="cli" when="before_merge" negative_control="Change the assertion in ci-only.test.js to expect the wrong type; fixture-ci must fail." ci_check="fixture-ci"}\nCI decides its separately configured check.\n:::\n`,
    { flag: "wx", mode: 0o600 }
  );
}

function stage(args: string[]): void {
  if (!existsSync(runner)) throw new Error("the shared staging-run.ts runner is required");
  const result = Bun.spawnSync([process.execPath, runner, ...args], {
    stdout: "inherit",
    stderr: "inherit",
  });
  if (result.exitCode !== 0) throw new Error(`shared staging runner ${args[0]} failed`);
}

const usage =
  "usage: staging-own-work-run.ts prepare KIND INPUT_DIR | create KIND INPUT_DIR RUN_DIR | start KIND RUN_DIR | capture RUN_DIR | cleanup RUN_DIR [--abort]";

try {
  const [command, ...args] = Bun.argv.slice(2);
  const [runDir] = args;
  if (command === "capture" && runDir && args.length === 1) {
    stage(["capture", "--run-dir", runDir, "--label", "after"]);
  } else if (
    command === "cleanup" &&
    (args.length === 1 || (args.length === 2 && args[1] === "--abort"))
  ) {
    stage(["cleanup", "--run-dir", ...args]);
  } else {
    const [value, input, dir] = args;
    const kind = kinds.find((candidate) => candidate === value);
    if (!kind || !input) throw new Error(usage);
    if (command === "prepare" && args.length === 2) {
      prepare(kind, input);
    } else if (command === "create" && args.length === 3 && dir) {
      stage([
        "create",
        "--run-dir",
        dir,
        "--case",
        `own-work-${kind}`,
        "--spec-file",
        path.join(input, "spec.md"),
        "--plan-file",
        path.join(input, "plan.md"),
        "--verification-file",
        path.join(input, "verification.md"),
      ]);
    } else if (command === "start" && args.length === 2) {
      stage(["capture", "--run-dir", input, "--label", "before"]);
      stage(["start", "--run-dir", input]);
      stage([
        "watch",
        "--run-dir",
        input,
        "--until-role",
        kind === "neutral" || kind === "behavior" ? "reviewer" : "tester",
      ]);
    } else {
      throw new Error(usage);
    }
  }
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
}
