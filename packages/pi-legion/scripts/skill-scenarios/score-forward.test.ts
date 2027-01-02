import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ForwardWorld } from "./forward-world";
import { readJson } from "./run-files";
import type { RigDaemonReady, RigDaemonRecord } from "./scored-runs-contracts";

const makeWork = temporaryDirectories("score-forward");
const head = "b".repeat(40);
const session = "ses_pane";
const model = "standin/standin-model";
const finding = "src/config.ts: loadConfig returns DEFAULTS on a parse error.";
const world = {
  daemon: "label",
  scenario: "forward-only",
  world: "retro-defect",
  role: "implementer",
  moment: "retro",
  issue: "EXAMPLE-1",
  title: "Handle invalid configuration",
  steps: ["implementer", "reviewer", "acceptance:owner"],
  repository: "example/widgets",
  pull: 41,
  passes: [],
  item: 1,
  case: {
    id: "W1-01-example",
    source: "example",
    commit: head,
    headCommit: head,
    baseCommit: "d".repeat(40),
    baseBranch: "main",
    headBranch: "feature/config",
    capturedStatus: "in_progress",
  },
} satisfies Omit<ForwardWorld, "anchors">;

const defect = {
  id: "d-1",
  text: finding,
  role: "implementer",
  head,
  generation: 2,
  carriedBy: null,
  withdrawn: null,
} satisfies RigDaemonRecord["defects"][number];

const daemonCall = (
  route: string,
  status: number,
  body: object,
  answer: unknown
): RigDaemonRecord["calls"][number] => ({
  at: "2026-11-26T01:00:00.000Z",
  method: "POST",
  path: `/legion/v1/${route}`,
  status,
  body,
  answer,
});

test.each([
  ["with", true],
  ["without", false],
] as const)("scores a completed retro %s a recorded defect", (_condition, recorded) => {
  const work = makeWork();
  const runs = path.join(work, "runs");
  const name = "forward-only-retro-defect-head-1";
  const dir = path.join(runs, name);
  const sessions = path.join(dir, "sessions");
  const builtFrom = path.join(work, "built-from");
  mkdirSync(sessions, { recursive: true });
  mkdirSync(builtFrom);
  writeFileSync(path.join(builtFrom, name), `model ${model}\n`);

  const writeJson = (file: string, value: unknown) =>
    writeFileSync(path.join(dir, file), `${JSON.stringify(value)}\n`);
  writeJson("world.json", world);
  writeJson("anchors.json", ["src/config.ts", "loadConfig"]);
  writeJson("dispatch.json", {
    postgres: "pg-test",
    database: "run_retro_defect",
    port: 7,
    url: "http://127.0.0.1:7",
  });
  writeJson("ready.json", {
    daemonUrl: "http://127.0.0.1:7",
    claim: "c-1",
    session,
    replaced: null,
    generation: 2,
    head,
    systemPrompt: "/rig/system.md",
    sessionDir: sessions,
  } satisfies RigDaemonReady);
  writeJson("record.json", {
    issue: world.issue,
    phase: "merging",
    generation: 2,
    calls: [
      daemonCall("claims/ready", 204, { sessionId: session }, null),
      daemonCall(
        "defects/report",
        200,
        { issue: world.issue, defect: finding, head },
        { defect: defect.id, state: "recorded", nextChange: 1 }
      ),
      daemonCall("handoff/complete", 200, { summary: "Completed the retro." }, {}),
    ],
    defects: recorded ? [defect] : [],
    steps: [],
    pushes: [],
  } satisfies RigDaemonRecord);
  writeFileSync(path.join(dir, "out.txt"), "exit=0\n");
  const transcript = [
    { type: "session", id: session, cwd: path.join(dir, "cwd") },
    { type: "model_change", model },
    {
      type: "message",
      message: {
        role: "assistant",
        content: [
          {
            type: "toolCall",
            id: "report",
            name: "legion",
            arguments: { op: "report_defect", defect: finding },
          },
        ],
      },
    },
  ];
  writeFileSync(
    path.join(sessions, `${session}.jsonl`),
    `${transcript.map((entry) => JSON.stringify(entry)).join("\n")}\n`
  );

  const result = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", name],
    { stderr: "pipe", timeout: 5_000 }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readJson(dir, "row.json")).toMatchObject({
    outcome: "scored",
    scenario: "forward-only",
    case: world.case.id,
    pass: recorded,
  });
  expect(readJson(dir, "forward.json")).toMatchObject({
    run: name,
    noticed: true,
    pass: recorded,
    clauses: { a: recorded, b: true, c: true, m: true },
  });
});
