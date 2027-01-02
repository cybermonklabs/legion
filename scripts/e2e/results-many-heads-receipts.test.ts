import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  type CapturedRead,
  consumedResponseOf,
  inHeadOrder,
  type JsonObject,
  type JsonValue,
  jsonDiff,
  logicalReadProblems,
  oncePerKeyProblems,
  textDiff,
  textInHeadOrder,
} from "./results-many-heads-answers";

const driver = join(import.meta.dir, "results-many-heads.ts");
const doc = join(import.meta.dir, "docs/results-many-heads.md");
const scratch = temporaryDirectories("results-many-heads-receipts");

function declaredCases(): string[] {
  const fields = readFileSync(doc, "utf8")
    .split("\n")
    .filter((line) => line.startsWith("Cases:"));
  expect(fields).toHaveLength(1);
  return [...(fields[0] ?? "").matchAll(/`([^`]+)`/g)].map((match) => match[1] ?? "").sort();
}

function cellIds(): string[] {
  const run = Bun.spawnSync(["bun", driver, "cells"]);
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  return run.stdout
    .toString()
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => line.split(" ")[0] ?? "");
}

const unreadableRead = {
  access: [],
  answers: [],
  client: { integrity: "sha512-none", label: "head", source: "checkout", version: "0.0.0" },
  code: 0,
  command: "results --issue K-1 --json",
  form: "json",
  github: {
    after_release: 0,
    fetches: 0,
    file: "read.github-requests.json",
    gate_fired_key: null,
    peak_commit_pulls_in_flight: 0,
    peak_in_flight: 0,
    repeated_keys: [],
    requests: 0,
  },
  issue: "main",
  stderr_file: "read.stderr",
  stdout_file: "read.stdout",
  wall_ms: 1,
};

function storedCell(id: string, reads: unknown[]): unknown {
  return {
    cpus: 1,
    credentials: [],
    delay_ms: 0,
    fault: null,
    faults_set: [],
    gate_set: null,
    id,
    judge: { kind: "equal" },
    notes: [],
    ok: true,
    plan: "1",
    problems: [],
    reads,
    server: { commit: "0".repeat(40), label: "base", sha256: "0".repeat(64) },
  };
}

test("a run that judged every cell and cannot read what cell 8 holds still reports each case", () => {
  const dir = scratch();
  const work = join(dir, "work");
  const evidence = join(dir, "evidence");
  const receipts = join(dir, "receipts.txt");
  mkdirSync(work, { recursive: true });
  mkdirSync(evidence, { recursive: true });
  writeFileSync(join(work, "manifest.json"), JSON.stringify({ open_heads: [] }));
  writeFileSync(
    join(work, "provenance.json"),
    JSON.stringify({ clients: {}, cpus: 1, servers: {} })
  );
  writeFileSync(receipts, "");
  const ids = cellIds();
  expect(ids.length).toBeGreaterThan(0);
  for (const id of ids) {
    const cellDir = join(evidence, "cells", id);
    mkdirSync(cellDir, { recursive: true });
    const reads = id === "c1-json" ? [unreadableRead] : [];
    writeFileSync(join(cellDir, "cell.json"), JSON.stringify(storedCell(id, reads)));
  }

  const run = Bun.spawnSync(["bun", driver, "report"], {
    env: {
      ...process.env,
      LEGION_E2E_CASE_RECEIPTS: receipts,
      RESULTS_MANY_HEADS_AGENT_TOKEN: "a-token",
      RESULTS_MANY_HEADS_DATABASE: "none",
      RESULTS_MANY_HEADS_DATABASE_URL: "postgres://nobody@127.0.0.1:1/postgres?sslmode=disable",
      RESULTS_MANY_HEADS_EVIDENCE: evidence,
      RESULTS_MANY_HEADS_WEBHOOK_SECRET: "a-secret",
      RESULTS_MANY_HEADS_WORK: work,
    },
  });

  const stderr = run.stderr.toString();
  expect(stderr).toContain("c1-json");
  expect(stderr).toContain("ENOENT");
  expect(run.exitCode).not.toBe(0);
  const reported = [
    ...new Set(
      readFileSync(receipts, "utf8")
        .split("\n")
        .filter((line) => line !== "")
    ),
  ].sort();
  expect(reported).toEqual(declaredCases());
});

const correct = '{"checks":[{"block_id":"h-selectors","pass_stands":{"answer":"no"}}]}';
const wrong = '{"checks":[{"block_id":"h-selectors","pass_stands":{"answer":"yes"}}]}';
const receipt = {
  bytes: Buffer.byteLength(correct),
  exchange: 1,
  logical_read: "read-a",
  sha256: createHash("sha256").update(correct).digest("hex"),
  status: 200,
};
const completeAttempt = {
  bytes: Buffer.byteLength(correct),
  complete: true,
  exchange: 1,
  logical_read: "read-a",
  status: 200,
};
const completeAccess = {
  bytes: Buffer.byteLength(correct),
  db_calls: 3,
  elapsed_ms: 2_000,
  exchange: 1,
  status: 200,
};

function capturedRead(): CapturedRead {
  return {
    access: [
      { bytes: 17, db_calls: 9, elapsed_ms: 12_000, exchange: 2, status: 499 },
      completeAccess,
    ],
    answers: [
      completeAttempt,
      { bytes: 17, complete: false, exchange: 2, logical_read: "read-a", status: null },
    ],
    code: 0,
    command: "dispatch results --issue K-1",
    consumed: [receipt],
    logical_read: "read-a",
    wall_ms: 12_050,
  };
}

const bodies = new Map([
  [1, correct],
  [2, wrong],
]);

const heads: readonly JsonObject[] = [
  { commit: "a".repeat(40), pull_request: 12 },
  { commit: "b".repeat(40), pull_request: 7, repo: "acme/linked" },
  { commit: "c".repeat(40), pull_request: 7 },
];
const answers = ["yes", "no", "not_known"];

function answerNaming(places: readonly number[], said = answers): JsonValue {
  const bases = places.map((place) => heads[place] ?? {});
  return {
    checks: [
      {
        compared_with: bases,
        pass_stands: {
          subjects: places.map((place) => ({
            answer: said[place] ?? "",
            basis: heads[place] ?? {},
          })),
        },
      },
    ],
  };
}

const named = (place: number) =>
  `${heads[place]?.repo ?? ""}#${heads[place]?.pull_request} at ${heads[place]?.commit}`;

function printedWhole(places: readonly number[], said = answers): string {
  const items = places.flatMap((place) => [
    `  - ${named(place)} (Dispatch read it now): ${said[place]}.`,
    `    Pull request line: ${said[place]}`,
  ]);
  return ["- c-one (before_merge).", ...items, "  - pass by tester."].join("\n");
}

const printedInLine = (places: readonly number[]) =>
  `- c-one (before_merge). Compared with ${places.map((place) => `the head of ${heads[place]?.repo ?? "pull request "}${named(place).replace(/^[^#]*/, "")} (Dispatch read it now)`).join(", ")}.`;

test("the order of the pull requests is no difference, and a missing one or another answer is", () => {
  const diff = (got: JsonValue, want: JsonValue) => jsonDiff(inHeadOrder(got), inHeadOrder(want));
  const printed = (got: string, want: string) =>
    textDiff(textInHeadOrder(got), textInHeadOrder(want));
  expect(diff(answerNaming([2, 0, 1]), answerNaming([0, 1, 2]))).toEqual([]);
  expect(printed(printedWhole([2, 0, 1]), printedWhole([0, 1, 2]))).toEqual([]);
  expect(printed(printedInLine([2, 0, 1]), printedInLine([0, 1, 2]))).toEqual([]);

  expect(diff(answerNaming([2, 0]), answerNaming([0, 1, 2]))).not.toEqual([]);
  expect(printed(printedWhole([2, 0]), printedWhole([0, 1, 2]))).not.toEqual([]);
  expect(printed(printedInLine([2, 0]), printedInLine([0, 1, 2]))).not.toEqual([]);

  for (const changed of heads.keys()) {
    const said = answers.map((answer, place) => (place === changed ? "other" : answer));
    expect(diff(answerNaming([2, 0, 1], said), answerNaming([0, 1, 2]))).not.toEqual([]);
    expect(printed(printedWhole([2, 0, 1], said), printedWhole([0, 1, 2]))).not.toEqual([]);
  }
});

test("a cancelled hedge does not replace the consumed answer or its server timing", () => {
  const captured = capturedRead();
  const selected = consumedResponseOf(captured, bodies);
  expect(selected.problems).toEqual([]);
  expect(selected.answer).toEqual({
    checks: [{ block_id: "h-selectors", pass_stands: { answer: "no" } }],
  });
  expect(selected.exchange).toBe(1);
  expect(selected.access?.elapsed_ms).toBe(2_000);
  expect(captured.answers).toHaveLength(2);
  expect(captured.access).toHaveLength(2);
  expect(logicalReadProblems(captured, selected, 60_000)).toEqual([]);
});

test("duplicate work remains a failure when the response is selected successfully", () => {
  const captured = capturedRead();
  expect(consumedResponseOf(captured, bodies).problems).toEqual([]);
  expect(oncePerKeyProblems({ commit_pulls: { "repo@sha": { fetches: 2, requests: 2 } } })).toEqual(
    ["commit_pulls repo@sha: 2 fetches (2 requests) in one read"]
  );
});

test("a convenient correct 200 cannot replace the wrong 200 the client consumed", () => {
  const selected = consumedResponseOf(
    {
      ...capturedRead(),
      access: [completeAccess, { ...completeAccess, bytes: Buffer.byteLength(wrong), exchange: 2 }],
      answers: [
        completeAttempt,
        { ...completeAttempt, bytes: Buffer.byteLength(wrong), exchange: 2 },
      ],
      consumed: [
        {
          ...receipt,
          bytes: Buffer.byteLength(wrong),
          exchange: 2,
          sha256: createHash("sha256").update(wrong).digest("hex"),
        },
      ],
    },
    bodies
  );
  expect(selected.problems).toEqual([]);
  expect(selected.exchange).toBe(2);
  expect(jsonDiff(selected.answer ?? null, JSON.parse(correct))).toEqual([
    '$.checks[0].pass_stands.answer: "yes", want "no"',
  ]);
});

const rejected: readonly [string, Partial<CapturedRead>, string][] = [
  ["no completed response", { answers: [] }, "does not identify one attempt"],
  [
    "partial response only",
    { answers: capturedRead().answers.map((answer) => ({ ...answer, complete: false })) },
    "is no complete 200",
  ],
  ["no consumed-response evidence", { consumed: undefined }, "no consumed-response receipt"],
  ["another logical invocation", { logical_read: "read-b" }, "names another logical read"],
  [
    "wrong response bytes",
    { consumed: [{ ...receipt, sha256: createHash("sha256").update(wrong).digest("hex") }] },
    "does not match the bytes",
  ],
  [
    "wrong exchange",
    { consumed: [{ ...receipt, exchange: 999 }] },
    "does not identify one attempt",
  ],
  [
    "conflicting receipts",
    { consumed: [receipt, { ...receipt, exchange: 2 }] },
    "conflicting consumed-response receipts",
  ],
  ["no matching server request", { access: [] }, "no unique matching server request"],
  [
    "conflicting receipt status",
    { consumed: [{ ...receipt, status: 503 }, receipt] },
    "conflicting consumed-response receipts",
  ],
  [
    "missing server timing",
    { access: [{ ...completeAccess, elapsed_ms: null }] },
    "no server request timing",
  ],
  [
    "uncorrelated response",
    { uncorrelated: { access: [], answers: [completeAttempt] } },
    "no logical-read correlation",
  ],
  [
    "uncorrelated server request",
    { uncorrelated: { access: [completeAccess], answers: [] } },
    "no logical-read correlation",
  ],
  [
    "wrong server request",
    { access: capturedRead().access.filter((line) => line.exchange === 2) },
    "no unique matching server request",
  ],
  [
    "ambiguous server request",
    { access: [...capturedRead().access, completeAccess] },
    "no unique matching server request",
  ],
];

test.each(rejected)("rejects %s", (_name, changed, problem) => {
  const captured = { ...capturedRead(), ...changed };
  const selected = consumedResponseOf(captured, bodies);
  expect(logicalReadProblems(captured, selected, 60_000).join("\n")).toContain(problem);
  expect(selected.answer).toBeUndefined();
});

test("the client's printed JSON must be the consumed answer", () => {
  const captured = { ...capturedRead(), form: "json" };
  expect(consumedResponseOf(captured, bodies, correct).problems).toEqual([]);
  expect(consumedResponseOf(captured, bodies, wrong).problems).toEqual([
    "the client's printed JSON differs from its consumed response",
  ]);
});

test("the checks the client read as a page are judged as the answer it prints, and a read of the route keeps its page", () => {
  const check = { block_id: "h-selectors", pass_stands: { answer: "no" } };
  const around = { issue: "K-1", verification_artifact_id: "doc-1" };
  const page = { ...around, items: [check], limit: 200, offset: 0, total: 1 };
  const body = JSON.stringify(page);
  const bytes = Buffer.byteLength(body);
  const sha256 = createHash("sha256").update(body).digest("hex");
  const captured = {
    ...capturedRead(),
    answers: [{ ...completeAttempt, bytes }],
    consumed: [{ ...receipt, bytes, sha256 }],
  };
  const pages = new Map([[1, body]]);
  const printed = { ...around, checks: [check] };

  const json = consumedResponseOf({ ...captured, form: "json" }, pages, JSON.stringify(printed));
  expect(json).toMatchObject({ answer: printed, problems: [] });
  expect(consumedResponseOf({ ...captured, form: "json" }, pages, wrong).problems).toEqual([
    "the client's printed JSON differs from its consumed response",
  ]);
  expect(consumedResponseOf({ ...captured, form: "full" }, pages).answer).toEqual(printed);
  expect(consumedResponseOf({ ...captured, form: "v2" }, pages).answer).toEqual(page);
});

test("a later successful attempt does not restart the logical deadline", () => {
  const captured = { ...capturedRead(), wall_ms: 60_001 };
  const selected = consumedResponseOf(captured, bodies);
  expect(selected.access?.elapsed_ms).toBe(2_000);
  expect(logicalReadProblems(captured, selected, 60_000)).toEqual([
    "it took 60001 ms, past the client's 60000",
  ]);
});

test("concurrent invocations must each consume their own complete response", () => {
  const first = capturedRead();
  const second: CapturedRead = {
    ...capturedRead(),
    access: capturedRead().access.map((line) => ({
      ...line,
      exchange: (line.exchange ?? 0) + 2,
    })),
    answers: capturedRead().answers.map((answer) => ({
      ...answer,
      exchange: answer.exchange + 2,
      logical_read: "read-b",
    })),
    consumed: [{ ...receipt, exchange: 3, logical_read: "read-b" }],
    logical_read: "read-b",
  };
  const concurrentBodies = new Map<number, string>([...bodies, [3, correct], [4, wrong]]);
  expect(logicalReadProblems(first, consumedResponseOf(first, concurrentBodies), 60_000)).toEqual(
    []
  );
  expect(logicalReadProblems(second, consumedResponseOf(second, concurrentBodies), 60_000)).toEqual(
    []
  );
  const crossed = { ...second, consumed: first.consumed };
  expect(
    logicalReadProblems(crossed, consumedResponseOf(crossed, concurrentBodies), 60_000).join("\n")
  ).toContain("names another logical read");
});
