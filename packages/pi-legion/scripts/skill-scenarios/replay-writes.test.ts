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
import { capturedAnswer } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { applyOps, openerId, splitBlocks } from "./markdown-blocks";
import { planTaskBlocks } from "./owner-walk";
import { ReplayWrites } from "./replay-writes";
import { type CapturedRead, ReplayWriteLine } from "./scored-runs-contracts";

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
 *  Dispatch does, the Idempotency-Key it named back, the one the write sent, and the block
 *  pointers it named that Dispatch would refuse. */
type Sent = {
  status: number;
  body: unknown;
  answered: boolean;
  key: string | null;
  sentKey: string;
  brokenPointers: readonly string[] | undefined;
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
  const result = applyOps(start, [
    { op: "replace", find: "first rule", with: "first rule, kept" },
    { op: "insert", after: "block:b1", markdown: "A new rule.\n\nAnother." },
    { op: "delete", block: "b4" },
    { op: "move", block: "b0", after: "end" },
    { op: "retype", block: "b3", type: "check", attributes: { run: "bun test" } },
    { op: "replace", find: "first rule, kept", with: "first rule, kept" },
  ]);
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
  const ambiguous = refusalOf(() => applyOps(twice, [{ op: "delete", find: "A rule" }]));
  expect(ambiguous.status).toBe(409);
  expect(undeclared("POST", "/api/v1/artifacts/art-1/edits", ambiguous)).toEqual([]);
  expect(ambiguous.body.code).toBe("TARGET_AMBIGUOUS");
  expect(joined(applyOps(twice, [{ op: "delete", find: "A rule", occurrence: 1 }]))).toBe(
    "A rule.\n\n again."
  );
  for (const [ops, code] of [
    [[{ op: "replace", find: "nowhere", with: "x" }], "TARGET_NOT_FOUND"],
    [[{ op: "delete", block: "b9" }], "TARGET_NOT_FOUND"],
    [[{ op: "insert", markdown: "x" }], "INVALID_OP"],
    [[{ op: "replace", find: "A rule." }], "INVALID_OP"],
    [[{ op: "split" }], "INVALID_OP"],
  ] as const) {
    expect(refusalOf(() => applyOps(twice, ops)).body.code).toBe(code);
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
  const listed = z
    .object({ blocks: z.array(z.object({ id: z.string(), type: z.string() })) })
    .parse(served(writes, `/api/v1/artifacts/${planId}/text?blocks=true`).body);
  const minted = listed.blocks.find((block) => block.type === "paragraph")?.id;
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

// Catches: a block whose opener writes its id `id="t1"`, a spelling Dispatch reads though its own
// render writes `#t1`, given a made-up id, so that an edit naming the block by that id is refused
// where Dispatch applies it.
test('an edit names a block by the id its opener writes as id="…"', async () => {
  const writes = new ReplayWrites(capture, { at });
  const plan = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "plan.md",
    content: '# Plan\n\n:::plan_task{id="t1" steps="implementer reviewer"}\nOn Claude.\n:::\n',
    actor,
  });
  const planId = Uploaded.parse(plan.body).artifact.id;
  const deleted = await send(writes, "POST", `/api/v1/artifacts/${planId}/edits`, {
    ops: [{ op: "delete", block: "t1" }],
    actor,
  });
  expect(deleted).toMatchObject({ status: 200, body: { applied: 1, changed: true } });
  expect(served(writes, `/api/v1/artifacts/${planId}/text`).body).toMatchObject({
    markdown: "# Plan\n",
  });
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
