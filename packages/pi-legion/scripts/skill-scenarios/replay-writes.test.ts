import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { answersOf, instance } from "@legion/envoy-client/test/route-answers";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { blockSchemaRead, stagedBlockSchema } from "./block-schema";
import { isRefusal } from "./dispatch-blocks";
import { capturedAnswer, repositoryParser, send } from "./dispatch-fixtures";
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
export const reword = { op: "replace", find: "first rule", with: "only rule" };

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
export const notCaptured = (missing: string) => ({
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
