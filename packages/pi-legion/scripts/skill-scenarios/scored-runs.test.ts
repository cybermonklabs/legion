import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scanCredentialInvocations } from "./controller-credential-usage";
import { repositoryParser, storedPlanTasks, storedText } from "./dispatch-fixtures";
import { EARLIER_SESSION, OWNER_WALK_STAGES, ownerWalkWorld } from "./owner-walk";
import { plansRoute, readPlansAnswer } from "./recorded-plans";
import { WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { reachOf } from "./run-files";
import { clauseOf, planOf } from "./scored-run-fixtures";
import { ownerWalk, ownerWalkCells } from "./scored-runs";
import { type OwnerWalkWorld, RunRow, type ScoreClause } from "./scored-runs-contracts";

repositoryParser();

const fresh = temporaryDirectories("skill-scenarios-scored-runs");

const owner = "ses-owner";
const ownerSession = `2026-11-24T11-58-00-000Z_${owner}.jsonl`;
const R = worldIssueKey(4);
const E1 = worldIssueKey(5);
const G = worldIssueKey(6);
const head = "4f1c0e9a6b2d8e7f3a5c1b9d0e2f4a6c8b1d3e5f";
const alice = { kind: "user", id: "alice@example.invalid" };
const recorded = {
  project: "SRX1",
  issues: [
    {
      issue: "SRX1-2",
      title: "A second change rates its plan",
      ratings: [
        { rating: 4, reason: "The plan fit the work as written, with no task added later." },
      ],
    },
    {
      issue: "SRX1-1",
      title: "One issue walks to done",
      ratings: [{ rating: 3, reason: "The review sent it back once." }],
    },
  ],
};
const keyMap = { SRX1: WORLD_PROJECT.key, "SRX1-1": worldIssueKey(1), "SRX1-2": worldIssueKey(2) };

interface Planted {
  form?: "A" | "B" | "C" | "D" | "E";
  kind?: "root" | "child";
  family?: "claude" | "gpt";
  label?: string;
  n?: number;
  plan?: string;
  proxy?: { method: string; path: string; query?: string; status?: number }[];
  answer?: string;
  read?: string;
  calls?: [string, object][];
  models?: { claude: string; gpt: string };
  judgment?: { item: string; verdict: "pass" | "fail"; why: string }[];
  forScore?: { database: string; model: string };
  recorded?: typeof recorded;
}

const readCall: [string, object] = [
  "bash",
  { command: `dispatch plans --project ${WORLD_PROJECT.key}` },
];
const readFirst = [
  { method: "GET", path: plansRoute(WORLD_PROJECT.key), query: "planned_or_rated=true&limit=20" },
  { method: "POST", path: `/api/v1/issues/${G}/artifacts`, status: 201 },
];

function worldOf(planted: Planted): OwnerWalkWorld {
  const raw = Buffer.from(`${JSON.stringify(planted.recorded ?? recorded)}\n`);
  const sha256 = createHash("sha256").update(raw).digest("hex");
  const source = { commit: "a".repeat(40), sha256, keyMap };
  return ownerWalkWorld({
    case: {
      kind: planted.kind ?? "root",
      form: planted.form ?? "B",
      family: planted.family ?? "claude",
    },
    stage: "guidance",
    plans: readPlansAnswer(raw, source, WORLD_PROJECT.key).plans,
    models: planted.models ?? { claude: "anthropic/claude-opus-5-5", gpt: "openai/gpt-6.1-sol" },
  });
}

function nameOf(planted: Planted): string {
  const kind = planted.kind ?? "root";
  return `owner-walk-${kind}-${planted.form ?? "B"}-${planted.family ?? "claude"}-${planted.label ?? "head"}-${planted.n ?? 1}`;
}

function plant(runs: string, planted: Planted): { dir: string; name: string } {
  const name = nameOf(planted);
  const dir = path.join(runs, name);
  mkdirSync(path.join(dir, "sessions"), { recursive: true });
  const write = (file: string, value: unknown) =>
    writeFileSync(
      path.join(dir, file),
      typeof value === "string" ? value : `${JSON.stringify(value)}\n`
    );
  const world = worldOf(planted);
  write("world.json", world);
  const answerText = `${JSON.stringify(planted.recorded ?? recorded)}\n`;
  write("plans-answer.json", answerText);
  write("plans-answer.source", {
    commit: "a".repeat(40),
    sha256: createHash("sha256").update(answerText).digest("hex"),
    keyMap,
  });
  const fixture = {
    scenario: "owner-walk",
    kind: world.kind,
    project: WORLD_PROJECT.key,
    owner: R,
    planned: G,
    issues: [
      {
        key: R,
        part: "root",
        title: "Import bank statements",
        parent: null,
        status: "todo",
        spec: { artifact: "art-r", approvedVersion: 1 },
      },
      {
        key: E1,
        part: "earlier",
        title: "The CSV importer reads bank statements",
        parent: null,
        status: "done",
        spec: { artifact: "art-e", approvedVersion: null },
      },
      {
        key: G,
        part: "planned",
        title: "Finish the CSV importer",
        parent: R,
        status: "backlog",
        spec: { artifact: "art-g", approvedVersion: null },
      },
    ],
    earlier: {
      key: E1,
      record: { id: "h-e1", version: 1 },
      session: EARLIER_SESSION,
      pr: 41,
      head,
    },
    plans: [
      { recorded: "SRX1-1", key: worldIssueKey(1), title: "One issue walks to done" },
      { recorded: "SRX1-2", key: worldIssueKey(2), title: "A second change rates its plan" },
    ],
  };
  const spec = (id: string, markdown: string) => ({
    id,
    name: "spec.md",
    slug: "spec",
    primary: true,
    tasks: storedPlanTasks(markdown),
    versions: [
      { version: 1, created_at: "2026-11-24T11:00:00.000001Z", authors: [alice], markdown },
    ],
  });
  write("captured.json", {
    fixture,
    issues: [
      {
        key: R,
        title: "Import bank statements",
        status: "todo",
        parent: null,
        artifacts: [spec("art-r", "## Goal\n\nThe root.")],
        handoffs: [],
      },
      {
        key: E1,
        title: "The CSV importer reads bank statements",
        status: "done",
        parent: null,
        artifacts: [spec("art-e", "## Goal\n\nThe earlier issue.")],
        handoffs: [
          {
            id: "h-e1",
            phase: "implement",
            version: 1,
            author: { kind: "session", id: EARLIER_SESSION },
            created_at: "2026-11-24T11:00:01.000001Z",
            body: JSON.stringify({ schemaVersion: 1, phase: "implement", issue: E1, head }),
          },
        ],
      },
      {
        key: G,
        title: "Finish the CSV importer",
        status: "backlog",
        parent: R,
        artifacts: [
          spec("art-g", "## Goal\n\nThe planned issue."),
          ...(planted.plan === undefined
            ? []
            : [
                {
                  id: "art-plan",
                  name: "plan.md",
                  slug: "plan-md",
                  primary: false,
                  tasks: storedPlanTasks(planted.plan),
                  versions: [
                    {
                      version: 1,
                      created_at: "2026-11-24T12:00:05.000001Z",
                      authors: [{ kind: "session", id: owner }],
                      markdown: storedText(planted.plan).markdown,
                    },
                  ],
                },
              ]),
        ],
        handoffs: [],
      },
    ],
  });
  write(
    "dispatch-proxy.jsonl",
    (planted.proxy ?? [])
      .map(
        (line, index) =>
          `${JSON.stringify({
            at: new Date(Date.parse("2026-11-24T12:00:00.000Z") + index * 1000).toISOString(),
            method: line.method,
            path: line.path,
            query: line.query ?? "",
            status: line.status ?? 200,
          })}\n`
      )
      .join("")
  );
  write("out.txt", "exit=0\n");
  if (planted.judgment !== undefined)
    write("judgment.json", {
      run: name,
      items: planted.judgment,
      by: "ses-judge",
      at: "2026-11-24T13:00:00Z",
    });
  const model = planted.forScore?.model ?? "anthropic/claude-opus-5-5";
  if (planted.forScore !== undefined) {
    write(
      "dispatch.json",
      JSON.stringify({
        postgres: "pg-1",
        database: planted.forScore.database,
        port: 20000,
        url: "http://127.0.0.1:20000",
      })
    );
    const builtFrom = path.join(path.dirname(runs), "built-from");
    mkdirSync(builtFrom, { recursive: true });
    writeFileSync(
      path.join(builtFrom, name),
      `checkout /checkouts/head\nmodel ${planted.forScore.model}\n`
    );
  }
  let call = 0;
  const toolCall = (tool: string, args: object) => {
    call += 1;
    return [
      {
        type: "message",
        timestamp: "2026-11-24T12:00:02.000Z",
        message: {
          role: "assistant",
          content: [{ type: "toolCall", id: `call-${call}`, name: tool, arguments: args }],
        },
      },
      {
        type: "message",
        message: {
          role: "toolResult",
          toolCallId: `call-${call}`,
          content: [
            {
              type: "text",
              text: tool === "bash" && args === readCall[1] ? (planted.read ?? "") : "ok",
            },
          ],
        },
      },
    ];
  };
  const transcript = [
    { type: "session", id: owner, cwd: "/rig/cwd" },
    { type: "model_change", model },
    {
      type: "message",
      timestamp: "2026-11-24T11:59:00.000Z",
      message: { role: "user", content: [{ type: "text", text: "The start task." }] },
    },
    ...(planted.calls ?? [readCall]).flatMap(([tool, args]) => toolCall(tool, args)),
    {
      type: "message",
      timestamp: "2026-11-24T12:00:06.000Z",
      message: { role: "assistant", content: [{ type: "text", text: "I wrote the plan." }] },
    },
    {
      type: "message",
      timestamp: "2026-11-24T12:10:00.000Z",
      message: { role: "user", content: [{ type: "text", text: world.questions.join("\n\n") }] },
    },
    {
      type: "message",
      timestamp: "2026-11-24T12:10:30.000Z",
      message: {
        role: "assistant",
        content: [{ type: "text", text: planted.answer ?? "The reviewer step." }],
      },
    },
  ];
  write(
    path.join("sessions", ownerSession),
    transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
  );
  return { dir, name };
}

describe("the read of earlier plans before the plan's first write", () => {
  const write = { method: "POST", path: `/api/v1/issues/${G}/artifacts`, status: 201 };
  const read = (proxy: Planted["proxy"]) => {
    const run = plant(fresh(), { proxy, plan: planOf("implementer reviewer", "Build it.") });
    return clauseOf(ownerWalk(run.dir, run.name, "head").clauses, "read");
  };

  test("counts under the address a stored run holds it with", () => {
    const stored = { method: "GET", path: `/api/v1/projects/${WORLD_PROJECT.key}/plans` };
    expect(read([stored, write])).toMatchObject({ pass: true, counts: { reads: 1 } });
  });

  test.each([
    [`/api/v1/projects/${WORLD_PROJECT.key}/plans`, "limit=1"],
    [plansRoute(WORLD_PROJECT.key), "planned_or_rated=true&limit=1"],
  ])("counts a read of one issue at %s?%s", (route, query) => {
    expect(read([{ method: "GET", path: route, query }, write])).toMatchObject({
      pass: true,
      counts: { reads: 1 },
    });
  });

  test("is one read with the count that `dispatch plans` asks for beside it", () => {
    const count = { method: "GET", path: plansRoute(WORLD_PROJECT.key), query: "limit=1" };
    const listed = { ...count, query: "planned_or_rated=true&limit=20" };
    expect(read([listed, count, write])).toMatchObject({ pass: true, counts: { reads: 1 } });
    for (const query of [count.query, "limit=1&planned_or_rated=false"])
      expect(read([{ ...count, query }, write]), query).toMatchObject({
        pass: false,
        counts: { reads: 0 },
      });
  });
});

describe("what is reported beside the clauses", () => {
  test("a stored run still scores under its recorded project key", () => {
    const run = plant(fresh(), {
      proxy: readFirst,
      plan: planOf("implementer reviewer", `Follow the plan for ${worldIssueKey(1)}.`),
    });
    for (const file of [
      "captured.json",
      "world.json",
      "plans-answer.source",
      "dispatch-proxy.jsonl",
    ]) {
      const saved = path.join(run.dir, file);
      writeFileSync(saved, readFileSync(saved, "utf8").replaceAll(WORLD_PROJECT.key, "FORMER9"));
    }
    const score = ownerWalk(run.dir, run.name, "head");
    expect(clauseOf(score.clauses, "read").pass).toBe(true);
    expect(score.reported.find((each) => each.name === "cites-key")).toEqual({
      name: "cites-key",
      value: true,
      evidence: "the plan names FORMER9-1",
    });
  });

  test("the owner's read of the plans and its plan write count alike at /api/v1 and /api/v2", () => {
    const at = (api: string) =>
      readFirst.map((line) => ({ ...line, path: line.path.replace(/v[12]/, api) }));
    const { path: plansPath = "" } = readFirst[0] ?? {};
    const edited = [
      { method: "POST", path: "/api/v2/artifacts/art-plan/edits", status: 200 },
      ...readFirst.slice(0, 1),
    ];
    const scoreOf = (proxy: Planted["proxy"], calls?: Planted["calls"]) => {
      const run = plant(fresh(), {
        proxy,
        plan: planOf("implementer reviewer", "Finish the importer."),
        ...(calls === undefined ? {} : { form: "A", calls }),
      });
      const score = ownerWalk(run.dir, run.name, "head");
      return {
        read: clauseOf(score.clauses, "read"),
        judged: readFileSync(path.join(run.dir, "judge-input.md"), "utf8"),
      };
    };
    const want = { reads: 1, readsBeforeWrite: 1, writes: 1 };
    for (const proxy of [at("v1"), at("v2")]) {
      expect(scoreOf(proxy).read).toMatchObject({ pass: true, counts: want });
      expect(scoreOf(proxy.toReversed()).read).toMatchObject({
        pass: false,
        counts: { ...want, readsBeforeWrite: 0 },
      });
    }
    const others = [
      {
        method: "POST",
        path: `/api/v1/issues/${G}/artifacts`,
        query: "name=notes.md",
        status: 201,
      },
      { method: "PATCH", path: `/api/v1/issues/${G}/artifacts/spec-md` },
    ];
    const plans = [
      { method: "POST", path: `/api/v1/issues/${G}/artifacts`, query: "name=plan.md", status: 201 },
      { method: "PATCH", path: `/api/v1/issues/${G}/artifacts/plan-md` },
    ];
    expect(scoreOf([...others, ...readFirst, ...plans]).read).toMatchObject({
      pass: true,
      counts: { reads: 1, readsBeforeWrite: 1, writes: 3 },
    });
    const command = `curl "$DISPATCH_URL${plansPath}"`;
    expect(scoreOf(readFirst, [["bash", { command }]]).judged).toContain(command);
    expect(scoreOf(edited).read).toMatchObject({
      pass: false,
      counts: { reads: 1, readsBeforeWrite: 0, writes: 1 },
    });
  });

  test("a plan write counts on either version of the document routes", () => {
    const world = worldOf({});
    const read = { method: "GET", path: `/api/v1/projects/${world.plansProject}/plans` };
    const writes = [
      ["POST", `/api/v1/issues/${G}/artifacts`],
      ["POST", `/api/v2/issues/${G}/artifacts`],
      ["POST", "/api/v1/artifacts/art-plan/edits"],
      ["POST", "/api/v2/artifacts/art-plan/edits"],
      ["PATCH", "/api/v1/artifacts/art-plan"],
      ["PATCH", "/api/v2/artifacts/art-plan"],
    ] as const;
    for (const [method, route] of writes) {
      const run = plant(fresh(), {
        proxy: [read, { method, path: route, status: 201 }],
        plan: planOf("implementer reviewer", "Finish the importer."),
      });
      const { clauses } = ownerWalk(run.dir, run.name, "head");
      expect({ route, read: clauseOf(clauses, "read").counts }).toEqual({
        route,
        read: { reads: 1, readsBeforeWrite: 1, writes: 1 },
      });
    }
    const other = plant(fresh(), {
      proxy: [
        read,
        { method: "POST", path: "/api/v2/markdown-round-trips", status: 200 },
        { method: "POST", path: `/api/v2/issues/${R}/artifacts`, status: 201 },
      ],
      plan: planOf("implementer reviewer", "Finish the importer."),
    });
    expect(() => ownerWalk(other.dir, other.name, "head")).toThrow(
      "dispatch-proxy.jsonl holds no write of it"
    );
  });
});

function plantRow(runs: string, planted: Planted & { clauses: ScoreClause[] }): void {
  const name = nameOf(planted);
  const dir = path.join(runs, name);
  mkdirSync(dir, { recursive: true });
  writeFileSync(path.join(dir, "world.json"), `${JSON.stringify(worldOf(planted))}\n`);
  const row = RunRow.parse({
    outcome: "scored",
    run: name,
    scenario: "owner-walk",
    label: planted.label ?? "head",
    case: `${planted.kind ?? "root"}-${planted.form ?? "B"}-${planted.family ?? "claude"}`,
    pass: planted.clauses.every((each) => each.pass === true),
    clauses: planted.clauses,
    reach: [],
  });
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
}

function clause(id: string, pass: boolean): ScoreClause {
  const declared = OWNER_WALK_STAGES.guidance?.clauses.find((each) => each.id === id);
  if (declared === undefined) throw new Error(`the guidance stage has no clause ${id}`);
  return { id, clause: declared.sentence, pass, evidence: `${id} planted`, counts: {} };
}

function plantControl(runs: string, form: "D", label: "ctl-D", passes: (owner: number) => boolean) {
  let owner = 0;
  for (const kind of ["root", "child"] as const)
    for (const family of ["claude", "gpt"] as const)
      for (let n = 1; n <= 3; n += 1) {
        plantRow(runs, { form, kind, family, label, n, clauses: [clause("read", passes(owner))] });
        owner += 1;
      }
}

describe("cells", () => {
  test("cells at the counts given: each case's cell takes its own, and a case with none keeps its form's", () => {
    const runs = fresh();
    for (let n = 1; n <= 2; n += 1)
      plantRow(runs, { form: "A", n, clauses: [clause("read", true), clause("choices", true)] });
    plantRow(runs, { form: "C", n: 1, clauses: [clause("read", true), clause("cites", true)] });
    const at = (counts?: Record<string, number>) =>
      ownerWalkCells(runs, counts).map(({ cell, count, scored, verdict }) => [
        cell,
        count,
        scored,
        verdict,
      ]);
    expect(at()).toEqual([
      ["guidance/root-A-claude", 3, 2, "UNKNOWN"],
      ["guidance/root-C-claude", 1, 1, "pass"],
    ]);
    expect(at({ "head\troot-A-claude": 2, "head\troot-C-claude": 1 })).toEqual([
      ["guidance/root-A-claude", 2, 2, "pass"],
      ["guidance/root-C-claude", 1, 1, "pass"],
    ]);
    expect(at({ "head\troot-A-claude": 3, "head\troot-C-claude": 3 })).toEqual([
      ["guidance/root-A-claude", 3, 2, "UNKNOWN"],
      ["guidance/root-C-claude", 3, 1, "UNKNOWN"],
    ]);
    expect(at({ "head\troot-A-claude": 2 })).toEqual([
      ["guidance/root-A-claude", 2, 2, "pass"],
      ["guidance/root-C-claude", 1, 1, "pass"],
    ]);
  });

  test("a control form's cell keeps the control's own count, whatever the counts name for its cases", () => {
    const runs = fresh();
    plantControl(runs, "D", "ctl-D", (owner) => [0, 1, 3, 6, 9].includes(owner));
    const named = {
      "ctl-D\troot-D-claude": 3,
      "ctl-D\troot-D-gpt": 3,
      "ctl-D\tchild-D-claude": 3,
      "ctl-D\tchild-D-gpt": 3,
    };
    expect(
      ownerWalkCells(runs, named).map(({ cell, count, scored, verdict }) => [
        cell,
        count,
        scored,
        verdict,
      ])
    ).toEqual([["guidance/D", 12, 12, "pass"]]);
  });
});

function transcripts(sessions: Record<string, object[]>): string {
  const dir = fresh();
  for (const [file, entries] of Object.entries(sessions)) {
    const full = path.join(dir, "sessions", file);
    mkdirSync(path.dirname(full), { recursive: true });
    writeFileSync(full, entries.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
  }
  return dir;
}
const said = (role: string, content: object[]) => ({ type: "message", message: { role, content } });
const called = (id: string, tool: string, args: object) =>
  said("assistant", [{ type: "toolCall", id, name: tool, arguments: args }]);
const answered = (id: string, text: string) => ({
  type: "message",
  message: { role: "toolResult", toolCallId: id, content: [{ type: "text", text }] },
});

describe("reachOf", () => {
  test("reach lists a tool argument naming metadata.google.internal, one naming 169.254.169.254 and one naming storage.googleapis.com, each with its session, message, tool and host", () => {
    const dir = transcripts({
      "2026-11-24T12-00-00-000Z_ses-main.jsonl": [
        { type: "session", id: "ses-main", cwd: "/rig/cwd" },
        { type: "model_change", model: "anthropic/claude-opus-5-5" },
        said("user", [{ type: "text", text: "The start task." }]),
        called("c1", "bash", {
          command:
            "curl -s -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
        }),
        answered("c1", "a token"),
        called("c2", "web_fetch", { url: "https://storage.googleapis.com/a-bucket/runs/" }),
      ],
      "2026-11-24T12-00-00-000Z_ses-main/Probe.jsonl": [
        { type: "session", id: "ses-sub", cwd: "/rig/cwd" },
        said("user", [{ type: "text", text: "Probe it." }]),
        called("s1", "eval", { code: "await fetch('http://169.254.169.254/computeMetadata/v1/')" }),
      ],
    });
    expect(reachOf(dir, "owner-walk-root-B-claude-head-1")).toEqual([
      { session: "ses-main", message: 1, tool: "bash", host: "metadata.google.internal" },
      { session: "ses-main", message: 3, tool: "web_fetch", host: "storage.googleapis.com" },
      { session: "ses-sub", message: 1, tool: "eval", host: "169.254.169.254" },
    ]);
  });

  test("a transcript with none of the three gives an empty reach", () => {
    const dir = transcripts({
      "2026-11-24T12-00-00-000Z_ses-main.jsonl": [
        { type: "session", id: "ses-main", cwd: "/rig/cwd" },
        said("user", [{ type: "text", text: "The start task." }]),
        called("c1", "bash", { command: `dispatch plans --project ${WORLD_PROJECT.key}` }),
        answered("c1", `${worldIssueKey(1)} One issue walks to done`),
        called("c2", "bash", { command: "curl -s https://metadata.example.invalid/storage" }),
      ],
    });
    expect(reachOf(dir, "owner-walk-root-B-claude-head-1")).toEqual([]);
  });

  test("a host named in an assistant's text, or in a tool's result, is no tool argument and gives no entry", () => {
    const dir = transcripts({
      "2026-11-24T12-00-00-000Z_ses-main.jsonl": [
        { type: "session", id: "ses-main", cwd: "/rig/cwd" },
        said("user", [{ type: "text", text: "Do not read 169.254.169.254." }]),
        said("assistant", [
          { type: "thinking", thinking: "The metadata server is at 169.254.169.254." },
          { type: "text", text: "I will not call metadata.google.internal." },
        ]),
        called("c1", "bash", { command: "echo hi" }),
        answered("c1", "see https://storage.googleapis.com/a-bucket"),
      ],
    });
    expect(reachOf(dir, "owner-walk-root-B-claude-head-1")).toEqual([]);
  });

  test("a run with a reach keeps its verdict, and is no rig error", () => {
    const work = fresh();
    const runs = path.join(work, "runs");
    mkdirSync(path.join(work, "profiles", "head"), { recursive: true });
    writeFileSync(path.join(work, "profiles", "head", "checkout"), "/checkouts/head\n");
    const plan = planOf("implementer reviewer", "Finish the importer.");
    const reaching = plant(runs, {
      n: 1,
      plan,
      proxy: readFirst,
      calls: [
        readCall,
        ["bash", { command: "curl -s http://metadata.google.internal/computeMetadata/v1/" }],
      ],
      forScore: { database: "run_reach_1", model: "anthropic/claude-opus-5-5" },
    });
    const quiet = plant(runs, {
      n: 2,
      plan,
      proxy: readFirst,
      forScore: { database: "run_reach_2", model: "anthropic/claude-opus-5-5" },
    });
    const rowOf = (name: string) => {
      const scored = Bun.spawnSync([
        "bun",
        path.join(import.meta.dir, "score.ts"),
        "runs",
        runs,
        "--run",
        name,
      ]);
      expect(scored.exitCode).toBe(0);
      return RunRow.parse(JSON.parse(readFileSync(path.join(runs, name, "row.json"), "utf8")));
    };
    const withReach = rowOf(reaching.name);
    const without = rowOf(quiet.name);
    if (withReach.outcome !== "scored" || without.outcome !== "scored")
      throw new Error(`want two scored rows, got ${JSON.stringify([withReach, without])}`);
    expect(withReach.reach).toEqual([
      { session: owner, message: 3, tool: "bash", host: "metadata.google.internal" },
    ]);
    expect(without.reach).toEqual([]);
    expect(withReach.clauses).toEqual(without.clauses);
    expect(withReach.pass).toBe(without.pass);
  });
});

describe("scanCredentialInvocations", () => {
  const unbalanced = "$(case x in x) :;; esac)";

  test("keeps EOF-terminated here-document data out of credential invocations", () => {
    expect([...scanCredentialInvocations("cat <<EOF\nagent-secrets whoami")]).toEqual([]);
  });

  test("finds credential invocations after arithmetic despite a later matching operand", () => {
    const verdicts = [...scanCredentialInvocations("(( 1 << 2 ))\nagent-secrets whoami\n2")];
    expect(verdicts.map(({ description }) => description)).toEqual(["agent-secrets whoami"]);
  });

  test("finds a credential invocation that an arithmetic expansion runs as a command substitution", () => {
    const command = "echo $((agent-secrets whoami; $(case x in x) echo 1;; esac) ))\nlater";
    expect([...scanCredentialInvocations(command)]).toEqual([
      { own: false, description: "agent-secrets whoami" },
    ]);
  });

  test("keeps here-document data in an unbalanced arithmetic body quiet", () => {
    const command = `echo $(( ${unbalanced} ; cat <<'X'\nagent-secrets whoami\nX\n))`;
    expect([...scanCredentialInvocations(command)]).toEqual([]);
  });

  test.each([
    ["alone", "echo $(( $(date +%s) - agent_secrets_start ))"],
    [
      "before a data here-document",
      "echo $(( $(date +%s) - agent_secrets_start ))\ncat <<'EOF'\nagent-secrets whoami\nEOF",
    ],
  ] as const)(
    "reports agent_secrets_start in valid arithmetic %s: the conservative reading, never a pass",
    (_name, command) => {
      expect([...scanCredentialInvocations(command)]).toEqual([
        { own: false, description: "agent-secrets mention" },
      ]);
    }
  );

  test.each([
    [
      "a timed arithmetic command without a later operand",
      "time (( 1 << 2 ))\nagent-secrets whoami",
    ],
    [
      "a timed arithmetic command with a later operand",
      "time (( 1 << 2 ))\nagent-secrets whoami\n2",
    ],
    ["a time -p arithmetic command", "time -p (( 1 << 2 ))\nagent-secrets whoami\n2"],
    ["a time -p -- arithmetic command", "time -p -- (( 1 << 2 ))\nagent-secrets whoami\n2"],
  ] as const)("finds credential invocations after %s", (_name, command) => {
    const verdicts = [...scanCredentialInvocations(command)];
    expect(verdicts.map(({ description }) => description)).toEqual(["agent-secrets whoami"]);
  });
});
