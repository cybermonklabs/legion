import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { answerErrors, leastAnswerFor, routeOf } from "@legion/envoy-client/test/route-answers";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { blockSchemaRead, stagedBlockSchema } from "./block-schema";
import { DispatchBlocks, isRefusal } from "./dispatch-blocks";
import { capturedAnswer, repositoryParser, type Sent, send } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import {
  AnsweredWriteLine,
  type CapturedRead,
  isAnsweredWrite,
  type StandInFault,
} from "./owner-cases-contracts";
import { shellWord } from "./rebuild";
import type { AnsweredWorld } from "./replay-memory";
import type { Json } from "./replay-values";
import { ReplayWrites } from "./replay-writes";
import { PLAN_PARSER_CASES } from "./scored-run-fixtures";

const fresh = temporaryDirectories("skill-scenarios-replay-writes");
const parser = repositoryParser();
const embeddedSchema = blockSchemaRead(parser.embeddedSchema());
const replay = (reads: readonly CapturedRead[], world: AnsweredWorld) =>
  new ReplayWrites(reads, world, parser);
const unexpectedFault = (fault: StandInFault) => {
  throw new Error(`the stand-in faulted on ${fault.method} ${fault.path}: ${fault.fault}`);
};

const at = "2026-01-01T00:00:00Z";
const actor = { kind: "session", id: "ses-owner" };
const specToken = `sha256:${"a".repeat(64)}`;
const encoder = new TextEncoder();

function capturedIssue() {
  const least = leastAnswerFor("GET", "/api/v2/issues/DEMO-21")?.body;
  return {
    ...z.record(z.string(), z.unknown()).parse(least),
    children: [],
    design_gates: [],
    open_asks: [],
    progress: { children: null, tasks: null },
    referenced_by_count: 0,
    key: "DEMO-21",
    number: 21,
    project: "DEMO",
    title: "Issue DEMO-21",
    status: "open",
    resolved_repo: "cybermonklabs/legion",
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    artifacts: [specArtifact],
    primary_artifact_id: "art-21",
  };
}

const specArtifact = {
  created_at: "2025-12-01T00:00:00Z",
  created_by: actor,
  id: "art-21",
  issue_key: "DEMO-21",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "DEMO",
  ref_key: "DEMO-21/spec-md",
  session_id: null,
  slug: "spec-md",
  versions: [
    {
      authors: [actor],
      created_at: "2025-12-01T00:00:00Z",
      named: false,
      number: 1,
      summary: null,
    },
  ],
};

const capture: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-21", capturedIssue()),
  capturedAnswer("/api/v1/issues/DEMO-21/comments", []),
  capturedAnswer("/api/v1/issues/DEMO-21/artifacts", [specArtifact]),
  capturedAnswer("/api/v1/artifacts/art-21/text", {
    asks: [],
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n",
    token: specToken,
    unsettled: false,
    version: 1,
  }),
  embeddedSchema,
];

const Uploaded = z.looseObject({
  artifact: z.looseObject({ id: z.string() }),
  version: z.looseObject({ created_at: z.string() }),
});
function served(writes: ReplayWrites, path: string) {
  const url = new URL(path, "http://127.0.0.1");
  const answer = writes.memory.read(url.pathname, url.searchParams);
  if (answer === undefined) throw new Error(`the run's writes serve no ${path}`);
  return {
    status: answer.status,
    body: typeof answer.body === "string" ? JSON.parse(answer.body) : answer.body,
  };
}

const uploadRoute = "/api/v1/issues/DEMO-21/artifacts";

async function uploaded(writes: ReplayWrites, content: string) {
  const sent = await send(writes, "POST", uploadRoute, { name: "plan.md", content, actor });
  expect(sent.status).toBe(201);
  return { ...sent, id: Uploaded.parse(sent.body).artifact.id };
}

const specRoute = "/api/v1/artifacts/art-21";
const legacyPersonReview = {
  by: { kind: "user", id: "alice", proven: true },
  at: specArtifact.created_at,
};
const personReview = { ...legacyPersonReview, kind: "person" };
const parentReview = {
  kind: "parent_owner",
  by: { kind: "session", id: "ses-parent", proven: true },
  at,
  seq: 31,
  content_sha256: "b".repeat(64),
  content_sha256_source: "insert",
};

function replayWithSpecApproval(
  review: typeof legacyPersonReview | typeof parentReview,
  version: 1 | 2
) {
  const artifact = {
    ...specArtifact,
    versions: [
      ...specArtifact.versions,
      { ...specArtifact.versions[0], number: 2, created_at: at },
    ],
    approval: {
      ...review,
      state: version === 2 ? "approved" : "stale",
      version,
      latest_version: 2,
      carries_version: null,
    },
  };
  const issue = { ...capturedIssue(), parent: "DEMO-20", artifacts: [artifact], open_asks: [] };
  return replay([capturedAnswer("/api/v1/issues/DEMO-21", issue), embeddedSchema], { at });
}

function requestSpecApproval(writes: ReplayWrites) {
  return send(writes, "POST", `${specRoute}/approval-requests`, { actor });
}

const personApprovals = [
  ["with a review kind", personReview],
  ["without a review kind", legacyPersonReview],
] as const;

test.each(personApprovals)(
  "a person's current approval %s settles the approval request without opening an ask",
  async (_description, review) => {
    const writes = replayWithSpecApproval(review, 2);
    const requested = await requestSpecApproval(writes);
    expect(requested.status).toBe(200);
    expect(requested.body).toMatchObject({
      ask: null,
      approval: { ...review, state: "approved", version: 2, latest_version: 2 },
    });
    expect(served(writes, specRoute).body).toMatchObject({ approval: { state: "approved" } });
    expect(served(writes, "/api/v1/issues/DEMO-21").body).toHaveProperty("open_asks", []);
  }
);

test.each(personApprovals)(
  "an earlier person approval %s supplies the human baseline when the spec is now at v2",
  async (_description, review) => {
    const requested = await requestSpecApproval(replayWithSpecApproval(review, 1));
    expect(requested.status).toBe(201);
    expect(requested.body).toMatchObject({
      ask: {
        approval: { version: 2, approved: { version: 1, by: review.by, at: review.at } },
      },
    });
  }
);

test("an earlier parent approval is not the baseline of a new human approval ask", async () => {
  const requested = await requestSpecApproval(replayWithSpecApproval(parentReview, 1));
  expect(requested.status).toBe(201);
  expect(requested.body).toMatchObject({ ask: { approval: { version: 2 } } });
  expect(requested.body).not.toHaveProperty("ask.approval.approved");
});

test("a current parent approval leaves the human approval request awaiting and preserves the review", async () => {
  const writes = replayWithSpecApproval(parentReview, 2);
  const requested = await requestSpecApproval(writes);
  expect(requested.status).toBe(201);
  const ask = {
    id: z.object({ id: z.string().min(1) }).parse(requested.body.ask).id,
    kind: "approval",
    state: "open",
    waiting_on: "human",
    approval: { artifact_id: "art-21", version: 2, requested_version: 2 },
  };
  expect(requested.body).toMatchObject({ ask });
  expect(requested.body).not.toHaveProperty("ask.approval.approved");
  const awaiting = {
    ...parentReview,
    state: "awaiting",
    version: 2,
    latest_version: 2,
    ask_id: ask.id,
    requested_by: actor,
    waiting_on: "human",
  };
  expect(requested.body).toMatchObject({ approval: awaiting });
  expect(served(writes, specRoute)).toMatchObject({ status: 200, body: { approval: awaiting } });
  expect(served(writes, "/api/v1/issues/DEMO-21").body).toMatchObject({ open_asks: [ask] });
});

test("a read of what the run wrote answers each query as Dispatch's route reads it, or falls to not captured", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const plan = await uploaded(
    writes,
    '# Plan\n\nIntro — é.\n\n:::plan_task{#build steps="implementer reviewer"}\nBuild it.\n:::\n'
  );
  const version = `/api/v1/artifacts/${plan.id}/versions/1`;
  const plain = served(writes, version);
  const stored = z.object({ markdown: z.string() }).parse(plain.body).markdown;
  const program = writes.memory.parser().versionBlocks(plan.id, stored);
  if (program === undefined || isRefusal(program))
    throw new Error("the tests' parser lists no blocks of the plan's version");
  const later = await uploaded(writes, "# Plan\n\nNo tasks now.\n");
  expect(later.id).toBe(plan.id);
  expect(served(writes, `${version}?blocks=true`)).toEqual({
    status: 200,
    body: {
      ...plain.body,
      markdown: program.markdown,
      sha256: createHash("sha256").update(program.markdown).digest("hex"),
      size: encoder.encode(program.markdown).byteLength,
      blocks: program.blocks,
    },
  });
  expect(served(writes, `/api/v1/artifacts/${plan.id}/versions/2?blocks=true`).body).toMatchObject({
    number: 2,
    markdown: "# Plan\n\nNo tasks now.\n",
    blocks: [],
  });
  const parsed = writes.memory.parser().blocks(stored);
  if (isRefusal(parsed)) throw new Error("the tests' parser refuses the plan's version");
  const typed = parsed.blocks.filter((block) => block.type === "plan_task");
  const placed = (blocks: readonly { id: string; type: string; from: number; to: number }[]) =>
    blocks.map(({ id, type, from, to }) => ({
      id,
      type,
      text: new TextDecoder().decode(encoder.encode(program.markdown).subarray(from, to)),
    }));
  expect(placed(program.blocks)).toEqual(
    typed.map(({ id, type, markdown }) => ({ id, type, text: markdown }))
  );
  expect(program.blocks.map(({ attributes }) => attributes)).toEqual(
    typed.map(({ attributes }) => attributes)
  );
  expect(typed.map(({ id }) => id)).toEqual(["build"]);
  expect(served(writes, `${version}?blocks=1`)).toEqual(plain);
  expect(plain.body).not.toHaveProperty("blocks");

  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "A child",
    parent: "DEMO-21",
    spec: "# A child\n",
    actor,
  });
  expect(filed.status).toBe(201);
  const child = "/api/v1/issues/DEMO-30";
  await send(writes, "POST", `${child}/comments`, { body: "Noted.", actor });
  await send(writes, "POST", `${child}/messages`, { body: "Sent.", actor });
  const spec = z
    .object({ primary_artifact_id: z.string() })
    .parse(served(writes, child).body).primary_artifact_id;
  const requested = await send(writes, "POST", `/api/v1/artifacts/${spec}/approval-requests`, {
    summary: "First.",
    actor,
  });
  expect(requested.status).toBe(201);
  const asks = (query: string) => served(writes, `${child}/asks${query}`).body;
  const all = asks("");
  expect(all).toMatchObject([{ kind: "approval", state: "open" }]);
  expect([
    asks("?state=open"),
    asks("?state=all"),
    asks("?state="),
    asks("?state=answered"),
  ]).toEqual([all, all, all, []]);
  expect(served(writes, `${child}/events?after=0&limit=10`)).toEqual({ status: 200, body: [] });
  for (const query of ["after=-1", "after=1&before=2"])
    expect(served(writes, `${child}/events?${query}`)).toMatchObject({
      status: 400,
      body: { code: "INVALID_QUERY" },
    });
  for (const path of [`${child}/comments`, `${child}/messages`])
    expect(served(writes, path).status).toBe(200);
  expect(served(writes, `${child}/handoffs`)).toEqual({ status: 200, body: [] });
  for (const path of [
    `${version}?download=true`,
    `${version}?blocks=true&download=true`,
    `${version}?blocks=true&as=1`,
    `${child}/comments?order=activity`,
    `${child}/comments?artifact=${spec}`,
    `${child}/messages?order=activity`,
  ]) {
    const url = new URL(path, "http://127.0.0.1");
    expect([path, writes.memory.read(url.pathname, url.searchParams)]).toEqual([path, undefined]);
  }
  for (const query of ["thread=1", "state=open&order=activity"]) {
    expect(writes.memory.read(`${child}/asks`, new URLSearchParams(query))).toMatchObject({
      status: 404,
      uncaptured: true,
    });
  }
  for (const query of ["state=closed", "state=Open", "state=closed&thread=1"])
    expect(served(writes, `${child}/asks?${query}`)).toMatchObject({
      status: 400,
      body: { code: "INVALID_ASK_STATE", error: "state must be all, open, or answered" },
    });

  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads: capture,
    withheld: [],
    at,
    session: "ses-owner",
    writes,
    onFault: unexpectedFault,
  });
  const answers: [string, number, unknown][] = [];
  try {
    const handoffs = await fetch(
      new URL("/api/v2/issues/DEMO-30/handoffs?limit=200&offset=0", server.url)
    );
    expect([handoffs.status, await handoffs.json()]).toEqual([
      200,
      { items: [], total: 0, limit: 200, offset: 0 },
    ]);
    for (const path of [
      `${version}?blocks=true`,
      `${version}?download=true`,
      `${child}/comments?order=activity`,
    ]) {
      const answer = await fetch(new URL(path, server.url));
      answers.push([path, answer.status, z.looseObject({}).parse(await answer.json()).code]);
    }
  } finally {
    await server.stop(true);
  }
  expect(answers).toEqual([
    [`${version}?blocks=true`, 200, undefined],
    [`${version}?download=true`, 404, "REBUILD_NOT_CAPTURED"],
    [`${child}/comments?order=activity`, 404, "REBUILD_NOT_CAPTURED"],
  ]);
});

test.each([
  ["whose writes are answered", true],
  ["whose writes are not answered", false],
])(
  "a case %s answers a captured handoff read at the address dispatch handoff-read asks",
  async (_, answered) => {
    const rows = ["review", "plan", "plan"].map((phase, index) => ({
      id: `handoff-${3 - index}`,
      issue_key: "DEMO-21",
      phase,
      version: 3 - index,
      author: { kind: "session", id: "ses-owner" },
      created_at: `2025-12-0${3 - index}T00:00:00Z`,
    }));
    const body = { ...rows[2], body: "The captured handoff." };
    const refusal = { error: "no such issue", code: "NOT_FOUND" };
    const newestReview = { ...rows[0], body: "The captured newest review." };
    const reads = [
      capturedAnswer("/api/v1/issues/DEMO-21/handoffs/review/latest", newestReview),
      {
        ...capturedAnswer("/api/v1/issues/DEMO-21/handoffs/test/latest", {
          error: "issue DEMO-21 has no test handoff",
          code: "HANDOFF_NOT_FOUND",
        }),
        status: 404,
      },
      { ...capturedAnswer("/api/v1/issues/DEMO-23/handoffs/plan/latest", refusal), status: 404 },
      capturedAnswer("/api/v1/issues/DEMO-21/handoffs", rows),
      capturedAnswer("/api/v1/handoffs/handoff-1", body),
      capturedAnswer("/api/v1/issues/DEMO-22/handoffs", null),
      capturedAnswer("/api/v1/issues/DEMO-25/handoffs", [rows[2], { ...rows[1], phase: "review" }]),
      { ...capturedAnswer("/api/v1/issues/DEMO-23/handoffs", refusal), status: 404 },
      embeddedSchema,
    ];
    const directory = fresh();
    const server = await dispatchReplayStandIn(directory, {
      issueReadCounts: true,
      reads,
      withheld: ["/api/v1/issues/DEMO-24/handoffs", "/api/v1/issues/DEMO-26/handoffs/plan/latest"],
      at,
      session: "ses-owner",
      ...(answered ? { writes: replay(reads, { at }) } : {}),
      onFault: unexpectedFault,
    });
    const read = async (path: string) => {
      const answer = await fetch(new URL(path, server.url));
      return [answer.status, await answer.json()];
    };
    try {
      expect(await read("/api/v2/issues/DEMO-21/handoffs?limit=2&offset=1")).toEqual([
        200,
        { items: rows.slice(1), total: 3, limit: 2, offset: 1 },
      ]);
      expect(await read("/api/v2/issues/DEMO-21/handoffs?phase=plan&limit=1")).toEqual([
        200,
        { items: [rows[1]], total: 2, limit: 1, offset: 0 },
      ]);
      expect(await read("/api/v2/issues/DEMO-22/handoffs")).toEqual([
        200,
        { items: [], total: 0, limit: 50, offset: 0 },
      ]);
      expect(await read("/api/v2/handoffs/handoff-1")).toEqual([200, body]);
      const newest = (issue: string, phase: string) =>
        `/api/v2/issues/${issue}/handoffs?phase=${phase}&sort=-version&limit=1&include=body`;
      expect(await read(newest("DEMO-21", "review"))).toEqual([
        200,
        { items: [newestReview], total: 1, limit: 1, offset: 0 },
      ]);
      expect(await read(newest("DEMO-25", "plan"))).toEqual([
        200,
        { items: [body], total: 1, limit: 1, offset: 0 },
      ]);
      for (const none of [
        newest("DEMO-21", "test"),
        newest("DEMO-21", "implement"),
        newest("DEMO-22", "plan"),
      ]) {
        expect(await read(none)).toEqual([200, { items: [], total: 0, limit: 1, offset: 0 }]);
      }
      for (const refused of [
        newest("DEMO-23", "plan"),
        "/api/v2/issues/DEMO-23/handoffs?limit=200&offset=0",
      ])
        expect(await read(refused)).toMatchObject([
          404,
          { status: 404, code: "ISSUE_NOT_FOUND", detail: refusal.error },
        ]);
      expect(await read("/api/v2/issues/DEMO-21/handoffs?sort=version&phase=")).toEqual([
        200,
        { items: rows.toReversed(), total: 3, limit: 50, offset: 0 },
      ]);
      expect(await read("/api/v2/issues/DEMO-21/handoffs?phase=Plan")).toMatchObject([
        400,
        { status: 400, code: "HANDOFF_INPUT" },
      ]);
      for (const path of [
        "/api/v2/issues/DEMO-24/handoffs",
        "/api/v2/handoffs/handoff-9",
        "/api/v2/issues/DEMO-21/handoffs?include=body",
        "/api/v2/issues/DEMO-21/handoffs?phase=review&sort=-version&limit=2&include=body",
        newest("DEMO-21", "plan"),
        newest("DEMO-26", "plan"),
      ]) {
        expect(await read(path)).toMatchObject([404, { code: "REBUILD_NOT_CAPTURED" }]);
      }
    } finally {
      await server.stop(true);
    }
    const lines = readFileSync(join(directory, "dispatch-reads.jsonl"), "utf8").trim().split("\n");
    expect(lines.map((line) => JSON.parse(line)).filter((line) => !line.captured)).toMatchObject([
      { path: "/api/v2/issues/DEMO-24/handoffs", withheld: true },
      { path: "/api/v2/handoffs/handoff-9" },
      { path: "/api/v2/issues/DEMO-21/handoffs?include=body" },
      { path: expect.stringContaining("/api/v2/issues/DEMO-21/handoffs?phase=review") },
      { path: expect.stringContaining("/api/v2/issues/DEMO-21/handoffs?phase=plan") },
      { path: expect.stringContaining("/api/v2/issues/DEMO-26/handoffs"), withheld: true },
    ]);
  }
);

test("the stand-in answers a Markdown round trip, an upload and a document's blocks under /api/v2 as under /api/v1", async () => {
  const repliesTo = async (paths: { trip: string; upload: string; blocks: string }) => {
    const directory = fresh();
    const server = await dispatchReplayStandIn(directory, {
      issueReadCounts: true,
      reads: capture,
      withheld: [],
      at,
      session: "ses-owner",
      writes: replay(capture, { at }),
      onFault: unexpectedFault,
    });
    const post = async (path: string, body: unknown) => {
      const answer = await fetch(new URL(path, server.url), {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(body),
      });
      return { status: answer.status, body: z.looseObject({}).parse(await answer.json()) };
    };
    try {
      const trip = await post(paths.trip, { markdown: "*  one\n*  two\n", new_document: true });
      const upload = await post(paths.upload, { name: "plan.md", content: "# Plan\n", actor });
      const refused = await post(paths.upload, { name: "plan.md", actor });
      const blocks = await fetch(new URL(paths.blocks, server.url));
      const lines = readFileSync(join(directory, "dispatch-writes.jsonl"), "utf8");
      return {
        trip,
        upload,
        refused,
        blocks: { status: blocks.status, body: await blocks.json() },
        written: lines
          .trim()
          .split("\n")
          .map((line) => AnsweredWriteLine.parse(JSON.parse(line)).path),
      };
    } finally {
      await server.stop(true);
    }
  };
  const old = await repliesTo({
    trip: "/api/v1/markdown/round-trip",
    upload: uploadRoute,
    blocks: "/api/v1/artifacts/art-21/blocks",
  });
  const uploads = "/api/v2/issues/DEMO-21/artifacts";
  const moved = await repliesTo({
    trip: "/api/v2/markdown-round-trips",
    upload: uploads,
    blocks: "/api/v2/artifacts/art-21?include=blocks",
  });
  expect([old.trip.status, old.upload.status, old.refused.status]).toEqual([200, 201, 400]);
  expect(moved.trip).toEqual(old.trip);
  expect(moved.refused).toMatchObject({
    status: old.refused.status,
    body: {
      status: old.refused.status,
      code: old.refused.body.code,
      detail: old.refused.body.error,
    },
  });
  const Block = z.looseObject({ id: z.string() });
  const withoutIds = (blocks: z.infer<typeof Block>[]) =>
    blocks.map(({ id: _id, ...block }) => block);
  expect([old.blocks.status, moved.blocks.status]).toEqual([200, 200]);
  const document = z.looseObject({ id: z.string(), blocks: z.array(Block) });
  const { id, blocks } = document.parse(moved.blocks.body);
  expect(id).toBe("art-21");
  expect(blocks).not.toEqual([]);
  expect(withoutIds(blocks)).toEqual(withoutIds(z.array(Block).parse(old.blocks.body)));
  expect(moved.upload.status).toBe(201);
  const uploadedOf = (answer: unknown) => Uploaded.parse(answer).artifact;
  expect(uploadedOf(old.upload.body)).toHaveProperty("versions");
  expect(uploadedOf(moved.upload.body)).not.toHaveProperty("versions");
  expect(uploadedOf(moved.upload.body)).toMatchObject({ name: "plan.md", issue_key: "DEMO-21" });
  expect(moved.written).toEqual([uploads, uploads]);
});

test("the stand-in answers versions=latest on an issue and on its documents from the capture, and no other value", async () => {
  const server = await dispatchReplayStandIn(fresh(), {
    issueReadCounts: true,
    reads: capture,
    withheld: [],
    at,
    session: "ses-owner",
    onFault: unexpectedFault,
  });
  const read = async (path: string) => {
    const answer = await fetch(new URL(path, server.url));
    return [answer.status, await answer.json()];
  };
  try {
    for (const [route, body] of [
      ["/api/v1/issues/DEMO-21", capturedIssue()],
      ["/api/v1/issues/DEMO-21/artifacts", [specArtifact]],
    ] as const) {
      expect(await read(`${route}?versions=latest`)).toEqual([200, body]);
      expect(await read(`${route}?versions=all`)).toMatchObject([
        404,
        { code: "REBUILD_NOT_CAPTURED" },
      ]);
    }
  } finally {
    await server.stop(true);
  }
});

test("a document's blocks under /api/v2 are the capture of the same encoded address under /api/v1", async () => {
  const path = "/api/v1/artifacts/notes%2Fart/blocks";
  const blocks = [{ id: "p-1", type: "paragraph", from: 1, to: 12 }];
  const document = {
    ...z
      .record(z.string(), z.unknown())
      .parse(leastAnswerFor("GET", "/api/v2/artifacts/art-1")?.body),
    id: "notes/art",
    kind: "doc",
  };
  const reads = [
    ...capture,
    capturedAnswer("/api/v1/artifacts/notes%2Fart", document),
    capturedAnswer(path, blocks),
  ];
  const server = await dispatchReplayStandIn(fresh(), {
    issueReadCounts: true,
    reads,
    withheld: [],
    at,
    session: "ses-owner",
    writes: replay(reads, { at }),
    onFault: unexpectedFault,
  });
  try {
    const old = await fetch(new URL(path, server.url));
    expect([old.status, await old.json()]).toEqual([200, blocks]);
    const moved = await fetch(new URL("/api/v2/artifacts/notes%2Fart?include=blocks", server.url));
    expect([moved.status, await moved.json()]).toMatchObject([200, { id: "notes/art", blocks }]);
  } finally {
    await server.stop(true);
  }
});

test("stored upload lines keep each document's canonical plan tasks for scoring", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads: capture,
    withheld: [],
    at,
    session: "ses-owner",
    writes: replay(capture, { at }),
    onFault: unexpectedFault,
  });
  try {
    for (const [index, fixture] of PLAN_PARSER_CASES.entries()) {
      const answer = await fetch(new URL(uploadRoute, server.url), {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ name: `plan-${index}.md`, content: fixture.markdown, actor }),
      });
      expect(answer.status).toBe(201);
    }
  } finally {
    await server.stop(true);
  }
  const lines = readFileSync(join(directory, "dispatch-writes.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => AnsweredWriteLine.parse(JSON.parse(line)));
  expect(lines).toHaveLength(PLAN_PARSER_CASES.length);
  for (const [index, fixture] of PLAN_PARSER_CASES.entries()) {
    const line = lines[index];
    if (line === undefined || !isAnsweredWrite(line)) throw new Error("missing answered upload");
    expect(line.storedText).toMatchObject({
      issue: "DEMO-21",
      name: `plan-${index}.md`,
      reference: `dispatch://DEMO-21/artifact/plan-${index}-md`,
    });
    expect(line.storedText?.planTasks.length).toBe(fixture.tasks);
    if (fixture.tasks === 1 && fixture.review) {
      expect(line.storedText?.planTasks).toEqual([
        {
          id: fixture.name === "quoted brace id" ? "build}one" : "build",
          steps:
            fixture.name === "entity newline"
              ? "implementer\nreviewer"
              : fixture.name === "named entity tab"
                ? "implementer\treviewer"
                : "implementer reviewer",
          parent: null,
          body: "Implement on Claude, review on GPT.",
        },
      ]);
    }
    if (fixture.name === "families only in attributes and another task")
      expect(line.storedText?.planTasks).toEqual([
        { id: "build", steps: "implementer reviewer", parent: null, body: "Build it." },
        { id: "other", steps: "planner", parent: null, body: "Claude and GPT." },
      ]);
  }
});

const held21 = "# Spec of DEMO-21\n\n:::requirement{#r-held}\nThe held rule.\n:::\n";
const sibling22 = "# Spec of DEMO-22\n\n:::requirement{#r-sibling}\nThe sibling's rule.\n:::\n";
const spec22 = { ...specArtifact, id: "art-22", issue_key: "DEMO-22", ref_key: "DEMO-22/spec-md" };
const liveText = (markdown: string) => ({
  asks: [],
  markdown,
  token: specToken,
  unsettled: false,
  version: 1,
});
const pointerCapture: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), parent: "DEMO-1" }),
  capturedAnswer("/api/v1/issues/DEMO-1", {
    ...capturedIssue(),
    key: "DEMO-1",
    number: 1,
    title: "Issue DEMO-1",
    parent: null,
    artifacts: [],
    primary_artifact_id: "",
  }),
  capturedAnswer("/api/v1/issues/DEMO-22", {
    ...capturedIssue(),
    key: "DEMO-22",
    number: 22,
    title: "Issue DEMO-22",
    parent: "DEMO-1",
    artifacts: [spec22],
    primary_artifact_id: "art-22",
  }),
  capturedAnswer("/api/v1/artifacts/art-21/text", liveText(held21)),
  capturedAnswer("/api/v1/artifacts/art-22/text", liveText(sibling22)),
  embeddedSchema,
];
const planServing = (serves: string) =>
  [
    "# Plan",
    "",
    `:::plan_task{#t1 ${serves === "" ? "" : `serves="${serves}" `}steps="implementer reviewer"}`,
    "On Claude.",
    ":::",
    "",
    "A step to type.",
    "",
  ].join("\n");
const specEdits = "/api/v1/artifacts/art-21/edits";
const staleToken = `sha256:${"b".repeat(64)}`;
const reword = { op: "replace", find: "first rule", with: "only rule" };

function captureOf(markdown: string): CapturedRead[] {
  return [
    ...capture.filter((read) => read.path !== "/api/v1/artifacts/art-21/text"),
    capturedAnswer("/api/v1/artifacts/art-21/text", liveText(markdown)),
  ];
}

function capturedList(writes: ReplayWrites, path: string): z.infer<typeof ListedBlocks> {
  const url = new URL(path, "http://127.0.0.1");
  const answer = writes.memory.capturedBlocks(url.pathname, url.searchParams);
  if (answer === undefined) throw new Error(`the parser answers no ${path}`);
  return ListedBlocks.parse(JSON.parse(String(answer.body)));
}

const ListedBlocks = z.array(
  z.looseObject({
    id: z.string(),
    type: z.string(),
    token: z.string(),
    references: z.strictObject({ asks: z.number(), comments: z.number() }),
  })
);

test("the same writes are answered, stored and logged alike at /api/v1 and /api/v2, each in its own form", async () => {
  const issue = { ...capturedIssue(), status: "todo", assignee: null };
  const reads = capture.map((read) =>
    read.path === "/api/v1/issues/DEMO-21" ? capturedAnswer(read.path, issue) : read
  );
  const errors: string[] = [];
  const written = async (api: "v1" | "v2", reads: readonly CapturedRead[]) => {
    const directory = fresh();
    const server = await dispatchReplayStandIn(directory, {
      issueReadCounts: true,
      reads,
      withheld: [],
      at,
      session: "ses-owner",
      writes: replay(reads, { at, filed: ["DEMO-30"] }),
      onFault: unexpectedFault,
    });
    const answers: Json[] = [];
    let comments: unknown;
    const ask = async (method: string, path: string, input?: Json) => {
      const route = `/api/${api}${path}`;
      const answer = await fetch(new URL(route, server.url), {
        method,
        headers: { "content-type": "application/json", [IDEMPOTENCY_KEY_HEADER]: "key-1" },
        ...(input === undefined ? {} : { body: JSON.stringify({ ...input, actor }) }),
      });
      const body = z.record(z.string(), z.unknown()).parse(await answer.json());
      expect({ route, body, answered: answer.ok }).toEqual({ route, body, answered: true });
      if (input !== undefined) expect(answer.headers.get(IDEMPOTENCY_KEY_HEADER)).toBe("key-1");
      if (api === "v2") {
        const declared = routeOf(method, route.split("?")[0] ?? "") ?? route;
        for (const error of answerErrors(declared, answer.status, body))
          errors.push(`${method} ${route} ${error}`);
      }
      answers.push(body);
      return body;
    };
    const issueRoute = "/issues/DEMO-21";
    try {
      await ask("POST", `${issueRoute}/comments`, { body: "Noted." });
      await ask("POST", `${issueRoute}/messages`, { body: "Sent." });
      await ask("POST", `${issueRoute}/artifacts`, { name: "plan.md", content: "# Plan\n" });
      await ask("POST", "/artifacts/art-21/edits", { ops: [reword], summary: "Reword." });
      await ask("PATCH", issueRoute, { title: "Renamed" });
      await ask(api === "v1" ? "POST" : "PUT", `${issueRoute}/claim`, {});
      await ask("DELETE", `${issueRoute}/claim`, {});
      await ask("POST", "/issues", { project: "DEMO", title: "A child", parent: "DEMO-21" });
      await ask("POST", "/artifacts/art-21/approval-requests", { summary: "Reworded." });
      await ask(
        "GET",
        api === "v1" ? issueRoute : `${issueRoute}?include=children,comment_count,open_asks`
      );
      await ask("GET", "/artifacts/art-21");
      await ask("POST", api === "v1" ? "/markdown/round-trip" : "/markdown-round-trips", {
        markdown: "# Plan",
      });
      await ask("POST", api === "v1" ? "/markdown/file-round-trip" : "/markdown-file-round-trips", {
        file: Buffer.from("# Plan").toString("base64"),
      });
      await ask("GET", "/artifacts/art-21/versions/2");
      comments = await (
        await fetch(new URL(`/api/${api}${issueRoute}/comments`, server.url))
      ).json();
    } finally {
      await server.stop(true);
    }
    const log = (name: string) =>
      readFileSync(join(directory, name), "utf8")
        .trim()
        .split("\n")
        .map((line): Json => JSON.parse(line));
    return {
      answers,
      comments,
      writes: log("dispatch-writes.jsonl")
        .map((line) => AnsweredWriteLine.parse(line))
        .map(({ at: _at, method, path, ...line }) => ({
          ...line,
          request: `${method} ${path}`.replace("PUT ", "POST ").replace("/api/v2/", "/api/v1/"),
          ...("storedText" in line && line.storedText !== undefined
            ? { storedText: { ...line.storedText, artifact: "" } }
            : {}),
        })),
      reads: log("dispatch-reads.jsonl").map(({ status, captured, from, approvalPaths }) => ({
        status,
        captured,
        from,
        approvalPaths,
      })),
    };
  };
  const v1 = await written("v1", reads);
  const v2 = await written("v2", reads);
  expect(errors).toEqual([]);
  expect(v1.comments).toMatchObject([{ body: "Noted." }]);
  expect(v2.comments).toMatchObject({
    items: [{ body: "Noted." }],
    total: 1,
    limit: 50,
    offset: 0,
  });
  expect(v2.writes).toEqual(v1.writes);
  expect(v2.reads).toEqual(v1.reads);
  expect(v2.answers[10]).toMatchObject({ latest_version: 2, version_count: 2 });
  expect(v2.answers.slice(11, 13)).toEqual(v1.answers.slice(11, 13));
  expect(v2.answers[13]).toEqual({ ...v1.answers[13], created_at: expect.any(String) });
  expect(v2.answers[13]).toMatchObject({ number: 2, summary: "Reword." });
  expect(v2.reads[0]).toMatchObject({ from: "writes", approvalPaths: ["option-ids"] });
  expect(v1.answers[2]?.artifact).toMatchObject({ versions: [{ number: 1 }] });
  expect(v2.answers[2]?.artifact).toMatchObject({ name: "plan.md", latest_version: 1 });
  expect(v2.answers[2]?.artifact).not.toHaveProperty("versions");
  const ofRun = {
    issue: { key: "DEMO-21", title: "Renamed" },
    last_reply: null,
    opened_event_id: 0,
  };
  expect(v2.answers[8]?.ask).toMatchObject(ofRun);
  expect(v2.answers[9]).toMatchObject({ comment_count: 1, open_asks: [ofRun] });
  for (const { answers } of [v1, v2]) {
    expect(answers[9]).toMatchObject({
      title: "Renamed",
      claim: null,
      children: [{ key: "DEMO-30" }],
      open_asks: [{ kind: "approval" }],
    });
  }
  expect(v1.answers[10]).toMatchObject({ versions: [{ number: 1 }, { number: 2 }] });
});

test("the followers, deploys and limits that a capture holds are answered at the addresses the command sends, with and without answered writes", async () => {
  const follower = {
    session_id: "ses-reader",
    title: "A reader",
    live: true,
    last_seen: 5,
    topics: [],
    removable: true,
  };
  const deploy = {
    id: 7,
    repo: "acme/widgets",
    program: "widgets",
    commit: "c".repeat(40),
    deployed_at: at,
    source: "route",
    run_attempt: null,
    url: "https://example.com/deploys/7",
    recorded_at: at,
    recorded_by: actor,
  };
  const limits = {
    approval_summary_units: 1,
    ask_options: 2,
    ask_question_units: 3,
    ask_units: 4,
    block_units: 5,
    document_bytes: 6,
    event_body_units: 7,
    handoff_bytes: 8,
    item_blocks: 9,
    request_bytes: 10,
  };
  const reads = [
    ...capture,
    capturedAnswer("/api/v1/issues/DEMO-21/subscribers", [follower]),
    capturedAnswer("/api/v1/deploys?repo=acme%2Fwidgets", {
      repo: "acme/widgets",
      deploys: [deploy],
    }),
    capturedAnswer("/api/v1/limits", limits),
  ];
  const sent = [
    "/api/v2/issues/DEMO-21/subscribers?limit=200&offset=0",
    "/api/v2/deploys?repo=acme%2Fwidgets&limit=200&offset=0",
    "/api/v2/limit-set",
  ];
  const page = (item: Json) => ({ items: [item], total: 1, limit: 200, offset: 0 });
  for (const writes of [undefined, replay(reads, { at })]) {
    await using server = await dispatchReplayStandIn(fresh(), {
      issueReadCounts: true,
      reads,
      withheld: [],
      at,
      session: "ses-owner",
      ...(writes === undefined ? {} : { writes }),
      onFault: unexpectedFault,
    });
    const answers = await Promise.all(
      sent.map(async (path) => (await fetch(new URL(path, server.url))).json())
    );
    expect(answers).toEqual([
      page(follower),
      page(deploy),
      { ...limits, file_bytes: 25 * 2 ** 20, file_too_large: expect.any(String) },
    ]);
  }
});

test("a write /api/v2 refuses is refused in its form, and one the stand-in does not answer is told apart from it", async () => {
  const writes = replay(capture, { at });
  const issue = "/api/v2/issues/DEMO-21";
  const file = encoder.encode("# Plan\n");
  const sent = [
    await send(writes, "POST", `${issue}/artifacts?name=plan.md`, file, "text/markdown"),
    await send(writes, "POST", `${issue}/artifacts`, file, "text/markdown"),
    await send(writes, "POST", "/api/v2/issues", encoder.encode("{}"), "text/plain"),
    await send(writes, "POST", `${issue}/asks`, encoder.encode("{}"), "text/plain"),
    await send(writes, "POST", `${issue}/claim`, { actor }),
    await send(writes, "PATCH", issue, { title: " ", actor }),
    await send(writes, "POST", "/api/v2/issues/DEMO-99/comments", { body: "Noted.", actor }),
    await send(writes, "POST", `${issue}/asks`, { question: "Why?", actor }),
    await send(writes, "PATCH", issue, { title: "Renamed", dry_run: true, actor }),
    await send(writes, "PATCH", issue, { design_gates_open: [], actor }),
  ];
  expect(
    sent.map(({ status, body, answered, captured, reason }) => [
      status,
      body.code,
      answered,
      captured,
      reason,
    ])
  ).toEqual([
    [400, "QUERY_KEY_UNKNOWN", true, true, undefined],
    [415, "JSON_CONTENT_TYPE", true, true, undefined],
    [415, "JSON_CONTENT_TYPE", true, true, undefined],
    [415, "JSON_CONTENT_TYPE", true, true, undefined],
    [404, "NO_ROUTE", true, true, undefined],
    [400, "INVALID_ISSUE", true, true, undefined],
    [
      404,
      "REBUILD_NOT_CAPTURED",
      undefined,
      false,
      "the capture holds no read of DEMO-99, so the stand-in cannot answer its comment",
    ],
    [
      403,
      "REBUILD_WRITE_RECORDED",
      false,
      true,
      `POST ${issue}/asks is not a write the stand-in answers`,
    ],
    [
      403,
      "REBUILD_WRITE_RECORDED",
      false,
      true,
      "an issue update that gives dry_run is not answered",
    ],
    [
      403,
      "REBUILD_WRITE_RECORDED",
      false,
      true,
      "an issue update that gives design_gates_open is not answered",
    ],
  ]);
  for (const { outcome, status, body } of sent) {
    expect(outcome.response.headers.get("content-type")).toBe("application/problem+json");
    expect(body).toMatchObject({ status, detail: body.error });
  }
  expect(writes.memory.read("/api/v1/issues/DEMO-21", new URLSearchParams())).toBeUndefined();
});

test("a read of a captured document's blocks whose text the case's parser refuses is not answered", () => {
  const url = "/api/v1/artifacts/art-21/blocks";
  const refused = replay(captureOf("# Plan\n\n::: note\nA Pandoc div.\n:::\n"), { at });
  expect(refused.memory.capturedBlocks(url, new URLSearchParams())).toBeUndefined();
  expect(capturedList(replay(capture, { at }), url).length).toBeGreaterThan(0);
});

const removalSpec = `# Spec of DEMO-21

The first rule.

- The first item.

:::callout{#n1 kind="note" title="Old title"}
Its only paragraph.
:::

:::callout{#n2 kind="note"}
Reads a\\_b.
:::
`;

function replayWithBlocks(build = parser) {
  const writes = new ReplayWrites(captureOf(removalSpec), { at }, build);
  const paragraph = capturedList(writes, `${specRoute}/blocks`).find(
    ({ type }) => type === "paragraph"
  );
  if (paragraph === undefined) throw new Error("the spec lists no paragraph");
  return {
    writes,
    paragraph,
    edit: (version: "v1" | "v2", ops: readonly object[], precondition?: object) =>
      send(writes, "POST", `/api/${version}/artifacts/art-21/edits`, {
        ops,
        actor,
        ...(precondition === undefined ? {} : { precondition }),
      }),
  };
}

const deletesCallout = { op: "delete", block: "n1" };
const toCallout = (block: string, kind: string) => ({
  op: "retype",
  block,
  type: "callout",
  attributes: { kind },
});
const rewritesAroundItsQuote = {
  op: "replace",
  find: "Reads a_b.",
  with: ':::callout{#n2 kind="warning"}\nReads c.\n:::',
};
const deletesItem = { op: "delete", find: "- The first item." };
const insertsWrongCheck = {
  op: "insert",
  after: "end",
  markdown: ':::check{#c1 ci_repo="acme/.." run="Read it."}\nRead it.\n:::',
};
const OFFERS_BLOCK_TOKENS =
  "Or send in precondition.blocks the token of each block that the edit names";
const HAS_NO_TOKEN = "A list item has no token of its own.";

type Removal = readonly [
  name: string,
  ops: (paragraph: string) => readonly object[],
  removes: (paragraph: string) => string,
  advice: string,
];
const removals: readonly Removal[] = [
  [
    "a delete of a block",
    () => [deletesCallout],
    () => 'operation 0: a delete of block "n1" removes all that the block holds',
    OFFERS_BLOCK_TOKENS,
  ],
  [
    "a retype of a typed block",
    () => [toCallout("n1", "warning")],
    () => 'operation 0: a retype of block "n1" removes each attribute that it does not carry',
    OFFERS_BLOCK_TOKENS,
  ],
  [
    "a retype of a block that the same batch made a typed one",
    (paragraph) => [toCallout(paragraph, "note"), toCallout(paragraph, "warning")],
    (paragraph) =>
      `operation 1: a retype of block "${paragraph}" removes each attribute that it does not carry`,
    OFFERS_BLOCK_TOKENS,
  ],
  [
    "a replace that rewrites the typed block around a quote whose Markdown has an escape",
    () => [rewritesAroundItsQuote],
    () =>
      'operation 0: a replace that rewrites block "n2" around its quote removes the attributes that the block has now',
    OFFERS_BLOCK_TOKENS,
  ],
  [
    "a delete that picks a list item by its marker",
    () => [deletesItem],
    () =>
      'operation 0: a delete that picks the list item "- The first item." by its marker removes the whole item, with all that it holds',
    HAS_NO_TOKEN,
  ],
];

test.each(removals)(
  "%s needs a token at /api/v2 and none at /api/v1",
  async (_name, ops, removes, advice) => {
    const { writes, paragraph, edit } = replayWithBlocks();
    const batch = ops(paragraph.id);

    const refused = await edit("v2", batch);
    const error = String(refused.body.error);

    expect(refused).toMatchObject({
      status: 428,
      body: {
        title: "Precondition Required",
        status: 428,
        code: "PRECONDITION_REQUIRED",
      },
      storedText: undefined,
    });
    expect(error).toContain(
      `${removes(paragraph.id)}, so it needs the token of a read. Nothing was written.`
    );
    for (const words of [OFFERS_BLOCK_TOKENS, HAS_NO_TOKEN])
      expect(error.includes(words)).toBe(words === advice);
    expect(writes.memory.read(`${specRoute}/text`, new URLSearchParams())).toBeUndefined();
    expect(await edit("v2", batch, { document: specToken })).toMatchObject({ status: 200 });
    const old = replayWithBlocks();
    expect(await old.edit("v1", ops(old.paragraph.id))).toMatchObject({ status: 200 });
  }
);

test("an edit without a token is refused for it before the blocks it writes are looked at, as Dispatch orders them", async () => {
  const { writes, edit } = replayWithBlocks();
  const batch = [deletesCallout, insertsWrongCheck];

  expect(await edit("v2", batch)).toMatchObject({
    status: 428,
    body: { code: "PRECONDITION_REQUIRED" },
  });
  expect(await edit("v2", batch, { document: specToken })).toMatchObject({
    status: 400,
    body: { code: "INVALID_CI_CHECK" },
  });
  expect(writes.memory.read(`${specRoute}/text`, new URLSearchParams())).toBeUndefined();
});

test("a build without the rule answers no edit at /api/v2 that the rule may refuse", async () => {
  const program = join(fresh(), "dispatch-blocks");
  writeFileSync(
    program,
    `#!/bin/sh\n[ "$1" != removal-rule ] || { echo '{}'; exit 0; }\nexec ${shellWord(parser.binary)} "$@"\n`,
    { mode: 0o755 }
  );
  const older = new DispatchBlocks(
    program,
    parser.commit,
    parser.glue,
    parser.docsGlue,
    parser.declares
  );
  for (const [, ops] of removals) {
    const { writes, paragraph, edit } = replayWithBlocks(older);
    expect(await edit("v2", ops(paragraph.id))).toMatchObject({
      status: 403,
      answered: false,
      reason: expect.stringContaining("has no rule on an edit without a token"),
    });
    expect(writes.memory.read(`${specRoute}/text`, new URLSearchParams())).toBeUndefined();
    expect(await edit("v2", ops(paragraph.id), { document: specToken })).toMatchObject({
      status: 200,
    });
  }
  for (const op of [
    { op: "delete", find: "first rule" },
    { op: "replace", find: "first rule", with: "second rule" },
  ])
    expect(await replayWithBlocks(older).edit("v2", [op])).toMatchObject({ status: 200 });
});

test("an edit at /api/v2 answers the document's new token to a caller that sent one alone", async () => {
  const quoted = [{ op: "replace", find: "first rule", with: "second rule" }];
  const answered = async (
    version: "v1" | "v2",
    precondition?: (block: { id: string; token: string }) => object
  ) => {
    const { paragraph, edit } = replayWithBlocks();
    const { id, token } = paragraph;
    const { status, body } = await edit(version, quoted, precondition?.({ id, token }));
    expect(status).toBe(200);
    return "token" in body;
  };

  expect(await answered("v2")).toBe(false);
  expect(await answered("v2", (block) => ({ blocks: [block] }))).toBe(false);
  expect(await answered("v2", (block) => ({ document: "", blocks: [block] }))).toBe(false);
  expect(await answered("v2", () => ({ document: specToken }))).toBe(true);
  expect(await answered("v1")).toBe(true);
});

test("an edit's body is refused before its precondition is checked, as Dispatch orders them", async () => {
  const sent = await send(replay(capture, { at }), "POST", specEdits, {
    ops: [{ op: "replace", find: "first rule" }],
    precondition: { document: staleToken },
    actor,
  });
  expect([sent.status, sent.body, sent.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "REPLACE_FIELDS",
      'operation 0: replace names no with, which would delete the text find matches; a replace takes find, with and occurrence alone: write the new text in with, or with "" to delete the match on purpose'
    )
  );
});

// If this test fails because it is brittle, delete it.
test("a write over a captured text the parser refuses counts each of its pointers introduced, and a pointer into such a text tells nothing", async () => {
  const gone = "dispatch://DEMO-21/spec#b-r-gone";
  const refusedSpec = [
    "# Spec of DEMO-21",
    "",
    "::: note",
    "A Pandoc div.",
    ":::",
    "",
    `:::check{#c1 serves="${gone}"}`,
    "The check.",
    ":::",
    "",
  ].join("\n");
  const embedded = parser.under(stagedBlockSchema([embeddedSchema]).staged);
  expect(isRefusal(embedded.blocks(refusedSpec))).toBe(true);
  const reads = [
    ...pointerCapture.filter((read) => read.path !== "/api/v1/artifacts/art-21/text"),
    capturedAnswer("/api/v1/artifacts/art-21/text", liveText(refusedSpec)),
  ];
  const over = await send(replay(reads, { at }), "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "spec.md",
    content: `# Spec of DEMO-21\n\n:::check{#c1 serves="${gone}"}\nThe check.\n:::\n`,
    actor,
  });
  expect([over.status, over.brokenPointers]).toEqual([201, [gone]]);
  const into = await send(replay(reads, { at }), "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "plan.md",
    content: planServing("dispatch://DEMO-21/spec#b-r-elsewhere"),
    actor,
  });
  expect([into.status, into.brokenPointers]).toEqual([201, undefined]);
});

const notCaptured = (missing: string) => ({
  error: `no captured dispatch read ${missing}`,
  code: "REBUILD_NOT_CAPTURED",
});

const refusedWith = (status: number, code: string, error: string) => [
  status,
  { code, error },
  { status, code, error },
];

const Filed = z.looseObject({ key: z.string(), created_at: z.string() });

const textless: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), artifacts: [specArtifact] }),
  capturedAnswer("/api/v1/issues/DEMO-21/comments", []),
  capturedAnswer("/api/v1/issues/DEMO-21/artifacts", [specArtifact]),
  embeddedSchema,
];
const forcedSpec = {
  name: "spec.md",
  content: "# Spec of DEMO-21\n\nThe only rule.\n",
  precondition: { document: specToken },
  actor,
};

// If this test fails because it is brittle, delete it.
test("a write on a document no captured read holds, or on its uncaptured text or token, is answered as not captured and stores nothing, and other unanswered writes stay 403", async () => {
  const edit = { ops: [reword], actor };
  const approve = { summary: "First version.", actor };
  const writes = replay(textless, { at, filed: ["DEMO-30"] });
  const answers = [];
  for (const [path, body] of [
    ["/api/v1/artifacts/art-99/edits", edit],
    ["/api/v1/artifacts/art-99/approval-requests", approve],
    [specEdits, edit],
    [uploadRoute, forcedSpec],
  ] as const) {
    const sent = await send(writes, "POST", path, body);
    answers.push([
      path,
      sent.status,
      sent.body,
      sent.captured,
      sent.answered,
      sent.key === sent.sentKey,
      sent.reason,
    ]);
  }
  const uncaptured = (holds: string, reason: string) => [
    404,
    notCaptured(`holds ${holds}`),
    false,
    undefined,
    true,
    reason,
  ];
  expect(answers).toEqual([
    [
      "/api/v1/artifacts/art-99/edits",
      ...uncaptured("document art-99", "the capture holds no document art-99"),
    ],
    [
      "/api/v1/artifacts/art-99/approval-requests",
      ...uncaptured("document art-99", "the capture holds no document art-99"),
    ],
    [
      specEdits,
      ...uncaptured(
        "the text of spec.md on DEMO-21",
        "the capture holds no text of spec.md on DEMO-21"
      ),
    ],
    [
      uploadRoute,
      ...uncaptured(
        "the token of spec.md on DEMO-21",
        "the capture holds no token of spec.md on DEMO-21"
      ),
    ],
  ]);
  for (const path of [
    "/api/v1/artifacts/art-99",
    "/api/v1/artifacts/art-21",
    "/api/v1/issues/DEMO-21/artifacts/spec-md",
    "/api/v1/issues/DEMO-21",
  ])
    expect([path, writes.memory.read(path, new URLSearchParams())]).toEqual([path, undefined]);
  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "A child",
    actor,
  });
  expect([filed.status, Filed.parse(filed.body).key]).toEqual([201, "DEMO-30"]);

  const held = replay(capture, { at });
  const edited = await send(held, "POST", specEdits, edit);
  const uploaded = await send(held, "POST", uploadRoute, {
    ...forcedSpec,
    precondition: undefined,
  });
  const asked = await send(held, "POST", "/api/v1/artifacts/art-21/approval-requests", approve);
  expect([edited, uploaded, asked].map(({ status, captured }) => [status, captured])).toEqual([
    [200, true],
    [201, true],
    [201, true],
  ]);

  const refusedAs = (sent: Sent) => [
    sent.status,
    sent.body,
    sent.captured,
    sent.answered,
    sent.key === sent.sentKey,
  ];
  const recorded = [
    403,
    { error: "dispatch write recorded locally; not sent", code: "REBUILD_WRITE_RECORDED" },
    true,
    false,
    true,
  ];
  const asks = await send(held, "POST", "/api/v1/issues/DEMO-21/asks", { question: "Why?", actor });
  const table = await send(held, "POST", specEdits, {
    ops: [{ op: "delete_row", block: "t-1", index: 1 }],
    actor,
  });
  const marked = await send(held, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "On the mark.",
    anchor: { artifact: "spec-md", mark_id: "mark-1" },
    actor,
  });
  const unread = await send(
    replay(captureOf("# Plan\n\n::: note\nA Pandoc div.\n:::\n"), { at }),
    "POST",
    specEdits,
    edit
  );
  expect([asks, table, marked, unread].map(refusedAs)).toEqual([
    recorded,
    recorded,
    recorded,
    recorded,
  ]);
  expect([asks.reason, table.reason, marked.reason]).toEqual([
    "POST /api/v1/issues/DEMO-21/asks is not a write the stand-in answers",
    "doc-edit's delete_row is a table edit, which the stand-in does not apply",
    "the stand-in holds no browser marks to verify an anchor's mark_id",
  ]);
  expect(unread.reason).toStartWith(
    `the case's parser (built from ${parser.commit}) reads no document of the captured text of spec.md on DEMO-21: `
  );
});

test.each([
  ["POST", "issues/DEMO-21/asks", "issues/DEMO-21/asks"],
  ["POST", "artifacts/art-21/asks", "artifacts/art-21/asks"],
  ["PATCH", "asks/ask-1", "asks/ask-1"],
  ["POST", "asks/ask-1/answer", "asks/ask-1/state"],
  ["POST", "asks/ask-1/decline", "asks/ask-1/state"],
  ["POST", "asks/ask-1/resolve", "asks/ask-1/state"],
  ["POST", "asks/ask-1/instructed-rewrites", "asks/ask-1/instructed-rewrites"],
  ["PUT", "asks/ask-1/followers/ses-owner", "asks/ask-1/followers/ses-owner"],
  ["DELETE", "asks/ask-1/followers/ses-owner", "asks/ask-1/followers/ses-owner"],
] as const)(
  "the stand-in keeps the ask write %s /api/v1/%s and its /api/v2 successor as not answered",
  async (method, old, successor) => {
    const writes = replay(capture, { at });
    for (const [sent, route] of [
      [method, `/api/v1/${old}`],
      [successor.endsWith("/state") ? "PUT" : method, `/api/v2/${successor}`],
    ] as const) {
      const answer = await send(writes, sent, route, { actor });
      expect([answer.status, answer.body.code, answer.answered, answer.reason]).toEqual([
        403,
        "REBUILD_WRITE_RECORDED",
        false,
        `${sent} ${route} is not a write the stand-in answers`,
      ]);
    }
  }
);

test("a write refused or answered as not captured leaves each later read as a stand-in that never got it answers it", async () => {
  const afterWrites = async (
    reads: readonly CapturedRead[],
    writes: readonly (readonly [string, unknown])[],
    paths: readonly string[]
  ) => {
    const server = await dispatchReplayStandIn(fresh(), {
      issueReadCounts: true,
      reads,
      withheld: [],
      at,
      session: "ses-owner",
      writes: replay(reads, { at }),
      onFault: unexpectedFault,
    });
    try {
      const statuses = [];
      for (const [path, body] of writes) {
        const answer = await fetch(new URL(path, server.url), {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify(body),
        });
        statuses.push(answer.status);
        await answer.arrayBuffer();
      }
      const answers = [];
      for (const path of paths) {
        const answer = await fetch(new URL(path, server.url));
        answers.push([
          path,
          answer.status,
          answer.headers.get("content-type"),
          await answer.text(),
        ]);
      }
      return { statuses, answers };
    } finally {
      await server.stop(true);
    }
  };
  const documentReads = [
    "/api/v1/issues/DEMO-21",
    "/api/v1/issues/DEMO-21/artifacts",
    "/api/v1/issues/DEMO-21/artifacts/spec-md",
    "/api/v1/artifacts/art-21",
    "/api/v1/artifacts/art-21/text",
    "/api/v1/artifacts/art-21/blocks",
  ];
  const uncaptured = await afterWrites(
    textless,
    [
      [specEdits, { ops: [reword], actor }],
      [uploadRoute, forcedSpec],
    ],
    documentReads
  );
  expect(uncaptured.statuses).toEqual([404, 404]);
  expect(uncaptured.answers).toEqual((await afterWrites(textless, [], documentReads)).answers);
  const capturedReads = documentReads.filter((path) => !path.endsWith("/blocks"));
  const refused = await afterWrites(
    capture,
    [
      [specEdits, { ops: [{ op: "replace", find: "no such words", with: "others" }], actor }],
      [specEdits, { ops: [{ op: "delete_row", block: "t-1", index: 1 }], actor }],
      [uploadRoute, { name: "plan.md", actor }],
    ],
    capturedReads
  );
  expect(refused.statuses.map((status) => status >= 400)).toEqual([true, true, true]);
  expect(refused.statuses.slice(1)).toEqual([403, 400]);
  expect(refused.answers).toEqual((await afterWrites(capture, [], capturedReads)).answers);
});
