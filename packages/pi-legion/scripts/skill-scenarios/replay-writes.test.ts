import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { answersOf, instance } from "@legion/envoy-client/test/route-answers";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { blockSchemaRead, stagedBlockSchema } from "./block-schema";
import { isRefusal } from "./dispatch-blocks";
import { capturedAnswer, repositoryParser, type Sent, send } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import {
  AnsweredWriteLine,
  type CapturedRead,
  isAnsweredWrite,
  type StandInFault,
} from "./owner-cases-contracts";
import type { AnsweredWorld } from "./replay-memory";
import { ReplayWrites } from "./replay-writes";
import { PLAN_PARSER_CASES } from "./scored-run-fixtures";

const fresh = temporaryDirectories("skill-scenarios-replay-writes");
/** The replay's Dispatch parser's build in these tests: dispatch-blocks.go built once, from this
 *  repository's packages/envoy at its commit (dispatch-fixtures.ts repositoryParser). */
const parser = repositoryParser();
/** The read of Dispatch's schema route a run of a case that stages no schema of its own holds:
 *  the schema the build embeds, as runStagedCase adds it (rebuild.ts). */
const embeddedSchema = blockSchemaRead(parser.embeddedSchema());
/** The answered writes of a run of a case whose capture is `reads`, answered by `parser`. */
const replay = (reads: readonly CapturedRead[], world: AnsweredWorld) =>
  new ReplayWrites(reads, world, parser);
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

/** An upload's answer: its artifact, and its version, which for a document carries no token, as
 *  Dispatch gives none (model.StateFileTokens); the document's token is its text read's. */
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

/** Uploads a plan and reads its id from the stand-in's 201 answer. */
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
const specEdits = "/api/v1/artifacts/art-21/edits";
const staleToken = `sha256:${"b".repeat(64)}`;
/** An edit of DEMO-21's spec that Dispatch applies, which changes it. */
const reword = { op: "replace", find: "first rule", with: "only rule" };

/** The capture with DEMO-21's spec holding `markdown` as its live text. */
function captureOf(markdown: string): CapturedRead[] {
  return [
    ...capture.filter((read) => read.path !== "/api/v1/artifacts/art-21/text"),
    capturedAnswer("/api/v1/artifacts/art-21/text", liveText(markdown)),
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

/** A write's `[status, body, dispatchRefusal]` where Dispatch's own code refused it at `status` with
 *  `code` and `error`: that answer, which the write's outcome names as its refusal. */
const refusedWith = (status: number, code: string, error: string) => [
  status,
  { code, error },
  { status, code, error },
];

const Filed = z.looseObject({ key: z.string(), created_at: z.string() });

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
