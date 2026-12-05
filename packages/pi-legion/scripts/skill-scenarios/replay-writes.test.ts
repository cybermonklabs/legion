import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import {
  answerErrors,
  answersOf,
  instance,
  routeOf,
} from "@legion/envoy-client/test/route-answers";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { BLOCK_SCHEMA_ROUTE, REPOSITORY_BLOCK_SCHEMA } from "./block-schema";
import { capturedAnswer } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { applyOps, openerId, splitBlocks } from "./markdown-blocks";
import { type CapturedRead, ReplayWriteLine } from "./owner-cases-contracts";
import { planTaskBlocks } from "./owner-walk";
import { ReplayWrites } from "./replay-writes";

const fresh = temporaryDirectories("skill-scenarios-replay-writes");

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
  versions: [
    {
      authors: [actor],
      created_at: "2025-12-01T00:00:00Z",
      named: false,
      number: 1,
      summary: null,
      token: specToken,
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
];

/** The members of an answer the tests read. */
const Filed = z.looseObject({ key: z.string(), created_at: z.string() });
const Commented = z.looseObject({ id: z.string() });
const Uploaded = z.looseObject({
  artifact: z.looseObject({ id: z.string() }),
  version: z.looseObject({ token: z.string(), created_at: z.string() }),
});
const Edited = z.looseObject({
  token: z.string(),
  version: z.looseObject({ created_at: z.string() }),
});
const Refusal = z.looseObject({
  answer: z.looseObject({ status: z.number(), body: z.looseObject({ code: z.string() }) }),
});

/** What a write's answer was: its status and JSON body, whether the stand-in answered it as
 *  Dispatch does, the Idempotency-Key it named back, the one the write sent, the block pointers
 *  it named that Dispatch would refuse, and the refusal on the block schema it named. */
type Sent = {
  status: number;
  body: unknown;
  answered: boolean;
  key: string | null;
  sentKey: string;
  brokenPointers: readonly string[] | undefined;
  schemaRefusal: string | undefined;
};

/** The writes sent so far, which give each its own Idempotency-Key. */
let sentWrites = 0;

/** `writes` sent one write of `method` to `path`: `body` as JSON, or a form as multipart. */
async function send(
  writes: ReplayWrites,
  method: string,
  path: string,
  body: unknown
): Promise<Sent> {
  const encoded = body instanceof FormData ? new Response(body) : undefined;
  sentWrites += 1;
  const sentKey = `key-${sentWrites}`;
  const headers = new Headers({
    [IDEMPOTENCY_KEY_HEADER]: sentKey,
    "content-type": encoded?.headers.get("content-type") ?? "application/json",
  });
  const bytes =
    encoded === undefined
      ? encoder.encode(JSON.stringify(body))
      : new Uint8Array(await encoded.arrayBuffer());
  const outcome = await writes.write({
    method,
    url: new URL(path, "http://127.0.0.1"),
    headers,
    bytes,
  });
  return {
    status: outcome.response.status,
    body: await outcome.response.json(),
    answered: outcome.answered,
    key: outcome.response.headers.get(IDEMPOTENCY_KEY_HEADER),
    sentKey,
    brokenPointers: outcome.brokenPointers,
    schemaRefusal: outcome.schemaRefusal,
  };
}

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
  const answer = writes.read(url.pathname, url.searchParams);
  if (answer === undefined) throw new Error(`the run's writes serve no ${path}`);
  return {
    status: answer.status,
    body: typeof answer.body === "string" ? JSON.parse(answer.body) : answer.body,
  };
}

/** The blocks the run's writes list of document `id` (its text with `?blocks=true`): each one's
 *  type and id, in order. */
function listedBlocks(writes: ReplayWrites, id: string): [string, string][] {
  return z
    .object({ blocks: z.array(z.object({ id: z.string(), type: z.string() })) })
    .parse(served(writes, `/api/v1/artifacts/${id}/text?blocks=true`).body)
    .blocks.map((block) => [block.type, block.id]);
}

/** `content` uploaded through `writes` as DEMO-21's `name`, which the stand-in answers 201, and
 *  the answer. */
async function uploaded(writes: ReplayWrites, content: string, name = "plan.md") {
  const sent = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name,
    content,
    actor,
  });
  expect(sent.status).toBe(201);
  return { ...sent, id: Uploaded.parse(sent.body).artifact.id };
}

// Catches: an answer of a route of the set whose status or JSON shape is not one Dispatch's
// OpenAPI document declares for that route (which the CLI's client reads as an answer it lost),
// an answer that names no Idempotency-Key back, a write the stand-in leaves unanswered, or a read
// of what the run wrote served in another shape than its route's.
test("replay writes answer each route of the set in the shape its route declares", async () => {
  const writes = new ReplayWrites(capture, { at, filed: ["DEMO-30"] });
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

// Catches: a filing given a key of another project, the n-th filing not the n-th key of
// world.filed, a spare key given before world.filed is used up, or a filing past both answered.
test("replay writes give each filing the next key of its project, then a spare key", async () => {
  const writes = new ReplayWrites(capture, {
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

const blocks = (markdown: string) =>
  splitBlocks(markdown).map((text, index) => ({ id: `b${index}`, markdown: text }));
/** The typed blocks the repository's schema declares, which a case that stages none takes. */
const declared = REPOSITORY_BLOCK_SCHEMA.names;
const joined = (result: { blocks: { markdown: string }[] }) =>
  result.blocks.map((block) => block.markdown).join("\n\n");

/** The refusal `apply` throws: its status and body, as the stand-in answers it. */
function refusalOf(apply: () => unknown): { status: number; body: Record<string, unknown> } {
  try {
    apply();
  } catch (error) {
    return Refusal.parse(error).answer;
  }
  throw new Error("the ops were applied");
}

// Catches: a doc-edit op applied to other text than it names, a fenced block or a typed block
// split at its blank lines, a quote that matches twice taken without an occurrence, a quote or a
// block the document does not hold taken, or an op missing what it needs taken.
test("replay writes apply doc-edit ops to a document's top-level blocks", () => {
  const start = blocks(
    "# Spec\n\nThe first rule.\n\n```sh\nbun test\n\nbun lint\n```\n\n:::check{#c-one}\nThe check.\n\nMore.\n:::\n\nThe last rule.\n"
  );
  expect(start.map((block) => block.markdown)).toEqual([
    "# Spec",
    "The first rule.",
    "```sh\nbun test\n\nbun lint\n```",
    ":::check{#c-one}\nThe check.\n\nMore.\n:::",
    "The last rule.",
  ]);
  const result = applyOps(
    start,
    [
      { op: "replace", find: "first rule", with: "first rule, kept" },
      { op: "insert", after: "block:b1", markdown: "A new rule.\n\nAnother." },
      { op: "delete", block: "b4" },
      { op: "move", block: "b0", after: "end" },
      { op: "retype", block: "b3", type: "check", attributes: { run: "bun test" } },
      { op: "replace", find: "first rule, kept", with: "first rule, kept" },
    ],
    declared
  );
  expect(joined(result)).toBe(
    [
      "The first rule, kept.",
      "A new rule.",
      "Another.",
      "```sh\nbun test\n\nbun lint\n```",
      ':::check{#b3 run="bun test"}\nThe check.\n\nMore.\n:::',
      "# Spec",
    ].join("\n\n")
  );
  expect(result.unchanged).toEqual([5]);
  const twice = blocks("A rule.\n\nA rule again.\n");
  const ambiguous = refusalOf(() => applyOps(twice, [{ op: "delete", find: "A rule" }], declared));
  expect(ambiguous.status).toBe(409);
  expect(undeclared("POST", "/api/v1/artifacts/art-1/edits", ambiguous)).toEqual([]);
  expect(ambiguous.body.code).toBe("TARGET_AMBIGUOUS");
  expect(joined(applyOps(twice, [{ op: "delete", find: "A rule", occurrence: 1 }], declared))).toBe(
    "A rule.\n\n again."
  );
  for (const [ops, code] of [
    [[{ op: "replace", find: "nowhere", with: "x" }], "TARGET_NOT_FOUND"],
    [[{ op: "delete", block: "b9" }], "TARGET_NOT_FOUND"],
    [[{ op: "insert", markdown: "x" }], "INVALID_OP"],
    [[{ op: "replace", find: "A rule." }], "INVALID_OP"],
    [[{ op: "split" }], "INVALID_OP"],
  ] as const) {
    expect(refusalOf(() => applyOps(twice, ops, declared)).body.code).toBe(code);
  }
});

// Catches: the stand-in and the scorer reading one plan into different blocks: a backtick line
// indented 4 spaces taken for a fence, though it is indented code to CommonMark and to Dispatch; a
// backtick line with text after it taken for the fence's close; or a fence indented 3 spaces not
// taken for one.
test("the stand-in's blocks and the scorer's task blocks read a fence by one rule", () => {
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
  expect(planTaskBlocks(plan).map((block) => block.id)).toEqual(ids);
  expect(
    splitBlocks(plan)
      .filter((block) => block.startsWith(":::plan_task"))
      .map((block) => openerId(block))
  ).toEqual(ids);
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
  const writes = new ReplayWrites(capture, { at, filed: ["DEMO-30"] });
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
  const { artifact, version } = Uploaded.parse(uploaded.body);
  expect(JSON.stringify(capture)).not.toContain(artifact.id);
  expect(version.token).not.toBe(specToken);
  expect(Edited.parse(edited.body).token).not.toBe(specToken);
  expect(served(writes, `/api/v1/artifacts/${artifact.id}/text`).body).toMatchObject({
    markdown: "# Plan\n",
    token: version.token,
  });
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
  const writes = new ReplayWrites(pointerCapture, { at });
  const plan = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "plan.md",
    content: fourPointers,
    actor,
  });
  const bare = await send(
    new ReplayWrites(pointerCapture, { at }),
    "POST",
    "/api/v1/issues/DEMO-21/artifacts",
    { name: "plan.md", content: planServing(""), actor }
  );
  const route = "/api/v1/issues/DEMO-21/artifacts";
  expect([plan.status, plan.answered, undeclared("POST", route, plan)]).toEqual([201, true, []]);
  expect([bare.status, bare.answered, bare.brokenPointers]).toEqual([201, true, undefined]);
  expect(plan.brokenPointers).toEqual([missing, outside]);

  const planId = Uploaded.parse(plan.body).artifact.id;
  const minted = listedBlocks(writes, planId).find(([type]) => type === "paragraph")?.[1];
  if (minted === undefined) throw new Error("the plan's text lists no paragraph");
  const alsoGone = "dispatch://DEMO-21/spec#b-r-also-gone";
  const retyped = await send(writes, "POST", `/api/v1/artifacts/${planId}/edits`, {
    ops: [{ op: "retype", block: minted, type: "plan_task", attributes: { serves: alsoGone } }],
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
// such a block holds left unnamed, at the top level and inside a typed block.
test("the pointer check reads a typed block that follows a text line with no blank line between", async () => {
  const plan = [
    "# Plan",
    '::::plan_task{#t1 steps="implementer reviewer"}',
    "On Claude.",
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
    new ReplayWrites(pointerCapture, { at }),
    "POST",
    "/api/v1/issues/DEMO-21/artifacts",
    { name: "plan.md", content: plan, actor }
  );
  expect([sent.status, sent.brokenPointers]).toEqual([201, [missing]]);
});

// Catches: a block whose opening line writes its id `id="t1"`, a spelling Dispatch reads though
// its own render writes `#t1`, given another id than t1, so that the blocks read lists no t1 and
// an edit anchored on t1 or naming it is refused where Dispatch applies it. Dispatch's answer:
// pmdoc/directive.go parseDirectiveAttributes and quotedTypedBlockID read `id="t1"` as the
// block's id, and pmdoc/block_ids.go ensureBlockIDs keeps that id (storedBlockID).
test('an edit names a block by the id its opener writes as id="…"', async () => {
  const writes = new ReplayWrites(capture, { at });
  const plan = await uploaded(
    writes,
    '# Plan\n\n:::plan_task{id="t1" steps="implementer reviewer"}\nOn Claude.\n:::\n'
  );
  expect(listedBlocks(writes, plan.id)[1]).toEqual(["plan_task", "t1"]);
  const inserted = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "insert", after: "block:t1", markdown: "After the task." }],
    actor,
  });
  expect(inserted).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
  const deleted = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "delete", block: "t1" }],
    actor,
  });
  expect(deleted).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
  expect(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).toMatchObject({
    markdown: "# Plan\n\nAfter the task.\n",
  });
});

// Catches: an `id="…"` value read as written rather than decoded as Dispatch decodes it, so that
// the block `id="a&amp;b"` names is listed as `a&amp;b` and an edit of block `a&b` is refused.
// Dispatch's answer: pmdoc/directive.go quotedTypedBlockID decodes the value (html.UnescapeString),
// so the block's id is `a&b`.
test('a block whose opener writes id="a&amp;b" is the block a&b', async () => {
  const writes = new ReplayWrites(capture, { at });
  const plan = await uploaded(
    writes,
    '# Plan\n\n:::plan_task{id="a&amp;b" steps="implementer reviewer"}\nOn Claude.\n:::\n'
  );
  expect(listedBlocks(writes, plan.id)[1]).toEqual(["plan_task", "a&b"]);
  const deleted = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "delete", block: "a&b" }],
    actor,
  });
  expect(deleted).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
});

// Catches: a retype that writes the block's id `#<id>` whatever the id holds, so that the text it
// serves opens the block with a line that names another id or none: `#a&b` is no opening line
// Dispatch reads. Dispatch's answer: pmdoc/schema.go renderTypedAttributes writes the id as
// pmdoc/directive.go TypedBlockIDAttribute spells it, `id="a&amp;b"` for an id that holds `&`.
test("a retype writes the block's id as Dispatch's render writes it", async () => {
  const writes = new ReplayWrites(capture, { at });
  const plan = await uploaded(
    writes,
    '# Plan\n\n:::plan_task{id="a&amp;b" steps="implementer reviewer"}\nOn Claude.\n:::\n'
  );
  const retyped = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "retype", block: "a&b", type: "check", attributes: {} }],
    actor,
  });
  expect(retyped).toMatchObject({ status: 200, body: { changed: true } });
  const text = z
    .object({ markdown: z.string() })
    .parse(served(writes, `/api/v1/artifacts/${plan.id}/text`).body);
  expect(text.markdown.split("\n")[2]).toBe(':::check{id="a&amp;b"}');
  expect(listedBlocks(writes, plan.id)[1]).toEqual(["check", "a&b"]);
});

// Catches: an `:::ask{` line inside a fenced code block counted among a write's ask blocks
// (advice.decision_blocks), where Dispatch opens no block. Dispatch's answer: pmdoc/parse.go
// blockParsers reads a fenced code block with goldmark's fenced code parser, which holds each of
// its lines as code, so pmdoc/directive.go typedDirectiveParser reads none of them, and the
// advice counts the tree's ask blocks alone (api/write_advice.go documentBlocksOf).
test("a write's advice counts no ask block quoted in a fenced code block", async () => {
  const notes = [
    "# Notes",
    "",
    ':::ask{#q1 urgency="med"}',
    "Which one?",
    ":::",
    "",
    "```md",
    ':::ask{#q2 urgency="low"}',
    "A quote of the form.",
    ":::",
    "```",
    "",
  ].join("\n");
  const sent = await uploaded(new ReplayWrites(capture, { at }), notes, "notes.md");
  expect(sent.body).toMatchObject({ advice: { decision_blocks: 1 } });
});

// Catches: a typed block on the line right after a heading or a paragraph line read as that
// line's block, so that the blocks read lists no such block and an edit anchored on it is refused;
// and a typed block in a list item, indented to the item's text, read as a block of its own. Dispatch's
// answer: pmdoc/directive.go typedDirectiveParser.CanInterruptParagraph opens the typed block on
// that line, and a list item takes each line indented to its text (goldmark's
// listItemParser.Continue, which pmdoc/parse.go blockParsers reads with), so the check stays in
// the list.
test("a typed block right after a text line is a block of its own, and one in a list item is the list's", async () => {
  const plan = [
    "# Plan",
    ':::plan_task{#t1 steps="implementer reviewer"}',
    "On Claude.",
    ":::",
    "The tasks run in order:",
    ':::plan_task{#t2 steps="implementer reviewer"}',
    "On GPT.",
    ":::",
    "",
    "- The checks:",
    "  :::check{#c1}",
    "  The check.",
    "  :::",
    "",
  ].join("\n");
  const writes = new ReplayWrites(capture, { at });
  const sent = await uploaded(writes, plan);
  expect(listedBlocks(writes, sent.id)).toEqual([
    ["heading", expect.any(String)],
    ["plan_task", "t1"],
    ["paragraph", expect.any(String)],
    ["plan_task", "t2"],
    ["bullet_list", expect.any(String)],
  ]);
  const inserted = await send(writes, "POST", `/api/v1/artifacts/${sent.id}/edits`, {
    ops: [{ op: "insert", after: "block:t2", markdown: "After the tasks." }],
    actor,
  });
  expect(inserted).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
});

// Catches: a fenced code block on the line right after a paragraph line read as that paragraph's
// text, cut at a blank line inside it, and a typed block quoted after that blank line read as a
// block of the document, so that an edit naming it is applied where Dispatch refuses it.
// Dispatch's answer: goldmark's fenced code parser opens the code block on that line, as it
// interrupts a paragraph (pmdoc/parse.go blockParsers, which reads with it through pmdoc/lines.go
// fenceClosure), and the block runs to its closing fence, blank lines included; no typed block
// opens inside it.
test("a fence right after a text line is a block of its own, and a typed block quoted in it is none", async () => {
  const notes = [
    "The form:",
    "```md",
    "# Plan",
    "",
    ':::plan_task{#t1 steps="implementer reviewer"}',
    "The task.",
    ":::",
    "```",
    "",
  ].join("\n");
  const writes = new ReplayWrites(capture, { at });
  const sent = await uploaded(writes, notes, "notes.md");
  expect(listedBlocks(writes, sent.id)).toEqual([
    ["paragraph", expect.any(String)],
    ["code_block", expect.any(String)],
  ]);
  const deleted = await send(writes, "POST", `/api/v1/artifacts/${sent.id}/edits`, {
    ops: [{ op: "delete", block: "t1" }],
    actor,
  });
  expect(deleted).toMatchObject({ status: 404, body: { code: "TARGET_NOT_FOUND" } });
});

// Catches: a typed block read to a closing line of its own count of colons alone, so that one
// holding a typed block of as many colons, or closed by a longer line of colons, runs on past
// where Dispatch closes it and takes the blocks after it. Dispatch's answer: pmdoc/directive.go
// typedDirectiveParser.Continue closes a typed block at the first line of at least its fence's
// colons, whatever block inside it the line would continue, so a closing line closes the
// outermost block it can (pmdoc/typed_nesting_test.go TestParseForWriteReads32NestedTypedBlocks),
// and a line of colons left after it is a paragraph.
test("a typed block ends at the first line of at least its own colons", async () => {
  const plan = [
    "# Plan",
    "",
    ':::plan_task{#t1 steps="implementer reviewer"}',
    "On Claude.",
    ":::check{#c1}",
    "The check.",
    ":::",
    ":::",
    "",
    ":::check{#c2}",
    "Another check.",
    "::::",
    "",
    "After the checks.",
    "",
  ].join("\n");
  const writes = new ReplayWrites(capture, { at });
  const sent = await uploaded(writes, plan);
  expect(listedBlocks(writes, sent.id)).toEqual([
    ["heading", expect.any(String)],
    ["plan_task", "t1"],
    ["paragraph", expect.any(String)],
    ["check", "c2"],
    ["paragraph", expect.any(String)],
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
    new ReplayWrites(pointerCapture, { at }),
    "POST",
    "/api/v1/issues/DEMO-21/artifacts",
    { name: "plan.md", content: planServing(written.join(" ")), actor }
  );
  expect([sent.status, sent.brokenPointers]).toEqual([201, [missing]]);
});

// Catches: the pointers a write named left off its line of dispatch-writes.jsonl, a line that
// names them twice, or a line of a write that introduced none given the record.
test("the stand-in keeps the pointers an answered write named on its line of dispatch-writes.jsonl", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    reads: pointerCapture,
    withheld: [],
    at,
    session: "ses-owner",
    writes: new ReplayWrites(pointerCapture, { at }),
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
const uploadRoute = "/api/v1/issues/DEMO-21/artifacts";

/** `content` uploaded through `writes` as DEMO-21's `name`, whatever the stand-in answers. */
const upload = (writes: ReplayWrites, content: string, name = "plan.md") =>
  send(writes, "POST", uploadRoute, { name, content, actor });

/** Whether the run's writes hold a document of DEMO-21 of `slug`. */
const holds = (writes: ReplayWrites, slug: string) =>
  writes.read(`/api/v1/issues/DEMO-21/artifacts/${slug}`, new URLSearchParams()) !== undefined;

/** A check block of id `id`. */
const check = (id: string, text = "The check.") => `:::check{#${id}}\n${text}\n:::`;

// Catches: a text that names one block id on two blocks stored, as an upload or as an edit's
// insert, where Dispatch refuses it, refused with another status, code or words, or stored in
// part. Dispatch's answer: pmdoc/block_ids.go RepeatedBlockID, which pmdoc/parse.go
// parseForWriteHolding makes an ErrSchema refusal of a new document's text; docs/tree.go
// uploadedInput names it ErrInvalidMarkdown and api/handler_errors.go writeHandlerError answers it
// 400 INVALID_MARKDOWN (api/testdata/text-refusals.json, "a block id named on two blocks"). An
// insert that names an id the document holds is refused after its splice, docs/edits.go
// applyOperation `insert` (RepeatedBlockID, ErrInvalidOp on `markdown`), which writeHandlerError
// answers 400 INVALID_OP.
test("a write that names one block id on two blocks is refused as Dispatch refuses it", async () => {
  const writes = new ReplayWrites(capture, { at });
  const twice = await upload(writes, `# Plan\n\n${check("c1")}\n\n${check("c1", "Again.")}\n`);
  const repeated =
    'block id "c1" would name two blocks; give one of them another id, or omit {#c1} to have one minted';
  expect([twice.status, twice.body, twice.schemaRefusal]).toEqual([
    400,
    { code: "INVALID_MARKDOWN", error: `${notAProofDocument}${repeated}` },
    "repeated-block-id",
  ]);
  expect(holds(writes, "plan-md")).toBe(false);
  const plan = await uploaded(writes, `# Plan\n\n${check("c1")}\n`);
  const edits = `/api/v1/artifacts/${plan.id}/edits`;
  const inserted = await send(writes, "POST", edits, {
    ops: [{ op: "insert", after: "end", markdown: check("c1", "Again.") }],
    actor,
  });
  expect([inserted.status, inserted.body, inserted.schemaRefusal]).toEqual([
    400,
    {
      code: "INVALID_OP",
      error: `operation 0: invalid document operation field "markdown": ${repeated}`,
    },
    "repeated-block-id",
  ]);
  expect(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).toMatchObject({
    markdown: `# Plan\n\n${check("c1")}\n`,
    version: 1,
  });
});

// Catches: a `:::` line Dispatch reads as no typed block (a Pandoc fenced div, an opening line whose
// attributes it cannot read) stored, where Dispatch refuses the text, or refused with another
// status, code or words; such a line refused inside a fenced code block, where it is code; or a
// filing whose spec holds one given its key, which Dispatch leaves untaken. Dispatch's answer:
// pmdoc/directive.go unsupportedDirectiveParser opens on the line, and unsupportedDirectiveReason
// names it malformedDirectiveReason; pmdoc/refusals.go blockRefusal makes that an ErrSchema
// refusal, docs/tree.go uploadedInput names it ErrInvalidMarkdown, and api/handler_errors.go
// writeHandlerError answers it 400 INVALID_MARKDOWN, a spec's as an upload's (api/issue_create.go,
// docs/mutation.go SeedText).
test("a malformed ::: line is refused as Dispatch refuses it, and one in code is not", async () => {
  const writes = new ReplayWrites(capture, { at, filed: ["DEMO-30"] });
  const malformed = {
    code: "INVALID_MARKDOWN",
    error: `${notAProofDocument}typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported`,
  };
  for (const content of [
    "# Plan\n\n::: note\nA Pandoc div.\n:::\n",
    '# Plan\n\n:::plan_task{id=t1 steps="implementer reviewer"}\nOn Claude.\n:::\n',
  ]) {
    const sent = await upload(writes, content);
    expect([sent.status, sent.body, sent.schemaRefusal]).toEqual([
      400,
      malformed,
      "malformed-directive",
    ]);
  }
  expect(holds(writes, "plan-md")).toBe(false);
  const quoted = await uploaded(writes, "# Plan\n\n```md\n::: note\nA Pandoc div.\n:::\n```\n");
  expect(quoted.schemaRefusal).toBeUndefined();
  const child = { project: "DEMO", title: "A child", actor };
  const spec = await send(writes, "POST", "/api/v1/issues", { ...child, spec: "::: note\n:::\n" });
  expect([spec.status, spec.body, spec.schemaRefusal]).toEqual([
    400,
    malformed,
    "malformed-directive",
  ]);
  const filed = await send(writes, "POST", "/api/v1/issues", child);
  expect([filed.status, Filed.parse(filed.body).key]).toEqual([201, "DEMO-30"]);
});

// Catches: a typed block no line closes stored at the top level of a text, as an upload or an
// edit's insert, where Dispatch refuses it, or refused with another status, code or words.
// Dispatch's answer: pmdoc/refusals.go typedDirectiveRefusal refuses a typed block at the
// document's level that is not Closed (pmdoc/directive.go typedDirectiveParser.Continue closes one
// at a line of at least its colons); an upload answers it 400 INVALID_MARKDOWN (docs/tree.go
// uploadedInput, api/handler_errors.go writeHandlerError), an insert 400 INVALID_OP on its
// `markdown` (docs/edits.go applyOperation `insert`, parseFragmentInput, invalidMarkdownOp).
test("a typed block left open at the top level is refused as Dispatch refuses it", async () => {
  const writes = new ReplayWrites(capture, { at });
  const open = await upload(
    writes,
    '# Plan\n\n:::plan_task{#t1 steps="implementer reviewer"}\nOn Claude.\n'
  );
  expect([open.status, open.body, open.schemaRefusal]).toEqual([
    400,
    {
      code: "INVALID_MARKDOWN",
      error: `${notAProofDocument}typed block "plan_task" is unclosed at document level`,
    },
    "unclosed-typed-block",
  ]);
  expect(holds(writes, "plan-md")).toBe(false);
  const inserted = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "insert", after: "end", markdown: ":::check{#c1}\nThe check.\n" }],
    actor,
  });
  expect([inserted.status, inserted.body, inserted.schemaRefusal]).toEqual([
    400,
    {
      code: "INVALID_OP",
      error: `operation 0: invalid document operation field "markdown": ${notAProofDocument}typed block "check" is unclosed at document level`,
    },
    "unclosed-typed-block",
  ]);
  expect(served(writes, "/api/v1/artifacts/art-21/text").body).toMatchObject({
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n",
    version: 1,
  });
});

// Catches: a typed block of a type the schema does not declare stored, as an upload or a retype,
// where Dispatch refuses it, or refused with other words than Dispatch's, which name the types the
// schema declares, or a retype to it refused for its block first. Dispatch's answer:
// pmdoc/refusals.go typedDirectiveRefusal refuses it naming pmdoc/schema.go typedBlockNames (the
// words pmdoc/typed_blocks_test.go holds for this schema), answered 400 INVALID_MARKDOWN as above;
// pmdoc/retype.go RetypeBlock refuses a retype to it (ErrUnknownBlockType) before it looks its
// block up, which docs/edits.go applyOperation `retype` answers 400 INVALID_OP on its `type`.
test("a typed block of a type the schema does not declare is refused as Dispatch refuses it", async () => {
  const writes = new ReplayWrites(capture, { at });
  const note = await upload(writes, "# Notes\n\n:::note{#n1}\nA note.\n:::\n", "notes.md");
  expect([note.status, note.body, note.schemaRefusal]).toEqual([
    400,
    {
      code: "INVALID_MARKDOWN",
      error: `${notAProofDocument}unknown typed block "note" (known types: ask, callout, check, decision, plan_role, plan_task, reading, requirement)`,
    },
    "undeclared-block-type",
  ]);
  expect(holds(writes, "notes-md")).toBe(false);
  const retyped = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "retype", block: "nowhere", type: "note" }],
    actor,
  });
  expect([retyped.status, retyped.body, retyped.schemaRefusal]).toEqual([
    400,
    {
      code: "INVALID_OP",
      error:
        'operation 0: invalid document operation field "type": outside Proof schema: unknown typed block "note"',
    },
    "undeclared-block-type",
  ]);
});

// Catches: a case's writes judged by the repository's block schema rather than the one its bundle
// holds (the stage's read of Dispatch's schema route, block-schema.ts): a type the case's schema
// lacks and today's declares taken, a type only the case's declares refused, or the pointers of an
// attribute only the case's declares left unread. Dispatch's answer: the schema it held at the
// case's time decides (pmdoc/schema.go typedBlock and typedBlockNames, which pmdoc/refusals.go
// typedDirectiveRefusal reads), and pmdoc.CheckBlockPointers reads that schema's pointer
// attributes (pmdoc/pointers.go).
test("a case's writes are judged by the block schema its bundle holds", async () => {
  const caseSchema = {
    version: 9,
    types: [
      ...REPOSITORY_BLOCK_SCHEMA.names
        .filter((name) => name !== "decision")
        .map((name) => ({ name, attributes: {} })),
      { name: "legacy_note", attributes: { cites: { kind: "block[]", targets: ["requirement"] } } },
    ],
  };
  const decision = "# Notes\n\n:::decision{#d1}\nWe keep it.\n:::\n";
  const gone = "dispatch://DEMO-21/spec#b-r-gone";
  const note = `# Notes\n\n:::legacy_note{#n1 cites="${gone}"}\nOn the rule.\n:::\n`;
  const atCommit = new ReplayWrites([...capture, capturedAnswer(BLOCK_SCHEMA_ROUTE, caseSchema)], {
    at,
  });
  const refused = await upload(atCommit, decision, "decision.md");
  expect([refused.status, refused.body]).toEqual([
    400,
    {
      code: "INVALID_MARKDOWN",
      error: `${notAProofDocument}unknown typed block "decision" (known types: ask, callout, check, legacy_note, plan_role, plan_task, reading, requirement)`,
    },
  ]);
  const taken = await upload(atCommit, note, "note.md");
  expect([taken.status, taken.brokenPointers]).toEqual([201, [gone]]);
  const today = new ReplayWrites(capture, { at });
  expect((await upload(today, decision, "decision.md")).status).toBe(201);
  expect((await upload(today, note, "note.md")).schemaRefusal).toBe("undeclared-block-type");
});

// Catches: a list whose items stand apart (a loose list) split at each blank line into blocks of
// its own, so that the blocks read lists each item and an edit anchored on an item lands inside
// the list where Dispatch lands it after the list; a list that follows a text line read as that
// line's block; or a list continued by an item of another marker. Dispatch's answer: goldmark's
// parser/list.go listParser.Continue, which pmdoc/parse.go blockParsers reads with, continues a
// list across a blank line and opens its next item at an item of its marker
// (ast.List.CanContinue), and closes it at any other line below its items' text; an item holding
// text interrupts a paragraph (pmdoc/empty_item_guard.go emptyItemGuard); and docs/edits.go
// applyOperation `insert` lands a paragraph anchored in a list at the document-level boundary of
// the block holding its anchor, after the whole list (ValidDocument.BlockBoundary).
test("a loose list is one block, and an edit anchored on one of its items lands after it", async () => {
  expect(
    splitBlocks("The steps:\n- One.\n\n- Two.\n\n  More of two.\n* Three.\n\nAfter.\n")
  ).toEqual(["The steps:", "- One.\n\n- Two.\n\n  More of two.", "* Three.", "After."]);
  const writes = new ReplayWrites(capture, { at });
  const plan = await uploaded(
    writes,
    "# Plan\n\n- One.\n\n- Two.\n\n- Three.\n\nAfter the list.\n"
  );
  expect(listedBlocks(writes, plan.id).map(([type]) => type)).toEqual([
    "heading",
    "bullet_list",
    "paragraph",
  ]);
  const inserted = await send(writes, "POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [{ op: "insert", after: "Two.", markdown: "Next." }],
    actor,
  });
  expect(inserted).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
  expect(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).toMatchObject({
    markdown: "# Plan\n\n- One.\n\n- Two.\n\n- Three.\n\nNext.\n\nAfter the list.\n",
  });
});

// Catches: a write the stand-in answered with Dispatch's refusal on the block schema kept on its
// line of dispatch-writes.jsonl without the refusal, or as a write the stand-in refused, or a line
// of a write it stored given one.
test("the stand-in names on a write's line of dispatch-writes.jsonl the refusal on the block schema it answered", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    reads: capture,
    withheld: [],
    at,
    session: "ses-owner",
    writes: new ReplayWrites(capture, { at }),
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
      "answered" in line && line.answered,
      "status" in line && line.status,
      "schemaRefusal" in line ? line.schemaRefusal : "none",
    ])
  ).toEqual([
    [true, 400, "malformed-directive"],
    [true, 201, "none"],
  ]);
});
