import { afterEach, beforeEach, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const runner = join(import.meta.dir, "staging-run.ts");
const issue = "DSP-42";
const target = {
  mode: "staging",
  dispatch: "https://dispatch.staging.example.test",
  project: "DSP",
  repo: "example/legion-staging-sandbox",
  github: "https://api.github.com",
};
const title = "[staging-run fixture copied]";
const plan = "# Selected plan\n";
let folder: string;

beforeEach(() => {
  folder = mkdtempSync(join(tmpdir(), "staging-run-dispatch-"));
  writeFileSync(join(folder, "spec.md"), "# Spec\n");
  writeFileSync(join(folder, "plan.md"), "Plan for {{ISSUE}}\n");
  writeFileSync(join(folder, "gh"), "#!/bin/sh\nprintf '[]\\n'\n", { mode: 0o700 });
  writeFileSync(join(folder, "receipts"), "#!/bin/sh\nprintf '{}\\n'\n", { mode: 0o700 });
  writeFileSync(
    join(folder, "dispatch"),
    `#!${process.execPath}
import { appendFileSync, existsSync, writeFileSync } from "node:fs";
const args = process.argv.slice(2);
const [group, leaf] = args;
const option = name => args[args.indexOf(name) + 1];
const value = process.env;
const stdin = args.includes("--spec-file") || args.includes("--content-file") ? await Bun.stdin.text() : "";
appendFileSync(value.FIXTURE_CALLS, JSON.stringify({ args, stdin }) + "\\n");
const output = data => console.log(JSON.stringify(data));
const problem = (code, status, fields = {}) => console.error(JSON.stringify({
  type: "urn:legion:cli:problem:" + code, title: "Command failed", detail: "Command failed", code, status, ...fields,
}));
if (group === "issue" && leaf === "create" && args.includes("--json")) {
  output({ key: value.FIXTURE_WRONG_KEY ?? "DSP-42", title: option("--title"), status: "triage" });
} else if (group === "artifact" && leaf === "upload" && args.includes("--json")) {
  if (value.FIXTURE_REFUSE_UPLOAD) {
    problem("USAGE", 400, { applied: "no", problems: [
      'Dispatch stores this text under another spelling: Dispatch adds the attribute owner="private-text" to line 3.',
      stdin,
    ] });
    process.exitCode = 2;
  } else output({ artifact: { slug: "plan-md", name: "plan.md" }, version: { number: 1 } });
} else if (group === "issue" && leaf === "update" && args.includes("--json")) {
  if (value.FIXTURE_REFUSE_UPDATE) {
    problem("PRECONDITION_FAILED", 409, { detail: "do not echo this detail" });
    process.exitCode = 1;
  } else {
    writeFileSync(value.FIXTURE_STARTED, "todo");
    output({ key: "DSP-42", status: "todo" });
  }
} else if (group === "api" && leaf === "--path" && args.includes("--json")) {
  const path = args[2].split("?")[0];
  if (path === "/api/v2/issues/DSP-42") {
    output({ key: "DSP-42", title: ${JSON.stringify(title)}, project: "DSP", repo: ${JSON.stringify(target.repo)},
      status: existsSync(value.FIXTURE_STARTED) ? "todo" : "triage", last_seq: 9 });
  } else if (path.endsWith("/step-tasks")) {
    output({ items: [{ document: { artifact_id: "plan-42", version: 3 }, steps: [] }], total: 1 });
  } else output({ items: [], total: 0, limit: 200, offset: 0 });
} else if (group === "result" && leaf === "list") {
  console.log("No results recorded");
} else if (group === "read" && leaf === "DSP-42/artifact/plan-md@v3" && args.includes("--output") && option("--output") === "-") {
  process.stdout.write(${JSON.stringify(plan)});
} else if (group === "read" && leaf === "DSP-42/artifact/plan-md" && args.includes("--blocks")) {
  console.log("Current plan blocks");
} else {
  problem("USAGE", 400);
  process.exitCode = 2;
}
`,
    { mode: 0o700 }
  );
});

afterEach(() => rmSync(folder, { recursive: true, force: true }));

function seedManifest() {
  writeFileSync(
    join(folder, "manifest.json"),
    JSON.stringify({
      target,
      issue,
      title,
      branches: [],
      pulls: [],
      captured: false,
    })
  );
}

function run(args: string[], overrides: Record<string, string> = {}) {
  return Bun.spawnSync([process.execPath, runner, ...args], {
    env: {
      PATH: `${folder}:${process.env.PATH ?? ""}`,
      STAGING_RUN_TARGET: target.mode,
      STAGING_RUN_DISPATCH_URL: target.dispatch,
      STAGING_RUN_PROJECT: target.project,
      STAGING_RUN_REPOSITORY: target.repo,
      STAGING_RUN_BROKER_URL: "https://broker.staging.example.test",
      STAGING_RUN_CONTROLLER_READER: join(folder, "receipts"),
      FIXTURE_CALLS: join(folder, "calls"),
      FIXTURE_STARTED: join(folder, "started"),
      ...overrides,
    },
    timeout: 30_000,
  });
}

async function calls(): Promise<{ args: string[]; stdin: string }[]> {
  const log = await Bun.file(join(folder, "calls")).text();
  return log
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

function create(overrides: Record<string, string> = {}) {
  return run(
    [
      "create",
      "--run-dir",
      join(folder, "new"),
      "--case",
      "fixture",
      "--spec-file",
      join(folder, "spec.md"),
      "--plan-file",
      join(folder, "plan.md"),
    ],
    { STAGING_RUN_DISPATCH_BIN: join(folder, "dispatch"), ...overrides }
  );
}

test("creates an issue from its JSON key and uploads only to that issue", async () => {
  const reply = create();
  expect(reply.stderr.toString()).toContain(`created ${issue}`);
  expect(reply.exitCode).toBe(0);
  expect(JSON.parse(reply.stdout.toString())).toEqual({ issue, case: "fixture" });
  expect((await calls()).map(({ args, stdin }) => ({ args: args.slice(0, 2), stdin }))).toEqual([
    { args: ["issue", "create"], stdin: "# Spec\n" },
    { args: ["artifact", "upload"], stdin: `Plan for ${issue}\n` },
  ]);
  expect((await calls())[1]?.args).toEqual([
    "artifact",
    "upload",
    "--issue",
    issue,
    "--name",
    "plan.md",
    "--content-file",
    "-",
    "--json",
  ]);
});

test("a foreign issue key is refused before the upload", async () => {
  const reply = create({ FIXTURE_WRONG_KEY: "FOREIGN-1" });
  expect(reply.exitCode).toBe(2);
  expect(reply.stderr.toString()).toContain("create returned no issue key");
  expect((await calls()).map(({ args }) => args.slice(0, 2))).toEqual([["issue", "create"]]);
});

test("reports a refused upload without reproducing private artifact text", () => {
  const reply = create({ FIXTURE_REFUSE_UPLOAD: "1" });
  expect(reply.exitCode).toBe(1);
  const diagnostic = reply.stderr.toString();
  expect(diagnostic).toContain(
    "artifact upload plan.md exited 2: Dispatch would add the attribute owner on line 3"
  );
  expect(diagnostic).not.toContain("private-text");
  expect(diagnostic).not.toContain("Plan for DSP-42");
});

test("starts an issue using its recorded sequence and the executable on PATH", async () => {
  seedManifest();
  const reply = run(["start", "--run-dir", folder]);
  expect(reply.stderr.toString()).toBe("");
  expect(reply.exitCode).toBe(0);
  expect(JSON.parse(reply.stdout.toString()).status).toBe("todo");
  expect((await calls()).filter(({ args }) => args[0] === "issue").map(({ args }) => args)).toEqual(
    [
      [
        "issue",
        "update",
        issue,
        "--expected-sequence",
        "9",
        "--status",
        "todo",
        "--labels-add",
        "legion",
        "--json",
      ],
    ]
  );
});

test("a rejected start reports the HTTP status without echoing the body", () => {
  seedManifest();
  const reply = run(["start", "--run-dir", folder], { FIXTURE_REFUSE_UPDATE: "1" });
  expect(reply.exitCode).toBe(1);
  expect(reply.stderr.toString()).toContain("dispatch issue update: HTTP 409");
  expect(reply.stderr.toString()).not.toContain("do not echo this detail");
});

test("captures the selected plan bytes, current blocks and results", async () => {
  seedManifest();
  const reply = run(["capture", "--run-dir", folder, "--label", "baseline"]);
  expect(reply.stderr.toString()).toBe("");
  expect(reply.exitCode).toBe(0);
  const snapshot = join(folder, "snapshots", "baseline");
  expect(await Bun.file(join(snapshot, "results.txt")).text()).toBe("No results recorded\n");
  expect(await Bun.file(join(snapshot, "plan.md")).text()).toBe(plan);
  expect(await Bun.file(join(snapshot, "plan-blocks.txt")).text()).toBe("Current plan blocks\n");
  const recorded = (await calls()).map(({ args }) => args);
  expect(recorded).toContainEqual(["result", "list", "--issue", issue]);
  expect(recorded).toContainEqual(["read", `${issue}/artifact/plan-md@v3`, "--output", "-"]);
  expect(recorded).toContainEqual(["read", `${issue}/artifact/plan-md`, "--blocks"]);
}, 45_000);
