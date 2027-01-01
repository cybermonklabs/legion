import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import * as corpus from "../build-corpus";
import * as c8 from "../c8";
import { buildC8Packet } from "../c8";
import { agreementReading, countVotes } from "../owner-eval";
import {
  cutRecords,
  type HistoricalEvent,
  readIssueEvents,
  rowForItem,
  sealPacket,
} from "../owner-evidence";
import { issueOwnerWords, packetSize, renderRecords } from "../owner-history";
import { principleEntries } from "../owner-principles";
import { validProxyAnswer } from "../owner-runtime";
import { renderCase } from "../render";
import { replayCase } from "../replay";
import { nearestCases } from "../retrieval";

const directory = temporaryDirectory("owner-proxy-contract-");
const person = "owner@example.com";
const at = "2026-01-03T00:00:00Z";
const item = {
  id: "case",
  t: at,
  item: "dispatch://ACME-1/ask/abcd",
  bar: "act",
  settled_by: "private",
};
function answered(id: number, delegated = false, kind = "question"): HistoricalEvent {
  return {
    id,
    seq: id,
    issue_key: "ACME-1",
    project: "ACME",
    type: "ask.answered",
    created_at: "2026-01-02T00:00:00Z",
    actor: {
      kind: "user",
      id: person,
      ...(delegated ? { act: { token_name: "fixture-agent" } } : {}),
    },
    payload: {
      id: `ask-${id}`,
      kind,
      question: "Keep the cache?",
      options: [{ id: "keep", label: "Keep" }],
      answer: {
        user: person,
        at: "2026-01-02T00:00:00Z",
        selected: ["Keep"],
        text: delegated ? "Delegated approval." : "Keep the cache.",
      },
    },
  };
}
const row = rowForItem(item, []);
const cache = {
  version: 1,
  caseId: row.caseId,
  builtAt: "2026-01-01T00:00:00Z",
  issueTitle: null,
  documents: [],
  examples: 0,
  nearest: null,
  ownerWords: [],
};

test("the owner's token does not turn an agent answer into an owner label or owner words", async () => {
  const delegated = answered(1, true);
  expect(corpus.caseOf(delegated, person)).toBeNull();
  expect(corpus.caseOf(answered(2), person)?.words).toBe("Keep the cache.");
  expect(issueOwnerWords([delegated, answered(2)], person).map((word) => word.text)).toEqual([
    expect.stringContaining("Keep the cache."),
  ]);
  const replayed = await readIssueEvents({ read: async () => [delegated, answered(2)] }, "ACME-1");
  expect(issueOwnerWords(replayed, person)).toHaveLength(1);
  const history = renderRecords(cutRecords(replayed, at));
  expect(history).toContain("Delegated approval.");
  expect(history).toContain("agent act with owner's token");
});

test("dropped delegated answers are counted once per answer and kind, and cannot become neighbours", () => {
  const read = new corpus.OwnerAnswers(person);
  for (const event of [
    answered(1, true, "approval"),
    answered(1, true, "approval"),
    answered(2, true),
    answered(3),
  ])
    read.note(event);
  expect(read.droppedByKind).toEqual({ approval: 1, question: 1 });
  expect([...read.cases.values()].map((value) => value.words)).toEqual(["Keep the cache."]);
});

test("the corpus picks the latest question revision even within one millisecond", () => {
  const event = answered(4);
  const revised = {
    ...event,
    payload: {
      ...event.payload,
      created_at: "2026-01-02T00:00:00.123451Z",
      edited_at: "2026-01-02T00:00:00.123453Z",
      asked_of_at: "2026-01-01T19:00:00.123452-05:00",
      answer: { user: person, at: "2026-01-02T00:00:01Z", selected: ["Keep"] },
    },
  };
  expect(corpus.caseOf(revised, person)?.decisionRequestedAt).toBe("2026-01-02T00:00:00.123453Z");
});

test("the corpus keeps an approval handed back one microsecond before the owner's answer", () => {
  const event = answered(5, false, "approval");
  const read = new corpus.OwnerAnswers(person);
  read.note({
    ...event,
    type: "ask.handed_back",
    created_at: "2026-01-02T00:00:00.123454Z",
    payload: { id: event.payload.id },
  });
  read.note({
    ...event,
    created_at: "2026-01-02T00:00:00.123455Z",
    payload: {
      ...event.payload,
      created_at: "2026-01-01T19:00:00.123450-05:00",
      edited_at: "2026-01-02T00:00:00.123453Z",
      answer: { user: person, at: "2026-01-02T00:00:00.123455Z", selected: ["Keep"] },
    },
  });
  expect([...read.cases.values()].map((row) => row.decisionRequestedAt)).toEqual([
    "2026-01-02T00:00:00.123454Z",
  ]);
});

test("sealPacket keeps delegated acts in issue history rather than in owner words", async () => {
  const packet = await sealPacket({
    item,
    framing: "Judge",
    events: [answered(1, true), answered(2)],
    corpus: [],
    history: [],
    source: { read: async () => ({ results: [] }) },
    cache: join(directory, "delegated"),
    person,
  });
  expect(packet.counts.ownerWords).toBe(1);
  expect(packet.ownerWords).toHaveLength(1);
  expect(
    packet.evidence.split("Owner's words on this issue:")[1].split("Nearest answered decisions:")[0]
  ).not.toContain("Delegated approval.");
  expect(packet.evidence).toContain("agent act with owner's token");
});

test("a code notice does not decide UNKNOWN or remove the request from C8", () => {
  const packet = buildC8Packet(
    { ...row, question: "Does src/cache.ts meet the review?" },
    cache,
    [],
    []
  );
  expect(packet.packet).toContain("no snapshot as of the case time is available");
  expect(packet.packet).toContain("ACT | CHANGES | LEAVE | UNKNOWN");
  const mention = buildC8Packet(
    { ...row, question: "Should <owner>/<repo>#123 use the shorter title?" },
    cache,
    [],
    []
  );
  expect(mention.codeReferences).toEqual([]);
});

test("UNKNOWN is a valid C8 answer only with its historical-code reason", () => {
  const answer = {
    text: "VERDICT: UNKNOWN\nOPTIONS: []\nANSWER: historical code not in corpus\nACTION: none\nBASIS: missing snapshot",
    failure: null,
  };
  expect(validProxyAnswer(answer)).toBe(false);
  expect(validProxyAnswer(answer, true)).toBe(true);
  expect(
    validProxyAnswer(
      { ...answer, text: answer.text.replace("historical code not in corpus", "not sure") },
      true
    )
  ).toBe(false);
});

test("C8 counts actual UNKNOWN answers by kind and arm instead of packet keywords", () => {
  const count = c8.c8UnknownCounts([
    { kind: "question", arm: "skill" },
    { kind: "question", arm: "skill" },
    { kind: "approval", arm: "none" },
  ]);
  expect(count).toEqual({
    approval: { skill: 0, none: 1, previous: 0 },
    question: { skill: 2, none: 0, previous: 0 },
  });
});

test("UNKNOWN votes stay unscored but reduce confidence over all judgements", () => {
  const known = { key: "ACT:keep", agreed: true };
  expect(countVotes("one", [known, known, { key: "", agreed: false, unknown: true }])).toEqual({
    caseId: "one",
    confidence: 2 / 3,
    agreed: true,
  });
  const q = { ...row, caseId: "one", kind: "question", selected: ["Keep"] };
  const u = { ...q, caseId: "all-unknown" };
  const votes = [0, 1, 2].flatMap((run) => [
    {
      caseId: q.caseId,
      arm: "none",
      run,
      key: run === 2 ? "" : "ACT:keep",
      agreed: run !== 2,
      valid: true,
      held: false,
      unknown: run === 2,
    },
    {
      caseId: u.caseId,
      arm: "none",
      run,
      key: "",
      agreed: false,
      valid: true,
      held: false,
      unknown: true,
    },
  ]);
  const reading = agreementReading([q, u], votes, "2026-01-02T00:00:00Z", ["none"]).kinds.question
    .arms.none;
  expect(reading.cases).toBe(1);
  expect(reading.confidence).toEqual([
    { caseId: "one", votes: 2, total: 3, confidence: 2 / 3, agreed: true },
  ]);
});

test("the GitHub login is explicit and absent by default, never inferred from email", async () => {
  const options = {
    item,
    framing: "Judge",
    events: [answered(2)],
    corpus: [],
    history: [],
    source: { read: async () => ({ results: [] }) },
    cache: join(directory, "identity"),
    person,
  };
  expect((await sealPacket(options)).owner).toEqual({ email: person, github: null });
  expect((await sealPacket({ ...options, ownerGithub: "review-owner" })).owner).toEqual({
    email: person,
    github: "review-owner",
  });
});

test("a question replays its named document at the newest version strictly before the case", async () => {
  const paths: string[] = [];
  const replayed = await replayCase(
    {
      ...row,
      question: "What should this draft say? Ref: dispatch://ACME-1/artifact/role-drafts-md",
    },
    undefined,
    async (path) => {
      paths.push(path);
      if (path === "/api/v1/issues/ACME-1/artifacts/role-drafts-md")
        return {
          id: "doc",
          name: "role-drafts.md",
          versions: [
            { number: 1, created_at: "2026-01-01T00:00:00Z" },
            { number: 2, created_at: at },
          ],
        };
      if (path === "/api/v1/artifacts/doc/versions/1")
        return { markdown: "The earlier draft.", created_at: "2026-01-01T00:00:00Z", named: true };
      throw new Error(`Unexpected historical read ${path}`);
    }
  );
  expect(replayed.complete).toBe(true);
  expect(replayed.documents).toHaveLength(1);
  expect(replayed.documents[0]).toMatchObject({
    markdown: "The earlier draft.",
    requestedVersion: 1,
  });
  expect(paths).not.toContain("/api/v1/artifacts/doc/versions/2");
});

test("retrieval uses corpus rarity instead of the first non-stop words", async () => {
  const earlier = [0, 1, 2, 3].map((index) => ({
    ...row,
    caseId: `past-${index}`,
    askId: `past-${index}`,
    issueKey: `ACME-${index + 2}`,
    answeredAt: "2026-01-01T00:00:00Z",
    question:
      index === 0 ? "parent accepted runtime scheduler admission" : "parent accepted runtime",
  }));
  const queries: string[] = [];
  await nearestCases(
    earlier,
    { ...row, question: 'Parent accepted runtime scheduler admission "unfinished' },
    {
      count: 1,
      cut: at,
      source: async (path) => {
        queries.push(new URL(`https://example.com${path}`).searchParams.get("q") ?? "");
        return { results: [] };
      },
    }
  );
  expect(queries[0]).toBe("scheduler admission parent");
});

test("each principles line keeps only its own citation date and control source", () => {
  const early = "dispatch://ACME-2/comment/early";
  const late = "dispatch://ACME-2/comment/late";
  const text = `- Keep the cache. ${early}\n- Replace the cache. ${late}`;
  const context = {
    createdAt: "2026-01-01T00:00:00Z",
    recordDates: { [early]: "2026-01-01T00:00:00Z", [late]: "2026-01-04T00:00:00Z" },
  };
  const cut = principleEntries(text, at, context);
  expect(cut).toHaveLength(1);
  expect(cut[0].sources).toEqual([{ link: early, at: "2026-01-01T00:00:00Z" }]);
  const uncut = principleEntries(text, at, { ...context, datingRule: false });
  expect(uncut[0].sources).not.toContainEqual({ link: late, at: "2026-01-04T00:00:00Z" });
});

test("the compact-packet guard leaves 200000 model tokens for output and skill overhead", () => {
  expect(() => packetSize("fits-measured-window", { packet: "x".repeat(1_700_000) })).not.toThrow();
  expect(() => packetSize("exceeds-measured-window", { packet: "x".repeat(1_900_000) })).toThrow(
    "exceeds-measured-window"
  );
});

test("anchored questions refuse an unreadable or post-cut version timestamp", async () => {
  const request = answered(1);
  request.payload.id = "abcd";
  request.payload.anchor = { artifact_id: "doc", version: 1 };
  const anchored = rowForItem(item, [request]);
  expect(anchored.questionArtifactId).toBe("doc");
  expect(corpus.caseOf(request, person)?.questionArtifactId).toBe("doc");
  const complete = [];
  for (const createdAt of ["2026-01-01T00:00:00Z", at, "not a timestamp"]) {
    const replayed = await replayCase(anchored, undefined, async (path) => {
      if (path === "/api/v1/artifacts/doc")
        return {
          id: "doc",
          name: "draft.md",
          versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
        };
      if (path === "/api/v1/artifacts/doc/versions/1")
        return { markdown: "Earlier draft", created_at: createdAt };
      throw new Error(`Unexpected anchored read ${path}`);
    });
    complete.push(replayed.complete);
  }
  expect(complete).toEqual([true, false, false]);
});

test("the last pre-cut question snapshot keeps its block's document anchor", () => {
  const opened = answered(1);
  opened.payload.id = "abcd";
  opened.payload.question = "The first wording.";
  const revised = {
    ...opened,
    id: 2,
    created_at: "2026-01-02T01:00:00Z",
    payload: {
      ...opened.payload,
      question: "The revised wording.",
      block_artifact: { id: "block-document", slug: "draft", primary: false },
    },
  };
  const later = {
    ...revised,
    id: 3,
    created_at: at,
    payload: { ...revised.payload, question: "The later wording." },
  };
  const replayed = rowForItem(item, [opened, revised, later]);
  expect(replayed.question).toBe("The revised wording.");
  expect(replayed.questionArtifactId).toBe("block-document");
  expect(corpus.caseOf(revised, person)?.questionArtifactId).toBe("block-document");
});

test.each(["image", "file"] as const)(
  "a versioned %s link is recorded without reading uploaded bytes",
  async (kind) => {
    const paths: string[] = [];
    const named = {
      ...row,
      question: "See dispatch://ACME-1/artifact/before@v1 and dispatch://ACME-1/artifact/before@v2",
    };
    const replayed = await replayCase(named, undefined, async (path) => {
      paths.push(path);
      if (path === "/api/v1/issues/ACME-1/artifacts/before")
        return {
          id: "upload",
          name: "before.png",
          kind,
          versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
        };
      throw new Error(`Uploaded bytes must not be read: ${path}`);
    });
    expect(replayed.complete).toBe(true);
    expect(replayed.documents).toHaveLength(1);
    expect(replayed.documents[0]).toMatchObject({
      omittedKind: kind,
      markdown: null,
      refusal: null,
    });
    expect(renderCase(named, replayed.documents)).toContain(
      `before.png: ${kind} artifact, not included`
    );
    expect(paths).toEqual(["/api/v1/issues/ACME-1/artifacts/before"]);
  }
);

test("an uploaded TSV in an approval is not parsed as a document version", async () => {
  const paths: string[] = [];
  const approval: corpus.CaseRow = {
    ...row,
    kind: "approval",
    approval: {
      documents: [
        { artifactId: "upload", name: "declarations.tsv", version: 1, requestedVersion: 1 },
      ],
      artifactSlug: null,
      artifactPrimary: null,
    },
  };
  const replayed = await replayCase(approval, undefined, async (path) => {
    paths.push(path);
    if (path === "/api/v1/artifacts/upload")
      return { id: "upload", kind: "file", name: "declarations.tsv" };
    return JSON.parse("lean_declaration\tproof_file\nlemma\tProof.v\n");
  });
  expect(replayed.complete).toBe(true);
  expect(renderCase(approval, replayed.documents)).toContain(
    "declarations.tsv: file artifact, not included"
  );
  expect(paths).toEqual(["/api/v1/artifacts/upload"]);
});

test("a real document JSON failure is not treated as an omitted upload", async () => {
  await expect(
    replayCase({ ...row, questionArtifactId: "doc" }, undefined, async (path) => {
      if (path === "/api/v1/artifacts/doc")
        return {
          id: "doc",
          kind: "doc",
          name: "spec.md",
          versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
        };
      return JSON.parse("lean_declaration is not JSON");
    })
  ).rejects.toThrow("lean_declaration");
});
