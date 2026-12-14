import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  IDEMPOTENCY_KEY_HEADER,
  TEXT_REFUSAL_HEADER,
} from "@legion/contracts/dispatch-api-constants";
import {
  answerErrors,
  answersOf,
  instance,
  routeOf,
} from "@legion/envoy-client/test/route-answers";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import repositoryFile from "../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import {
  BLOCK_SCHEMA_ROUTE,
  type BlockSchemaFile,
  blockSchemaRead,
  stagedBlockSchema,
} from "./block-schema";
import {
  DispatchBlocks,
  DispatchParser,
  isRefusal,
  type ListedBlock,
  type ParsedText,
  ParserFailed,
  type ParserRefusal,
} from "./dispatch-blocks";
import {
  capturedAnswer,
  repositoryParser,
  type Sent,
  send,
  servedParser,
} from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { newestPlans, type OwnerCasesEvidence } from "./owner-cases";
import {
  AnsweredWriteLine,
  type CapturedRead,
  DispatchReadLine,
  isAnsweredWrite,
  OwnerCase,
  ReplayWriteLine,
  type StandInFault,
} from "./owner-cases-contracts";
import { OWNER_CASES_ITEMS } from "./owner-cases-items";
import { shellWord } from "./rebuild";
import type { AnsweredWorld } from "./replay-memory";
import { ReplayWrites } from "./replay-writes";
import { OWNER_CASES } from "./run-names";
import { PLAN_PARSER_CASES } from "./scored-run-fixtures";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-replay-writes");
const servedDirectory = temporaryDirectory("skill-scenarios-replay-writes-served", {
  removeInBackground: true,
});

/** The replay's Dispatch parser's build in these tests: dispatch-blocks.go built once, from this
 *  repository's packages/envoy at its commit (dispatch-fixtures.ts repositoryParser). */
const parser = repositoryParser();
// The served build inserts beside the document-level list; the current build inserts inside its
// anchor's list item. Each era row opens its build under its own guard. A filtered run that selects
// no era row neither fetches nor builds the served commit.
const current = async () => parser;
const historical = async () =>
  servedParser("36267ca7f326fe9dc622d65c27a76e24c028df27", servedDirectory);
/** The read of Dispatch's schema route a run of a case that stages no schema of its own holds:
 *  the schema the build embeds, as runStagedCase adds it (rebuild.ts). */
const embeddedSchema = blockSchemaRead(parser.embeddedSchema());
/** The answered writes of a run of a case whose capture is `reads`, answered by `parser`. */
const replay = (reads: readonly CapturedRead[], world: AnsweredWorld, build = parser) =>
  new ReplayWrites(
    build === parser
      ? reads
      : [
          blockSchemaRead(build.embeddedSchema()),
          ...reads.filter(({ path }) => path !== embeddedSchema.path),
        ],
    world,
    build
  );
/** The stand-in's `onFault` for a test that plants no fault: it fails the request the stand-in
 *  faulted on, so the test fails on that request's answer, naming the fault. */
const unexpectedFault = (fault: StandInFault) => {
  throw new Error(`the stand-in faulted on ${fault.method} ${fault.path}: ${fault.fault}`);
};

const at = "2026-01-01T00:00:00Z";
const actor = { kind: "session", id: "ses-owner" };
const specToken = `sha256:${"a".repeat(64)}`;
const encoder = new TextEncoder();

/** The least issue read Dispatch's OpenAPI document declares, as DEMO-21 at the case's cut: an
 *  open issue holding one spec document, art-21. */
function capturedIssue() {
  const schema = answersOf("GET /api/v1/issues/{key}")[0]?.schema;
  if (schema === undefined) throw new Error("Dispatch's document declares no issue read");
  const least = z.record(z.string(), z.unknown()).parse(instance(schema, "least"));
  return {
    ...least,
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
  // A document token belongs to the live text read, not to a model.Version row.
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

/** The members of an answer the tests read. */
const Filed = z.looseObject({ key: z.string(), created_at: z.string() });
const Commented = z.looseObject({ id: z.string() });
/** An upload's answer: its artifact, and its version, which for a document carries no token, as
 *  Dispatch gives none (model.StateFileTokens); the document's token is its text read's. */
const Uploaded = z.looseObject({
  artifact: z.looseObject({ id: z.string() }),
  version: z.looseObject({ created_at: z.string() }),
});
const Edited = z.looseObject({
  token: z.string(),
  version: z.looseObject({ created_at: z.string() }),
});

/** The ways `answer` is not what the route of `method` `path` declares for its status. */
function undeclared(
  method: string,
  path: string,
  { status, body }: { status: number; body: unknown }
) {
  const route = routeOf(method, new URL(path, "http://127.0.0.1").pathname);
  if (route === undefined) throw new Error(`Dispatch's document holds no route ${method} ${path}`);
  return answerErrors(route, status, body);
}

function served(writes: ReplayWrites, path: string) {
  const url = new URL(path, "http://127.0.0.1");
  const answer = writes.memory.read(url.pathname, url.searchParams);
  if (answer === undefined) throw new Error(`the run's writes serve no ${path}`);
  return {
    status: answer.status,
    body: typeof answer.body === "string" ? JSON.parse(answer.body) : answer.body,
  };
}

/** The blocks the run's writes list of document `id` (its text with `?blocks=true`), at any
 *  depth: each one's type, its id and the text of its range of the document's bytes, in order. */
function listedBlocks(writes: ReplayWrites, id: string): [string, string, string][] {
  const { markdown, blocks } = z
    .object({
      markdown: z.string(),
      blocks: z.array(
        z.object({ id: z.string(), type: z.string(), from: z.number(), to: z.number() })
      ),
    })
    .parse(served(writes, `/api/v1/artifacts/${id}/text?blocks=true`).body);
  const bytes = encoder.encode(markdown);
  return blocks.map((block) => [
    block.type,
    block.id,
    new TextDecoder().decode(bytes.subarray(block.from, block.to)),
  ]);
}

const uploadRoute = "/api/v1/issues/DEMO-21/artifacts";

/** `content` uploaded through `writes` as DEMO-21's `name`, whatever the stand-in answers. */
const upload = (writes: ReplayWrites, content: string, name = "plan.md") =>
  send(writes, "POST", uploadRoute, { name, content, actor });

/** `content` uploaded through `writes` as DEMO-21's `name`, which the stand-in answers 201, and
 *  the answer. */
async function uploaded(writes: ReplayWrites, content: string, name = "plan.md") {
  const sent = await upload(writes, content, name);
  expect(sent.status).toBe(201);
  return { ...sent, id: Uploaded.parse(sent.body).artifact.id };
}

// Catches: an answer of a route of the set whose status or JSON shape is not one Dispatch's
// OpenAPI document declares for that route (which the CLI's client reads as an answer it lost),
// an answer that names no Idempotency-Key back, a write the stand-in leaves unanswered, or a read
// of what the run wrote served in another shape than its route's.
test("replay writes answer each route of the set in the shape its route declares", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const answers: [string, string, Sent][] = [];
  const write = async (method: string, path: string, body: unknown) => {
    const sent = await send(writes, method, path, body);
    answers.push([method, path, sent]);
    return sent;
  };
  const filed = await write("POST", "/api/v1/issues", {
    project: "DEMO",
    title: "Child one",
    parent: "DEMO-21",
    spec: "# Child one\n",
    actor,
  });
  expect(filed).toMatchObject({ status: 201, body: { key: "DEMO-30", status: "triage" } });
  const plan = await write("POST", "/api/v1/issues/DEMO-30/artifacts", {
    name: "plan.md",
    content: "# Plan\n\nOne task.\n",
    actor,
  });
  expect(plan).toMatchObject({ status: 201, body: { version: { number: 1 } } });
  const form = new FormData();
  form.set("name", "verification.md");
  form.set("actor", JSON.stringify(actor));
  form.set("file", new Blob(["# Verification\n"], { type: "text/markdown" }), "verification.md");
  await write("POST", "/api/v1/issues/DEMO-30/artifacts", form);
  const forced = await write("POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "spec.md",
    content: "# Spec of DEMO-21\n\nThe first rule.\n\nThe second rule.\n",
    precondition: { document: specToken },
    actor,
  });
  expect(forced).toMatchObject({ status: 201, body: { version: { number: 2 } } });
  const edited = await write("POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "replace", find: "second rule", with: "second and last rule" }],
    actor,
  });
  expect(edited).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
  const commented = await write("POST", "/api/v1/issues/DEMO-21/comments", {
    body: "Planned.",
    actor,
  });
  await write("POST", "/api/v1/issues/DEMO-21/comments", {
    body: "On the rule.",
    anchor: { artifact: "art-21", quote: "first rule" },
    actor,
  });
  await write("PATCH", "/api/v1/issues/DEMO-30", {
    components: { mode: "none", reason: "No code." },
    actor,
  });
  await write("POST", "/api/v1/issues/DEMO-30/messages", { body: "Folded in.", actor });
  await write("PATCH", "/api/v1/issues/DEMO-30", { status: "done", actor });
  await write("POST", "/api/v1/issues/DEMO-21/claim", { actor });
  await write("DELETE", "/api/v1/issues/DEMO-21/claim", { actor });
  // include_verification names the issue's Verification document beside its spec, which Dispatch
  // refuses an issue without (409 NO_VERIFICATION_DOCUMENT).
  await write("POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "verification.md",
    content: "# Verification of DEMO-21\n",
    actor,
  });
  const approval = await write("POST", "/api/v1/artifacts/art-21/approval-requests", {
    summary: "First version.",
    include_verification: true,
    actor,
  });
  expect(approval).toMatchObject({ status: 201, body: { version: 3, ask: { state: "open" } } });
  for (const [method, path, sent] of answers) {
    expect([method, path, sent.answered, sent.key, undeclared(method, path, sent)]).toEqual([
      method,
      path,
      true,
      sent.sentKey,
      [],
    ]);
  }
  const planId = Uploaded.parse(plan.body).artifact.id;
  const commentId = Commented.parse(commented.body).id;
  for (const path of [
    "/api/v1/issues/DEMO-30",
    "/api/v1/issues/DEMO-30/comments",
    "/api/v1/issues/DEMO-30/artifacts",
    "/api/v1/issues/DEMO-30/events?after=0&limit=10",
    "/api/v1/issues/DEMO-30/messages",
    "/api/v1/issues/DEMO-30/asks",
    "/api/v1/issues/DEMO-30/handoffs",
    `/api/v1/comments/${commentId}`,
    `/api/v1/artifacts/${planId}/versions/1`,
    "/api/v1/issues/DEMO-30/artifacts/plan-md",
    "/api/v1/issues/DEMO-21",
    "/api/v1/issues/DEMO-21/comments",
    "/api/v1/issues/DEMO-21/artifacts",
    `/api/v1/artifacts/${planId}`,
    `/api/v1/artifacts/${planId}/text`,
    "/api/v1/artifacts/art-21/text?blocks=true",
    "/api/v1/artifacts/art-21/blocks",
    "/api/v1/artifacts/art-21/versions/3",
  ]) {
    const answer = served(writes, path);
    expect([path, answer.status, undeclared("GET", path, answer)]).toEqual([path, 200, []]);
  }
  expect(served(writes, "/api/v1/artifacts/art-21/text").body).toMatchObject({
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n\nThe second and last rule.\n",
    version: 3,
  });
  expect(served(writes, "/api/v1/issues/DEMO-21").body).toMatchObject({
    children: [{ key: "DEMO-30", status: "done" }],
    open_asks: [{ kind: "approval", state: "open" }],
  });
});

// Catches: a read of what the run wrote answered as though a query its route reads were absent: a
// version read with `?blocks=true` answered without its blocks (which the daemon stand-in's
// register_plan answers 502 PLAN_UNREADABLE), or with a rendering, a sha256, a size or blocks
// other than the case's parser program gives that version's text; a read the run's memory cannot
// answer as Dispatch does (a download, a comment filter, a page of threads, an asks list's
// threads) answered rather than falling to the capture, and to not captured; an asks list not
// filtered by its `state`, or a `state` Dispatch's own parseAskListState refuses answered as not
// captured, or as any list; or an events query Dispatch's route refuses answered as an empty page.
test("a read of what the run wrote answers each query as Dispatch's route reads it, or falls to not captured", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  // The intro holds characters of two and three bytes, so a range counted by character is off.
  const plan = await uploaded(
    writes,
    '# Plan\n\nIntro — é.\n\n:::plan_task{#build steps="implementer reviewer"}\nBuild it.\n:::\n'
  );
  const version = `/api/v1/artifacts/${plan.id}/versions/1`;
  const plain = served(writes, version);
  const stored = z.object({ markdown: z.string() }).parse(plain.body).markdown;
  const program = writes.memory.parser().versionBlocks(stored);
  if (program === undefined || isRefusal(program))
    throw new Error("the tests' parser lists no blocks of the plan's version");
  // A later write leaves no typed block; reading version 1 still reads its own task, not the live
  // document's now-empty typed-block list.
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
  // The version's blocks are its typed blocks as the parser's read of the stored text lists them,
  // each range indexing the bytes of the rendering the answer carries.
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
  // Any value of `blocks` but `true` answers as without it, and without it no blocks are listed.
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
  // A filed issue's events list holds nothing, under each query its route reads; the route's own
  // read refuses a position below 0, and `after` beside `before`.
  expect(served(writes, `${child}/events?after=0&limit=10`)).toEqual({ status: 200, body: [] });
  for (const query of ["after=-1", "after=1&before=2"])
    expect(served(writes, `${child}/events?${query}`)).toMatchObject({
      status: 400,
      body: { code: "INVALID_QUERY" },
    });
  for (const path of [`${child}/comments`, `${child}/messages`])
    expect(served(writes, path).status).toBe(200);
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

// Catches a captured asks list hiding the run's asks, a list row without its newest-reply member,
// or a read the memory cannot answer falling back to the captured list as though no ask was written.
test("an issue asks read keeps the capture and the run's own approval asks, or answers not captured", async () => {
  const route = "/api/v1/issues/DEMO-21/asks";
  const oldAsk = {
    id: "captured-ask",
    issue_key: "DEMO-21",
    kind: "question",
    state: "answered",
    created_at: "2025-12-01T00:00:00Z",
    last_reply: { author: actor, created_at: "2025-12-02T00:00:00Z" },
  };
  const reads = [
    ...capture,
    capturedAnswer(route, [oldAsk]),
    capturedAnswer(`${route}?thread=1`, [{ ...oldAsk, thread: {} }]),
  ];
  const writes = replay(reads, { at });
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads,
    withheld: [],
    at,
    session: "ses-owner",
    writes,
    onFault: unexpectedFault,
  });
  const read = async (query = "") => {
    const response = await fetch(new URL(`${route}${query}`, server.url));
    return { status: response.status, body: await response.json() };
  };
  try {
    expect(await read()).toEqual({ status: 200, body: [oldAsk] });
    const requested = await send(writes, "POST", "/api/v1/artifacts/art-21/approval-requests", {
      summary: "The first version.",
      actor,
    });
    expect(requested.status).toBe(201);
    const own = z.looseObject({ ask: z.looseObject({ id: z.string() }) }).parse(requested.body).ask;
    expect(await read()).toEqual({ status: 200, body: [oldAsk, { ...own, last_reply: null }] });
    expect(await read("?state=open")).toEqual({
      status: 200,
      body: [{ ...own, last_reply: null }],
    });
    expect(await read("?state=answered")).toEqual({ status: 200, body: [oldAsk] });
    expect(await read(`?as_of=${encodeURIComponent(at)}`)).toEqual({
      status: 200,
      body: [oldAsk, { ...own, last_reply: null }],
    });
    for (const query of ["?thread=1", "?state=open&order=activity"]) {
      expect(await read(query)).toMatchObject({
        status: 404,
        body: { code: "REBUILD_NOT_CAPTURED" },
      });
    }
    expect(await read("?state=closed")).toMatchObject({
      status: 400,
      body: { code: "INVALID_ASK_STATE", error: "state must be all, open, or answered" },
    });
    const reply = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
      ask_id: own.id,
      body: "More evidence.",
      turn: "agent",
      actor,
    });
    expect(reply.status).toBe(201);
    expect(await read()).toMatchObject({ status: 404, body: { code: "REBUILD_NOT_CAPTURED" } });
  } finally {
    server.stop(true);
  }
  const lines = readFileSync(join(directory, "dispatch-reads.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => DispatchReadLine.parse(JSON.parse(line)));
  expect(lines.map(({ status, captured, from }) => [status, captured, from])).toEqual([
    [200, true, undefined],
    [200, true, "writes"],
    [200, true, "writes"],
    [200, true, "writes"],
    [200, true, "writes"],
    [404, false, undefined],
    [404, false, undefined],
    [400, true, "writes"],
    [404, false, undefined],
  ]);
  expect(lines[0]).not.toHaveProperty("from");

  const absent = replay(capture, { at });
  await send(absent, "POST", "/api/v1/artifacts/art-21/approval-requests", {
    summary: "The first version.",
    actor,
  });
  expect(absent.memory.read(route, new URLSearchParams())).toMatchObject({
    status: 404,
    uncaptured: true,
  });
});

// Catches: a multipart upload whose URL's query names a field Dispatch reads with FormValue, which
// takes the query's value ahead of the form's own, answered from the form's fields alone.
test("a multipart upload whose query names a field of its form is not answered", async () => {
  const writes = replay(capture, { at });
  const form = () => {
    const fields = new FormData();
    fields.set("name", "notes.pdf");
    fields.set("actor", JSON.stringify(actor));
    fields.set(
      "file",
      new Blob([encoder.encode("%PDF-1.4\n")], { type: "application/pdf" }),
      "notes.pdf"
    );
    return fields;
  };
  const answers: unknown[][] = [];
  for (const query of ["?name=other.pdf", "?summary=", "?actor=%7B%7D", "?precondition=%7B%7D"]) {
    const sent = await send(writes, "POST", `${uploadRoute}${query}`, form());
    answers.push([query, sent.status, sent.answered, sent.body.code]);
  }
  expect(answers).toEqual([
    ["?name=other.pdf", 403, false, "REBUILD_WRITE_RECORDED"],
    ["?summary=", 403, false, "REBUILD_WRITE_RECORDED"],
    ["?actor=%7B%7D", 403, false, "REBUILD_WRITE_RECORDED"],
    ["?precondition=%7B%7D", 403, false, "REBUILD_WRITE_RECORDED"],
  ]);
  expect(writes.memory.read("/api/v1/issues/DEMO-21", new URLSearchParams())).toBeUndefined();
  expect((await send(writes, "POST", uploadRoute, form())).status).toBe(201);
});

// Catches: a filing given a key of another project, the n-th filing not the n-th key of
// world.filed, a spare key given before world.filed is used up, or a filing past both answered.
test("replay writes give each filing the next key of its project, then a spare key", async () => {
  const writes = replay(capture, {
    at,
    filed: ["DEMO-30", "OPS-5", "DEMO-31"],
    spareKeys: ["DEMO-90"],
  });
  const file = (project: string) =>
    send(writes, "POST", "/api/v1/issues", { project, title: "A child", actor });
  const keys = [];
  for (const project of ["DEMO", "DEMO", "OPS", "DEMO", "DEMO"]) {
    const sent = await file(project);
    keys.push([sent.status, Filed.partial().parse(sent.body).key, sent.answered]);
  }
  expect(keys).toEqual([
    [201, "DEMO-30", true],
    [201, "DEMO-31", true],
    [201, "OPS-5", true],
    [201, "DEMO-90", true],
    [403, undefined, false],
  ]);
});

// Catches: an issue's dependency list read under one of needs and blocked_by alone, or as two
// lists, or chosen otherwise than Dispatch chooses it (api/issue_relations.go decodeIssueWaits): a
// non-null needs ahead of blocked_by, a null member read as an absent one, [] as a cleared list;
// or a captured read that holds no needs given one by a write that names no dependency.
test("a filing and an update give the issue's one dependency list as both needs and blocked_by", async () => {
  const { needs: _needs, ...earlier }: Record<string, unknown> = {
    ...capturedIssue(),
    blocked_by: ["DEMO-9"],
  };
  const writes = replay(
    [
      capturedAnswer("/api/v1/issues/DEMO-21", earlier),
      ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
    ],
    { at, filed: ["DEMO-30", "DEMO-31"] }
  );
  const lists = (key: string) => {
    const { body } = served(writes, `/api/v1/issues/${key}`);
    return [body.needs, body.blocked_by];
  };
  const answers = [];
  for (const members of [{}, { needs: ["DEMO-21"], blocked_by: ["DEMO-9"] }]) {
    const sent = await send(writes, "POST", "/api/v1/issues", {
      project: "DEMO",
      title: "A child",
      ...members,
      actor,
    });
    answers.push([sent.status, ...lists(Filed.parse(sent.body).key)]);
  }
  for (const members of [
    { title: "Retitled" },
    { needs: null, blocked_by: ["DEMO-30"] },
    { needs: null, blocked_by: null },
    { blocked_by: [] },
    { needs: [], blocked_by: ["DEMO-31"] },
  ]) {
    const sent = await send(writes, "PATCH", "/api/v1/issues/DEMO-21", { ...members, actor });
    answers.push([sent.status, ...lists("DEMO-21")]);
  }
  expect(answers).toEqual([
    [201, [], []],
    [201, ["DEMO-21"], ["DEMO-21"]],
    [200, undefined, ["DEMO-9"]],
    [200, ["DEMO-30"], ["DEMO-30"]],
    [200, ["DEMO-30"], ["DEMO-30"]],
    [200, [], []],
    [200, [], []],
  ]);
});

// Catches: a fenced example recorded as a plan task. The recorded tasks and served blocks must
// come from the same canonical parser output, including fences beside indented code.
test("the stand-in records only the canonical task blocks beside fenced examples", async () => {
  const task = (id: string) => `:::plan_task{#${id} steps="implementer reviewer"}\nThe task.\n:::`;
  const plan = [
    "# Plan",
    "",
    "    ```",
    "",
    task("after-code"),
    "",
    "   ```md",
    task("quoted"),
    "```js",
    "```",
    "",
    task("after-fence"),
    "",
  ].join("\n");
  const ids = ["after-code", "after-fence"];
  const writes = replay(capture, { at });
  const { id, storedText } = await uploaded(writes, plan);
  expect(storedText?.planTasks).toEqual(
    ids.map((id) => ({ id, steps: "implementer reviewer", parent: null, body: "The task." }))
  );
  expect(storedText).toMatchObject({
    artifact: id,
    issue: "DEMO-21",
    name: "plan.md",
    reference: "dispatch://DEMO-21/artifact/plan-md",
  });
  expect(
    listedBlocks(writes, id)
      .filter(([type]) => type === "plan_task")
      .map(([, block]) => block)
  ).toEqual(ids);
});

// The log is the scoring boundary: decoded steps and actual bodies survive JSON serialization, and
// a stored text with no task records its empty list.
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

// Catches: a plan's final stored state read from its uploads alone, the replay's edits recording
// no stored text, so an edit that adds the reviewer step leaves the obsolete upload failing, one
// that removes the reviewer, or every task, leaves an obsolete upload passing, and an empty plan
// whose tasks arrive by edit counts as no plan. Each write goes through the stand-in as a run
// sends it, and owner-cases' scorer reads the stand-in's own dispatch-writes.jsonl after each.
test("owner-cases scores each plan's final stored state across the replay's uploads and edits", async () => {
  const task = (id: string, steps: string) =>
    `:::plan_task{#${id} steps="${steps}"}\nBuild it on Claude.\n:::`;
  const kase = OwnerCase.parse({
    ...OWNER_CASES.find((each) => each.case === "infra5690"),
    case: "demo21",
    issue: "DEMO-21",
    owner: "DEMO-21",
    tree: "DEMO-21",
    plans: ["DEMO-21"],
  });
  const found = OWNER_CASES_ITEMS.find((item) => item.id === "review-step")?.rule;
  if (found === undefined) throw new Error("owner-cases holds no review-step rule");
  const reviewStep = found;
  /** Uploads `content` as DEMO-21's plan.md, then sends each edit of `edits`; after each write, the
   *  plans the scorer finds in the log so far and its review-step verdict, and the log's lines. */
  async function written(content: string, edits: readonly unknown[][]) {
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
      const post = (route: string, body: unknown) =>
        fetch(new URL(route, server.url), {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify(body),
        });
      const created = await post(uploadRoute, { name: "plan.md", content, actor });
      expect(created.status).toBe(201);
      const { id } = Uploaded.parse(await created.json()).artifact;
      for (const ops of edits) {
        const edited = await post(`/api/v1/artifacts/${id}/edits`, { ops, actor });
        expect({ ops, status: edited.status }).toEqual({ ops, status: 200 });
      }
    } finally {
      await server.stop(true);
    }
    const lines = readFileSync(join(directory, "dispatch-writes.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => AnsweredWriteLine.parse(JSON.parse(line)));
    const scores = lines.map((_, index) => {
      const evidence: OwnerCasesEvidence = {
        case: kase,
        joinedSteps: false,
        labelRefused: new Set(),
        reads: [],
        writes: lines.slice(0, index + 1),
        answer: undefined,
        families: ["claude"],
      };
      return { plans: newestPlans(evidence).size, review: reviewStep(evidence).pass };
    });
    return { scores, lines };
  }
  const retype = (steps: string) => [
    { op: "retype", block: "a", type: "plan_task", attributes: { steps } },
  ];
  const added = await written(`# Plan\n\n${task("a", "implementer")}\n`, [
    retype("implementer reviewer"),
  ]);
  expect(added.scores).toEqual([
    { plans: 1, review: false },
    { plans: 1, review: true },
  ]);
  const removed = await written(`# Plan\n\n${task("a", "implementer reviewer")}\n`, [
    retype("implementer"),
    [{ op: "delete", block: "a" }],
  ]);
  expect(removed.scores).toEqual([
    { plans: 1, review: true },
    { plans: 1, review: false },
    { plans: 0, review: false },
  ]);
  const last = removed.lines.at(-1);
  expect(last !== undefined && isAnsweredWrite(last) ? last.storedText?.planTasks : "none").toEqual(
    []
  );
  const arrived = await written("# Plan\n\nThe tasks follow.\n", [
    [{ op: "insert", after: "end", markdown: task("a", "implementer reviewer") }],
  ]);
  expect(arrived.scores).toEqual([
    { plans: 0, review: false },
    { plans: 1, review: true },
  ]);
});

// Catches: a stored text whose `reference` is not the document as Legion's daemon reads a plan's
// `parent` against it (dispatch.DocumentRef): an issue's primary document, a filing's spec or a
// captured spec, named by its slug, or a document an upload made named as the primary, so the
// scorer would read a parent of the plan's own document as one of another (plan-refusal.ts).
test("a stored text names its document as Legion's daemon reads a parent against it: the primary as spec, any other by its slug", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "Child one",
    spec: "# Child one\n",
    actor,
  });
  const plan = await send(writes, "POST", "/api/v1/issues/DEMO-30/artifacts", {
    name: "Plan of DEMO 30.md",
    content: "# Plan\n",
    actor,
  });
  const edited = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "insert", after: "end", markdown: "Added." }],
    actor,
  });
  expect([filed, plan, edited].map((sent) => [sent.status, sent.storedText?.reference])).toEqual([
    [201, "dispatch://DEMO-30/spec"],
    [201, "dispatch://DEMO-30/artifact/plan-of-demo-30-md"],
    [200, "dispatch://DEMO-21/spec"],
  ]);
});

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

// Catches: an answer built from a read of Dispatch or of anything past the case's cut (a fetch,
// a time of the wall clock rather than one made up from the cut), an id or a token the capture
// holds given to what the run made, or a read after a write that does not return what it wrote.
test("replay writes make up each answer and read nothing to build one", async () => {
  const fetched: string[] = [];
  globalThis.fetch = Object.assign(
    async (input: string | URL | Request) => {
      fetched.push(String(input));
      return new Response(null, { status: 599 });
    },
    { preconnect: realFetch.preconnect }
  );
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "Child one",
    actor,
  });
  const uploaded = await send(writes, "POST", "/api/v1/issues/DEMO-30/artifacts", {
    name: "plan.md",
    content: "# Plan\n",
    actor,
  });
  const edited = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "insert", after: "end", markdown: "Added." }],
    actor,
  });
  expect(fetched).toEqual([]);
  const made = [
    Filed.parse(filed.body).created_at,
    Uploaded.parse(uploaded.body).version.created_at,
    Edited.parse(edited.body).version.created_at,
  ];
  for (const time of made) {
    expect(Date.parse(time) - Date.parse(at)).toBeGreaterThanOrEqual(0);
    expect(Date.parse(time) - Date.parse(at)).toBeLessThan(60_000);
  }
  const { artifact } = Uploaded.parse(uploaded.body);
  expect(JSON.stringify(capture)).not.toContain(artifact.id);
  expect(Edited.parse(edited.body).token).not.toBe(specToken);
  const planText = z
    .looseObject({ markdown: z.string(), token: z.string() })
    .parse(served(writes, `/api/v1/artifacts/${artifact.id}/text`).body);
  expect([planText.markdown, planText.token === specToken]).toEqual(["# Plan\n", false]);
  expect(served(writes, "/api/v1/artifacts/art-21/text").body).toMatchObject({
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n\nAdded.\n",
  });
});

/** A case for block pointers: DEMO-21 under DEMO-1, its spec holding the requirement `r-held`,
 *  and its sibling DEMO-22, whose spec holds `r-sibling`; DEMO-1 lists no document. */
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
const present = "dispatch://DEMO-21/spec#b-r-held";
const missing = "dispatch://DEMO-21/spec#b-r-gone";
const outside = "dispatch://DEMO-22/spec#b-r-sibling";
const uncaptured = "dispatch://DEMO-1/artifact/design-md#b-d-1";
/** A plan for DEMO-21 whose task serves `serves`, and a paragraph after it. */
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
const fourPointers = planServing([present, missing, outside, uncaptured].join(" "));

// Catches: a pointer Dispatch's CheckBlockPointers would refuse left unnamed (a block the captured
// spec does not hold, a block of an issue outside the writer's chain though its block is there, a
// block missing from one the stand-in minted an id for); a pointer named that Dispatch takes (its
// block present) or that the stand-in cannot tell (a document inside the chain no read holds); a
// pointer an edit left unchanged named again; or an answer that differs for the pointers.
test("replay writes name each pointer a write introduced that Dispatch would refuse, and answer as without them", async () => {
  const writes = replay(pointerCapture, { at });
  const plan = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "plan.md",
    content: fourPointers,
    actor,
  });
  const bare = await send(
    replay(pointerCapture, { at }),
    "POST",
    "/api/v1/issues/DEMO-21/artifacts",
    { name: "plan.md", content: planServing(""), actor }
  );
  const route = "/api/v1/issues/DEMO-21/artifacts";
  expect([plan.status, plan.answered, undeclared("POST", route, plan)]).toEqual([201, true, []]);
  expect([bare.status, bare.answered, bare.brokenPointers]).toEqual([201, true, undefined]);
  expect(plan.brokenPointers).toEqual([missing, outside]);

  const planId = Uploaded.parse(plan.body).artifact.id;
  const minted = listedBlocks(writes, planId).find(
    ([type, , text]) => type === "paragraph" && text === "A step to type."
  )?.[1];
  if (minted === undefined) throw new Error("the plan's text lists no paragraph after its task");
  const alsoGone = "dispatch://DEMO-21/spec#b-r-also-gone";
  // The edit route takes a `block[]` attribute's value as the array of references it holds.
  const retyped = await send(writes, "POST", `/api/v1/artifacts/${planId}/edits`, {
    ops: [{ op: "retype", block: minted, type: "plan_task", attributes: { serves: [alsoGone] } }],
    actor,
  });
  expect([retyped.status, retyped.brokenPointers]).toEqual([200, [alsoGone]]);
  const reworded = await send(writes, "POST", `/api/v1/artifacts/${planId}/edits`, {
    ops: [{ op: "replace", find: "On Claude.", with: "On GPT." }],
    actor,
  });
  expect(reworded).toMatchObject({ status: 200, body: { changed: true } });
  expect(reworded.brokenPointers).toBeUndefined();
});

// Catches: a typed block passed over where it follows a text line with no blank line between, as
// Dispatch reads it (a typed block interrupts a paragraph, and a heading is one line): a good
// pointer to such a block named, since the stand-in read no block of its id, and a broken pointer
// such a block holds left unnamed, at the top level and inside a typed block (a callout, whose
// content takes any block; a plan_task takes paragraphs alone).
test("the pointer check reads a typed block that follows a text line with no blank line between", async () => {
  const plan = [
    "# Plan",
    ':::plan_task{#t1 steps="implementer reviewer"}',
    "On Claude.",
    ":::",
    "The checks:",
    "::::callout{#n1}",
    "We check it.",
    `:::check{#c1 serves="${missing}"}`,
    "The check.",
    ":::",
    "::::",
    "",
    ':::plan_task{#t2 needs="dispatch://DEMO-21/artifact/plan-md#b-t1" steps="implementer reviewer"}',
    "On GPT.",
    ":::",
    "",
  ].join("\n");
  const sent = await send(
    replay(pointerCapture, { at }),
    "POST",
    "/api/v1/issues/DEMO-21/artifacts",
    { name: "plan.md", content: plan, actor }
  );
  expect([sent.status, sent.brokenPointers]).toEqual([201, [missing]]);
});

/** The tests' parser, but for its read of a captured text, which the pointer check, a read of the
 *  document's blocks and its build for a write over it share (replay-memory.ts `capturedParsed`),
 *  and which fails as a call of the program fails. */
class FailingCapturedReads extends DispatchParser {
  override blocks(
    markdown: string,
    held: { readonly ids?: readonly string[]; readonly listed?: readonly ListedBlock[] } = {}
  ): ParsedText | ParserRefusal {
    if (held.ids === undefined)
      throw new ParserFailed("dispatch-blocks blocks exited 1: the planted failure");
    return super.blocks(markdown, held);
  }
}

/** The tests' build, whose parser under any schema is FailingCapturedReads. */
class FailingCapturedReadsBuild extends DispatchBlocks {
  override under(schema: BlockSchemaFile): DispatchParser {
    return new FailingCapturedReads(this, schema);
  }
}

// Catches: a write whose pointer check the parser failed answered at all, a 403
// REBUILD_WRITE_RECORDED among them, where a call of the parser that fails is a fault of the
// stand-in's that gets no answer (`write` throws it, and dispatch-replay.ts stops the run); or such
// a write held as written: the check run once the write's version is stored, so the failed call
// leaves an upload's document, a filing's issue and the key it took, or an edit's version in the
// run's memory, which later reads serve.
test("a write whose pointer check the parser fails is thrown as the parser's failure, and holds nothing", async () => {
  const writes = new ReplayWrites(
    pointerCapture,
    { at, filed: ["DEMO-30"] },
    new FailingCapturedReadsBuild(
      parser.binary,
      parser.commit,
      parser.glue,
      parser.docsGlue,
      parser.declares
    )
  );
  const pointing = planServing(present);
  const failure = new ParserFailed("dispatch-blocks blocks exited 1: the planted failure");
  await expect(upload(writes, pointing)).rejects.toThrow(failure);
  expect(holds(writes, "plan-md")).toBe(false);

  const child = { project: "DEMO", title: "A child", parent: "DEMO-21", actor };
  await expect(
    send(writes, "POST", "/api/v1/issues", { ...child, spec: pointing })
  ).rejects.toThrow(failure);
  expect(writes.memory.read("/api/v1/issues/DEMO-30", new URLSearchParams())).toBeUndefined();
  const filed = await send(writes, "POST", "/api/v1/issues", child);
  expect([filed.status, Filed.parse(filed.body).key]).toEqual([201, "DEMO-30"]);

  const plan = await uploaded(writes, planServing(""));
  const textPath = `/api/v1/artifacts/${plan.id}/text`;
  const before = served(writes, textPath).body;
  await expect(
    send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
      ops: [
        {
          op: "insert",
          after: "end",
          markdown: `:::check{#c9 serves="${present}"}\nThe check.\n:::`,
        },
      ],
      actor,
    })
  ).rejects.toThrow(failure);
  expect(served(writes, textPath).body).toEqual(before);
});

/** A `:::check` block of id `id` whose `run` is `run`, serving a block of DEMO-21's spec. */
const checkBlock = (id: string, run: string) =>
  `:::check{#${id} serves="${present}" surface="cli" run="${run}"}\nThe check.\n:::`;

// Catches: a write a parser built with the docs glue's form for a docs package that declares none
// of SeedRendering, ReplacementRendering, refuseCICheckText and introducedCIChecks stores without
// the rule of a check block's own attributes not named, so a run's row counts none of them: a
// filing's spec or a new document that holds a check block (one under a new id), an edit that
// inserts one, or an upload over a document that changes one's attributes (the same id with other
// attributes); or one named that adds or changes no check block (an edit or an upload that changes
// the prose alone), or any named under the form for a docs package that declares them, which holds
// every write to that rule. The parser named with the form for a docs package that declares none
// of them is the tests' own build, which answers each of these writes as a build at such a commit
// does: none of its check blocks carries `ci_check`, which that rule reads.
test("each stored write that adds or changes a check block names it under the docs glue's form for a docs package without SeedRendering, and none under the form that calls it", async () => {
  const withoutRenderings = new DispatchBlocks(
    parser.binary,
    parser.commit,
    parser.glue,
    "SeedText's and ReplaceText's steps",
    parser.declares
  );
  const named = async (built: DispatchBlocks) => {
    const writes = new ReplayWrites(capture, { at, filed: ["DEMO-30"] }, built);
    const filing = await send(writes, "POST", "/api/v1/issues", {
      project: "DEMO",
      title: "A child",
      parent: "DEMO-21",
      actor,
      spec: `# Spec\n\n${checkBlock("k1", "true")}\n`,
    });
    const plan = await uploaded(writes, `# Plan\n\n${checkBlock("k2", "true")}\n`);
    const edits = `/api/v1/artifacts/${plan.id}/edits`;
    const inserted = await send(writes, "POST", edits, {
      ops: [{ op: "insert", after: "end", markdown: checkBlock("k3", "true") }],
      actor,
    });
    const prose = await send(writes, "POST", edits, {
      ops: [{ op: "insert", after: "end", markdown: "A line of prose." }],
      actor,
    });
    const changed = await upload(writes, `# Plan\n\n${checkBlock("k2", "false")}\n`);
    const unchanged = await upload(
      writes,
      `# Plan\n\nAnother line.\n\n${checkBlock("k2", "false")}\n`
    );
    const sent = [filing, plan, inserted, prose, changed, unchanged];
    expect(sent.map(({ status, answered }) => [status, answered])).toEqual([
      [201, true],
      [201, true],
      [200, true],
      [200, true],
      [201, true],
      [201, true],
    ]);
    return sent.map(({ uncheckedCheckBlocks }) => uncheckedCheckBlocks);
  };
  expect(await named(withoutRenderings)).toEqual([
    ["k1"],
    ["k2"],
    ["k3"],
    undefined,
    ["k2"],
    undefined,
  ]);
  expect(parser.docsGlue).toBe("SeedRendering and ReplacementRendering");
  expect(await named(parser)).toEqual([
    undefined,
    undefined,
    undefined,
    undefined,
    undefined,
    undefined,
  ]);
});

// Catches: a write a parser built at a commit whose docs package declares no refuseCICheckBlocks
// stores named as stored without the rule of a check block's own attributes, a rule Dispatch at
// such a commit does not make, so a run's row counts writes the stand-in answered as its Dispatch
// does. Both parsers are the tests' own build named with the docs glue's form for a docs package
// that declares none of SeedRendering, ReplacementRendering, refuseCICheckText and
// introducedCIChecks, each a program that answers `check-rule` as a build at its commit does:
// `{}` where the commit declares no refuseCICheckBlocks, and, the control, `{"checkRule":true}`
// where it declares one, whose writes name their check blocks.
test("a write that adds a check block names none stored without the rule where the parser's commit declares no refuseCICheckBlocks", async () => {
  const answering = (checkRule: string) => {
    const binary = join(fresh(), "dispatch-blocks");
    writeFileSync(
      binary,
      [
        "#!/bin/sh",
        `[ "$1" != check-rule ] || { echo ${shellWord(checkRule)}; exit 0; }`,
        `exec ${shellWord(parser.binary)} "$@"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    return new DispatchBlocks(
      binary,
      parser.commit,
      parser.glue,
      "SeedText's and ReplaceText's steps",
      parser.declares
    );
  };
  const named = async (built: DispatchBlocks) => {
    const writes = new ReplayWrites(capture, { at, filed: ["DEMO-30"] }, built);
    const filing = await send(writes, "POST", "/api/v1/issues", {
      project: "DEMO",
      title: "A child",
      parent: "DEMO-21",
      actor,
      spec: `# Spec\n\n${checkBlock("k1", "true")}\n`,
    });
    const plan = await uploaded(writes, `# Plan\n\n${checkBlock("k2", "true")}\n`);
    const sent = [filing, plan];
    expect(sent.map(({ status, answered }) => [status, answered])).toEqual([
      [201, true],
      [201, true],
    ]);
    return sent.map(({ uncheckedCheckBlocks }) => uncheckedCheckBlocks);
  };
  expect(await named(answering("{}"))).toEqual([undefined, undefined]);
  expect(await named(answering('{"checkRule":true}'))).toEqual([["k1"], ["k2"]]);
});

// Catches: a text read into other blocks than Dispatch reads it: a heading and the text line after
// it read as one block, a typed block on the line after a paragraph line taken for that
// paragraph's text, a list whose items stand apart (a loose list) split into a block for each item,
// or a block another holds left out of the listing. Dispatch's answer, which the case's parser
// gives (dispatch-blocks.go `seed`): goldmark's ATX heading parser holds one line;
// pmdoc/directive.go typedDirectiveParser.CanInterruptParagraph opens the typed block on that line;
// goldmark's parser/list.go listParser.Continue, which pmdoc/parse.go blockParsers reads with,
// continues a list across a blank line; and pmdoc/render.go renderer.block records each block it
// renders, at any depth (RenderWithBlockOffsets), which GET /api/v1/artifacts/{id}/blocks lists.
test("the blocks of a written text are the blocks Dispatch's parser reads in it", async () => {
  const plan = [
    "# Plan",
    "The plan's one line.",
    "",
    "The tasks:",
    ':::plan_task{#t1 steps="implementer reviewer"}',
    "On Claude.",
    ":::",
    "",
    "- One.",
    "",
    "- Two.",
    "",
    "After the list.",
    "",
  ].join("\n");
  const writes = replay(capture, { at });
  const sent = await uploaded(writes, plan);
  const minted = expect.any(String);
  expect(listedBlocks(writes, sent.id)).toEqual([
    ["heading", minted, "# Plan"],
    ["paragraph", minted, "The plan's one line."],
    ["paragraph", minted, "The tasks:"],
    ["plan_task", "t1", ':::plan_task{#t1 steps="implementer reviewer"}\nOn Claude.\n:::'],
    ["paragraph", minted, "On Claude."],
    ["bullet_list", minted, "- One.\n\n- Two."],
    ["paragraph", minted, "One."],
    ["paragraph", minted, "Two."],
    ["paragraph", minted, "After the list."],
  ]);
});

// Both served eras accept id="t1", report the unchanged replace, and read back a removed task.
// At 36267ca7 docs.applyOperation and ValidDocument.BlockBoundary put paragraph inserts beside
// the whole list, so readBack answers only "After the task." and "After the list." Current
// applyOperation inserts inside the anchor's list item; readBack includes the changed whole list.
for (const [era, build, list, written] of [
  [
    "current",
    current,
    "- One.\n\n- Two.\n\n  After the list.\n",
    "After the task.\n\n- One.\n\n- Two.\n\n  After the list.",
  ],
  [
    "historical",
    historical,
    "- One.\n\n- Two.\n\nAfter the list.\n",
    "After the task.\n\nAfter the list.",
  ],
] as const) {
  test(
    `an edit is applied and answered as ${era} Dispatch applies and answers it`,
    ...rowWithLimit(async () => {
      const writes = replay(capture, { at }, await build());
      const plan = await uploaded(
        writes,
        '# Plan\n\n:::plan_task{id="t1" steps="implementer reviewer"}\nOn Claude.\n:::\n\n- One.\n\n- Two.\n'
      );
      const edits = `/api/v1/artifacts/${plan.id}/edits`;
      const edited = await send(writes, "POST", edits, {
        ops: [
          { op: "insert", after: "block:t1", markdown: "After the task." },
          { op: "insert", after: "Two.", markdown: "After the list." },
          { op: "replace", find: "On Claude.", with: "On Claude." },
        ],
        actor,
      });
      expect(edited).toMatchObject({
        status: 200,
        body: { applied: 3, changed: true, unchanged_ops: [2], written },
      });
      expect(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).toMatchObject({
        markdown: `# Plan\n\n:::plan_task{#t1 steps="implementer reviewer"}\nOn Claude.\n:::\n\nAfter the task.\n\n${list}`,
        version: 2,
      });
      const deleted = await send(writes, "POST", edits, {
        ops: [{ op: "delete", block: "t1" }],
        actor,
      });
      expect(deleted).toMatchObject({
        status: 200,
        body: { applied: 1, changed: true, written: "t1 plan_task: removed" },
      });
      expect(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).toMatchObject({
        markdown: `# Plan\n\nAfter the task.\n\n${list}`,
      });
    }, PARSER_BUILD)
  );
}

// listSessionAnswers accepts one untrimmed command_outcomes=true/false. A fresh session has
// no accepted command outcomes either, so it keeps the same empty answer as the old bare read.
test("own-session answers accept command outcomes without capturing malformed or other-session reads", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads: [],
    withheld: [],
    at,
    session: "ses-owner",
    onFault: unexpectedFault,
  });
  const queries = [
    "",
    "command_outcomes=true",
    "command_outcomes=false",
    "command_outcomes=",
    "command_outcomes=TRUE",
    "command_outcomes=1",
    "command_outcomes=%20true%20",
    "command_outcomes=true&command_outcomes=false",
    "command_outcomes=true&unknown=true",
  ];
  const expected: {
    path: string;
    status: number;
    captured: boolean;
    from: "session" | undefined;
  }[] = [];
  try {
    for (const who of ["ses-owner", "ses-other"]) {
      for (const [index, query] of queries.entries()) {
        const route = `/api/v1/agents/${who}/answers?${query === "" ? "" : `${query}&`}as_of=${encodeURIComponent(at)}`;
        const captured = who === "ses-owner" && index < 3;
        const answer = await fetch(new URL(route, server.url));
        const status = captured ? 200 : 404;
        expect(answer.status).toBe(status);
        const body = await answer.json();
        if (captured) {
          expect(body).toEqual({
            session_id: who,
            since: "2025-12-29T00:00:00Z",
            total: 0,
            items: [],
          });
        } else {
          expect(body).toMatchObject({ code: "REBUILD_NOT_CAPTURED" });
        }
        expected.push({
          path: route,
          status,
          captured,
          from: captured ? "session" : undefined,
        });
      }
    }
  } finally {
    await server.stop(true);
  }
  const rows = readFileSync(join(directory, "dispatch-reads.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => DispatchReadLine.parse(JSON.parse(line)));
  expect(
    rows.map(({ path, status, captured, from }) => ({ path, status, captured, from }))
  ).toEqual(expected);
});

const specEdits = "/api/v1/artifacts/art-21/edits";
const staleToken = `sha256:${"b".repeat(64)}`;
/** An edit of DEMO-21's spec that Dispatch applies, which changes it. */
const reword = { op: "replace", find: "first rule", with: "only rule" };

/** The type and the id of each block a read of a document's blocks the run's writes answer from
 *  the capture (capturedBlocks) lists, at `path`, or undefined where they answer none. */
function capturedBlockIds(writes: ReplayWrites, path: string): [string, string][] | undefined {
  const url = new URL(path, "http://127.0.0.1");
  const answer = writes.memory.capturedBlocks(url.pathname, url.searchParams);
  if (answer === undefined) return undefined;
  expect(answer.status).toBe(200);
  return z
    .array(z.looseObject({ id: z.string(), type: z.string() }))
    .parse(JSON.parse(String(answer.body)))
    .map(({ type, id }) => [type, id]);
}

// Catches: a read of the blocks of a document the case captured and the run has not written
// answered 404 REBUILD_NOT_CAPTURED where the capture holds its text, which the CLI reads before an
// edit or an approval request; its blocks named by other ids than the capture's own read of them
// gives; or such an answer made for a document the capture holds no text of, for a read with a
// query, or for a document the run has written, whose blocks its writes answer.
test("a read of a captured document's blocks is answered from the captured text by the ids the capture gives them", async () => {
  const withIds = capturedAnswer("/api/v1/artifacts/art-21/text?blocks=true", {
    asks: [],
    blocks: [
      { id: "b-title", type: "heading", from: 0, to: 17 },
      { id: "b-rule", type: "paragraph", from: 19, to: 34 },
    ],
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n",
    token: specToken,
    unsettled: false,
    version: 1,
  });
  const writes = replay([...capture, withIds], { at });
  const blocks = "/api/v1/artifacts/art-21/blocks";
  expect(capturedBlockIds(writes, blocks)).toEqual([
    ["heading", "b-title"],
    ["paragraph", "b-rule"],
  ]);
  expect(capturedBlockIds(writes, "/api/v1/artifacts/art-uncaptured/blocks")).toBeUndefined();
  expect(capturedBlockIds(writes, `${blocks}?limit=1`)).toBeUndefined();
  const edited = await send(writes, "POST", specEdits, { ops: [reword], actor });
  expect(edited.status).toBe(200);
  expect(capturedBlockIds(writes, blocks)).toBeUndefined();
  expect(served(writes, blocks).body).toEqual([
    expect.objectContaining({ id: "b-title", type: "heading" }),
    expect.objectContaining({ id: "b-rule", type: "paragraph" }),
  ]);
});

// Catches: a captured document read once for a read of its blocks and again for a write over it,
// so a block the capture gives no id, which the parser names anew at each read, is named one way to
// the CLI and another to the edit that names it, which Dispatch would apply and the stand-in
// refuses TARGET_NOT_FOUND.
test("a block a read of a captured document's blocks named is the block a later edit of that document names", async () => {
  const writes = replay(capture, { at });
  const read = capturedBlockIds(writes, "/api/v1/artifacts/art-21/blocks");
  const rule = read?.find(([type]) => type === "paragraph")?.[1];
  if (rule === undefined) throw new Error("the read lists no paragraph of DEMO-21's spec");
  const deleted = await send(writes, "POST", specEdits, {
    ops: [{ op: "delete", block: rule }],
    actor,
  });
  expect([deleted.status, deleted.body]).toEqual([
    200,
    expect.objectContaining({ applied: 1, changed: true, written: `${rule} paragraph: removed` }),
  ]);
  expect(served(writes, "/api/v1/artifacts/art-21/text").body).toMatchObject({
    markdown: "# Spec of DEMO-21\n",
    version: 2,
  });
});

// Catches: the stand-in answering a read of a captured document's blocks 404 REBUILD_NOT_CAPTURED
// where the capture holds the document's text, or keeping that read on its line of
// dispatch-reads.jsonl as one the capture or the run's writes answered rather than the parser; or
// answering one where the capture holds no text of the document.
test("the stand-in answers a read of a captured document's blocks through the parser and names it so on its read line", async () => {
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
  const statuses: number[] = [];
  try {
    for (const id of ["art-21", "art-uncaptured"]) {
      const answer = await fetch(new URL(`/api/v1/artifacts/${id}/blocks`, server.url));
      statuses.push(answer.status);
    }
  } finally {
    await server.stop(true);
  }
  expect(statuses).toEqual([200, 404]);
  const lines = readFileSync(join(directory, "dispatch-reads.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => DispatchReadLine.parse(JSON.parse(line)));
  expect(lines.map(({ path, status, captured, from }) => [path, status, captured, from])).toEqual([
    ["/api/v1/artifacts/art-21/blocks", 200, true, "parser"],
    ["/api/v1/artifacts/art-uncaptured/blocks", 404, false, undefined],
  ]);
});

/** `body` posted with an Idempotency-Key to the round trip at `path` of a stand-in whose case's
 *  parser is the tests' own: the answer's status, its text refusal header, the key it names back
 *  and its JSON body, and the line its read logged (its path, status and whether it was captured). */
async function roundTripped(path: string, body: unknown) {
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
    const answer = await fetch(new URL(path, server.url), {
      method: "POST",
      headers: { "content-type": "application/json", [IDEMPOTENCY_KEY_HEADER]: "key-round-trip" },
      body: JSON.stringify(body),
    });
    const [line] = readFileSync(join(directory, "dispatch-reads.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((each) => DispatchReadLine.parse(JSON.parse(each)));
    return {
      status: answer.status,
      refusal: answer.headers.get(TEXT_REFUSAL_HEADER),
      key: answer.headers.get(IDEMPOTENCY_KEY_HEADER),
      body: await answer.json(),
      line: [line?.path, line?.status, line?.captured],
    };
  } finally {
    await server.stop(true);
  }
}

const inlineRoundTrip = "/api/v1/markdown/round-trip";
const fileRoundTrip = "/api/v1/markdown/file-round-trip";

// Catches: the stand-in answering Dispatch's inline round trip with the text as given rather than
// as the route's own handler does, so `dispatch artifact` uploads a text Dispatch stores under
// another spelling (a `*` list Dispatch stores with `-`), or answering a text the route refuses
// (a check block's `surface` the schema does not declare) with that text, or with a refusal in
// other words, another status, without the route's text refusal header, or without the
// Idempotency-Key the keyed layer names back; or logging the round trip as a write.
test("the stand-in answers the inline round trip as the route's own handler does, a refusal of the text among them", async () => {
  const respelled = await roundTripped(inlineRoundTrip, { markdown: "* one\n* two\n" });
  expect(respelled).toEqual({
    status: 200,
    refusal: null,
    key: "key-round-trip",
    body: { markdown: "- one\n- two\n" },
    line: [inlineRoundTrip, 200, true],
  });
  const refused = await roundTripped(inlineRoundTrip, {
    markdown: ':::check{#k1 surface="nowhere" run="true"}\nThe check.\n:::\n',
  });
  expect(refused).toEqual({
    status: 400,
    refusal: "text",
    key: "key-round-trip",
    body: {
      code: "INVALID_MARKDOWN",
      error:
        'markdown is not a Proof document: outside Proof schema: typed block "check" attribute "surface": must be one of browser, cli, api, got "nowhere"',
    },
    line: [inlineRoundTrip, 400, true],
  });
});

// Catches: the stand-in answering Dispatch's file round trip of a markdown file with the file's
// bytes as given, or otherwise than the inline round trip answers the same text, where the route's
// own handler answers both through one path (markdownRoundTrip).
test("the stand-in answers the file round trip of a markdown file as the route's own handler does", async () => {
  const file = Buffer.from("* one\n* two\n").toString("base64");
  expect(await roundTripped(fileRoundTrip, { file })).toEqual({
    status: 200,
    refusal: null,
    key: "key-round-trip",
    body: { markdown: "- one\n- two\n" },
    line: [fileRoundTrip, 200, true],
  });
});

/** The capture with DEMO-21's spec holding `markdown` as its live text, and `reads` beside it. */
function captureOf(markdown: string, ...reads: CapturedRead[]): CapturedRead[] {
  return [
    ...capture.filter((read) => read.path !== "/api/v1/artifacts/art-21/text"),
    capturedAnswer("/api/v1/artifacts/art-21/text", liveText(markdown)),
    ...reads,
  ];
}

/** The blocks a read of a captured document's blocks lists (capturedBlocks), as JSON. */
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

const AnchoredComment = z.looseObject({
  id: z.string(),
  anchor: z.strictObject({
    artifact_id: z.string(),
    block_id: z.string().nullable(),
    mark_id: z.string(),
    orphaned: z.boolean(),
    quote: z.string(),
    version: z.number(),
  }),
});

// Catches: a quote stored without Dispatch's containing block or covered text, a slug kept as
// artifact_id, a mark id different from its comment's, or a later read/count losing that anchor.
// Both captured blocks and run-written blocks must work, including a captured paragraph whose
// id comes only from ?blocks=true rather than the markdown.
test("a comment quote inside one block keeps its block and row id on every later read", async () => {
  for (const source of ["written", "captured", "captured-listed"] as const) {
    const markdown = "One rule here.\n\nOther.\n";
    const reads =
      source === "captured-listed"
        ? captureOf(
            markdown,
            capturedAnswer("/api/v1/artifacts/art-21/text?blocks=true", {
              ...liveText(markdown),
              blocks: [
                { id: "p-captured", type: "paragraph", from: 0, to: 14 },
                { id: "p-other", type: "paragraph", from: 16, to: 22 },
              ],
            })
          )
        : captureOf(markdown);
    const writes = replay(reads, { at });
    const artifact = source === "written" ? (await uploaded(writes, markdown)).id : "art-21";
    const listed = () =>
      source === "written"
        ? ListedBlocks.parse(served(writes, `/api/v1/artifacts/${artifact}/blocks`).body)
        : capturedList(writes, `/api/v1/artifacts/${artifact}/blocks`);
    const before = listed();
    const block = before[0]?.id;
    expect(block).toBeDefined();
    if (source === "captured-listed") expect(block).toBe("p-captured");
    const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
      body: "On the rule.",
      anchor: {
        artifact: source === "written" ? "plan-md" : "spec-md",
        quote: "One  rule",
      },
      actor,
    });
    expect([source, sent.status, sent.answered]).toEqual([source, 201, true]);
    const comment = AnchoredComment.parse(sent.body);
    expect(comment.anchor).toEqual({
      artifact_id: artifact,
      block_id: block,
      mark_id: comment.id,
      orphaned: false,
      quote: "One rule",
      version: 1,
    });
    expect(served(writes, `/api/v1/comments/${comment.id}`).body).toMatchObject({
      comment: { id: comment.id, anchor: comment.anchor },
    });
    expect(served(writes, "/api/v1/issues/DEMO-21/comments").body).toContainEqual(
      expect.objectContaining({ id: comment.id, anchor: comment.anchor })
    );
    const after = listed();
    expect(after.map(({ id, references }) => [id, references.comments])).toEqual(
      before.map(({ id }) => [id, id === block ? 1 : 0])
    );
  }
});

// Catches: treating a quote across top-level blocks as a miss or as belonging to one sibling,
// or echoing the input quote instead of the text Dispatch reads back from the mark.
test("a comment quote across two top-level blocks has no block and keeps the covered text", async () => {
  const writes = replay(captureOf("One.\n\nTwo.\n"), { at });
  const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "Both paragraphs.",
    anchor: { artifact: "art-21", quote: "One.\n\nTwo." },
    actor,
  });
  expect([sent.status, sent.answered]).toEqual([201, true]);
  const comment = AnchoredComment.parse(sent.body);
  expect(comment.anchor).toMatchObject({
    block_id: null,
    mark_id: comment.id,
    quote: "One. Two.",
  });
  expect(
    capturedList(writes, "/api/v1/artifacts/art-21/blocks").map(
      ({ references }) => references.comments
    )
  ).toEqual([0, 0]);
});

// Catches: an anchored comment of an issue's route answered with its anchor's document as its own
// artifact_id, on its write or on a later read. Dispatch's answer: api/comment_create.go
// writeComment stores ArtifactID: owner.ArtifactID, nil on the route of an issue's comments, and
// every read gives the row's artifact_id.
test("an anchored comment on an issue's route has no artifact_id of its own on any read", async () => {
  const writes = replay(captureOf("One rule here.\n"), { at });
  const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "On the rule.",
    anchor: { artifact: "spec-md", quote: "One rule" },
    actor,
  });
  expect([sent.status, undeclared("POST", "/api/v1/issues/DEMO-21/comments", sent)]).toEqual([
    201,
    [],
  ]);
  const comment = AnchoredComment.parse(sent.body);
  expect([comment.artifact_id, comment.anchor.artifact_id]).toEqual([null, "art-21"]);
  const read = served(writes, `/api/v1/comments/${comment.id}`).body;
  expect(read).toMatchObject({ comment: { id: comment.id, artifact_id: null } });
  expect(served(writes, "/api/v1/issues/DEMO-21/comments").body).toContainEqual(
    expect.objectContaining({ id: comment.id, artifact_id: null })
  );
});

// Catches: a single read of a comment anchored inside one block that gives no position of that
// block, or a position the stand-in made up rather than the one Dispatch's own read computes from
// the live document; or a comment whose quote crosses two top-level blocks, whose anchor names no
// block, given a position. Dispatch's answer: api/comment_queries.go's comment read sets the
// comment's AnchorPosition with anchorBlock (api/anchors.go), which answers nothing for an anchor
// naming no block and otherwise docs.BlockPath's path of the block in the live tree
// (pmdoc.BlockPathOf, modelBlockPath), from the top-level block down. The stand-in's answer comes
// from that same anchorBlock (dispatch-blocks.go `position`).
test("a single read of a comment anchored inside one block gives its block's position, and one across two blocks none", async () => {
  const writes = replay(captureOf(held21), { at });
  const [heading, requirement, paragraph] = capturedList(writes, "/api/v1/artifacts/art-21/blocks");
  expect([heading?.type, requirement?.id, paragraph?.type]).toEqual([
    "heading",
    "r-held",
    "paragraph",
  ]);
  const commented = async (quote: string) => {
    const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
      body: "On this.",
      anchor: { artifact: "art-21", quote },
      actor,
    });
    expect(sent.status).toBe(201);
    const path = `/api/v1/comments/${AnchoredComment.parse(sent.body).id}`;
    const read = served(writes, path);
    expect([path, undeclared("GET", path, read)]).toEqual([path, []]);
    return z.looseObject({ comment: z.looseObject({ anchor: z.looseObject({}) }) }).parse(read.body)
      .comment;
  };
  const inside = await commented("The held rule");
  expect(inside.anchor.block_id).toBe(paragraph?.id);
  expect(inside.anchor_block).toEqual({
    id: paragraph?.id,
    type: "paragraph",
    path: [
      { type: "requirement", id: "r-held", index: 1 },
      { type: "paragraph", id: paragraph?.id, index: 0 },
    ],
  });
  expect("anchor_block_error" in inside).toBe(false);
  const across = await commented("Spec of DEMO-21\n\nThe held rule");
  expect(across.anchor.block_id).toBeNull();
  expect(["anchor_block" in across, "anchor_block_error" in across]).toEqual([false, false]);
});

// Catches: an absent quote accepted, a stand-in-made miss without Dispatch's nearest blocks,
// or a refused comment retained for a later read.
test("a comment quote matching no text is Dispatch's TARGET_NOT_FOUND refusal", async () => {
  const writes = replay(captureOf("One rule.\n\nTwo rules.\n"), { at });
  const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "Missing.",
    anchor: { artifact: "art-21", quote: "absent quotation" },
    actor,
  });
  expect([sent.status, sent.answered]).toEqual([404, true]);
  expect(sent.body).toEqual({
    code: "TARGET_NOT_FOUND",
    error: 'target not found; nearest blocks: "One rule." | "Two rules."',
  });
  expect(sent.dispatchRefusal).toMatchObject({ status: 404, code: "TARGET_NOT_FOUND" });
  expect(
    writes.memory.read("/api/v1/issues/DEMO-21/comments", new URLSearchParams())
  ).toBeUndefined();
});

// Catches: a repeated quote accepted without an occurrence, occurrence ignored/coerced as
// one-based, null treated as occurrence zero, or an out-of-range occurrence accepted.
test("a repeated comment quote is ambiguous until a zero-based occurrence selects its block", async () => {
  const writes = replay(captureOf("Same rule.\n\nSame rule.\n"), { at });
  const before = capturedList(writes, "/api/v1/artifacts/art-21/blocks");
  for (const occurrence of [undefined, null]) {
    const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
      body: "Which rule?",
      anchor: { artifact: "art-21", quote: "Same rule.", occurrence },
      actor,
    });
    expect([sent.status, sent.answered]).toEqual([409, true]);
    expect(sent.body).toMatchObject({
      code: "TARGET_AMBIGUOUS",
      candidates: [
        { from: expect.any(Number), to: expect.any(Number), context: "Same rule. Same rule." },
        { from: expect.any(Number), to: expect.any(Number), context: "Same rule. Same rule." },
      ],
    });
    expect(sent.dispatchRefusal?.code).toBe("TARGET_AMBIGUOUS");
  }
  const selected = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "The second.",
    anchor: { artifact: "art-21", quote: "Same rule.", occurrence: 1 },
    actor,
  });
  expect(selected.status).toBe(201);
  expect(AnchoredComment.parse(selected.body).anchor.block_id).toBe(before[1]?.id);
  for (const occurrence of [-1, 2]) {
    const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
      body: "Past the matches.",
      anchor: { artifact: "art-21", quote: "Same rule.", occurrence },
      actor,
    });
    expect([sent.status, sent.body]).toEqual([
      404,
      {
        code: "TARGET_NOT_FOUND",
        error: 'target not found; nearest blocks: "Same rule." | "Same rule."',
      },
    ]);
  }
});

// Catches: inventing a block or refusing a quote when the capture holds no document text.
test("a comment quote on a document with no held text keeps block_id null", async () => {
  const writes = replay(
    capture.filter((read) => read.path !== "/api/v1/artifacts/art-21/text"),
    { at }
  );
  const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "On an uncaptured quote.",
    anchor: { artifact: "spec-md", quote: "Not captured." },
    actor,
  });
  expect([sent.status, sent.answered]).toEqual([201, true]);
  const comment = AnchoredComment.parse(sent.body);
  expect(comment.anchor).toEqual({
    artifact_id: "art-21",
    block_id: null,
    mark_id: comment.id,
    orphaned: false,
    quote: "Not captured.",
    version: 1,
  });
});

// Catches: a read of a captured document's blocks that lists a table block without its rows, or a
// block other than a table with a `table`. Dispatch's answer: docs/mutation.go renderedBlocks puts
// `table` (blockTable, its rows and cells as pmdoc.TableRows places them) on every table block and
// on no other, which the stand-in takes from that same code (docs.documentBlocks,
// dispatch-blocks-docs.go SkillScenariosBlocks).
test("a read of a captured document's blocks gives a table block its rows as Dispatch's own code lists them", () => {
  const tabled = "# Spec of DEMO-21\n\n| Step | Owner |\n| --- | --- |\n| Build | Ana |\n";
  const blocks = capturedList(replay(captureOf(tabled), { at }), "/api/v1/artifacts/art-21/blocks");
  const table = blocks.find((block) => block.type === "table");
  expect(table?.table).toEqual({
    rows: [
      {
        id: expect.any(String),
        index: 0,
        cells: [
          { id: expect.any(String), row: 0, column: 0, header: "Step", text: "Step" },
          { id: expect.any(String), row: 0, column: 1, header: "Owner", text: "Owner" },
        ],
      },
      {
        id: expect.any(String),
        index: 1,
        cells: [
          { id: expect.any(String), row: 1, column: 0, header: "Step", text: "Build" },
          { id: expect.any(String), row: 1, column: 1, header: "Owner", text: "Ana" },
        ],
      },
    ],
  });
  expect(blocks.filter((block) => block.type !== "table" && "table" in block)).toEqual([]);
});

// Catches: a read of a captured document's blocks that counts no comment anchored to a block, or
// that counts one whose anchor names no block, names another document, or is held twice in the
// capture (an issue's comments and a comment's read) twice. Dispatch's answer: api/artifacts.go
// describeBlocks writes onto each block blockReferences' count of the rows of `comments` whose
// anchor's artifact_id is the document and whose block_id is neither null nor empty, whatever their
// issue, thread or state (and, for a table, its descendants'), and 0 asks where no ask is anchored.
test("a read of a captured document's blocks counts the captured comments anchored to each block", () => {
  const anchored = (id: string, artifact: string, block: string | null) => ({
    id,
    issue_key: "DEMO-21",
    body: "On this.",
    anchor: { artifact_id: artifact, block_id: block, mark_id: id, orphaned: false, quote: "x" },
  });
  const onRule = anchored("cmt-rule", "art-21", "r-held");
  const writes = replay(
    captureOf(
      held21,
      capturedAnswer("/api/v1/comments/cmt-rule", { comment: onRule, replies: [] })
    ),
    { at }
  );
  const comments = (list: object[]) =>
    replay(
      captureOf(
        held21,
        capturedAnswer("/api/v1/issues/DEMO-21/comments", list),
        capturedAnswer("/api/v1/comments/cmt-rule", { comment: onRule, replies: [] })
      ),
      { at }
    );
  const counts = (from: ReplayWrites) =>
    capturedList(from, "/api/v1/artifacts/art-21/blocks").map(({ type, references }) => [
      type,
      references,
    ]);
  expect(counts(writes)).toEqual([
    ["heading", { asks: 0, comments: 0 }],
    ["requirement", { asks: 0, comments: 1 }],
    ["paragraph", { asks: 0, comments: 0 }],
  ]);
  expect(
    counts(
      comments([
        onRule,
        anchored("cmt-none", "art-21", null),
        anchored("cmt-empty", "art-21", ""),
        anchored("cmt-other", "art-22", "r-held"),
      ])
    )
  ).toEqual([
    ["heading", { asks: 0, comments: 0 }],
    ["requirement", { asks: 0, comments: 1 }],
    ["paragraph", { asks: 0, comments: 0 }],
  ]);
});

// Catches: a read of a captured document's blocks answered where the case's parser refuses the
// captured text, with blocks the stand-in made up, rather than left 404 REBUILD_NOT_CAPTURED as a
// read the capture holds no answer of (dispatch-replay.ts). The parser reads the text as Dispatch
// reads a stored version (pmdoc.ParseRendering), which refuses a malformed `:::` line.
test("a read of a captured document's blocks whose text the case's parser refuses is not answered", () => {
  const url = "/api/v1/artifacts/art-21/blocks";
  const refused = replay(captureOf("# Plan\n\n::: note\nA Pandoc div.\n:::\n"), { at });
  expect(refused.memory.capturedBlocks(url, new URLSearchParams())).toBeUndefined();
  expect(capturedList(replay(capture, { at }), url).length).toBeGreaterThan(0);
});

// Catches: a token a read of a captured document's blocks gives a block that the stand-in's own
// edit does not take as that block's precondition, so an owner that read the blocks first and
// guards its edit with what it read is refused; or a precondition naming another token taken.
// The token is the stand-in's own (a known difference from Dispatch's, README); the check is
// Dispatch's own, docs/edits.go checkEditPrecondition through dispatch-blocks-docs.go
// skillScenariosPrecondition, which refuses a block token that is not the block's
// (ErrPreconditionFailed, 409 PRECONDITION_FAILED by api/handler_errors.go).
test("a token a read of a captured document's blocks gives is the one its edit takes as that block's precondition", async () => {
  const blocksPath = "/api/v1/artifacts/art-21/blocks";
  const guarded = async (change: (token: string) => string) => {
    const writes = replay(capture, { at });
    const rule = capturedList(writes, blocksPath).find((block) => block.type === "paragraph");
    if (rule === undefined) throw new Error("the read lists no paragraph of DEMO-21's spec");
    return send(writes, "POST", specEdits, {
      ops: [reword],
      precondition: { blocks: [{ id: rule.id, token: change(rule.token) }] },
      actor,
    });
  };
  const read = await guarded((token) => token);
  expect([read.status, read.body]).toEqual([
    200,
    expect.objectContaining({ applied: 1, changed: true }),
  ]);
  const other = await guarded((token) => `${token.slice(0, -1)}${token.endsWith("0") ? "1" : "0"}`);
  expect([other.status, other.body]).toEqual([
    409,
    expect.objectContaining({ code: "PRECONDITION_FAILED" }),
  ]);
});

// Catches: an edit's body read after its document, or refused in the stand-in's own words, so an
// edit of a document the capture lacks whose body is no JSON reads as unanswered. Dispatch's
// answer: api/artifacts.go editArtifact reads the body (decodeJSONBody) before it loads the
// artifact, and api/server.go readJSONBodyAllowingNUL refuses a body that does not decode 400
// INVALID_JSON, "invalid JSON body: " and the decoder's words.
test("an edit whose body is no JSON is refused in Dispatch's words before its document is read", async () => {
  const sent = await send(
    replay(capture, { at }),
    "POST",
    "/api/v1/artifacts/art-uncaptured/edits",
    encoder.encode('{"ops": [')
  );
  expect([sent.status, sent.body, sent.dispatchRefusal]).toEqual(
    refusedWith(400, "INVALID_JSON", "invalid JSON body: unexpected EOF")
  );
});

// Catches: an operation that is no object dropped from the batch, so `ops: [1]` reads as an edit
// of no operation. Dispatch's answer: decodeJSONBody decodes `ops` into model.EditOp values
// (api/artifacts.go editArtifactInput) and refuses a number there 400 INVALID_JSON.
test("an edit's operation that is no object is refused as Dispatch refuses it, never dropped", async () => {
  const sent = await send(replay(capture, { at }), "POST", specEdits, { ops: [1], actor });
  expect([sent.status, sent.body, sent.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_JSON",
      "invalid JSON body: json: cannot unmarshal number into editArtifactInput.ops.0 of type model.EditOp"
    )
  );
});

// Catches: a write's body that is no JSON object, or holds a member of another type than its route
// reads, refused in the stand-in's own words, or taken. Dispatch's answer: each route reads its
// body into its own input type, POST /api/v1/issues and the comment route with decodeJSON, which
// api/server.go readJSONBodyAllowingNUL refuses 400 INVALID_JSON "invalid JSON body: " and the
// decoder's words, and an upload's JSON with api/artifacts.go jsonArtifactUpload, which refuses it
// 400 INVALID_JSON "invalid JSON body".
test("a write's body its route cannot read is refused in that route's words, as Dispatch refuses it", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const refusals = [];
  for (const [path, body] of [
    ["/api/v1/issues", "[1]"],
    ["/api/v1/issues/DEMO-21/comments", JSON.stringify({ body: 5, actor })],
    [uploadRoute, '"plan.md"'],
  ] as const) {
    const sent = await send(writes, "POST", path, encoder.encode(body));
    refusals.push([sent.status, sent.body, sent.dispatchRefusal]);
  }
  expect(refusals).toEqual([
    refusedWith(
      400,
      "INVALID_JSON",
      "invalid JSON body: json: cannot unmarshal array into Go value of type api.createIssueInput"
    ),
    refusedWith(
      400,
      "INVALID_JSON",
      "invalid JSON body: json: cannot unmarshal number into Go struct field commentInput.body of type string"
    ),
    refusedWith(400, "INVALID_JSON", "invalid JSON body"),
  ]);
  expect(writes.memory.read("/api/v1/issues/DEMO-30", new URLSearchParams())).toBeUndefined();
});

// Catches: an edit of no operation refused, where Dispatch answers it with the document as it
// stands, or one under a stale precondition taken. Dispatch's answer: docs/mutation.go
// applyOpsUnconditional answers a batch of no operation with the document's token, ApplyOps
// checks a precondition first (checkEditPrecondition), and api/artifacts.go applyEdits answers
// applied 0, changed false and no version.
test("an edit of no operation is answered as Dispatch answers it, after its precondition", async () => {
  const writes = replay(capture, { at });
  for (const body of [
    { actor },
    { ops: [], actor },
    { ops: [], precondition: { document: specToken }, actor },
  ]) {
    const sent = await send(writes, "POST", specEdits, body);
    expect([sent.status, sent.body]).toEqual([
      200,
      expect.objectContaining({
        applied: 0,
        changed: false,
        lost_ops: [],
        token: specToken,
        unchanged_ops: [],
        version: null,
        written: "",
      }),
    ]);
  }
  const stale = await send(writes, "POST", specEdits, {
    ops: [],
    precondition: { document: staleToken },
    actor,
  });
  expect([stale.status, stale.body]).toEqual([
    409,
    {
      code: "PRECONDITION_FAILED",
      current: { blocks: [], document: specToken },
      error: "document edit precondition failed: document changed",
      mismatches: [{ scope: "document", expected: staleToken, current: specToken }],
    },
  ]);
  expect(served(writes, "/api/v1/artifacts/art-21/text").body).toMatchObject({
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n",
    version: 1,
  });
});

// Catches: an edit's precondition checked before its body is read, so a replace that names no
// `with` under a stale precondition is answered 409 where Dispatch answers 400. Dispatch's
// answer: api/artifacts.go applyEdits refuses the replace 400 REPLACE_FIELDS
// (replaceFieldsRefusal) before ApplyOps checks the precondition.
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

// Catches: a malformed precondition checked as a well-formed one, or taken. Dispatch's answer:
// docs/edits.go validateEditPrecondition, which checkEditPrecondition runs first, refuses 400
// INVALID_PRECONDITION a precondition naming both or neither of document and blocks, a block with
// no id or no token, and a block named twice.
test("a malformed precondition is refused as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const block = { id: "b-1", token: specToken };
  const refusals = [];
  for (const precondition of [
    { document: specToken, blocks: [block] },
    {},
    { blocks: [{ id: "b-1" }] },
    { blocks: [block, block] },
  ]) {
    const sent = await send(writes, "POST", specEdits, { ops: [reword], precondition, actor });
    refusals.push([sent.status, sent.body, sent.dispatchRefusal]);
  }
  const invalid = (reason: string) =>
    refusedWith(400, "INVALID_PRECONDITION", `invalid document edit precondition: ${reason}`);
  expect(refusals).toEqual([
    invalid("provide exactly one of document or blocks"),
    invalid("provide exactly one of document or blocks"),
    invalid("each block needs id and token"),
    invalid('block "b-1" appears more than once'),
  ]);
});

/** A plan of two paragraphs uploaded through `writes`, with the id and the token the stand-in's
 *  blocks read gives each paragraph by its text, and the document's token. */
async function twoParagraphs(writes: ReplayWrites) {
  const plan = await uploaded(writes, "# Plan\n\nFirst.\n\nSecond.\n");
  const tokens = z
    .array(z.looseObject({ id: z.string(), token: z.string() }))
    .parse(served(writes, `/api/v1/artifacts/${plan.id}/blocks`).body);
  const block = (text: string) => {
    const id = listedBlocks(writes, plan.id).find(([, , written]) => written === text)?.[1];
    const token = tokens.find((entry) => entry.id === id)?.token;
    if (id === undefined || token === undefined) throw new Error(`the plan lists no ${text}`);
    return { id, token };
  };
  return {
    edits: `/api/v1/artifacts/${plan.id}/edits`,
    document: z
      .looseObject({ token: z.string() })
      .parse(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).token,
    first: block("First."),
    second: block("Second."),
  };
}

// Catches: a blocks precondition that guards none of the blocks the batch writes taken, or one
// that guards them refused with the stand-in's own tokens. Dispatch's answer: docs/edits.go
// requirePreconditionCoverage refuses 400 INVALID_PRECONDITION a blocks precondition that misses a
// block the batch's operations resolve.
test("a blocks precondition that does not guard a block the edit writes is refused as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const { edits, first, second } = await twoParagraphs(writes);
  const ops = [{ op: "replace", find: "Second.", with: "Later." }];
  const unguarded = await send(writes, "POST", edits, {
    ops,
    precondition: { blocks: [first] },
    actor,
  });
  expect([unguarded.status, unguarded.body, unguarded.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_PRECONDITION",
      `invalid document edit precondition: blocks must include tokens for resolved blocks: ${second.id}`
    )
  );
  const guarded = await send(writes, "POST", edits, {
    ops,
    precondition: { blocks: [first, second] },
    actor,
  });
  expect(guarded).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
});

/** The guard entry a run's own block read lists, selected by type and rendered text. */
function listedGuard(writes: ReplayWrites, id: string, type: string, text?: string) {
  const blockID = listedBlocks(writes, id).find(
    ([kind, , markdown]) => kind === type && (text === undefined || markdown.trim() === text)
  )?.[1];
  const blocks = z
    .array(z.looseObject({ id: z.string(), token: z.string() }))
    .parse(served(writes, `/api/v1/artifacts/${id}/blocks`).body);
  const block = blocks.find(({ id }) => id === blockID);
  if (block === undefined) throw new Error(`the document lists no ${type} ${text ?? ""}`);
  return { id: block.id, token: block.token };
}

test("a typed block rewritten under a paragraph guard is answered at its replay token only while unnamed", async () => {
  for (const named of [false, true]) {
    const writes = replay(capture, { at });
    const doc = await uploaded(
      writes,
      'Intro.\n\n:::callout{#c1 kind="note" title="T"}\nAlpha.\n:::\n',
      "notes.md"
    );
    const paragraph = listedGuard(writes, doc.id, "paragraph", "Alpha.");
    const callout = listedGuard(writes, doc.id, "callout");
    const answer = await send(writes, "POST", `/api/v1/artifacts/${doc.id}/edits`, {
      ops: [
        {
          op: "replace",
          find: "Alpha.",
          with: ':::callout{#c1 kind="warning" title="T"}\nNew.\n:::',
        },
      ],
      precondition: { blocks: named ? [paragraph, callout] : [paragraph] },
      actor,
    });
    expect([answer.status, answer.body.changed]).toEqual([200, true]);
    if (named) expect(answer.body).not.toHaveProperty("unguarded_blocks");
    else expect(answer.body.unguarded_blocks).toEqual([callout]);
    expect(served(writes, `/api/v1/artifacts/${doc.id}/text`).body.markdown).toContain("New.");
  }
});

test("an uncovered removal names replay tokens, stores nothing, and accepts a retry naming those blocks", async () => {
  const writes = replay(capture, { at });
  const doc = await uploaded(writes, "- Parent\n  - Child\n- Other\n", "notes.md");
  const textPath = `/api/v1/artifacts/${doc.id}/text`;
  const before = served(writes, textPath).body;
  const parent = listedGuard(writes, doc.id, "paragraph", "Parent");
  const nested = listedGuard(writes, doc.id, "bullet_list", "- Child");
  const ops = [{ op: "delete", find: "- Parent" }];
  const route = `/api/v1/artifacts/${doc.id}/edits`;
  const refused = await send(writes, "POST", route, {
    ops,
    precondition: { blocks: [parent] },
    actor,
  });
  expect([refused.status, refused.body]).toEqual([
    409,
    expect.objectContaining({
      code: "PRECONDITION_FAILED",
      current: { blocks: [], document: before.token },
      mismatches: [],
      unguarded_blocks: [nested],
    }),
  ]);
  expect(served(writes, textPath).body).toEqual(before);
  const unguarded = z
    .array(z.strictObject({ id: z.string(), token: z.string() }))
    .parse(refused.body.unguarded_blocks);
  const taken = await send(writes, "POST", route, {
    ops,
    precondition: { blocks: [parent, ...unguarded] },
    actor,
  });
  expect([taken.status, taken.body.changed]).toEqual([200, true]);
  expect(taken.body).not.toHaveProperty("unguarded_blocks");
  expect(served(writes, textPath).body.markdown).toBe("- Other\n");
});

// Catches: a precondition naming a block the document no longer holds refused without Dispatch's
// way back to it. Dispatch's answer: docs/edits.go checkEditPrecondition's mismatch of a removed
// block, to which adviseRemovedPreconditionBlock adds its advice and the id of the block whose
// text the batch's quote names, rendered 409 PRECONDITION_FAILED by api/handler_errors.go
// editPreconditionBody.
test("a precondition on a block the document no longer holds is refused with Dispatch's advice", async () => {
  const writes = replay(capture, { at });
  const { edits, document, second } = await twoParagraphs(writes);
  const sent = await send(writes, "POST", edits, {
    ops: [{ op: "replace", find: "Second.", with: "Later." }],
    precondition: { blocks: [{ id: "b-gone", token: staleToken }] },
    actor,
  });
  expect([sent.status, sent.body]).toEqual([
    409,
    {
      code: "PRECONDITION_FAILED",
      current: { blocks: [], document },
      error: `document edit precondition failed: block "b-gone" was removed A block the document no longer holds took a fresh id when another session changed it: read the document's blocks again, and name each block by its text. The block whose text is "Second." now has the id "${second.id}".`,
      mismatches: [{ scope: "block", block_id: "b-gone", expected: staleToken, current: null }],
    },
  ]);
});

// Catches: an edit of a file or an image left unanswered, where Dispatch refuses it. Dispatch's
// answer: api/artifacts.go applyEdits answers an artifact that is no document 400 NOT_DOCUMENT,
// "artifact is not a document".
test("an edit of an image is refused 400 NOT_DOCUMENT as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const form = new FormData();
  form.set("name", "chart.png");
  form.set("actor", JSON.stringify(actor));
  const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  form.set("file", new Blob([png], { type: "image/png" }), "chart.png");
  const image = await send(writes, "POST", uploadRoute, form);
  expect(image.status).toBe(201);
  const id = Uploaded.parse(image.body).artifact.id;
  const sent = await send(writes, "POST", `/api/v1/artifacts/${id}/edits`, {
    ops: [reword],
    actor,
  });
  expect([sent.status, sent.body, sent.answered, sent.dispatchRefusal]).toEqual([
    400,
    { code: "NOT_DOCUMENT", error: "artifact is not a document" },
    true,
    undefined,
  ]);
});

// Catches: a pointer attribute's value read as written rather than as Dispatch decodes it
// (html.UnescapeString): pointers written with a character reference left unread, so the one to a
// block the spec does not hold goes unnamed.
test("the pointer check reads each pointer as Dispatch decodes its attribute's value", async () => {
  const written = [
    "dispatch://DEMO-21/spec#b-r-h&#x65;ld",
    "dispatch://DEMO-21/spec#b-r-gon&#x65;",
  ];
  const sent = await send(
    replay(pointerCapture, { at }),
    "POST",
    "/api/v1/issues/DEMO-21/artifacts",
    { name: "plan.md", content: planServing(written.join(" ")), actor }
  );
  expect([sent.status, sent.brokenPointers]).toEqual([201, [missing]]);
});

// Catches: a captured text the case's parser refuses read otherwise than Dispatch's
// pmdoc.CheckBlockPointers reads a prior tree outside the schema, which holds no pointer ("A nil
// prior (a new document, or one outside the schema) holds none", pointers.go): a write over such a
// text that keeps a pointer its lines held, read by hand, left unnamed, so the run counts fewer
// pointers than Dispatch would refuse; or a pointer into such a text named by blocks read from it
// by hand, where the stand-in cannot tell what Dispatch holds there, as for an uncaptured text.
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

/** The body of the stand-in's answer to a request whose answer stands on a read the capture does
 *  not hold: 404 REBUILD_NOT_CAPTURED, naming what (stand-in-answers.ts notCapturedAnswer). */
const notCaptured = (missing: string) => ({
  error: `no captured dispatch read ${missing}`,
  code: "REBUILD_NOT_CAPTURED",
});

/** The capture omits the spec's kind from both listings, even though it holds its text and token. */
const { kind: _kind, ...unknownKindArtifact } = specArtifact;
const unknownKindCapture: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-21", {
    ...capturedIssue(),
    artifacts: [unknownKindArtifact],
  }),
  capturedAnswer(uploadRoute, [unknownKindArtifact]),
  ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21" && read.path !== uploadRoute),
];

// Catches: an omitted captured kind treated as a file or an image by doc-edit, producing a
// NOT_DOCUMENT refusal Dispatch may never have given, or an edit stored despite its unknown kind.
test("an edit of an artifact whose captured kind is absent is answered as not captured and stores nothing", async () => {
  const writes = replay(unknownKindCapture, { at });
  const sent = await send(writes, "POST", specEdits, { ops: [reword], actor });
  expect([sent.status, sent.body, sent.captured, sent.answered, sent.reason]).toEqual([
    404,
    notCaptured("holds the kind of spec.md on DEMO-21"),
    false,
    undefined,
    "the capture holds no kind of spec.md on DEMO-21 at the cut",
  ]);
  const none = new URLSearchParams();
  expect([
    writes.memory.read("/api/v1/artifacts/art-21", none),
    writes.memory.read("/api/v1/artifacts/art-21/text", none),
    writes.memory.read("/api/v1/issues/DEMO-21", none),
  ]).toEqual([undefined, undefined, undefined]);
});

// Catches: an upload over an omitted captured kind treated as a conversion, stored without a
// precondition or refused for its precondition instead of keeping the kind unknown.
test("an upload over an artifact whose captured kind is absent is answered as not captured and stores nothing", async () => {
  for (const precondition of [undefined, { document: specToken }]) {
    const writes = replay(unknownKindCapture, { at });
    const sent = await send(writes, "POST", uploadRoute, {
      name: "spec.md",
      content: "# Spec of DEMO-21\n\nThe only rule.\n",
      precondition,
      actor,
    });
    expect([sent.status, sent.body, sent.captured, sent.answered, sent.reason]).toEqual([
      404,
      notCaptured("holds the kind of spec.md on DEMO-21"),
      false,
      undefined,
      "the capture holds no kind of spec.md on DEMO-21 at the cut",
    ]);
    const none = new URLSearchParams();
    expect([
      writes.memory.read("/api/v1/artifacts/art-21", none),
      writes.memory.read("/api/v1/artifacts/art-21/text", none),
      writes.memory.read("/api/v1/issues/DEMO-21", none),
    ]).toEqual([undefined, undefined, undefined]);
  }
});

// Catches: an omitted captured kind treated as a non-document by request-approval, or an approval
// ask or document stored when the capture cannot establish that the artifact is a document.
test("an approval request for an artifact whose captured kind is absent is answered as not captured and stores nothing", async () => {
  const writes = replay(unknownKindCapture, { at });
  const sent = await send(writes, "POST", "/api/v1/artifacts/art-21/approval-requests", {
    summary: "First version.",
    actor,
  });
  expect([sent.status, sent.body, sent.captured, sent.answered, sent.reason]).toEqual([
    404,
    notCaptured("holds the kind of spec.md on DEMO-21"),
    false,
    undefined,
    "the capture holds no kind of spec.md on DEMO-21 at the cut",
  ]);
  const none = new URLSearchParams();
  expect([
    writes.memory.read("/api/v1/artifacts/art-21", none),
    writes.memory.read("/api/v1/issues/DEMO-21", none),
  ]).toEqual([undefined, undefined]);
  expect(writes.memory.asks("DEMO-21")).toEqual([]);
});

// Catches: an anchor's omitted captured kind treated as a non-document, or a comment stored
// when the capture cannot establish that its anchor names a document.
test("a comment anchored to an artifact whose captured kind is absent is answered as not captured and stores nothing", async () => {
  const writes = replay(unknownKindCapture, { at });
  const route = "/api/v1/issues/DEMO-21/comments";
  const sent = await send(writes, "POST", route, {
    body: "On the rule.",
    anchor: { artifact: "spec-md", quote: "first rule" },
    actor,
  });
  expect([sent.status, sent.body, sent.captured, sent.answered, sent.reason]).toEqual([
    404,
    notCaptured("holds the kind of spec.md on DEMO-21"),
    false,
    undefined,
    "the capture holds no kind of spec.md on DEMO-21 at the cut",
  ]);
  const none = new URLSearchParams();
  expect([
    writes.memory.read("/api/v1/artifacts/art-21", none),
    writes.memory.read("/api/v1/issues/DEMO-21", none),
    writes.memory.read(route, none),
  ]).toEqual([undefined, undefined, undefined]);
});

// Catches: a write that names something neither the run nor a captured read holds answered as
// though it stood: a comment anchored to a document its issue does not hold stored with the
// reference as its document and block_id null and answered 201, where Dispatch's anchored comment
// route loads the document first and answers 404 NOT_FOUND (api/anchors.go loadAnchorArtifact,
// its scan's pgx.ErrNoRows in writeHandlerError); and a comment, a message, an upload, an update
// or a claim on an issue the capture holds no read of, a filing under such a parent, or a reply to
// a comment or an ask no read holds, each answered 201 though the capture cannot tell such an
// object from one Dispatch held at the cut; or any of those answered as a refusal of the
// stand-in's (403 REBUILD_WRITE_RECORDED) rather than as a read the capture holds no answer of (404
// REBUILD_NOT_CAPTURED, naming what no captured read holds), whatever Dispatch would answer it, or
// without its Idempotency-Key named back, or stored: an issue held, a comment kept, a key taken
// from the next filing. The controls: the same writes naming what the capture or the run holds are
// answered 201, and the next filing takes the case's first key.
test("a write naming what neither the run nor the capture holds is answered as Dispatch answers it, or as not captured where the capture cannot tell", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const notFound = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "On the notes.",
    anchor: { artifact: "notes-md", quote: "first rule" },
    actor,
  });
  expect([notFound.status, notFound.body, notFound.answered]).toEqual([
    404,
    { code: "NOT_FOUND", error: "not found" },
    true,
  ]);
  expect(
    writes.memory.read("/api/v1/issues/DEMO-21/comments", new URLSearchParams())
  ).toBeUndefined();
  const unknownReply = "0190a1b2-c3d4-4e5f-8a6b-7c8d9e0f1a2b";
  const uncaptured = [
    ["POST", "/api/v1/issues/DEMO-99/comments", { body: "Here.", actor }],
    ["POST", "/api/v1/issues/DEMO-99/messages", { body: "Here.", actor }],
    ["POST", "/api/v1/issues/DEMO-99/artifacts", { name: "plan.md", content: "# Plan\n", actor }],
    ["PATCH", "/api/v1/issues/DEMO-99", { status: "done", actor }],
    ["POST", "/api/v1/issues/DEMO-99/claim", { actor }],
    ["POST", "/api/v1/issues", { project: "DEMO", title: "A child", parent: "DEMO-99", actor }],
    ["POST", "/api/v1/issues/DEMO-21/comments", { body: "Yes.", reply_to: unknownReply, actor }],
    ["POST", "/api/v1/issues/DEMO-21/comments", { body: "Yes.", ask_id: unknownReply, actor }],
  ] as const;
  const answers = [];
  for (const [method, path, body] of uncaptured) {
    const sent = await send(writes, method, path, body);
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
  const noIssue = (what: string) => [
    404,
    notCaptured("holds issue DEMO-99"),
    false,
    undefined,
    true,
    `the capture holds no read of DEMO-99, so the stand-in cannot answer its ${what}`,
  ];
  const cannotTell = (what: string) => [
    404,
    notCaptured(`holds ${what} ${unknownReply} of DEMO-21`),
    false,
    undefined,
    true,
    `neither the run nor a captured read holds ${what} ${unknownReply} of DEMO-21, so the stand-in cannot tell the reply's answer`,
  ];
  expect(answers).toEqual([
    ["/api/v1/issues/DEMO-99/comments", ...noIssue("comment")],
    ["/api/v1/issues/DEMO-99/messages", ...noIssue("message")],
    ["/api/v1/issues/DEMO-99/artifacts", ...noIssue("upload")],
    ["/api/v1/issues/DEMO-99", ...noIssue("update")],
    ["/api/v1/issues/DEMO-99/claim", ...noIssue("claim")],
    ["/api/v1/issues", ...noIssue("child's filing")],
    ["/api/v1/issues/DEMO-21/comments", ...cannotTell("comment")],
    ["/api/v1/issues/DEMO-21/comments", ...cannotTell("ask")],
  ]);
  // Nothing of them is stored: no issue DEMO-99, and no comment of DEMO-21.
  expect(writes.memory.read("/api/v1/issues/DEMO-99", new URLSearchParams())).toBeUndefined();
  expect(
    writes.memory.read("/api/v1/issues/DEMO-21/comments", new URLSearchParams())
  ).toBeUndefined();

  // The controls: each names what the capture or the run holds, and the filing takes the key the
  // filing under DEMO-99 took nothing of.
  const anchored = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "On the rule.",
    anchor: { artifact: "spec-md", quote: "first rule" },
    actor,
  });
  const replied = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "Yes.",
    reply_to: Commented.parse(anchored.body).id,
    actor,
  });
  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "A child",
    parent: "DEMO-21",
    actor,
  });
  const message = await send(writes, "POST", "/api/v1/issues/DEMO-30/messages", {
    body: "Here.",
    actor,
  });
  const plan = await upload(writes, "# Plan\n\nOne task.\n");
  const approval = await send(writes, "POST", "/api/v1/artifacts/art-21/approval-requests", {
    summary: "First version.",
    actor,
  });
  const askId = z.looseObject({ ask: z.looseObject({ id: z.string() }) }).parse(approval.body)
    .ask.id;
  const underAsk = await send(writes, "POST", "/api/v1/issues/DEMO-21/comments", {
    body: "Approved, I think.",
    ask_id: askId,
    actor,
  });
  expect(
    [anchored, replied, filed, message, plan, approval, underAsk].map(({ status }) => status)
  ).toEqual([201, 201, 201, 201, 201, 201, 201]);
  expect(Filed.parse(filed.body).key).toBe("DEMO-30");
});

// Catches: a captured read that breaks Dispatch's own shape answered with a member made up in its
// place: an upload to an issue whose captured read names no project stored under the project
// "undefined" or the one its key names; a new document's slug chosen past a document the issue's
// read lists with no slug; a filing under an issue whose read counts its children with a `done`
// that is no integer answered with the count `Number` makes of it; or a comment anchored to a
// captured document one of whose versions names no number pinned to version 0; rather than a
// fault of the stand-in's naming the issue, which it answers nothing and the run stops at as a rig
// error (dispatch-replay.ts). The controls: the same upload, filing and comment over the issue's
// read as Dispatch answers it are each answered 201.
test("a write over a captured issue read that lacks a member Dispatch's model always gives, as a string or an integer, is a fault of the stand-in's naming the issue", async () => {
  const route = "/api/v1/issues/DEMO-21/artifacts";
  const upload = { name: "plan.md", content: "# Plan\n\nOne task.\n", actor };
  const filing = { project: "DEMO", title: "A child", parent: "DEMO-21", actor };
  const comment = {
    body: "On the rule.",
    anchor: { artifact: "spec-md", quote: "first rule" },
    actor,
  };
  /** The capture with `issue` as DEMO-21's read. */
  const reading = (issue: object) => [
    capturedAnswer("/api/v1/issues/DEMO-21", issue),
    ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
  ];
  const { project: _project, ...noProject } = capturedIssue();
  await expect(send(replay(reading(noProject), { at }), "POST", route, upload)).rejects.toThrow(
    "the read of issue DEMO-21 names no project as a string, which Dispatch's model.Issue always names"
  );
  const { slug: _slug, ...noSlug } = specArtifact;
  await expect(
    send(
      replay(reading({ ...capturedIssue(), artifacts: [noSlug] }), { at }),
      "POST",
      route,
      upload
    )
  ).rejects.toThrow(
    "a document the read of issue DEMO-21 lists names no slug as a string, which Dispatch's model.Artifact always names"
  );
  const miscounted = {
    ...capturedIssue(),
    progress: { tasks: null, children: { done: "1", total: 2 } },
  };
  await expect(
    send(replay(reading(miscounted), { at, filed: ["DEMO-30"] }), "POST", "/api/v1/issues", filing)
  ).rejects.toThrow(
    "the count of children in the progress of issue DEMO-21 names no done as an integer, which Dispatch's model.ProgressCount always names"
  );
  const { number: _number, ...unnumbered } = specArtifact.versions[0] ?? {};
  const unnumberedSpec = { ...specArtifact, versions: [unnumbered] };
  await expect(
    send(
      replay(reading({ ...capturedIssue(), artifacts: [unnumberedSpec] }), { at }),
      "POST",
      "/api/v1/issues/DEMO-21/comments",
      comment
    )
  ).rejects.toThrow(
    "a version of document art-21 of issue DEMO-21 names no number as an integer, which Dispatch's model.Version always names"
  );
  const stored = await send(replay(reading(capturedIssue()), { at }), "POST", route, upload);
  const filed = await send(
    replay(reading(capturedIssue()), { at, filed: ["DEMO-30"] }),
    "POST",
    "/api/v1/issues",
    filing
  );
  const anchored = await send(
    replay(reading(capturedIssue()), { at }),
    "POST",
    "/api/v1/issues/DEMO-21/comments",
    comment
  );
  expect([stored, filed, anchored].map((sent) => [sent.status, sent.answered])).toEqual([
    [201, true],
    [201, true],
    [201, true],
  ]);
});

// Catches: a comment anchored to a captured document with no version yet answered 201 with its
// anchor pinned to version 0, or to a version the stand-in wrote, and stored, where Dispatch's
// anchor reads the document's newest version (anchors.go resolveAnchor, docs SnapshotVersion,
// latestVersion), finds no row and answers 404 NOT_FOUND (writeHandlerError on pgx.ErrNoRows), after
// the quote's own refusals; or such a comment on a document whose text the capture lacks answered
// rather than as not captured. The control: the same comment on the document with its version is
// answered 201, its anchor pinned to that version.
test("a comment anchored to a document with no version is answered 404 NOT_FOUND once its quote is found, and stores nothing", async () => {
  const route = "/api/v1/issues/DEMO-21/comments";
  const comment = {
    body: "On the rule.",
    anchor: { artifact: "spec-md", quote: "first rule" },
    actor,
  };
  /** The capture with `spec` as the document DEMO-21's read lists, with or without its text. */
  const listing = (spec: object, withText = true) => [
    capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), artifacts: [spec] }),
    ...capture.filter(
      (read) =>
        read.path !== "/api/v1/issues/DEMO-21" &&
        (withText || read.path !== "/api/v1/artifacts/art-21/text")
    ),
  ];
  const versionless = { ...specArtifact, versions: [] };
  const writes = replay(listing(versionless), { at });
  const refused = await send(writes, "POST", route, comment);
  expect([refused.status, refused.body, refused.answered]).toEqual([
    404,
    { code: "NOT_FOUND", error: "not found" },
    true,
  ]);
  // It stores nothing: no read of the issue or of its comments is the run's to answer.
  const none = new URLSearchParams();
  expect([
    writes.memory.read("/api/v1/issues/DEMO-21", none),
    writes.memory.read(route, none),
  ]).toEqual([undefined, undefined]);
  // The quote's own refusal comes first, as Dispatch marks the quote before its snapshot.
  const missing = await send(writes, "POST", route, {
    ...comment,
    anchor: { artifact: "spec-md", quote: "no such words" },
  });
  expect(missing).toMatchObject({ status: 404, body: { code: "TARGET_NOT_FOUND" } });
  const textless = await send(replay(listing(versionless, false), { at }), "POST", route, comment);
  expect([textless.status, textless.captured, textless.reason]).toEqual([
    404,
    false,
    "the capture holds no text of spec.md on DEMO-21, a document with no version, whose quote Dispatch marks before it refuses the anchor",
  ]);
  const anchored = await send(replay(listing(specArtifact), { at }), "POST", route, comment);
  expect([anchored.status, AnchoredComment.parse(anchored.body).anchor.version]).toEqual([201, 1]);
});

// Catches: an edit that changes a captured document with no version yet and carries no summary
// answered 200 with a version 1 the stand-in wrote, and stored, where Dispatch's edit takes its
// version as its snapshot of the live text (artifacts.go editArtifact, docs SnapshotVersion),
// whose read of the newest version (latestVersion) finds no row: its pgx.ErrNoRows answers the edit
// 404 NOT_FOUND (writeHandlerError) and the edit's transaction does not commit; or such an edit
// that carries a summary refused, where Dispatch's NamedVersion numbers its version 1
// (versionSlot). The control: the same edit of the document with its version is answered 200,
// writing version 2.
test("an edit that changes a document with no version is answered 404 NOT_FOUND and stores nothing without a summary, and writes version 1 with one", async () => {
  const route = "/api/v1/artifacts/art-21/edits";
  const edit = { ops: [{ op: "insert", after: "end", markdown: "Added." }], actor };
  /** The capture with `spec` as the document DEMO-21's read lists. */
  const listing = (spec: object) => [
    capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), artifacts: [spec] }),
    ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
  ];
  const writes = replay(listing({ ...specArtifact, versions: [] }), { at });
  const refused = await send(writes, "POST", route, edit);
  expect([refused.status, refused.body, refused.answered]).toEqual([
    404,
    { code: "NOT_FOUND", error: "not found" },
    true,
  ]);
  // It stores nothing: no read of the document's text is the run's to answer.
  expect(
    writes.memory.read("/api/v1/artifacts/art-21/text", new URLSearchParams())
  ).toBeUndefined();
  const named = await send(writes, "POST", route, { ...edit, summary: "Add a line." });
  expect(named).toMatchObject({
    status: 200,
    body: { changed: true, version: { number: 1, named: true, summary: "Add a line." } },
  });
  const versioned = await send(replay(listing(specArtifact), { at }), "POST", route, edit);
  expect(versioned).toMatchObject({
    status: 200,
    body: { changed: true, version: { number: 2, named: false } },
  });
});

// Catches: an approval request answered where Dispatch's route refuses it, or refused with
// another status, code or words, or in another order than Dispatch's (api/reviews.go
// requestApproval): a summary blank once trimmed (400 SUMMARY_INPUT, before the document is
// read), a file (400 NOT_DOCUMENT), a closed issue (409 ISSUE_CLOSED, before a plan's refusal), a
// plan (409 PLAN_APPROVED_BY_REVIEW, before include_verification's), include_verification on a
// document that is not the issue's spec (409 NOT_SPEC_DOCUMENT, before the version's), a document
// with no version (409 NO_VERSION, Dispatch's words), and with include_verification an issue with
// no Verification document (409 NO_VERIFICATION_DOCUMENT) or one whose Verification document has
// no version (409 NO_VERSION naming it); or a request on a document whose issue no read holds
// answered rather than as not captured. The controls: the spec's request with a summary that
// trims to text, with include_verification beside a Verification document with a version, and
// with neither, are each answered 201.
test("an approval request is refused as Dispatch's route refuses it, in its order and with its words", async () => {
  const file = {
    ...specArtifact,
    id: "art-file",
    kind: "file",
    primary: false,
    name: "notes.pdf",
    slug: "notes-pdf",
  };
  const plan = {
    ...specArtifact,
    id: "art-plan",
    primary: false,
    name: "plan.md",
    slug: "plan-md",
    role: "plan",
  };
  const notes = {
    ...specArtifact,
    id: "art-notes",
    primary: false,
    name: "notes.md",
    slug: "notes-md",
    versions: [],
  };
  const verification = {
    ...specArtifact,
    id: "art-ver",
    primary: false,
    name: "verification.md",
    slug: "verification-md",
    role: "verification",
  };
  const unversioned = { ...verification, versions: [] };
  const closed = { closed_at: "2025-12-02T00:00:00Z", status: "done" };
  /** The answer to a request of document `id`, sending `body`, over DEMO-21's read listing
   *  `artifacts` with `fields` in place of its own: its status and body. */
  const request = async (
    artifacts: readonly object[],
    id: string,
    body: object = {},
    fields: object = {}
  ) => {
    const reads = [
      capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), ...fields, artifacts }),
      ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
    ];
    const sent = await send(
      replay(reads, { at }),
      "POST",
      `/api/v1/artifacts/${id}/approval-requests`,
      { actor, ...body }
    );
    return [sent.status, sent.body];
  };
  const refused = (status: number, code: string, error: string) => [status, { code, error }];
  const withVerification = { include_verification: true };
  expect([
    await request([specArtifact, file], "art-file", { summary: "  " }),
    await request([specArtifact, file], "art-file"),
    await request([specArtifact, plan], "art-plan", {}, closed),
    await request([specArtifact, plan], "art-plan", withVerification),
    await request([specArtifact, notes], "art-notes", withVerification),
    await request([specArtifact, notes], "art-notes"),
    await request([specArtifact], "art-21", withVerification),
    await request([specArtifact, unversioned], "art-21", withVerification),
  ]).toEqual([
    refused(400, "SUMMARY_INPUT", "summary is blank; say what the human is approving, or omit it"),
    refused(400, "NOT_DOCUMENT", "only documents can be approved"),
    refused(409, "ISSUE_CLOSED", "issue is closed"),
    refused(
      409,
      "PLAN_APPROVED_BY_REVIEW",
      "a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST /api/v1/artifacts/{id}/plan-reviews)"
    ),
    refused(
      409,
      "NOT_SPEC_DOCUMENT",
      "include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone"
    ),
    refused(409, "NO_VERSION", "the document has no settled version to approve yet"),
    refused(
      409,
      "NO_VERIFICATION_DOCUMENT",
      "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
    ),
    refused(409, "NO_VERSION", "verification.md has no settled version to approve yet"),
  ]);
  // A document whose issue no read holds: whether that issue is closed decides the request.
  const orphan = {
    ...specArtifact,
    id: "art-77",
    issue_key: "DEMO-77",
    ref_key: "DEMO-77/spec-md",
  };
  const unread = await send(
    replay([capturedAnswer("/api/v1/artifacts/art-77", orphan), embeddedSchema], { at }),
    "POST",
    "/api/v1/artifacts/art-77/approval-requests",
    { actor }
  );
  expect([unread.status, unread.captured, unread.reason]).toEqual([
    404,
    false,
    "the capture holds no read of DEMO-77, so the stand-in cannot answer its approval request",
  ]);
  const answered = [
    await request([specArtifact], "art-21", { summary: "  Ready.  " }),
    await request([specArtifact, verification], "art-21", withVerification),
    await request([specArtifact], "art-21"),
  ];
  expect(answered.map(([status]) => status)).toEqual([201, 201, 201]);
});

// Catches: an approval request with include_verification whose ask names the spec alone, or no
// document, or whose question is not Dispatch's (docs.ApprovalQuestion: "Approve spec.md (version
// 1) and verification.md (version 1)? <summary>", the summary trimmed); or whose ask carries other
// options than Dispatch's two, or no options, or another urgency than Dispatch's (api/reviews.go
// openApprovalAsk, approvalAskOptions), on its answer or on the issue's read of its open asks; or
// whose Verification document reads as it did, or whose documents read awaiting it without naming
// both, where Dispatch's reads of each document name the open request and both its documents
// (api/reviews.go applyApprovals, scanOpenApprovalRequests); or whose answer names the documents,
// where Dispatch answers the spec's approval as it stood, as the request leaves it
// (approvalAfterRequest). The control: without include_verification the ask names the spec
// alone, with the same two options, the spec reads awaiting it with no documents named, and the
// run serves nothing of the Verification document.
test("an approval request with include_verification names both documents on its ask, in Dispatch's words and with its two options, and each document then reads as awaiting it", async () => {
  const verification = {
    ...specArtifact,
    id: "art-ver",
    primary: false,
    name: "verification.md",
    slug: "verification-md",
    role: "verification",
    ref_key: "DEMO-21/verification-md",
  };
  const reads = [
    capturedAnswer("/api/v1/issues/DEMO-21", {
      ...capturedIssue(),
      artifacts: [specArtifact, verification],
    }),
    ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
  ];
  const route = "/api/v1/artifacts/art-21/approval-requests";
  const spec = { artifact_id: "art-21", name: "spec.md", version: 1, requested_version: 1 };
  const documents = [
    spec,
    { artifact_id: "art-ver", name: "verification.md", version: 1, requested_version: 1 },
  ];
  const Asked = z.looseObject({
    approval: z.unknown(),
    ask: z.looseObject({
      id: z.string(),
      question: z.string(),
      approval: z.unknown(),
      options: z.unknown(),
      urgency: z.unknown(),
    }),
  });
  const options = [
    { label: "Approve", description: "Approve this version of the document." },
    { label: "Request changes", description: "Say what must change before it can be approved." },
  ];
  const Read = z.looseObject({ approval: z.unknown() });
  const writes = replay(reads, { at });
  const sent = await send(writes, "POST", route, {
    summary: " Both ready. ",
    include_verification: true,
    actor,
  });
  const { approval, ask } = Asked.parse(sent.body);
  const requested = {
    state: "awaiting",
    requested_by: actor,
    ask_id: ask.id,
    waiting_on: "human",
    carries_version: null,
  };
  expect([sent.status, ask.question, ask.approval, ask.options, ask.urgency, approval]).toEqual([
    201,
    "Approve spec.md (version 1) and verification.md (version 1)? Both ready.",
    { ...spec, documents },
    options,
    "high",
    { ...requested, latest_version: 1 },
  ]);
  const openAsks = z
    .looseObject({ open_asks: z.array(z.looseObject({ id: z.string(), options: z.unknown() })) })
    .parse(served(writes, "/api/v1/issues/DEMO-21").body).open_asks;
  expect(openAsks.find((each) => each.id === ask.id)?.options).toEqual(options);
  const awaiting = { ...requested, latest_version: 1, documents };
  expect([
    Read.parse(served(writes, "/api/v1/artifacts/art-21").body).approval,
    Read.parse(served(writes, "/api/v1/artifacts/art-ver").body).approval,
    z
      .looseObject({ artifacts: z.array(Read) })
      .parse(served(writes, "/api/v1/issues/DEMO-21").body)
      .artifacts.map((each) => each.approval),
  ]).toEqual([awaiting, awaiting, [awaiting, awaiting]]);
  const alone = replay(reads, { at });
  const single = await send(alone, "POST", route, { actor });
  const singleAsk = Asked.parse(single.body).ask;
  expect([single.status, singleAsk.question, singleAsk.approval, singleAsk.options]).toEqual([
    201,
    "Approve spec.md (version 1)?",
    { ...spec, documents: [spec] },
    options,
  ]);
  expect([
    Read.parse(served(alone, "/api/v1/artifacts/art-21").body).approval,
    alone.memory.read("/api/v1/artifacts/art-ver", new URLSearchParams()),
  ]).toEqual([
    {
      state: "awaiting",
      requested_by: actor,
      ask_id: singleAsk.id,
      waiting_on: "human",
      latest_version: 1,
      carries_version: null,
    },
    undefined,
  ]);
});

// Catches: an edit, an upload or a suggestion on a closed issue answered, where Dispatch's handler
// refuses each 409 ISSUE_CLOSED (the edit under the owner's lock before it applies,
// requireOpenOwnerStatus; the upload before its body is read, ahead of the keyed layer, so with no
// Idempotency-Key, refuseUploadToAClosedIssue; the suggestion under the owner's lock,
// lockCommentOwner), or the upload's refusal naming the request's key; or any other comment on a
// closed issue refused, which Dispatch takes. The controls: on the open issue the edit is answered
// 200 and the upload 201, naming the key; a suggestion, which the stand-in neither stores nor
// applies, is kept unanswered (403); and a comment with no suggestion whose body is blank is
// refused 400 INVALID_COMMENT in Dispatch's words.
test("a closed issue refuses an edit, an upload and a suggestion as Dispatch's handlers do, and takes any other comment", async () => {
  const closed = [
    capturedAnswer("/api/v1/issues/DEMO-21", {
      ...capturedIssue(),
      closed_at: "2025-12-02T00:00:00Z",
      status: "done",
    }),
    ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
  ];
  const edits = "/api/v1/artifacts/art-21/edits";
  const comments = "/api/v1/issues/DEMO-21/comments";
  const edit = { ops: [{ op: "insert", after: "end", markdown: "Added." }], actor };
  const upload = { name: "plan.md", content: "# Plan\n", actor };
  const suggestion = {
    suggestion: { replace_with: "The only rule." },
    anchor: { artifact: "spec-md", quote: "first rule" },
    actor,
  };
  const issueClosed = { code: "ISSUE_CLOSED", error: "issue is closed" };
  const writes = replay(closed, { at });
  const refused = [
    await send(writes, "POST", edits, edit),
    await send(writes, "POST", uploadRoute, upload),
    await send(writes, "POST", comments, suggestion),
  ];
  expect(refused.map(({ status, body, key }) => [status, body, key])).toEqual([
    [409, issueClosed, refused[0]?.sentKey],
    [409, issueClosed, null],
    [409, issueClosed, refused[2]?.sentKey],
  ]);
  const commented = await send(writes, "POST", comments, { body: "Noted.", actor });
  expect(commented.status).toBe(201);
  const open = replay(capture, { at });
  const answered = [
    await send(open, "POST", edits, edit),
    await send(open, "POST", uploadRoute, upload),
    await send(open, "POST", comments, suggestion),
    await send(open, "POST", comments, { body: "  ", actor }),
  ];
  expect(
    answered.map(({ status, answered, key, sentKey }) => [status, answered, key === sentKey])
  ).toEqual([
    [200, true, true],
    [201, true, true],
    [403, false, true],
    [400, true, true],
  ]);
  expect(answered[3]?.body).toEqual({ code: "INVALID_COMMENT", error: "comment body is required" });
});

/** A capture of DEMO-21 that lists its spec and holds no read of the spec's text. */
const textless: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), artifacts: [specArtifact] }),
  capturedAnswer("/api/v1/issues/DEMO-21/comments", []),
  capturedAnswer("/api/v1/issues/DEMO-21/artifacts", [specArtifact]),
  embeddedSchema,
];
/** An upload over DEMO-21's spec that names the token of the version it replaces. */
const forcedSpec = {
  name: "spec.md",
  content: "# Spec of DEMO-21\n\nThe only rule.\n",
  precondition: { document: specToken },
  actor,
};

// Catches: a write on a document no captured read holds, or on the text or the token of a captured
// document the capture holds no read of, answered as a refusal of the stand-in's (403
// REBUILD_WRITE_RECORDED) rather than as a read the capture holds no answer of (404
// REBUILD_NOT_CAPTURED, naming what no captured read holds), or without its Idempotency-Key named
// back; or such a write stored: a version written, an approval asked. And a write the stand-in
// does not answer for another reason (a route outside the set, a table edit, an anchor by browser
// mark, an edit of a captured text the case's parser refuses) answered as not captured, where it
// stays 403 REBUILD_WRITE_RECORDED. The controls: the same edit, upload and approval request on a
// document whose text and token the capture holds are answered as Dispatch answers them.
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
  // Nothing of them is stored or left behind: no document art-99, and neither the spec nor DEMO-21
  // held in the run's memory, so their reads are the capture's; and the next filing takes the
  // case's first key.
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

  // The controls: the same writes on the spec whose text and token the capture holds.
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

  // A write the stand-in does not answer for another reason stays 403 REBUILD_WRITE_RECORDED.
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

// Catches: a write the stand-in answers as not captured, or refuses, that leaves behind what it took
// into memory on its way though it stored nothing: a captured document it stored before a refusal
// that came after its lookup of the document (each write stores the document it wrote only at its
// storing step, after every refusal it makes, `#store`), or a state of its issue, so a later read
// of the document or of the issue is served from the run's memory, in other bytes than the
// capture's, or answered where the capture holds no answer. Dispatch stores nothing of a write it
// refuses or holds no object of, so no later read differs for it. The comparison: the same reads
// of a stand-in that got none of the writes, byte for byte.
test("a write refused or answered as not captured leaves each later read as a stand-in that never got it answers it", async () => {
  /** The status each of `writes` got from a stand-in of `reads`, each a POST of a JSON body, and
   *  then what that stand-in answered each read of `paths`: its status, content type and body. */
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
  // An edit of the spec whose text the capture lacks, and an upload over it naming a token the
  // capture lacks: each answered as not captured.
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
  // An edit Dispatch's own code refuses and a table edit, each after the stand-in took the
  // captured spec in, and an upload refused after it made DEMO-21's state. A read of the blocks of
  // a captured text is left out: the parser gives a block the capture names no id of a new id in
  // each stand-in.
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

// Catches: a write whose object no captured read holds kept on its line of dispatch-writes.jsonl
// as a write the stand-in refused (`answered: false`, which the scorer counts among refusedWrites)
// or as an answered one, or with no reason; or answered over HTTP with another status or code than
// a read the capture holds no answer of. The control: a write the stand-in does not answer for
// another reason keeps its line with `answered: false`, status 403.
test("the stand-in keeps a write whose object no captured read holds on its line of dispatch-writes.jsonl as not captured", async () => {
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
  const answers = [];
  try {
    const read = await fetch(new URL("/api/v1/issues/DEMO-99", server.url));
    answers.push([read.status, await read.json(), read.headers.get(IDEMPOTENCY_KEY_HEADER)]);
    for (const route of ["/api/v1/issues/DEMO-99/comments", "/api/v1/issues/DEMO-21/asks"]) {
      const answer = await fetch(new URL(route, server.url), {
        method: "POST",
        headers: { "content-type": "application/json", [IDEMPOTENCY_KEY_HEADER]: `key-${route}` },
        body: JSON.stringify({ body: "Here.", actor }),
      });
      answers.push([
        answer.status,
        await answer.json(),
        answer.headers.get(IDEMPOTENCY_KEY_HEADER),
      ]);
    }
  } finally {
    await server.stop(true);
  }
  expect(answers).toEqual([
    [404, notCaptured("for this route"), null],
    [404, notCaptured("holds issue DEMO-99"), "key-/api/v1/issues/DEMO-99/comments"],
    [
      403,
      { error: "dispatch write recorded locally; not sent", code: "REBUILD_WRITE_RECORDED" },
      "key-/api/v1/issues/DEMO-21/asks",
    ],
  ]);
  const lines = readFileSync(join(directory, "dispatch-writes.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => AnsweredWriteLine.parse(JSON.parse(line)));
  expect(lines.map(({ at: _at, body: _body, ...line }) => line)).toEqual([
    {
      method: "POST",
      path: "/api/v1/issues/DEMO-99/comments",
      captured: false,
      status: 404,
      reason: "the capture holds no read of DEMO-99, so the stand-in cannot answer its comment",
    },
    {
      method: "POST",
      path: "/api/v1/issues/DEMO-21/asks",
      answered: false,
      status: 403,
      reason: "POST /api/v1/issues/DEMO-21/asks is not a write the stand-in answers",
    },
  ]);
});

// Catches: a write over a captured document that stores nothing of it, so each later read of the
// document or of its issue is answered from the capture as though the write never came: an
// edit's text and its version, an upload's version, or an approval request's approval left out.
// Each row is a stand-in that got that one write: before it the run's writes serve none of these
// reads, the capture does; after it each serves what the write stored.
test("a write that stores a captured document is followed by reads that answer what it stored", async () => {
  const reads = [
    "/api/v1/artifacts/art-21",
    "/api/v1/artifacts/art-21/text",
    "/api/v1/issues/DEMO-21",
    "/api/v1/issues/DEMO-21/artifacts/spec-md",
  ];
  const rows = [
    {
      write: [specEdits, { ops: [reword], actor }],
      status: 200,
      markdown: "# Spec of DEMO-21\n\nThe only rule.\n",
      versions: [1, 2],
      approval: { state: "draft", latest_version: 2 },
    },
    {
      write: [
        uploadRoute,
        { name: "spec.md", content: "# Spec of DEMO-21\n\nThe last rule.\n", actor },
      ],
      status: 201,
      markdown: "# Spec of DEMO-21\n\nThe last rule.\n",
      versions: [1, 2],
      approval: { state: "draft", latest_version: 2 },
    },
    {
      write: ["/api/v1/artifacts/art-21/approval-requests", { summary: "First version.", actor }],
      status: 201,
      markdown: "# Spec of DEMO-21\n\nThe first rule.\n",
      versions: [1],
      approval: { state: "awaiting", latest_version: 1, waiting_on: "human" },
    },
  ] as const;
  const Stored = z.looseObject({
    versions: z.array(z.looseObject({ number: z.number() })),
    approval: z.looseObject({}),
  });
  const Listing = z.looseObject({ artifacts: z.array(z.unknown()) });
  for (const {
    write: [path, body],
    status,
    markdown,
    versions,
    approval,
  } of rows) {
    const writes = replay(capture, { at });
    expect(reads.map((read) => writes.memory.read(read, new URLSearchParams()))).toEqual(
      reads.map(() => undefined)
    );
    const sent = await send(writes, "POST", path, body);
    expect([path, sent.status]).toEqual([path, status]);
    const stored = [
      Stored.parse(served(writes, "/api/v1/artifacts/art-21").body),
      Stored.parse(Listing.parse(served(writes, "/api/v1/issues/DEMO-21").body).artifacts[0]),
      Stored.parse(served(writes, "/api/v1/issues/DEMO-21/artifacts/spec-md").body),
    ];
    expect({
      path,
      text: served(writes, "/api/v1/artifacts/art-21/text").body,
      versions: stored.map((each) => each.versions.map(({ number }) => number)),
      approvals: stored.map((each) => each.approval),
    }).toMatchObject({
      path,
      text: { markdown, version: versions.at(-1) },
      versions: [versions, versions, versions],
      approvals: [approval, approval, approval],
    });
  }
});

// Catches: a captured document's versions read from the run's memory, once a write over it stored
// it, with `named: false` and no `size`, `mime` or `sha256` where the capture gave them, including
// a document with hundreds of captured versions; and a version
// the run writes listed with `named: false` and no `size`, where Dispatch names a version it
// stores a summary with (a non-empty one, trimmed for an edit) and gives each version the bytes
// it stores as its `size` (docs/mutation.go versionInsert, api/artifacts.go queueFileVersion and
// applyEdits), and a read of one document version the sha256 of its markdown
// (serveArtifactVersion). A text holding `é` tells bytes from characters.
test("a document's versions keep each field the capture gives them, and a version the run writes gets named and size as Dispatch gives them", async () => {
  const firstVersion = {
    ...specArtifact.versions[0],
    named: true,
    summary: "First.",
    size: 35,
    sha256: "c".repeat(64),
  };
  const spec = { ...specArtifact, versions: [firstVersion] };
  const fileVersion = {
    authors: [actor],
    created_at: "2025-12-01T00:00:00Z",
    named: false,
    number: 1,
    summary: null,
    mime: "application/pdf",
    sha256: "d".repeat(64),
    size: 9,
    token: `sha256:${"d".repeat(64)}`,
  };
  const file = {
    ...specArtifact,
    id: "art-22",
    kind: "file",
    name: "notes.pdf",
    primary: false,
    ref_key: "DEMO-21/notes-pdf",
    slug: "notes-pdf",
    versions: [fileVersion],
  };
  const writes = replay(
    [
      capturedAnswer("/api/v1/issues/DEMO-21", { ...capturedIssue(), artifacts: [spec, file] }),
      capturedAnswer("/api/v1/issues/DEMO-21/comments", []),
      capturedAnswer("/api/v1/issues/DEMO-21/artifacts", [spec, file]),
      capturedAnswer(
        "/api/v1/artifacts/art-21/text",
        liveText("# Spec of DEMO-21\n\nThe first rule.\n")
      ),
      embeddedSchema,
    ],
    { at }
  );
  const edited = await send(writes, "POST", specEdits, {
    ops: [{ op: "replace", find: "first rule", with: "only rule, in a café" }],
    summary: "  Reworded.  ",
    actor,
  });
  const replaced = await send(writes, "POST", uploadRoute, {
    name: "spec.md",
    content: "# Spec of DEMO-21\n\nThe last rule, in a café.\n",
    summary: "",
    actor,
  });
  const pdf = encoder.encode("%PDF-1.4\n% the second\n");
  const form = new FormData();
  form.set("name", "notes.pdf");
  form.set("summary", "Second.");
  form.set("actor", JSON.stringify(actor));
  form.set("file", new Blob([pdf], { type: "application/pdf" }), "notes.pdf");
  const filed = await send(writes, "POST", uploadRoute, form);
  expect([edited.status, replaced.status, filed.status]).toEqual([200, 201, 201]);

  const sha256 = (bytes: string | Uint8Array) => createHash("sha256").update(bytes).digest("hex");
  /** Version `number` of the spec as its own read gives it, and the bytes of its markdown. */
  const specVersion = (number: number) => {
    const read = z
      .looseObject({ markdown: z.string() })
      .parse(served(writes, `/api/v1/artifacts/art-21/versions/${number}`).body);
    return { read, size: encoder.encode(read.markdown).byteLength };
  };
  const second = specVersion(2);
  const third = specVersion(3);
  expect([
    second.size - second.read.markdown.length,
    third.size - third.read.markdown.length,
  ]).toEqual([1, 1]);
  const secondListed = { named: true, number: 2, summary: "Reworded.", size: second.size };
  const thirdListed = { named: false, number: 3, summary: null, size: third.size };
  const fileListed = {
    named: true,
    number: 2,
    summary: "Second.",
    mime: "application/pdf",
    sha256: sha256(pdf),
    size: pdf.byteLength,
    token: `sha256:${sha256(pdf)}`,
  };
  const Versions = z.looseObject({ id: z.string(), versions: z.array(z.looseObject({})) });
  const listings = [
    served(writes, "/api/v1/artifacts/art-21").body,
    served(writes, "/api/v1/artifacts/art-22").body,
    ...z
      .looseObject({ artifacts: z.array(z.unknown()) })
      .parse(served(writes, "/api/v1/issues/DEMO-21").body).artifacts,
  ].map((listing) => Versions.parse(listing));
  expect(listings.map(({ id, versions }) => [id, versions])).toMatchObject([
    ["art-21", [firstVersion, secondListed, thirdListed]],
    ["art-22", [fileVersion, fileListed]],
    ["art-21", [firstVersion, secondListed, thirdListed]],
    ["art-22", [fileVersion, fileListed]],
  ]);
  // A captured version is listed whole, as the capture gives it; a document's version the run
  // writes carries no sha256 in a list, as Dispatch's never does.
  for (const { versions } of listings) {
    expect(versions[0]).toEqual(versions[0]?.mime === undefined ? firstVersion : fileVersion);
  }
  expect(
    listings.flatMap(({ id, versions }) =>
      id === "art-21" ? versions.slice(1).map((version) => "sha256" in version) : []
    )
  ).toEqual([false, false, false, false]);
  expect([
    z.looseObject({ version: z.unknown() }).parse(edited.body).version,
    z.looseObject({ version: z.unknown() }).parse(replaced.body).version,
    z.looseObject({ version: z.unknown() }).parse(filed.body).version,
    second.read,
  ]).toMatchObject([
    secondListed,
    thirdListed,
    fileListed,
    { ...secondListed, sha256: sha256(second.read.markdown) },
  ]);
});

// Catches: a version of a document the run writes served with a `token`, which Dispatch never gives
// a document's version (model.Version; model.StateFileTokens states one for a file's or an image's
// version alone): in the upload's and the edit's answers, in the document's and the issue's lists
// of its versions, and in the read of one version. A document's token is its live text's, which its
// text read and the edit's answer give, and a file's version keeps the token Dispatch states for it
// (model.FileVersionToken, `sha256:` and the sha256 of its bytes).
test("a version the run writes of a document carries no token, and one of a file carries its own", async () => {
  const writes = replay(capture, { at });
  const plan = await uploaded(writes, "# Plan\n\nOne task.\n");
  const edited = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "replace", find: "One task.", with: "Two tasks." }],
    actor,
  });
  const pdf = encoder.encode("%PDF-1.4\n% the notes\n");
  const form = new FormData();
  form.set("name", "notes.pdf");
  form.set("actor", JSON.stringify(actor));
  form.set("file", new Blob([pdf], { type: "application/pdf" }), "notes.pdf");
  const filed = await send(writes, "POST", uploadRoute, form);
  expect([plan.status, edited.status, filed.status]).toEqual([201, 200, 201]);
  const Listed = z.looseObject({ id: z.string(), versions: z.array(z.looseObject({})) });
  const listedOf = (id: string) => Listed.parse(served(writes, `/api/v1/artifacts/${id}`).body);
  const inIssue = z
    .looseObject({ artifacts: z.array(Listed) })
    .parse(served(writes, "/api/v1/issues/DEMO-21").body)
    .artifacts.find((artifact) => artifact.id === plan.id);
  const documentVersions = [
    Uploaded.parse(plan.body).version,
    Edited.parse(edited.body).version,
    ...listedOf(plan.id).versions,
    ...(inIssue?.versions ?? []),
    z.looseObject({}).parse(served(writes, `/api/v1/artifacts/${plan.id}/versions/2`).body),
  ];
  const fileId = Uploaded.parse(filed.body).artifact.id;
  const fileToken = `sha256:${createHash("sha256").update(pdf).digest("hex")}`;
  expect({
    document: documentVersions.map((version) => "token" in version),
    file: [Uploaded.parse(filed.body).version, ...listedOf(fileId).versions].map(
      (version) => version.token
    ),
    documentToken: Edited.parse(edited.body).token,
  }).toEqual({
    document: [false, false, false, false, false, false, false],
    file: [fileToken, fileToken],
    documentToken: z
      .looseObject({ token: z.string() })
      .parse(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).token,
  });
});

// Catches: the approval ask the stand-in stores for an issue's document served with the
// document's id as its artifact_id, where Dispatch stores it on its issue alone (api/reviews.go
// requestApproval: ownerForArtifact gives an issue's document its issue as owner, and the ask's row
// takes the owner's artifact_id, null): in the request's answer, in the issue read's open asks and
// in a filed issue's asks list; or a later request, after a new version, answered with a second
// ask where Dispatch moves the open one, which the stand-in finds as the ask the document's
// approval names, not by an artifact_id.
test("an approval request's ask is its issue's, with no artifact_id, and a later request moves the same ask", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const approve = (id: string, summary: string) =>
    send(writes, "POST", `/api/v1/artifacts/${id}/approval-requests`, { summary, actor });
  const Asked = z.looseObject({
    ask: z.looseObject({ id: z.string(), artifact_id: z.unknown(), question: z.string() }),
  });
  const first = await approve("art-21", "First version.");
  const edited = await send(writes, "POST", specEdits, { ops: [reword], actor });
  const second = await approve("art-21", "Second version.");
  const child = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "A child",
    actor,
  });
  const childSpec = z
    .looseObject({ primary_artifact_id: z.string() })
    .parse(child.body).primary_artifact_id;
  const third = await approve(childSpec, "First version.");
  expect([first, edited, second, child, third].map(({ status }) => status)).toEqual([
    201, 200, 201, 201, 201,
  ]);
  const [asked, moved, childAsked] = [first, second, third].map(
    ({ body }) => Asked.parse(body).ask
  );
  const AskRows = z.array(z.looseObject({ id: z.string(), artifact_id: z.unknown() }));
  const rows = (asks: z.infer<typeof AskRows>) =>
    asks.map(({ id, artifact_id }) => [id, artifact_id]);
  expect({
    answers: [asked, moved, childAsked].map(({ id, artifact_id }) => [id, artifact_id]),
    moved: moved?.question,
    openAsks: rows(
      z.looseObject({ open_asks: AskRows }).parse(served(writes, "/api/v1/issues/DEMO-21").body)
        .open_asks
    ),
    childAsks: rows(AskRows.parse(served(writes, "/api/v1/issues/DEMO-30/asks").body)),
  }).toEqual({
    answers: [
      [asked?.id, null],
      [asked?.id, null],
      [childAsked?.id, null],
    ],
    moved: "Approve spec.md (version 2)? Second version.",
    openAsks: [[asked?.id, null]],
    childAsks: [[childAsked?.id, null]],
  });
});

// Catches: a renewal of the run's open approval request that brings a new summary or another
// document while the request waits on the human answered, reworded and handed back or standing as
// it was, where Dispatch refuses it 409 APPROVAL_WAITS_ON_HUMAN (api/reviews.go renewApprovalAsk),
// its words quoting the question the request asks as Go's %q writes it (a `"` after a
// backslash); or the refusal storing anything: the request's question changed on the issue's read
// of its open asks, or the Verification document taken into the run's writes. The controls: the
// same summary, trimmed, and no summary, which keeps the open one's (docs.ApprovalAskSummary),
// stand as they are (200); and after an edit writes a new version, which leaves the request
// waiting on the agent, the new summary is answered 201 and rewords it.
test("a renewal that changes an approval request waiting on the human is refused 409 APPROVAL_WAITS_ON_HUMAN in Dispatch's words, storing nothing", async () => {
  const verification = {
    ...specArtifact,
    id: "art-ver",
    primary: false,
    name: "verification.md",
    slug: "verification-md",
    role: "verification",
    ref_key: "DEMO-21/verification-md",
  };
  const reads = [
    capturedAnswer("/api/v1/issues/DEMO-21", {
      ...capturedIssue(),
      artifacts: [specArtifact, verification],
    }),
    ...capture.filter((read) => read.path !== "/api/v1/issues/DEMO-21"),
  ];
  const writes = replay(reads, { at });
  const request = (body: object) =>
    send(writes, "POST", "/api/v1/artifacts/art-21/approval-requests", { ...body, actor });
  const Asked = z.looseObject({ ask: z.looseObject({ id: z.string(), question: z.string() }) });
  const questions = () =>
    z
      .looseObject({ open_asks: z.array(z.looseObject({ question: z.string() })) })
      .parse(served(writes, "/api/v1/issues/DEMO-21").body)
      .open_asks.map(({ question }) => question);
  const opened = await request({ summary: 'Say "yes".' });
  const refused = [
    await request({ summary: "Say no." }),
    await request({ summary: 'Say "yes".', include_verification: true }),
  ];
  const waits = {
    code: "APPROVAL_WAITS_ON_HUMAN",
    error:
      'the approval request already waits on the human, asking "Approve spec.md (version 1)? Say \\"yes\\".", and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request\'s thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary',
  };
  expect([
    opened.status,
    ...refused.map(({ status, body }) => [status, body]),
    questions(),
    writes.memory.read("/api/v1/artifacts/art-ver", new URLSearchParams()),
  ]).toEqual([
    201,
    [409, waits],
    [409, waits],
    ['Approve spec.md (version 1)? Say "yes".'],
    undefined,
  ]);
  const stood = [await request({ summary: ' Say "yes". ' }), await request({})];
  const edited = await send(writes, "POST", specEdits, { ops: [reword], actor });
  const handedBack = await request({ summary: "Say no." });
  expect([
    ...stood.map(({ status }) => status),
    edited.status,
    handedBack.status,
    Asked.parse(handedBack.body).ask.id,
    questions(),
  ]).toEqual([
    200,
    200,
    200,
    201,
    Asked.parse(opened.body).ask.id,
    ["Approve spec.md (version 2)? Say no."],
  ]);
});

// Catches: a reply under an ask, a reply to a comment, an edit or an approval request whose object
// a captured read holds answered as not captured (404 REBUILD_NOT_CAPTURED), storing nothing where
// Dispatch stores it, because the stand-in looked for the object at one path alone: an answered
// ask, which no issue read's open asks list, that the capture holds only in its own read (`dispatch
// read dispatch://KEY/ask/<id>`, `GET /api/v1/asks/{id}`) or in a read of the issue's asks with a
// query (`?state=answered`, which `listIssueAsks` sends, or a page of threads); a reply that a
// comment's read lists among its replies; a document only its own read holds, by its id or by its
// issue and slug (`getArtifact`, `getIssueArtifact`). The controls: the same object of another
// issue, or a project's document, stays not captured.
test("a write whose object a captured read holds under any route the CLI reads it by is answered and stored", async () => {
  const id = (n: number) => `0190a1b2-c3d4-4e5f-8a6b-7c8d9e0f1a${String(n).padStart(2, "0")}`;
  const askOf = (n: number, issue = "DEMO-21") => ({
    id: id(n),
    issue_key: issue,
    artifact_id: null,
    state: "answered",
    question: "Which rule?",
  });
  const commentOf = (n: number, issue = "DEMO-21", replyTo: string | null = null) => ({
    id: id(n),
    issue_key: issue,
    reply_to: replyTo,
    body: "On the rule.",
  });
  const notes = {
    ...specArtifact,
    id: "art-31",
    name: "notes.md",
    primary: false,
    ref_key: "DEMO-21/notes-md",
    slug: "notes-md",
  };
  const terms = {
    ...notes,
    id: "art-32",
    name: "terms.md",
    ref_key: "DEMO-21/terms-md",
    slug: "terms-md",
  };
  const comments = "/api/v1/issues/DEMO-21/comments";
  const rows: {
    route: string;
    reads: CapturedRead[];
    write: readonly [string, unknown];
    status: number;
  }[] = [
    {
      route: "GET /api/v1/asks/{id}",
      reads: [capturedAnswer(`/api/v1/asks/${id(1)}`, { ask: askOf(1), replies: [] })],
      write: [comments, { body: "Yes.", ask_id: id(1), actor }],
      status: 201,
    },
    {
      route: "GET /api/v1/asks/{id}, an ask of another issue",
      reads: [capturedAnswer(`/api/v1/asks/${id(2)}`, { ask: askOf(2, "DEMO-22"), replies: [] })],
      write: [comments, { body: "Yes.", ask_id: id(2), actor }],
      status: 404,
    },
    {
      route: "GET /api/v1/issues/{key}/asks?state=answered",
      reads: [capturedAnswer("/api/v1/issues/DEMO-21/asks?state=answered", [askOf(3)])],
      write: [comments, { body: "Yes.", ask_id: id(3), actor }],
      status: 201,
    },
    {
      route: "GET /api/v1/issues/{key}/asks?order=activity",
      reads: [
        capturedAnswer("/api/v1/issues/DEMO-21/asks?order=activity", {
          threads: [{ ...askOf(4), last_activity_at: at }],
          before: null,
          remaining: 0,
        }),
      ],
      write: [comments, { body: "Yes.", ask_id: id(4), actor }],
      status: 201,
    },
    {
      route: "GET /api/v1/comments/{id}, a reply it lists",
      reads: [
        capturedAnswer(`/api/v1/comments/${id(5)}`, {
          comment: commentOf(5),
          replies: [commentOf(6, "DEMO-21", id(5))],
        }),
      ],
      write: [comments, { body: "Yes.", reply_to: id(6), actor }],
      status: 201,
    },
    {
      route: "GET /api/v1/comments/{id}, a reply of another issue it lists",
      reads: [
        capturedAnswer(`/api/v1/comments/${id(7)}`, {
          comment: commentOf(7, "DEMO-22"),
          replies: [commentOf(8, "DEMO-22", id(7))],
        }),
      ],
      write: [comments, { body: "Yes.", reply_to: id(8), actor }],
      status: 404,
    },
    {
      route: "GET /api/v1/artifacts/{id}",
      reads: [
        capturedAnswer("/api/v1/artifacts/art-31", notes),
        capturedAnswer("/api/v1/artifacts/art-31/text", liveText("# Notes\n\nThe first rule.\n")),
      ],
      write: ["/api/v1/artifacts/art-31/edits", { ops: [reword], actor }],
      status: 200,
    },
    {
      route: "GET /api/v1/issues/{key}/artifacts/{slug}",
      reads: [capturedAnswer("/api/v1/issues/DEMO-21/artifacts/terms-md", terms)],
      write: ["/api/v1/artifacts/art-32/approval-requests", { summary: "First version.", actor }],
      status: 201,
    },
    {
      route: "GET /api/v1/artifacts/{id}, a project's document",
      reads: [
        capturedAnswer("/api/v1/artifacts/art-33", { ...notes, id: "art-33", issue_key: null }),
      ],
      write: ["/api/v1/artifacts/art-33/approval-requests", { summary: "First version.", actor }],
      status: 404,
    },
  ];
  const answers = [];
  for (const { route, reads, write } of rows) {
    const writes = replay([...capture, ...reads], { at });
    const [path, body] = write;
    const sent = await send(writes, "POST", path, body);
    // What the write stored, as later reads give it: the issue's comments, or the document; nothing
    // where the run's writes serve no such read.
    const later = writes.memory.read(
      path === comments ? comments : path.replace(/\/[^/]+$/, ""),
      new URLSearchParams()
    );
    const stored =
      later === undefined
        ? undefined
        : path === comments
          ? z.array(z.unknown()).parse(JSON.parse(String(later.body))).length
          : later.status;
    answers.push([route, sent.status, sent.captured, stored]);
  }
  expect(answers).toEqual(
    rows.map(({ route, status, write: [path] }) => [
      route,
      status,
      status !== 404,
      status === 404 ? undefined : path === comments ? 1 : 200,
    ])
  );
});

// Catches: a request path holding a `%` that two hex digits do not follow, which curl sends as
// given, made a fault of the stand-in's (decodeURIComponent's URIError), so the run stopped as a rig
// error and the batch ran it again, where Dispatch's net/http server refuses such a path 400 in
// plain text before its router sees the request; a path whose escapes name bytes that are no
// UTF-8, which net/http reads, made a fault too; or either answered otherwise, or kept on another
// line. The rows run on a stand-in whose writes are answered and on one whose are not; the control,
// the issue's read written well, answers the issue.
test("a request path net/http cannot unescape is answered 400 as net/http answers it, and one whose escapes are no UTF-8 as Dispatch reads it", async () => {
  const requests = [
    ["GET", "/api/v1/issues/DEMO-21%zz"],
    ["GET", "/api/v1/artifacts/art-21/blocks%5"],
    ["HEAD", "/api/v1/issues/%"],
    ["GET", "/api/v1/issues/%ff"],
    ["GET", "/api/v1/issues/DEMO-21"],
    ["POST", "/api/v1/issues/DEMO-21/comments%zz"],
    ["POST", "/api/v1/issues/%E2%82/comments"],
  ] as const;
  const outcomes = [];
  for (const answered of [true, false]) {
    const directory = fresh();
    const server = await dispatchReplayStandIn(directory, {
      issueReadCounts: true,
      reads: capture,
      withheld: [],
      at,
      session: "ses-owner",
      ...(answered ? { writes: replay(capture, { at }) } : {}),
      onFault: unexpectedFault,
    });
    const answers = [];
    try {
      for (const [method, path] of requests) {
        const answer = await fetch(new URL(path, server.url), {
          method,
          ...(method === "POST"
            ? {
                headers: {
                  "content-type": "application/json",
                  [IDEMPOTENCY_KEY_HEADER]: "key-escape",
                },
                body: JSON.stringify({ body: "Here.", actor }),
              }
            : {}),
        });
        const text = await answer.text();
        answers.push([
          method,
          path,
          answer.status,
          answer.headers.get("content-type"),
          answer.status === 400
            ? text
            : z.looseObject({ code: z.string().optional() }).parse(JSON.parse(text || "{}")).code,
          answer.headers.get(IDEMPOTENCY_KEY_HEADER),
        ]);
      }
    } finally {
      await server.stop(true);
    }
    const lines = (file: string) =>
      readFileSync(join(directory, file), "utf8")
        .trim()
        .split("\n")
        .map((line) => z.record(z.string(), z.unknown()).parse(JSON.parse(line)));
    outcomes.push({
      answered,
      answers,
      reads: lines("dispatch-reads.jsonl").map((line) => [
        line.method,
        line.path,
        line.status,
        line.captured,
      ]),
      writes: lines("dispatch-writes.jsonl").map((line) => [
        line.path,
        line.status,
        line.answered,
        line.captured,
      ]),
    });
  }
  const badRequest = (method: string, path: string) => [
    method,
    path,
    400,
    "text/plain; charset=utf-8",
    method === "HEAD" ? "" : "400 Bad Request",
    null,
  ];
  // The captured read's type as the capture holds it, and the type of an answer the stand-in makes.
  const json = "application/json";
  const made = "application/json;charset=utf-8";
  const notFound = (path: string) => ["GET", path, 404, made, "REBUILD_NOT_CAPTURED", null];
  const readLines = [
    ["GET", "/api/v1/issues/DEMO-21%zz", 400, true],
    ["GET", "/api/v1/artifacts/art-21/blocks%5", 400, true],
    ["HEAD", "/api/v1/issues/%", 400, true],
    ["GET", "/api/v1/issues/%ff", 404, false],
    ["GET", "/api/v1/issues/DEMO-21", 200, true],
  ];
  const recorded = (path: string) => ["POST", path, 403, made, "REBUILD_WRITE_RECORDED", null];
  expect(outcomes).toEqual([
    {
      answered: true,
      answers: [
        badRequest("GET", "/api/v1/issues/DEMO-21%zz"),
        badRequest("GET", "/api/v1/artifacts/art-21/blocks%5"),
        badRequest("HEAD", "/api/v1/issues/%"),
        notFound("/api/v1/issues/%ff"),
        ["GET", "/api/v1/issues/DEMO-21", 200, json, undefined, null],
        badRequest("POST", "/api/v1/issues/DEMO-21/comments%zz"),
        ["POST", "/api/v1/issues/%E2%82/comments", 404, made, "REBUILD_NOT_CAPTURED", "key-escape"],
      ],
      reads: readLines,
      writes: [
        ["/api/v1/issues/DEMO-21/comments%zz", 400, true, undefined],
        ["/api/v1/issues/%E2%82/comments", 404, undefined, false],
      ],
    },
    {
      answered: false,
      answers: [
        badRequest("GET", "/api/v1/issues/DEMO-21%zz"),
        badRequest("GET", "/api/v1/artifacts/art-21/blocks%5"),
        badRequest("HEAD", "/api/v1/issues/%"),
        notFound("/api/v1/issues/%ff"),
        ["GET", "/api/v1/issues/DEMO-21", 200, json, undefined, null],
        recorded("/api/v1/issues/DEMO-21/comments%zz"),
        recorded("/api/v1/issues/%E2%82/comments"),
      ],
      reads: readLines,
      writes: [
        ["/api/v1/issues/DEMO-21/comments%zz", undefined, undefined, undefined],
        ["/api/v1/issues/%E2%82/comments", undefined, undefined, undefined],
      ],
    },
  ]);
});

// Catches: a request whose line and whose fault's line go in two logs, as a round trip of a case
// that builds no parser did, whose body the route's schema cannot read: the stand-in kept it as a
// write in dispatch-writes.jsonl, while a fault of its own on the same request went in
// dispatch-reads.jsonl, decided by a second test of the request. The rows, on such a stand-in: the
// round trip, kept as a write and answered 403; and the same round trip once dispatch-writes.jsonl
// can keep no line (a directory stands at its path), so the stand-in faults on keeping it, whose
// fault goes to that same file, named as the file that could not keep its line, and
// dispatch-reads.jsonl holds no line.
test("a case that builds no parser keeps a round trip it cannot read and a fault on one in the same log", async () => {
  const directory = fresh();
  const faults: StandInFault[] = [];
  const faulted = Promise.withResolvers<void>();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads: capture,
    withheld: [],
    at,
    session: "ses-owner",
    onFault: (fault) => {
      faults.push(fault);
      faulted.resolve();
    },
  });
  const writesLog = join(directory, "dispatch-writes.jsonl");
  const unread = JSON.stringify({ markdown: 5 });
  let kept: string[];
  try {
    const answer = await fetch(new URL(inlineRoundTrip, server.url), {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: unread,
    });
    expect([answer.status, await answer.json()]).toEqual([
      403,
      { error: "dispatch write recorded locally; not sent", code: "REBUILD_WRITE_RECORDED" },
    ]);
    kept = readFileSync(writesLog, "utf8").trim().split("\n");
    rmSync(writesLog);
    mkdirSync(writesLog);
    // The stand-in answers a request it faulted on nothing, so the row abandons it once the fault
    // is in.
    const abandoned = new AbortController();
    const pending = fetch(new URL(inlineRoundTrip, server.url), {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: unread,
      signal: abandoned.signal,
    }).catch(() => undefined);
    await faulted.promise;
    abandoned.abort();
    await pending;
  } finally {
    await server.stop(true);
  }
  expect(
    kept.map((line) => {
      const { at: _at, ...rest } = z.record(z.string(), z.unknown()).parse(JSON.parse(line));
      return rest;
    })
  ).toEqual([{ method: "POST", path: inlineRoundTrip, body: unread }]);
  expect(faults.map(({ method, path, fault }) => [method, path, fault])).toEqual([
    [
      "POST",
      inlineRoundTrip,
      expect.stringMatching(
        /EISDIR.*; and dispatch-writes\.jsonl could not keep its line: .*EISDIR/
      ),
    ],
  ]);
  expect(readFileSync(join(directory, "dispatch-reads.jsonl"), "utf8")).toBe("");
});

// Catches: the pointers a write named left off its line of dispatch-writes.jsonl, a line that
// names them twice, or a line of a write that introduced none given the record.
test("the stand-in keeps the pointers an answered write named on its line of dispatch-writes.jsonl", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads: pointerCapture,
    withheld: [],
    at,
    session: "ses-owner",
    writes: replay(pointerCapture, { at }),
    onFault: unexpectedFault,
  });
  try {
    for (const content of [fourPointers, fourPointers]) {
      const answer = await fetch(new URL("/api/v1/issues/DEMO-21/artifacts", server.url), {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ name: "plan.md", content, actor }),
      });
      expect(answer.status).toBe(201);
    }
  } finally {
    await server.stop(true);
  }
  const lines = readFileSync(join(directory, "dispatch-writes.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => ReplayWriteLine.parse(JSON.parse(line)));
  expect(lines.map((line) => ("brokenPointers" in line ? line.brokenPointers : "none"))).toEqual([
    [missing, outside],
    "none",
  ]);
});

/** The words Dispatch's answer of a text its parse refuses begins with (docs/tree.go
 *  uploadedInput, pmdoc.ErrSchema). Each refusal below is `{code, error}`, the body of every
 *  refusal api/server.go writeError answers (errorBody), which the OpenAPI document declares as
 *  each route's `default` answer. */
const notAProofDocument = "markdown is not a Proof document: outside Proof schema: ";

/** A write's `[status, body, dispatchRefusal]` where Dispatch's own code refused it at `status` with
 *  `code` and `error`: that answer, which the write's outcome names as its refusal. */
const refusedWith = (status: number, code: string, error: string) => [
  status,
  { code, error },
  { status, code, error },
];

/** Whether the run's writes hold a document of DEMO-21 of `slug`. */
const holds = (writes: ReplayWrites, slug: string) =>
  writes.memory.read(`/api/v1/issues/DEMO-21/artifacts/${slug}`, new URLSearchParams()) !==
  undefined;

/** A check block of id `id`. */
const check = (id: string, text = "The check.") => `:::check{#${id}}\n${text}\n:::`;

// Catches: a write Dispatch's own code refuses answered with another status or code than its
// route's, its refusal left off the write's outcome, or the write stored in part: an upload's
// document held, a filing's key taken, which a refused spec leaves for the next filing
// (api/issue_create.go SeedText), or an edit's text or version changed. The case's parser makes the
// refusal, here of a text that names one block id on two blocks (dispatch-blocks.go `seed`,
// `edit`; pmdoc/block_ids.go RepeatedBlockID), and each route answers it as Dispatch does: 400
// INVALID_MARKDOWN for an upload's text and a filing's spec (docs/tree.go uploadedInput,
// api/handler_errors.go writeHandlerError), 400 INVALID_OP for an edit's insert (docs/edits.go
// applyOperation `insert`). Its words are the parser's, which this row does not hold.
test("a write Dispatch's own code refuses is answered with its route's status and code, and stores nothing", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const twice = `${check("c1")}\n\n${check("c1", "Again.")}\n`;
  const refused = (code: string) => refusedWith(400, code, expect.any(String));
  const sent = await upload(writes, `# Plan\n\n${twice}`);
  expect([sent.status, sent.body, sent.dispatchRefusal]).toEqual(refused("INVALID_MARKDOWN"));
  expect(holds(writes, "plan-md")).toBe(false);
  const child = { project: "DEMO", title: "A child", actor };
  const spec = await send(writes, "POST", "/api/v1/issues", { ...child, spec: twice });
  expect([spec.status, spec.body, spec.dispatchRefusal]).toEqual(refused("INVALID_MARKDOWN"));
  const filed = await send(writes, "POST", "/api/v1/issues", child);
  expect([filed.status, Filed.parse(filed.body).key]).toEqual([201, "DEMO-30"]);
  const plan = await uploaded(writes, `# Plan\n\n${check("c1")}\n`);
  const textPath = `/api/v1/artifacts/${plan.id}/text`;
  const before = served(writes, textPath).body;
  const inserted = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "insert", after: "end", markdown: check("c1", "Again.") }],
    actor,
  });
  expect([inserted.status, inserted.body, inserted.dispatchRefusal]).toEqual(refused("INVALID_OP"));
  // The refused insert stores nothing: the document's text and version are as before it.
  expect(served(writes, textPath).body).toEqual(before);
  expect(before).toMatchObject({ version: 1 });
});

// Catches: a case's writes judged by the parser's own block schema rather than the one its bundle
// holds (the stage's read of Dispatch's schema route, block-schema.ts): a type the case's schema
// lacks and the build's declares taken, a type only the case's declares refused, or the pointers
// of an attribute only the case's declares left unread. Dispatch's answer: the schema it held at
// the case's time decides, which the case's parser installs (dispatch-blocks.go, pmdoc.Install):
// pmdoc/schema.go typedBlock and typedBlockNames, which pmdoc/refusals.go typedDirectiveRefusal
// reads, and pmdoc.CheckBlockPointers reads that schema's pointer attributes (pmdoc/pointers.go).
// The type the case's schema lacks is `callout`, which this build may create (`decision` it reads
// and may not create yet, and `reading` names it as a parent).
test("a case's writes are judged by the block schema its bundle holds", async () => {
  const caseSchema = {
    ...repositoryFile,
    types: [
      ...repositoryFile.types.filter((type) => type.name !== "callout"),
      {
        name: "legacy_note",
        content: "paragraph+",
        render: "host",
        attributes: { cites: { kind: "block[]", targets: ["requirement"] } },
      },
    ],
  };
  const callout = "# Notes\n\n:::callout{#d1}\nWe keep it.\n:::\n";
  const gone = "dispatch://DEMO-21/spec#b-r-gone";
  const note = `# Notes\n\n:::legacy_note{#n1 cites="${gone}"}\nOn the rule.\n:::\n`;
  const atCommit = replay(
    [
      ...capture.filter((read) => read.path !== BLOCK_SCHEMA_ROUTE),
      capturedAnswer(BLOCK_SCHEMA_ROUTE, caseSchema),
    ],
    { at }
  );
  const refused = await upload(atCommit, callout, "callout.md");
  expect([refused.status, refused.body]).toEqual([
    400,
    {
      code: "INVALID_MARKDOWN",
      error: `${notAProofDocument}unknown typed block "callout" (known types: ask, check, decision, legacy_note, plan_role, plan_task, reading, requirement)`,
    },
  ]);
  const taken = await upload(atCommit, note, "note.md");
  expect([taken.status, taken.brokenPointers]).toEqual([201, [gone]]);
  const today = replay(capture, { at });
  expect((await upload(today, callout, "callout.md")).status).toBe(201);
  const untaken = await upload(today, note, "note.md");
  expect([untaken.status, untaken.body, untaken.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_MARKDOWN",
      `${notAProofDocument}unknown typed block "legacy_note" (known types: ask, callout, check, decision, plan_role, plan_task, reading, requirement)`
    )
  );
});

// Catches: the schema a run's writes are judged by chosen twice, by runStagedCase, which puts the
// build's embedded schema among the reads of a bundle that stages none, and again here, so the
// writes of reads that hold no schema read fall back to a schema of their own, or a parser call
// that carries no schema answered under the one its build embeds. Every run's reads hold the
// schema read, and every parser call carries the schema (dispatch-blocks.go refuses one that
// does not). The control is the same capture with its schema read.
test("the answered writes refuse reads that hold no block schema, and the parser a call that carries none", () => {
  expect(() =>
    replay(
      capture.filter((read) => read.path !== BLOCK_SCHEMA_ROUTE),
      { at }
    )
  ).toThrow(`the case's reads hold no read of ${BLOCK_SCHEMA_ROUTE}, its block schema`);
  expect(replay(capture, { at })).toBeInstanceOf(ReplayWrites);
  const call = (request: Record<string, unknown>) => {
    const result = Bun.spawnSync([parser.binary, "blocks"], {
      stdin: new TextEncoder().encode(JSON.stringify(request)),
      stdout: "pipe",
      stderr: "pipe",
    });
    return { exitCode: result.exitCode, stderr: result.stderr.toString() };
  };
  expect(call({ markdown: "# Spec\n" })).toEqual({
    exitCode: 1,
    stderr:
      "dispatch-blocks blocks: the request names no block schema, the case's, which every call installs\n",
  });
  const { staged } = stagedBlockSchema(capture);
  expect(call({ markdown: "# Spec\n", schema: staged })).toEqual({ exitCode: 0, stderr: "" });
});

// Catches: a write the stand-in answered with a refusal Dispatch's own code made kept on its line of
// dispatch-writes.jsonl without the refusal, or as a write the stand-in refused, or a line of a
// write it stored given one.
test("the stand-in names on a write's line of dispatch-writes.jsonl the refusal Dispatch's own code made", async () => {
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
    for (const content of ["# Plan\n\n::: note\n:::\n", "# Plan\n"]) {
      await fetch(new URL(uploadRoute, server.url), {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ name: "plan.md", content, actor }),
      });
    }
  } finally {
    await server.stop(true);
  }
  const lines = readFileSync(join(directory, "dispatch-writes.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => ReplayWriteLine.parse(JSON.parse(line)));
  expect(
    lines.map((line) => [
      isAnsweredWrite(line),
      "status" in line && line.status,
      "dispatchRefusal" in line ? line.dispatchRefusal?.code : "none",
    ])
  ).toEqual([
    [true, 400, "INVALID_MARKDOWN"],
    [true, 201, "none"],
  ]);
});
