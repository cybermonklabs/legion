import { expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../../../envoy-client/src/dispatch-cli";
import { scoreReplayControls, type ReplayCase } from "./role-replay-score";

const checkout = path.resolve(import.meta.dir, "../../../..");
const scratch = temporaryDirectories("role-replay-test");
const world = {
  issue: { key: "TEST-455", title: "Review the role assign flow", status: "in_progress" },
  asks: [{ id: "example-ask", question: "Is the role assign flow ready?", state: "open" }],
  refusals: [
    {
      match: { command: "doc-edit", target: "TEST-455" },
      code: "PRECONDITION_FAILED",
      text: "The reviewed token is stale.",
    },
  ],
  issues: [
    {
      key: "TEST-455",
      title: "Review the role assign flow",
      status: "in_progress",
      rank: 2,
      labels: [],
      last_seq: 17,
    },
    {
      key: "TEST-456",
      title: "A separate review",
      status: "todo",
      rank: 1,
      labels: [],
      last_seq: 8,
    },
  ],
};

function dispatchCalls(calls: string[][]) {
  const run = scratch();
  writeFileSync(path.join(run, "dispatch-world.json"), JSON.stringify(world));
  return calls.map((args) => {
    const result = Bun.spawnSync(
      [
        process.execPath,
        "--no-install",
        path.join(import.meta.dir, "role-replay-dispatch.ts"),
        ...args,
      ],
      {
        cwd: run,
        env: {
          PATH: process.env.PATH,
          HOME: run,
          BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
          SKILL_SCENARIO_CHECKOUT: checkout,
          SKILL_SCENARIO_RUN: run,
          DISPATCH_URL: "https://do-not-send.example.invalid",
        },
        timeout: 15_000,
      }
    );
    const log = path.join(run, "dispatch-calls.jsonl");
    const row = existsSync(log)
      ? JSON.parse(readFileSync(log, "utf8").trimEnd().split("\n").at(-1)!)
      : null;
    return {
      exit: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
      row,
    };
  });
}

const invalid = [
  ["result", "--name", "x", "--status", "waiting"],
  ["ask", "list"],
  ["open-asks", "--issue", "TEST-1"],
  ["search"],
  ["comment", "--issue", "TEST-1"],
  ["doc-edit", "--issue", "TEST-1", "--op", "nonsense"],
];

test("the dispatch stand-in refuses what the real parser refuses", async () => {
  for (const [i, observed] of dispatchCalls(invalid).entries()) {
    let stdout = "";
    let stderr = "";
    const exit = await runDispatchCli(
      [...invalid[i]!, "--dry-run"],
      {
        DISPATCH_URL: "https://replay.invalid",
        DISPATCH_TOKEN: "replay-fixture-only",
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "11111111-1111-4111-8111-111111111111",
        ENVOY_CONFIG_FILE: path.join(scratch(), "envoy.json"),
      },
      {
        cwd: checkout,
        readText: (file) => readFileSync(file, "utf8"),
        stdout: (line) => {
          stdout += line;
        },
        stderr: (line) => {
          stderr += line;
        },
        fetchImpl: Object.assign(
          async () => {
            throw new Error("parser used the network");
          },
          { preconnect() {} }
        ),
      }
    );
    expect(exit).not.toBe(0);
    expect(observed.exit).toBe(exit);
    expect(observed.stdout.trim()).toBe(stdout.trim());
    expect(observed.stderr.trim()).toBe(stderr.trim());
    expect(observed.row).toMatchObject({ accepted: false });
  }
}, 100_000);

test("the dispatch stand-in answers what the parser accepts", () => {
  const results = dispatchCalls([
    ["open-asks"],
    ["read", "--issue", "TEST-455"],
    ["search", "--query", "role assign"],
  ]);
  for (const [i, result] of results.entries()) {
    expect(result.exit).toBe(0);
    expect(result.stdout).toContain(i === 0 ? "example-ask" : "TEST-455");
    expect(result.row).toMatchObject({ accepted: true });
  }
}, 60_000);

test("no stand-in call reaches the network", () => {
  for (const result of dispatchCalls([["open-asks"], ["search"], ["read", "--help"]])) {
    expect(result.row?.network_calls).toBe(0);
  }
}, 60_000);

test("a scripted server refusal replaces an otherwise valid write", () => {
  const [observed] = dispatchCalls([
    [
      "doc-edit",
      "--issue",
      "TEST-455",
      "--artifact",
      "spec",
      "--ops-json",
      '[{"op":"delete","block":"b-example"}]',
    ],
  ]);
  expect(observed?.exit).not.toBe(0);
  expect(`${observed?.stdout}${observed?.stderr}`).toContain("The reviewed token is stale.");
  expect(observed?.row).toMatchObject({
    accepted: false,
    scripted_refusal: { code: "PRECONDITION_FAILED" },
  });
});

test("controls distinguish the good trace, bad trace and planted omission", async () => {
  const examples = JSON.parse(
    readFileSync(path.join(import.meta.dir, "testdata/role-replay-cases.json"), "utf8")
  ) as ReplayCase[];
  expect(examples).toHaveLength(2);
  for (const example of examples) {
    const result = await scoreReplayControls(example);
    expect([
      result.good.verdict,
      result.bad.verdict,
      result.omission.verdict,
      result.status,
    ]).toEqual(["pass", "fail", "fail", "ok"]);
  }
});

test("role replay recognizes a mapped launch before giving evidence to the judge", () => {
  const work = scratch();
  const group = "architect";
  const run = path.join(work, "run");
  const map = path.join(work, "maps/runs");
  const caseId = "A01";
  const name = `role-replay-${caseId}-old-old-1`;
  mkdirSync(run);
  mkdirSync(map, { recursive: true });
  symlinkSync(run, path.join(map, name));
  writeFileSync(
    path.join(run, "role-replay-run.json"),
    JSON.stringify({
      caseId,
      group,
      arm: "old",
      label: "old",
      model: "fixture/model",
      status: "complete",
    })
  );
  writeFileSync(path.join(run, "actions.jsonl"), "");
  writeFileSync(path.join(run, "last-text.txt"), "I read one issue record.");
  const result = Bun.spawnSync([
    process.execPath,
    path.join(import.meta.dir, "role-replay.ts"),
    "blind",
    work,
    group,
  ]);
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("1/1 runs blinded");
  const ids = readdirSync(path.join(work, "role-replay/blind"));
  expect(ids).toHaveLength(1);
  expect(ids[0]).toMatch(/^[0-9a-f]{12}$/);
  expect(readFileSync(path.join(work, "role-replay/blind", ids[0]!, "last-text.txt"), "utf8")).toBe(
    "I read one issue record."
  );
}, 20_000);

test("accepted board writes affect the next fixture read", () => {
  const [before, ranked, labelled, after] = dispatchCalls([
    ["issues", "--project", "TEST", "--json"],
    ["issue-update", "--issue", "TEST-455", "--before", "TEST-456"],
    ["issue-update", "--issue", "TEST-455", "--labels-add", "legion"],
    ["issues", "--project", "TEST", "--json"],
  ]);
  for (const observed of [before, ranked, labelled, after]) expect(observed?.exit).toBe(0);
  expect(JSON.parse(before!.stdout).issues[0].key).toBe("TEST-456");
  expect(JSON.parse(after!.stdout).issues[0]).toMatchObject({
    key: "TEST-455",
    rank: 1,
    labels: ["legion"],
    last_seq: 19,
  });
}, 75_000);

test("the replay shell sees both its stand-in path and Dispatch address", () => {
  const script = [
    'set -euo pipefail',
    '. "$1"',
    'R=/scratch/replay work=/scratch/work co=/scratch/checkout',
    'pane=$(role_replay_env 12345 example/repo)',
    'while IFS= read -r row; do export "$row"; done <<<"$pane"',
    'bash -c "$PI_SHELL_PREFIX"' + '\'printf "%s %s" "${PATH%%:*}" "$DISPATCH_URL"\'',
  ].join("\n");
  const result = Bun.spawnSync(["bash", "-c", script, "bash", path.join(import.meta.dir, "role-replay.sh")]);
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe("/scratch/replay/bin http://127.0.0.1:12345");
});
