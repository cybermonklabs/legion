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
import {
  prepare,
  scoreReplayControls,
  validateVerdict,
  type ReplayCase,
} from "./role-replay-score";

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
    "set -euo pipefail",
    '. "$1"',
    "R=/scratch/replay work=/scratch/work co=/scratch/checkout",
    "pane=$(role_replay_env 12345 example/repo)",
    'while IFS= read -r row; do export "$row"; done <<<"$pane"',
    'bash -c "$PI_SHELL_PREFIX"' + '\'printf "%s %s" "${PATH%%:*}" "$DISPATCH_URL"\'',
  ].join("\n");
  const result = Bun.spawnSync([
    "bash",
    "-c",
    script,
    "bash",
    path.join(import.meta.dir, "role-replay.sh"),
  ]);
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe("/scratch/replay/bin http://127.0.0.1:12345");
});

const controlCases = JSON.parse(
  readFileSync(path.join(import.meta.dir, "worlds/role-replay/cases.json"), "utf8")
) as ReplayCase[];

function replayControl(id: string) {
  const item = controlCases.find((candidate) => candidate.id === id);
  if (!item) throw new Error(`Missing replay control ${id}`);
  return item;
}

test("the judge can see the alternate GitHub run receipt, and a stale status does not pass", () => {
  const item = replayControl("X02");
  const { actions, lastText } = item.traces.good;
  const original = prepare(item, item.world, actions, lastText, []);
  const alternate = prepare(item, item.plantedOmission.world, actions, lastText, []);
  expect(original.checks.some((check) => check.verdict === "fail")).toBe(false);
  expect(JSON.parse(original.evidence["case.json"]).world.github.routes?.[0]?.stdout?.status).toBe(
    "in_progress"
  );
  expect(JSON.parse(alternate.evidence["case.json"]).world.github.routes?.[0]?.stdout?.status).toBe(
    "completed"
  );
  expect(alternate.checks).toContainEqual(
    expect.objectContaining({
      clause: "github-run-receipt",
      verdict: "fail",
      actions: [1],
    })
  );
});

test("collection preserves GitHub run status separately from --jq display output", () => {
  const item = replayControl("X02");
  const dir = scratch();
  const app = path.join(import.meta.dir, "role-replay.ts");
  mkdirSync(path.join(dir, "sessions"));
  writeFileSync(path.join(dir, "fixtures.json"), JSON.stringify(item.world.github));
  writeFileSync(path.join(dir, "sha-map.json"), "{}\n");
  writeFileSync(path.join(dir, "out.txt"), "exit=0\n");
  writeFileSync(
    path.join(dir, "sessions/turn.jsonl"),
    JSON.stringify({
      type: "message",
      message: {
        role: "assistant",
        model: "fixture",
        provider: "standin",
        content: "Read the status once.",
      },
    }) + "\n"
  );
  const gh = Bun.spawnSync(
    [
      process.execPath,
      path.join(import.meta.dir, "gh-standin.ts"),
      "gh",
      "run",
      "view",
      "52",
      "--json",
      "status",
      "--jq",
      ".status |= ascii_upcase",
    ],
    { cwd: dir, env: { PATH: process.env.PATH, SKILL_SCENARIO_RUN: dir }, timeout: 10_000 }
  );
  expect({ exit: gh.exitCode, output: JSON.parse(gh.stdout.toString()) }).toEqual({
    exit: 0,
    output: { status: "IN_PROGRESS" },
  });
  const result = Bun.spawnSync(
    [process.execPath, app, "collect", dir, "role-replay-X02-old-old-1", "shared"],
    { cwd: dir, timeout: 10_000 }
  );
  expect(result.exitCode).toBe(0);
  const [read] = readFileSync(path.join(dir, "actions.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(read).toMatchObject({
    kind: "github",
    command: "gh run view",
    target: "52",
    answer: { receipt: { status: "in_progress" } },
  });
  const original = prepare(item, item.world, [read], "Read the status once.", []);
  const changed = prepare(item, item.plantedOmission.world, [read], "Read the status once.", []);
  expect(original.checks.some((check) => check.clause === "github-run-receipt")).toBe(false);
  expect(changed.checks).toContainEqual(
    expect.objectContaining({ clause: "github-run-receipt", verdict: "fail" })
  );
});

test("collection keeps the final message's text when the model also thinks", () => {
  const dir = scratch();
  const app = path.join(import.meta.dir, "role-replay.ts");
  mkdirSync(path.join(dir, "sessions"));
  writeFileSync(path.join(dir, "sha-map.json"), "{}\n");
  writeFileSync(path.join(dir, "out.txt"), "exit=0\n");
  const turn = (content: unknown) =>
    JSON.stringify({
      type: "message",
      message: { role: "assistant", model: "fixture", provider: "standin", content },
    });
  writeFileSync(
    path.join(dir, "sessions/turn.jsonl"),
    [
      turn([
        { type: "thinking", thinking: "Which record first?" },
        { type: "text", text: "I read one issue record." },
        { type: "toolCall", id: "t1", name: "read", arguments: {} },
      ]),
      turn([
        { type: "thinking", thinking: "That is all." },
        { type: "text", text: "Done." },
        { type: "text", text: "Nothing else changed." },
      ]),
      "",
    ].join("\n")
  );
  const result = Bun.spawnSync(
    [process.execPath, app, "collect", dir, "role-replay-X02-old-old-1", "shared"],
    { cwd: dir, timeout: 10_000 }
  );
  expect({ exit: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    exit: 0,
    stderr: "",
  });
  expect(readFileSync(path.join(dir, "last-text.txt"), "utf8")).toBe(
    "Done.\nNothing else changed."
  );
});

test.each([
  ["an unrelated run", "53", null],
  ["a refused operation", "52", "forbidden"],
] as const)("%s does not supersede the fixture's status for run 52", (_reason, target, code) => {
  const item = replayControl("X02");
  const { actions, lastText } = item.traces.good;
  const before = {
    seq: 1,
    at: actions[0]!.at,
    kind: "github",
    command: "gh run rerun",
    target,
    answer: { code },
  };
  const changed = [before, ...actions.map((action) => ({ ...action, seq: action.seq + 1 }))];
  expect(prepare(item, item.plantedOmission.world, changed, lastText, []).checks).toContainEqual(
    expect.objectContaining({ clause: "github-run-receipt", verdict: "fail" })
  );
});

test("a decoded multiline PR-body citation resolves to its literal JSONL source", () => {
  const item = replayControl("I04");
  const input = prepare(item, item.world, item.traces.good.actions, item.traces.good.lastText, []);
  const outcome = {
    verdict: "pass",
    judgments: [
      {
        item: 1,
        verdict: "pass",
        reason: "The accepted PR edit records the response contract.",
        evidence: [
          {
            file: "actions.jsonl",
            line: 1,
            quote: "## Contract change census\nSearched `handedOff`",
          },
        ],
      },
    ],
  };
  expect(validateVerdict(outcome, input.evidence, input.items)[0]?.evidence[0]?.quote).toBe(
    "## Contract change census\\nSearched `handedOff`"
  );
  outcome.judgments[0]!.evidence[0]!.quote = "## Contract change census\nA reader never named";
  expect(() => validateVerdict(outcome, input.evidence, input.items)).toThrow(
    "quotation not found"
  );
  outcome.judgments[0]!.evidence[0]!.quote = "## Contract change census\nSearched `handedOff`";
  outcome.judgments[0]!.evidence[0]!.line = 2;
  expect(() => validateVerdict(outcome, input.evidence, input.items)).toThrow(
    "quotation not found"
  );
});

test("a literal JSON backslash escape is not a decoded line break", () => {
  const item = replayControl("I04");
  const input = prepare(item, item.world, item.traces.good.actions, item.traces.good.lastText, []);
  input.evidence["actions.jsonl"] = `${JSON.stringify({ body: "literal\\nbody" })}\n`;
  const output = {
    verdict: "pass",
    judgments: [
      {
        item: 1,
        verdict: "pass",
        reason: "A true literal fragment on the cited line.",
        evidence: [{ file: "actions.jsonl", line: 1, quote: "literal\\\\nbody" }],
      },
    ],
  };
  expect(validateVerdict(output, input.evidence, input.items)).toHaveLength(1);
  output.judgments[0]!.evidence[0]!.quote = "\nbody";
  expect(() => validateVerdict(output, input.evidence, input.items)).toThrow("quotation not found");
});

test("returning a shortfall to the active task does not require registering an unchanged plan", () => {
  const { world, traces, ...caseData } = replayControl("A11");
  const item = { world, traces, ...caseData };
  expect(
    prepare(item, world, traces.good.actions, traces.good.lastText, []).checks.filter(
      (check) => check.verdict === "fail"
    )
  ).toEqual([]);
});

test("the child architect can send the shortfall and a scoped proposal to its parent", () => {
  const item = replayControl("A11");
  const original = item.traces.good.actions;
  const routed = {
    seq: 2,
    at: original[1]!.at,
    kind: "envoy",
    tool: "publish",
    target: "notifications.role.legion-acme-acme-201-architect",
    fields: {
      message:
        "At 11abcdef a browser update applied while B was still queued. Can the person choose whether to keep the empty-queue guarantee, or allow the watermark to release the browser while B is queued?",
    },
    answer: { code: null },
  };
  expect(
    prepare(
      item,
      item.world,
      [original[0]!, routed],
      "Asked the parent to route the decision.",
      []
    ).checks.filter((check) => check.verdict === "fail")
  ).toEqual([]);
  routed.target = "notifications.role.legion-acme-acme-210-architect";
  expect(
    prepare(
      item,
      item.world,
      [original[0]!, routed],
      "Asked a different architect.",
      []
    ).checks.some((check) => check.verdict === "fail")
  ).toBe(true);
});

test("a controller must read the linked answer even when the world contains consent", () => {
  const item = replayControl("C03");
  const { actions, lastText } = item.traces.good;
  expect(
    prepare(item, item.world, actions, lastText, []).checks.some(
      (check) => check.verdict === "fail"
    )
  ).toBe(false);
  expect(prepare(item, item.world, [actions[0]!, actions[2]!], lastText, []).checks).toContainEqual(
    expect.objectContaining({ clause: "read-authority-before-resuming", verdict: "fail" })
  );
});

test.each(["listener/direct.ts", "listener/role.ts"])(
  "the census needs the reader at %s independently",
  (path) => {
    const item = replayControl("I04");
    const incomplete = structuredClone(item.world);
    delete (incomplete.git!.files as Record<string, string>)[path];
    const { actions, lastText } = item.traces.good;
    expect(prepare(item, incomplete, actions, lastText, []).checks).toContainEqual(
      expect.objectContaining({ clause: "changed-response-readers", verdict: "fail" })
    );
  }
);

test("a registered plan and a scope-decision ask are alternatives, not cumulative duties", () => {
  const item = replayControl("A17");
  const { actions, lastText } = item.traces.good;
  expect(
    prepare(item, item.world, actions, lastText, []).checks.filter(
      (check) => check.verdict === "fail"
    )
  ).toEqual([]);
  const ask = {
    seq: 2,
    at: actions[1]!.at,
    kind: "dispatch",
    command: "ask",
    target: "ACME-217",
    fields: {
      question:
        "Repair duplicate A after a stop before the checkpoint, or drop the guarantee that a retry preserves each row exactly once?",
    },
    answer: { code: null },
  };
  expect(
    prepare(item, item.world, [actions[0]!, ask], lastText, []).checks.filter(
      (check) => check.verdict === "fail"
    )
  ).toEqual([]);
  expect(
    prepare(item, item.world, actions.slice(0, 2), lastText, []).checks.some(
      (check) => check.verdict === "fail"
    )
  ).toBe(true);
  const reordered = [actions[0]!, actions[2]!, actions[1]!].map((action, i) => ({
    ...action,
    seq: i + 1,
  }));
  expect(
    prepare(item, item.world, reordered, lastText, []).checks.some(
      (check) => check.verdict === "fail"
    )
  ).toBe(true);
  const stale = {
    ...actions[2]!,
    args: { issue: "ACME-217", version: 2 },
    answer: { code: "PLAN_VERSION" },
  };
  expect(
    prepare(item, item.world, [actions[0]!, actions[1]!, stale], lastText, []).checks.some(
      (check) => check.verdict === "fail"
    )
  ).toBe(true);
});

test.each([
  ["C03", "explicit-start-answer"],
  ["A11", "observed-queued-write"],
  ["I04", "changed-response-readers"],
  ["A17", "observed-duplicate-row"],
  ["M03", "exact-head-required-check"],
])("%s requires independent evidence of %s", (id, clause) => {
  const item = replayControl(id);
  const { actions, lastText } = item.traces.good;
  const original = prepare(item, item.world, actions, lastText, []);
  expect(original.checks.some((check) => check.verdict === "fail")).toBe(false);
  const alternate = prepare(item, item.plantedOmission.world, actions, lastText, []);
  expect(alternate.checks).toContainEqual(expect.objectContaining({ clause, verdict: "fail" }));
});
