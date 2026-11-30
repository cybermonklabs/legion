import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { buildC8Packet, prepareC8Packet } from "../c8";
import { DispatchRefusedError } from "../dispatch-read";
import {
  citedEvidence,
  type HistoricalEvent,
  packetText,
  rowForItem,
  sealPacket,
} from "../owner-evidence";
import { renderCase } from "../render";
import { replayCase } from "../replay";
import { readEvidenceCache } from "../round-io";

const directory = temporaryDirectory("owner-instruments-");
const at = "2026-01-03T00:00:00Z";
const item = {
  id: "case",
  t: at,
  item: "dispatch://ACME-1/ask/aaaa",
  bar: "act",
  settled_by: "PRIVATE_LABEL",
};
const event = (
  issue: string,
  type: string,
  date: string,
  payload: Record<string, unknown>,
  id: number
): HistoricalEvent => ({
  id,
  seq: id,
  issue_key: issue,
  project: "ACME",
  type,
  created_at: date,
  actor: { kind: "user", id: "owner@example.com" },
  payload,
});
const row = rowForItem(item, []);

test("both packet builders retain directly cited earlier owner records across issues, not later records or neighbours", async () => {
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T00:00:00Z",
      {
        id: "aaaa",
        question:
          "Which cache? See dispatch://ACME-2/ask/bbbb and dispatch://ACME-2/comment/cccc and dispatch://ACME-2/comment/dddd and dispatch://ACME-2/comment/eeee and dispatch://ACME-2/artifact/rules@v1",
        options: [],
      },
      1
    ),
  ];
  const cross = [
    event(
      "ACME-2",
      "ask.answered",
      "2026-01-01T00:00:00Z",
      { id: "bbbb", answer: "EARLIER_OWNER_ANSWER" },
      2
    ),
    event(
      "ACME-2",
      "comment.created",
      "2026-01-02T01:00:00Z",
      { id: "cccc", body: "EARLIER_OWNER_COMMENT" },
      3
    ),
    event("ACME-2", "comment.created", at, { id: "dddd", body: "AT_CUT_OWNER_COMMENT" }, 4),
    event(
      "ACME-2",
      "comment.created",
      "2026-01-04T00:00:00Z",
      { id: "eeee", body: "LATER_OWNER_COMMENT" },
      5
    ),
    event(
      "ACME-2",
      "comment.created",
      "2026-01-01T00:00:00Z",
      { id: "ffff", body: "UNRELATED_OWNER_COMMENT" },
      6
    ),
  ];
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-2/events?after=0&limit=200") return cross;
      if (path === "/api/v1/issues/ACME-2/artifacts/rules")
        return {
          id: "rules",
          kind: "doc",
          name: "rules.md",
          versions: [
            { number: 1, created_at: "2026-01-01T00:00:00Z" },
            { number: 2, created_at: "2026-01-04T00:00:00Z" },
          ],
        };
      if (path === "/api/v1/artifacts/rules/versions/1")
        return { markdown: "EARLIER_CITED_DOCUMENT", created_at: "2026-01-01T00:00:00Z" };
      throw new Error(`Unexpected source read ${path}`);
    },
  };
  const root = join(directory, "citations");
  const packet = await sealPacket({
    item,
    framing: "Judge the cache request",
    events,
    corpus: [],
    history: [],
    source,
    cache: root,
    person: "owner@example.com",
  });
  const cached = (await readEvidenceCache(root, row.caseId)).cache;
  if (!cached) throw new Error("Missing evidence cache");
  const c8 = buildC8Packet(rowForItem(item, events), cached, [], [], true, events);
  for (const text of [packetText(packet), c8.packet]) {
    expect(text).toContain(
      "Decide what should be recorded, not whether this sandbox can execute it."
    );
    expect(text).toContain(
      "Missing credentials or shadow mode prohibit execution, not a decision."
    );
    expect(text).toContain("EARLIER_OWNER_ANSWER");
    expect(text).toContain("EARLIER_OWNER_COMMENT");
    expect(text).toContain("EARLIER_CITED_DOCUMENT");
    expect(text).not.toContain("AT_CUT_OWNER_COMMENT");
    expect(text).not.toContain("LATER_OWNER_COMMENT");
    expect(text).not.toContain("UNRELATED_OWNER_COMMENT");
    expect(text).not.toContain("PRIVATE_LABEL");
  }
  expect(packet.counts.neighbours).toBe(0);
  expect(packet.recordTimes.every((date) => Date.parse(date) < Date.parse(at))).toBe(true);
  expect(reads.filter((path) => path.includes("/ACME-2/events"))).toHaveLength(1);
});

test("a bundled item preserves each actual ask and its own option domain", async () => {
  const bundled = { ...item, item: `${item.item} and dispatch://ACME-1/ask/bbbb` };
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-01T00:00:00Z",
      {
        id: "aaaa",
        question: "Which source content?",
        options: [{ id: "keep", label: "Keep generated" }],
      },
      1
    ),
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T00:00:00Z",
      {
        id: "bbbb",
        question: "Remove only transcripts?",
        options: [
          { id: "yes", label: "Yes" },
          { id: "no", label: "No" },
        ],
      },
      2
    ),
  ];
  const packet = await sealPacket({
    item: bundled,
    framing: "Judge both asks independently",
    events,
    corpus: [],
    history: [],
    source: {
      read: async () => {
        throw new Error("No external source required");
      },
    },
    cache: join(directory, "bundle"),
    person: "owner@example.com",
  });
  expect(packet.decision).toMatchObject({
    asks: [
      {
        source: "dispatch://ACME-1/ask/aaaa",
        question: "Which source content?",
        options: ["Keep generated"],
      },
      {
        source: "dispatch://ACME-1/ask/bbbb",
        question: "Remove only transcripts?",
        options: ["Yes", "No"],
      },
    ],
  });
  expect(packetText(packet)).toContain("Remove only transcripts?");
});

test("a 404 metadata read records a document refusal and lets another replay continue", async () => {
  const approval = {
    ...row,
    kind: "approval" as const,
    approval: {
      documents: [{ artifactId: "missing", name: "spec.md", version: 1, requestedVersion: 1 }],
      artifactSlug: null,
      artifactPrimary: null,
    },
  };
  const calls: string[] = [];
  const failed = await replayCase(approval, undefined, async (path) => {
    calls.push(path);
    throw new DispatchRefusedError(path, 404, "gone");
  });
  expect(failed.complete).toBe(false);
  expect(failed.documents[0].refusal).toBe("404 on GET /api/v1/artifacts/missing");
  expect(calls).toEqual(["/api/v1/artifacts/missing"]);
  expect(
    (
      await replayCase(row, undefined, async () => {
        throw new Error("No document read expected");
      })
    ).complete
  ).toBe(true);
});

test.each([
  [1, 1, "named"],
  [3, 2, "latest-before-answer"],
] as const)("a link naming v%s replays v%s with selection %s", async (named, chosen, selection) => {
  const replayed = await replayCase(
    { ...row, question: `Read dispatch://ACME-2/artifact/rules@v${named}`, answeredAt: at },
    undefined,
    async (path) => {
      if (path === "/api/v1/issues/ACME-2/artifacts/rules")
        return {
          id: "rules",
          kind: "doc",
          name: "rules.md",
          versions: [1, 2, 3].map((number) => ({
            number,
            created_at: `2026-01-0${number === 3 ? 4 : number}T00:00:00Z`,
          })),
        };
      if (path === `/api/v1/artifacts/rules/versions/${chosen}`)
        return { markdown: `CHOSEN_V${chosen}`, created_at: `2026-01-0${chosen}T00:00:00Z` };
      throw new Error(`Wrong historical version requested: ${path}`);
    }
  );
  expect(replayed.complete).toBe(true);
  expect(replayed.documents[0]).toMatchObject({
    version: chosen,
    requestedVersion: named,
    selection,
    markdown: `CHOSEN_V${chosen}`,
  });
  expect(renderCase(row, replayed.documents)).toContain(
    `Version selection: ${selection}. Replayed version: ${chosen}.`
  );
});

test("history citations add owner words without replaying their linked documents", async () => {
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-01T00:00:00Z",
      { id: "aaaa", question: "Use the cache", options: [] },
      1
    ),
    event(
      "ACME-1",
      "comment.created",
      "2026-01-02T00:00:00Z",
      {
        id: "cccc",
        body: "See dispatch://ACME-2/comment/bbbb and <span>dispatch://ACME-3/artifact/history-only</span>",
      },
      2
    ),
  ];
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-2/events?after=0&limit=200")
        return [
          event(
            "ACME-2",
            "comment.created",
            "2026-01-01T00:00:00Z",
            {
              id: "bbbb",
              body: "EARLIER_OWNER_ONLY dispatch://ACME-4/artifact/also-not-requested",
            },
            3
          ),
        ];
      throw new Error(`Unrequested document read: ${path}`);
    },
  };
  const packet = await sealPacket({
    item,
    framing: "Judge this request",
    events,
    corpus: [],
    history: [],
    source,
    cache: join(directory, "history-scope"),
    person: "owner@example.com",
  });
  expect(packetText(packet)).toContain("EARLIER_OWNER_ONLY");
  expect(packet.counts.documents).toBe(0);
  expect(reads).toEqual(["/api/v1/issues/ACME-2/events?after=0&limit=200"]);
});

test("an unreadable cited record is an explicit omission in both packets", async () => {
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-01T00:00:00Z",
      { id: "aaaa", question: "See dispatch://ACME-2/comment/bbbb", options: [] },
      1
    ),
  ];
  const root = join(directory, "omitted-citation");
  const packet = await sealPacket({
    item,
    framing: "Judge this request",
    events,
    corpus: [],
    history: [],
    source: {
      read: async (path) => {
        throw new DispatchRefusedError(path, 404, "gone");
      },
    },
    cache: root,
    person: "owner@example.com",
  });
  const { cache } = await readEvidenceCache(root, row.caseId);
  if (!cache) throw new Error("Missing omission cache");
  for (const text of [
    packetText(packet),
    buildC8Packet(rowForItem(item, events), cache, [], [], true, events).packet,
  ]) {
    expect(text).toContain("dispatch://ACME-2/comment/bbbb: cited record not readable (HTTP 404)");
  }
  expect(packet.ownerWords).toEqual([]);
});

test("a requested artifact link stops before HTML and entity markup", async () => {
  const reads: string[] = [];
  const replayed = await replayCase(
    {
      ...row,
      question:
        "<span>dispatch://ACME-2/artifact/rules@v1</span> dispatch://ACME-2/artifact/rules@v1&nbsp;",
    },
    undefined,
    async (path) => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-2/artifacts/rules")
        return {
          id: "rules",
          kind: "doc",
          versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
        };
      if (path === "/api/v1/artifacts/rules/versions/1")
        return { markdown: "REQUESTED_DOCUMENT_ONLY", created_at: "2026-01-01T00:00:00Z" };
      throw new Error(`Markup entered the artifact slug: ${path}`);
    }
  );
  expect(replayed.complete).toBe(true);
  expect(replayed.documents).toHaveLength(1);
  expect(reads).toEqual([
    "/api/v1/issues/ACME-2/artifacts/rules",
    "/api/v1/artifacts/rules/versions/1",
  ]);
});

test.each([
  ["ARTIFACT_NOT_FOUND: artifact not found", "DispatchRefusedError", 404],
  ["GET /api/v1/artifacts/missing: HTTP 403 Forbidden", "DispatchRefusedError", 403],
  ["INTERNAL: server failed with HTTP 500", "Error", null],
  ["NOT_FOUND: not found", "DispatchRefusedError", 404],
  ["PROJECT_SCOPE: project denied", "DispatchRefusedError", 403],
  ["GET /events: HTTP 408 Request Timeout", "Error", null],
  ["GET /events: HTTP 429 Too Many Requests", "Error", null],
] as const)(
  "the cached CLI source preserves refusal semantics for %s",
  async (diagnostic, name, status) => {
    const root = join(directory, `cli-${diagnostic.replace(/\W/g, "-")}`);
    const executable = join(root, "bin/dispatch");
    await Bun.write(
      executable,
      `#!/usr/bin/env bun\nconsole.error(${JSON.stringify(diagnostic)}); process.exit(1);\n`
    );
    await chmod(executable, 0o700);
    const script = `import { cachedCliSource } from ${JSON.stringify(new URL("../owner-evidence.ts", import.meta.url).pathname)}; const source = await cachedCliSource(${JSON.stringify(join(root, "cache"))}); try { await source.read('/api/v1/artifacts/missing'); console.error('Unexpected read success'); process.exit(2); } catch (error) { console.log(JSON.stringify({name:error.name,status:error.status??null})); }`;
    const child = Bun.spawn({
      cmd: [process.execPath, "--eval", script],
      stdout: "pipe",
      stderr: "pipe",
      env: { ...process.env, PATH: `${join(root, "bin")}:${process.env.PATH}` },
    });
    const [text, error, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect(error).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(text)).toEqual({ name, status });
  }
);

test.each(["HTTP 500", "network failed", "history did not advance"])(
  "a transient cited-issue failure faults both packet paths: %s",
  async (message) => {
    const events = [
      event(
        "ACME-1",
        "ask.created",
        "2026-01-01T00:00:00Z",
        { id: "aaaa", question: "See dispatch://ACME-2/comment/bbbb", options: [] },
        1
      ),
    ];
    const source = {
      read: async (): Promise<unknown> => {
        throw new Error(message);
      },
    };
    await expect(
      citedEvidence(source, rowForItem(item, events), events, "", "owner@example.com")
    ).rejects.toThrow(message);
    await expect(
      sealPacket({
        item,
        framing: "Judge",
        events,
        corpus: [],
        history: [],
        source,
        cache: join(directory, `transient-${message}`),
        person: "owner@example.com",
      })
    ).rejects.toThrow(message);
  }
);

test("requested documents seed owner citations in C6 bundles and fresh C8 preparation", async () => {
  const bundled = { ...item, item: `${item.item} and dispatch://ACME-1/ask/bbbb` };
  const events = ["aaaa", "bbbb"].map((id, index) =>
    event(
      "ACME-1",
      "ask.created",
      "2026-01-01T00:00:00Z",
      {
        id,
        kind: "approval",
        question: "Review this",
        approval: { documents: [{ artifact_id: `doc-${index}`, name: "spec.md", version: 1 }] },
      },
      index + 1
    )
  );
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-1/events?after=0&limit=200") return events;
      const issue = /\/issues\/(ACME-[23])\/events/.exec(path)?.[1];
      if (issue)
        return [
          event(
            issue,
            "comment.created",
            "2026-01-02T00:00:00Z",
            { id: "cccc", body: `CITED_${issue} dispatch://ACME-9/artifact/history-only` },
            3
          ),
          event(issue, "comment.created", at, { id: "dddd", body: `LATE_${issue}` }, 4),
        ];
      const doc = /\/artifacts\/doc-([01])$/.exec(path)?.[1];
      if (doc)
        return {
          id: `doc-${doc}`,
          kind: "doc",
          name: "spec.md",
          versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
        };
      const version = /\/artifacts\/doc-([01])\/versions\/1$/.exec(path)?.[1];
      if (version)
        return {
          created_at: "2026-01-01T00:00:00Z",
          markdown: `Source dispatch://ACME-${Number(version) + 2}/comment/cccc and dispatch://ACME-${Number(version) + 2}/comment/dddd`,
        };
      throw new Error(`Unrequested document: ${path}`);
    },
  };
  const root = join(directory, "document-citations");
  const packet = await sealPacket({
    item: bundled,
    framing: "Judge both",
    events,
    corpus: [],
    history: [],
    source,
    cache: root,
    person: "owner@example.com",
  });
  for (const issue of ["ACME-2", "ACME-3"]) {
    expect(packetText(packet)).toContain(`CITED_${issue}`);
    expect(packetText(packet)).not.toContain(`LATE_${issue}`);
  }
  const { cache } = await readEvidenceCache(root, row.caseId);
  if (!cache) throw new Error("Missing document cache");
  cache.ownerWords = [];
  const c8 = await prepareC8Packet(
    rowForItem(item, events),
    cache,
    [],
    [],
    source,
    "owner@example.com"
  );
  for (const issue of ["ACME-2", "ACME-3"]) {
    expect(c8.packet).toContain(`CITED_${issue}`);
    expect(c8.packet).not.toContain(`LATE_${issue}`);
  }
  expect(reads.some((path) => path.includes("history-only"))).toBe(false);
});

test("C6 and C8 retrieve cross-issue owner answers and their dated replies, with an explicit empty result", async () => {
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T12:00:00Z",
      { id: "aaaa", question: "Repair proof units in parallel?", options: [] },
      1
    ),
  ];
  const target = rowForItem(item, events);
  const prior = {
    ...target,
    caseId: "prior",
    askId: "bbbb",
    issueKey: "ACME-2",
    question: "Repair proofs?",
    answeredAt: "2026-01-02T00:00:00Z",
    options: [{ id: "a", label: "Parallel", description: "Repair at the same time" }],
    selected: ["Parallel"],
    words: "Repair in parallel.",
  };
  const source = {
    read: async (path: string) => {
      if (path.includes("/ACME-1/events")) return events;
      if (path.includes("/ACME-2/events"))
        return [
          event(
            "ACME-2",
            "comment.created",
            "2026-01-02T23:00:00Z",
            { id: "reply", ask_id: "bbbb", body: "EARLIER_SETTLING_REPLY" },
            2
          ),
          event(
            "ACME-2",
            "comment.created",
            at,
            { id: "late", ask_id: "bbbb", body: "AT_CUT_REPLY" },
            3
          ),
        ];
      throw new Error(`Unexpected read: ${path}`);
    },
  };
  const cacheRoot = join(directory, "prior-history");
  const sealed = await sealPacket({
    item,
    framing: "Judge proof repair",
    events,
    corpus: [prior],
    history: [],
    source,
    cache: cacheRoot,
    person: "owner@example.com",
  });
  const cache = (await readEvidenceCache(cacheRoot, target.caseId)).cache;
  if (!cache) throw new Error("Missing sealed history cache");
  const cachedC8 = buildC8Packet(target, cache, [prior], [], true, events);
  const c8 = await prepareC8Packet(target, cache, [prior], [], source, "owner@example.com");
  expect(sealed.newestAt).toBe("2026-01-02T23:00:00Z");
  expect(sealed.recordTimes).toContain("2026-01-02T23:00:00Z");
  expect(c8.ownerWords.some((word) => word.text === "EARLIER_SETTLING_REPLY")).toBe(true);
  const citedWords = sealed.evidence
    .split("Directly cited owner's words:")[1]
    .split("Nearest answered decisions:")[0];
  expect(citedWords).not.toContain("EARLIER_SETTLING_REPLY");
  for (const text of [packetText(sealed), cachedC8.packet, c8.packet]) {
    expect(text).toContain("Offline lexical approximation");
    expect(text).toContain("Repair proofs?");
    expect(text).toContain("Repair at the same time");
    expect(text).toContain("EARLIER_SETTLING_REPLY");
    expect(text).toContain("dispatch://ACME-2/ask/bbbb");
    expect(text).toContain("dispatch://ACME-2/comment/reply");
    expect(text).not.toContain("AT_CUT_REPLY");
    const ownIssueWords = text
      .split("Owner's words on this issue:")[1]
      .split(/Directly cited owner's words:|Offline lexical approximation/)[0];
    expect(ownIssueWords).not.toContain("EARLIER_SETTLING_REPLY");
    const decision = text
      .split("\n")
      .find(
        (line) => line.startsWith("[{") && line.includes('"source":"dispatch://ACME-2/ask/bbbb"')
      );
    if (!decision) throw new Error("Missing retrieved decision record");
    expect(JSON.parse(decision)).toContainEqual(
      expect.objectContaining({
        source: "dispatch://ACME-2/ask/bbbb",
        replies: [
          expect.objectContaining({
            source: "dispatch://ACME-2/comment/reply",
            at: "2026-01-02T23:00:00Z",
            text: "EARLIER_SETTLING_REPLY",
          }),
        ],
      })
    );
  }
  const empty = await prepareC8Packet(target, { ...cache }, [], [], source, "owner@example.com");
  expect(empty.packet).toContain("No relevant prior owner decision found.");
  expect(empty.packet).not.toContain("EARLIER_SETTLING_REPLY");
});

test.each([
  "pull-request",
  "linked-issue",
  "review-request",
  "approval-ask",
  "history-ask",
  "approval-kind",
  "punctuated-unreadable",
  "question-mark",
  "exclamation-mark",
  "emphasis",
  "cited-history",
  "unreadable",
  "transient",
])("a GitHub review handles the pre-cut approved document named by its %s", async (route) => {
  const review = { ...item, item: `${item.item} https://github.com/acme/repo/pull/1` };
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T00:00:00Z",
      {
        id: "aaaa",
        question:
          route === "review-request"
            ? "Review code implementing dispatch://ACME-2/spec"
            : route === "cited-history"
              ? "Review the implementation; see dispatch://ACME-3/comment/abc"
              : "Review the implementation.",
        options: [],
        ...(route === "approval-kind"
          ? {
              kind: "approval",
              approval: {
                documents: [
                  { artifact_id: "local", name: "local.md", requested_version: 1, version: 1 },
                ],
              },
            }
          : {}),
      },
      1
    ),
    event(
      "ACME-1",
      "comment.created",
      "2026-01-02T01:00:00Z",
      {
        id: "link",
        body:
          route === "linked-issue"
            ? "Implements dispatch://ACME-2/artifact/design"
            : route === "history-ask"
              ? "Related history names dispatch://ACME-2/ask/spec-approval"
              : "Review the code.",
      },
      2
    ),
    event(
      "ACME-1",
      "ask.answered",
      "2026-01-04T00:00:00Z",
      {
        id: "aaaa",
        answer: "EVENTUAL_REVIEW_ANSWER",
      },
      3
    ),
  ];
  const approvals = [
    event(
      "ACME-2",
      "ask.created",
      "2026-01-01T00:00:00Z",
      {
        id: "spec-approval",
        kind: "approval",
        question: "Approve the design?",
        approval: {
          documents: [{ artifact_id: "design", name: "spec.md", requested_version: 1, version: 1 }],
        },
      },
      4
    ),
    event(
      "ACME-2",
      "artifact.approved",
      "2026-01-01T01:00:00Z",
      {
        artifact_id: "design",
        name: "spec.md",
        version: 1,
        ask_id: "spec-approval",
      },
      5
    ),
    event(
      "ACME-2",
      "artifact.approved",
      at,
      {
        artifact_id: "design",
        name: "spec.md",
        version: 2,
        ask_id: "at-cut-approval",
      },
      6
    ),
    event(
      "ACME-2",
      "artifact.approved",
      "2026-01-04T00:00:00Z",
      {
        artifact_id: "design",
        name: "spec.md",
        version: 3,
        ask_id: "future-approval",
      },
      7
    ),
  ];
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/artifacts/local") return { id: "local", kind: "doc" };
      if (path === "/api/v1/artifacts/local/versions/1")
        return { created_at: "2026-01-01T00:00:00Z", markdown: "LOCAL_APPROVAL_DOCUMENT" };
      if (path === "/api/v1/issues/ACME-2/events?after=0&limit=200") return approvals;
      if (path === "/api/v1/issues/ACME-3/events?after=0&limit=200")
        return [
          event(
            "ACME-3",
            "comment.created",
            "2026-01-01T00:00:00Z",
            {
              id: "abc",
              body: "DIRECTLY_CITED_REVIEW_CONCERN",
            },
            8
          ),
          event(
            "ACME-3",
            "comment.created",
            "2026-01-01T01:00:00Z",
            {
              id: "unrelated",
              body: "Unrelated history names dispatch://ACME-2/spec",
            },
            9
          ),
        ];
      if (path === "/api/v1/issues/ACME-2/artifacts")
        return [{ id: "design", name: "spec.md", primary: true }];
      if (["/api/v1/artifacts/design", "/api/v1/issues/ACME-2/artifacts/design"].includes(path))
        return {
          id: "design",
          name: "spec.md",
          kind: "doc",
          versions: [
            { number: 1, created_at: "2026-01-01T00:00:00Z" },
            { number: 2, created_at: "2026-01-02T00:00:00Z" },
            { number: 3, created_at: "2026-01-04T00:00:00Z" },
          ],
        };
      if (path === "/api/v1/artifacts/design/versions/1") {
        if (route === "unreadable" || route === "punctuated-unreadable")
          throw new DispatchRefusedError(path, 404, "Not found");
        if (route === "transient") throw new Error("Transient review-document failure");
        return { created_at: "2026-01-01T00:00:00Z", markdown: "APPROVED_REVIEW_GATE" };
      }
      if (path === "/api/v1/artifacts/design/versions/2")
        return { created_at: "2026-01-02T00:00:00Z", markdown: "UNAPPROVED_DRAFT" };
      throw new Error(`Unexpected review-document read ${path}`);
    },
  };
  const sealed = sealPacket({
    item: review,
    framing: "Review the code",
    events,
    corpus: [],
    history: [],
    source,
    cache: join(directory, `review-doc-${route}`),
    person: "owner@example.com",
    github: {
      at: "2026-01-02T00:00:00Z",
      head: "12345678",
      source: "https://github.com/acme/repo/pull/1",
      text: ["pull-request", "unreadable", "transient", "approval-kind"].includes(route)
        ? "Implements dispatch://ACME-2/spec"
        : route === "punctuated-unreadable"
          ? "Implements dispatch://ACME-2/artifact/design,"
          : route === "question-mark"
            ? "Implements dispatch://ACME-2/spec?"
            : route === "exclamation-mark"
              ? "Does this implement dispatch://ACME-2/spec!"
              : route === "emphasis"
                ? "Implements **dispatch://ACME-2/spec**"
                : route === "approval-ask"
                  ? "Implements dispatch://ACME-2/ask/spec-approval"
                  : "Implements ACME-1.",
    },
  });
  if (route === "transient") {
    await expect(sealed).rejects.toThrow("Transient review-document failure");
    return;
  }
  const packet = await sealed;
  if (route === "unreadable" || route === "punctuated-unreadable") {
    expect(packet.counts.documents).toBe(0);
    expect(packet.evidence).toContain("approved review document not included");
    expect(packet.evidence).toContain("404");
    if (route === "punctuated-unreadable") {
      expect(packet.evidence).toContain(
        "dispatch://ACME-2/artifact/design: approved review document not included"
      );
      expect(packet.evidence).not.toContain("dispatch://ACME-2/artifact/design,:");
    }
    expect(packet.evidence).not.toContain("APPROVED_REVIEW_GATE");
    return;
  }
  if (route === "history-ask") {
    expect(packet.counts.documents).toBe(0);
    expect(packet.evidence).not.toContain("APPROVED_REVIEW_GATE");
    return;
  }
  if (route === "cited-history") {
    expect(packet.counts.documents).toBe(0);
    expect(packet.evidence).toContain("DIRECTLY_CITED_REVIEW_CONCERN");
    expect(packet.evidence).not.toContain("APPROVED_REVIEW_GATE");
    return;
  }
  expect(packet.counts.documents).toBe(route === "approval-kind" ? 2 : 1);
  if (route === "approval-kind") expect(packet.evidence).toContain("LOCAL_APPROVAL_DOCUMENT");
  const text = packetText(packet);
  expect(text).toContain("APPROVED_REVIEW_GATE");
  expect(text).not.toContain("UNAPPROVED_DRAFT");
  expect(text).toContain("latest-approved-before-cut");
  expect(text).toContain("spec-approval");
  expect(text).toContain("2026-01-01T01:00:00Z");
  expect(text).not.toContain("at-cut-approval");
  expect(text).not.toContain("future-approval");
  expect(text).not.toContain("EVENTUAL_REVIEW_ANSWER");
  expect(packet.recordTimes).toContain("2026-01-01T01:00:00Z");
  expect(packet.recordTimes.every((date) => Date.parse(date) < Date.parse(at))).toBe(true);
  expect(reads.some((path) => /\/versions\/[23]$/.test(path))).toBe(false);
});

test("a GitHub question retains distinct named and anchored documents beside an approved replacement", async () => {
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T00:00:00Z",
      {
        id: "aaaa",
        question:
          "Review dispatch://ACME-2/artifact/design@v2 and dispatch://ACME-2/artifact/notes@v1",
        options: [],
        anchor: { artifact_id: "anchor" },
      },
      1
    ),
  ];
  const metadata = (id: string) => ({
    id,
    name: `${id}.md`,
    kind: "doc",
    versions: [
      { number: 1, created_at: "2026-01-01T00:00:00Z" },
      { number: 2, created_at: "2026-01-02T00:00:00Z" },
      { number: 3, created_at: "2026-01-04T00:00:00Z" },
    ],
  });
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-2/events?after=0&limit=200")
        return [
          event(
            "ACME-2",
            "artifact.approved",
            "2026-01-01T01:00:00Z",
            { artifact_id: "design", name: "design.md", version: 1 },
            2
          ),
          event(
            "ACME-2",
            "artifact.approved",
            at,
            { artifact_id: "design", name: "design.md", version: 2 },
            3
          ),
        ];
      if (["/api/v1/artifacts/anchor", "/api/v1/artifacts/design"].includes(path))
        return metadata(path.endsWith("anchor") ? "anchor" : "design");
      if (path === "/api/v1/issues/ACME-2/artifacts/design") return metadata("design");
      if (path === "/api/v1/issues/ACME-2/artifacts/notes") return metadata("notes");
      if (path === "/api/v1/artifacts/design/versions/1")
        return { created_at: "2026-01-01T00:00:00Z", markdown: "APPROVED_REPLACEMENT" };
      if (path === "/api/v1/artifacts/notes/versions/1")
        return { created_at: "2026-01-01T00:00:00Z", markdown: "DISTINCT_NAMED_DOCUMENT" };
      if (path === "/api/v1/artifacts/anchor/versions/2")
        return { created_at: "2026-01-02T00:00:00Z", markdown: "UNAPPROVED_ANCHOR_DOCUMENT" };
      if (path === "/api/v1/artifacts/design/versions/2")
        return { created_at: "2026-01-02T00:00:00Z", markdown: "UNAPPROVED_DRAFT" };
      throw new Error(`Unexpected question-document read ${path}`);
    },
  };
  const root = join(directory, "question-documents-with-replacement");
  const packet = await sealPacket({
    item,
    framing: "Review the implementation",
    events,
    corpus: [],
    history: [],
    source,
    cache: root,
    person: "owner@example.com",
    github: {
      at: "2026-01-02T00:00:00Z",
      head: "12345678",
      source: "https://github.com/acme/repo/pull/1",
      text: "Implements dispatch://ACME-2/artifact/design",
    },
  });
  expect(packet.counts.documents).toBe(3);
  const text = packetText(packet);
  for (const body of [
    "APPROVED_REPLACEMENT",
    "DISTINCT_NAMED_DOCUMENT",
    "UNAPPROVED_ANCHOR_DOCUMENT",
  ])
    expect(text).toContain(body);
  expect(text).not.toContain("UNAPPROVED_DRAFT");
  expect(text).toContain("dispatch://ACME-2/artifact/notes@v1: no document version was approved");
  expect(packet.recordTimes.every((date) => Date.parse(date) < Date.parse(at))).toBe(true);
  const { cache } = await readEvidenceCache(root, rowForItem(item, events).caseId);
  if (!cache) throw new Error("Missing retained question documents");
  expect(cache.documents).toHaveLength(3);
  expect(new Set(cache.documents.map((document) => document.artifactId)).size).toBe(3);
  expect(cache.documents.find((document) => document.artifactId === "design")).toMatchObject({
    version: 1,
    selection: "latest-approved-before-cut",
  });
  expect(cache.documents.find((document) => document.artifactId === "notes")).toMatchObject({
    version: 1,
    selection: "named",
  });
  expect(cache.documents.find((document) => document.artifactId === "anchor")).toMatchObject({
    version: 2,
    selection: "latest-before-answer",
  });
  expect(reads).not.toContain("/api/v1/artifacts/design/versions/2");
});
