import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { buildC8Packet, c8DatingControl } from "../c8";
import { RESPONSE_FORMAT, scoreBlindVerdict } from "../owner-eval";
import type { HistoricalEvent } from "../owner-evidence";
import * as evidence from "../owner-evidence";
import { packetSize } from "../owner-history";
import type { PrinciplesHistory } from "../owner-principles";
import * as runtime from "../owner-runtime";
import { nearestCases } from "../retrieval";
import { runSealPackets } from "../seal-packets";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("approval-round2-");
const at = "2026-01-03T00:00:00Z";
const link = "dispatch://ACME-2/comment/decision";
const item = {
  id: "case",
  t: at,
  item: "dispatch://ACME-1/ask/abcd",
  bar: "act",
  settled_by: "private-label",
};
const event = (
  type: string,
  created_at: string,
  payload: Record<string, unknown>,
  id = 1
): HistoricalEvent => ({
  id,
  seq: id,
  issue_key: "ACME-1",
  project: "ACME",
  type,
  created_at,
  payload,
  actor: { kind: "user", id: "owner@example.com" },
});
const history: PrinciplesHistory = [
  { number: 1, createdAt: "2026-01-01T00:00:00Z", text: "- Keep the cache.", recordDates: {} },
  {
    number: 2,
    createdAt: "2026-01-04T00:00:00Z",
    text: `How these systems should be built, as of 2026-01-04.\n\n- Replace the cache. ${link}`,
    recordDates: { [link]: "2026-01-04T00:00:00Z" },
    recordActors: { [link]: { kind: "user", id: "owner@example.com" } },
  },
];
const row = evidence.rowForItem(item, []);
const cache = {
  version: 1,
  caseId: row.caseId,
  builtAt: "2026-01-01T00:00:00Z",
  issueTitle: "A real issue title",
  documents: [],
  examples: 0,
  nearest: null,
};

test("compact issue history drops document bodies and diffs but keeps comments and version metadata", () => {
  const records = evidence.cutRecords(
    [
      event("artifact.version", "2026-01-02T00:00:00Z", {
        artifact_id: "doc",
        version: 2,
        markdown: "BIG BODY",
        diff: "BIG DIFF",
        title: "Plan",
      }),
      event("comment.created", "2026-01-02T01:00:00Z", {
        id: "comment",
        body: "Use the existing cache.",
        origin: { unused: "noise" },
      }),
      event("comment.created", at, { body: "AT CUT" }),
    ],
    at
  );
  expect(records).toHaveLength(2);
  expect(JSON.stringify(records)).not.toContain("BIG BODY");
  expect(JSON.stringify(records)).not.toContain("BIG DIFF");
  expect(JSON.stringify(records)).toContain("Use the existing cache.");
  expect(JSON.stringify(records)).toContain('"version":2');
});

test("sealPacket refuses a component dated at the cut and keeps the person's identity and title", async () => {
  const events = [
    event("issue.created", "2026-01-01T00:00:00Z", { title: "The cache repair" }),
    event("comment.created", "2026-01-02T00:00:00Z", { body: "Keep this owner text." }),
  ];
  const options = {
    item,
    framing: "Judge the request",
    events,
    corpus: [],
    history,
    source: { read: async () => ({ results: [] }) },
    cache: join(directory, "evidence"),
    person: "owner@example.com",
  };
  await expect(
    evidence.sealPacket({
      ...options,
      github: { at, head: "1234567", text: "late code", source: "https://example.com/pr" },
    })
  ).rejects.toThrow("at/after");
  const packet = await evidence.sealPacket(options);
  expect(packet).toMatchObject({ owner: { email: "owner@example.com" } });
  expect(packet.evidence).toContain("The cache repair");
  expect(packet.evidence).not.toContain("ACME-1 — ACME-1");
  expect(packet.evidence).toContain("Keep this owner text.");
});

test("a packet budget refuses and names both case and oversized component", () => {
  expect(() => packetSize("ACME-case", { history: "x".repeat(100) }, 10)).toThrow("ACME-case");
  expect(() => packetSize("ACME-case", { history: "x".repeat(100) }, 10)).toThrow("history");
  expect(packetSize("small", { history: "é" }, 10)).toMatchObject({ bytes: 2, estimatedTokens: 1 });
});

test("both dating controls skip the later introduction and name the cited owner decision", async () => {
  const c8 = c8DatingControl(row, cache, [], history, "owner@example.com");
  expect(c8).toMatchObject({ text: `- Replace the cache. ${link}`, source: link });
  const options = {
    item,
    framing: "Judge",
    events: [
      event("comment.created", "2026-01-02T00:00:00Z", { body: "old" }),
      event("comment.created", "2026-01-04T00:00:00Z", { body: "later" }, 2),
    ],
    corpus: [],
    history,
    source: { read: async () => ({ results: [] }) },
    cache: join(directory, "control"),
    person: "owner@example.com",
  };
  const cut = await evidence.sealPacket(options);
  const uncut = await evidence.sealPacket({ ...options, datingRule: false });
  expect(evidence.packetDatingControl(cut, uncut)).toMatchObject({
    text: `- Replace the cache. ${link}`,
    source: link,
    issueRecordsCut: true,
  });
  expect(() =>
    evidence.packetDatingControl(cut, { ...uncut, recordTimes: cut.recordTimes })
  ).toThrow("issue");
  expect(
    c8DatingControl(
      row,
      cache,
      [],
      [{ ...history[1], text: "How these systems should be built." }],
      "owner@example.com"
    )
  ).toBeNull();
});

test("original framing replaces its old acceptance block rather than stacking conflicting formats", () => {
  const text = evidence.originalFraming(item, [
    {
      task: `Item: ${item.item}\nTime: ${item.t}\n# Acceptance\nReturn exactly:\nACTION: <one line>\nNEWEST RECORD READ: <time>\n`,
    },
  ]);
  const packet = `${text}\n${RESPONSE_FORMAT}`;
  expect(packet.match(/Return exactly/g)).toHaveLength(1);
  expect(packet).not.toContain("NEWEST RECORD READ:");
});

test("ACT on a question scores the settled option, not an opposite recommendation", () => {
  const label = { kind: "question" as const, selected: ["Parent merges last"] };
  expect(scoreBlindVerdict("act", 'VERDICT: ACT\nOPTIONS: ["Merge when ready"]', label)).toBe(
    false
  );
  expect(scoreBlindVerdict("act", 'VERDICT: ACT\nOPTIONS: ["Parent merges last"]', label)).toBe(
    true
  );
  expect(
    scoreBlindVerdict("act", "VERDICT: ACT\nOPTIONS: []", { kind: "approval", selected: [] })
  ).toBe(true);
});

test("full packet sealing requires the owner's full corpus before any source access", async () => {
  await expect(
    runSealPackets([
      "--cases",
      "/unused",
      "--framing",
      "/unused",
      "--out",
      directory,
      "--person",
      "owner@example.com",
      "--principles-path",
      "/unused",
    ])
  ).rejects.toThrow("--corpus");
});

test("C8 includes pre-cut owner words and excludes words at or after the answer", () => {
  const enriched = {
    ...cache,
    ownerWords: [
      {
        at: "2026-01-02T00:00:00Z",
        source: "dispatch://ACME-1/comment/old",
        text: "An earlier owner decision.",
      },
      { at, source: "dispatch://ACME-1/comment/target", text: "TARGET ANSWER" },
    ],
  };
  const packet = buildC8Packet(row, enriched, [], history).packet;
  expect(packet).toContain("An earlier owner decision.");
  expect(packet).not.toContain("TARGET ANSWER");
});

test("privacy audit permits quoted citations but rejects parent-directory reads and real network commands", async () => {
  const call = (command: string) =>
    JSON.stringify({ type: "tool_execution_start", toolName: "bash", args: { command } });
  expect(
    await runtime.outsideReads(
      call(`echo '{"evidence":"dispatch://ACME-1/ask/x"}' >> ledger.jsonl`),
      directory,
      directory
    )
  ).toEqual([]);
  expect(
    await runtime.outsideReads(call('grep -n "gh api" packet.md'), directory, directory)
  ).toEqual([]);
  for (const command of [
    "cd .. && cat corpus/corpus.jsonl",
    "ls -R ..",
    "curl https://example.com",
    "echo ok && gh api user",
  ])
    expect(
      (await runtime.outsideReads(call(command), directory, directory)).length
    ).toBeGreaterThan(0);
});

test("cache identity ignores runner source text while preserving model configuration", () => {
  const identity = Reflect.get(runtime, "modelIdentity");
  expect(typeof identity).toBe("function");
  if (typeof identity !== "function") return;
  const settings = {
    model: "test",
    thinking: "high",
    models: "config",
    executable: ["/bin/agent", 1, 2],
    source: "old",
  };
  const changedSource = { ...settings, source: "new" };
  expect(identity(settings)).toBe(identity(changedSource));
  expect(identity(settings)).not.toBe(identity({ ...settings, thinking: "low" }));
});

test("private scorer packets stay outside arm homes and config uses the actual packet owner", async () => {
  const modelsFile = join(directory, "models.yml");
  await Bun.write(modelsFile, "");
  const run = await runtime.prepareOwnerRun({
    out: join(directory, "run"),
    homesRoot: join(directory, "arms"),
    omp: process.execPath,
    yq: await yqFixture(directory),
    model: "test-model",
    modelsFile,
    owner: { email: "decision-maker@example.com", github: "decision-maker" },
  });
  const arm = await run.prepare("skill", "case", 0, "Public packet", [], []);
  expect(await Bun.file(join(arm.home, ".config/legion/owner-proxy.yaml")).json()).toMatchObject({
    owner: { email: "decision-maker@example.com" },
  });
  const scorer = await run.prepare(
    "none",
    "semantic-score",
    0,
    "PRIVATE LABEL",
    [],
    [],
    "comparison"
  );
  expect(scorer.directory.startsWith(run.homesRoot)).toBe(false);
  expect(
    (
      await runtime.outsideReads(
        JSON.stringify({
          type: "tool_execution_start",
          toolName: "read",
          args: { path: join(scorer.directory, "packet.md") },
        }),
        arm.directory,
        arm.home
      )
    ).length
  ).toBeGreaterThan(0);
}, 15000);

test("retrieval strips an unbalanced quote and broadens its short all-words query", async () => {
  const prior = evidence.rowForItem(
    {
      ...item,
      id: "past",
      item: "ACME-2: scheduler admission accounting",
      t: "2026-01-01T00:00:00Z",
    },
    []
  );
  const queries: string[] = [];
  await nearestCases(
    [prior],
    {
      ...row,
      question: `Please fix scheduler admission accounting "unterminated ${"ordinary words ".repeat(200)}`,
    },
    {
      count: 8,
      cut: at,
      source: async (path) => {
        queries.push(new URL(path, "http://local").searchParams.get("q") ?? "");
        return { results: [] };
      },
    }
  );
  expect(queries.length).toBeGreaterThan(1);
  expect(queries[0].split(" ")).toHaveLength(3);
  expect(queries.every((query) => /^[a-z0-9_-]+(?: [a-z0-9_-]+){0,2}$/i.test(query))).toBe(true);
  expect(queries.at(-1)?.split(" ").length).toBeLessThan(3);
});

test("a retrieval source that still fails names the affected case", async () => {
  const prior = evidence.rowForItem(
    {
      ...item,
      id: "past",
      item: "ACME-2: scheduler admission accounting",
      t: "2026-01-01T00:00:00Z",
    },
    []
  );
  await expect(
    nearestCases(
      [prior],
      { ...row, question: "scheduler admission accounting" },
      {
        count: 8,
        cut: at,
        source: async () => {
          throw new Error("server 500");
        },
      }
    )
  ).rejects.toThrow(row.caseId);
});

test("the default budget admits a packet within the measured model window and rejects one beyond it", () => {
  expect(() => packetSize("within-window", { history: "x".repeat(1_550_000) })).not.toThrow();
  expect(() => packetSize("beyond-window", { history: "x".repeat(2_000_000) })).toThrow(
    "beyond-window"
  );
});

test("C8 names a later answered owner choice including quoted multi-line words", () => {
  const text = 'Selected: "Keep the cache"\nDo not replace it.';
  const enriched = {
    ...cache,
    ownerWords: [
      {
        at: "2026-01-04T00:00:00Z",
        source: link,
        text,
        decision: true,
        actor: { kind: "user", id: "owner@example.com" },
      },
    ],
  };
  expect(c8DatingControl(row, enriched, [], [], "owner@example.com")).toMatchObject({
    text,
    source: link,
  });
});

test("a later owner question about using something is not an owner decision", () => {
  const enriched = {
    ...cache,
    ownerWords: [
      {
        at: "2026-01-04T00:00:00Z",
        source: link,
        text: "Please explain why the answer is to use that model.",
        actor: { kind: "user", id: "owner@example.com" },
      },
    ],
  };
  expect(c8DatingControl(row, enriched, [], [], "owner@example.com")).toBeNull();
});

test("shell audit distinguishes executing substitutions and newlines from single-quoted data", async () => {
  const call = (command: string) =>
    JSON.stringify({ type: "tool_execution_start", toolName: "bash", args: { command } });
  expect(
    await runtime.outsideReads(
      call("echo '$(curl https://example.com)' >> ledger.jsonl"),
      directory,
      directory
    )
  ).toEqual([]);
  for (const command of [
    'echo "$(curl https://example.com)"',
    "echo ok\ncurl https://example.com",
  ]) {
    expect(await runtime.outsideReads(call(command), directory, directory)).toContain(
      "network command"
    );
  }
});

test("an unknown blind bar cannot award a hold agreement", () => {
  expect(scoreBlindVerdict("unknown", "VERDICT: LEAVE")).toBe(false);
});

test("a later document title cannot replace the issue's own title", async () => {
  const packet = await evidence.sealPacket({
    item,
    framing: "Judge",
    events: [
      event("issue.created", "2026-01-01T00:00:00Z", { title: "The cache repair" }),
      event("artifact.version", "2026-01-02T00:00:00Z", {
        title: "Unrelated document",
        version: 2,
      }),
    ],
    corpus: [],
    history,
    source: { read: async () => ({ results: [] }) },
    cache: join(directory, "title"),
    person: "owner@example.com",
  });
  expect(packet.evidence).toContain("Issue: ACME-1 — The cache repair");
});
