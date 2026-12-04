import { afterEach, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import {
  answerErrors,
  answersOf,
  instance,
  routeOf,
} from "@legion/envoy-client/test/route-answers";
import { z } from "zod";
import { applyOps, openerId, splitBlocks } from "./markdown-blocks";
import { planTaskBlocks } from "./owner-walk";
import { ReplayWrites } from "./replay-writes";
import type { CapturedRead } from "./scored-runs-contracts";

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

function captured(path: string, body: unknown): CapturedRead {
  return { path, status: 200, contentType: "application/json", body: JSON.stringify(body) };
}

const capture: CapturedRead[] = [
  captured("/api/v1/issues/DEMO-21", capturedIssue()),
  captured("/api/v1/issues/DEMO-21/comments", []),
  captured("/api/v1/issues/DEMO-21/artifacts", [specArtifact]),
  captured("/api/v1/artifacts/art-21/text", {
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
 *  Dispatch does, the Idempotency-Key it named back, and the one the write sent. */
type Sent = {
  status: number;
  body: unknown;
  answered: boolean;
  key: string | null;
  sentKey: string;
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
