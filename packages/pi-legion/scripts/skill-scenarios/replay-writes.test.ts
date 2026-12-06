import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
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
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import repositoryFile from "../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { BLOCK_SCHEMA_ROUTE } from "./block-schema";
import {
  DispatchParser,
  isRefusal,
  type ListedBlock,
  type ParsedText,
  ParserFailed,
  type ParserRefusal,
} from "./dispatch-blocks";
import { capturedAnswer, repositoryParser } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import {
  type CapturedRead,
  DispatchReadLine,
  ReplayWriteLine,
  type StandInFault,
} from "./owner-cases-contracts";
import { planTaskBlocks } from "./owner-walk";
import { type AnsweredWorld, ReplayWrites } from "./replay-writes";
import type { DispatchCodeRefusal } from "./scored-runs-contracts";

const fresh = temporaryDirectories("skill-scenarios-replay-writes");

/** The replay's Dispatch parser in these tests: dispatch-blocks.go built once, from this
 *  repository's packages/envoy at its commit (dispatch-fixtures.ts repositoryParser), whose
 *  embedded block schema is the schema of a case that stages none. */
const parser = repositoryParser();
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

/** What a write's answer was: its status and JSON body, whether the stand-in answered it as
 *  Dispatch does and why not where not, the Idempotency-Key it named back, the one the write sent,
 *  the block pointers it named that Dispatch would refuse, the check blocks it named as stored
 *  without the rule of a check block's own attributes, and the refusal Dispatch's own code made
 *  that it named. */
type Sent = {
  status: number;
  body: unknown;
  answered: boolean;
  reason: string | undefined;
  key: string | null;
  sentKey: string;
  brokenPointers: readonly string[] | undefined;
  uncheckedCheckBlocks: readonly string[] | undefined;
  dispatchRefusal: DispatchCodeRefusal | undefined;
};

/** The writes sent so far, which give each its own Idempotency-Key. */
let sentWrites = 0;

/** `writes` sent one write of `method` to `path`: `body` as JSON, bytes as they stand, or a form
 *  as multipart. */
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
    body instanceof Uint8Array
      ? body
      : encoded === undefined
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
    reason: outcome.reason,
    key: outcome.response.headers.get(IDEMPOTENCY_KEY_HEADER),
    sentKey,
    brokenPointers: outcome.brokenPointers,
    uncheckedCheckBlocks: outcome.uncheckedCheckBlocks,
    dispatchRefusal: outcome.dispatchRefusal,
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

// Catches: the stand-in and the scorer reading one plan into different blocks: a backtick line
// indented 4 spaces taken for a fence by the scorer, though it is indented code to CommonMark and
// to Dispatch; a backtick line with text after it taken for the fence's close; or a fence indented
// 3 spaces not taken for one. The stand-in's blocks are Dispatch's parser's.
test("the stand-in's blocks and the scorer's task blocks read a fence by one rule", async () => {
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
  const writes = replay(capture, { at });
  const { id } = await uploaded(writes, plan);
  expect(
    listedBlocks(writes, id)
      .filter(([type]) => type === "plan_task")
      .map(([, block]) => block)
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
 *  document's blocks and its adoption share (replay-writes.ts `#capturedParsed`), and which fails
 *  as a call of the program fails. */
class FailingCapturedReads extends DispatchParser {
  override withSchema(): DispatchParser {
    return this;
  }

  override blocks(
    markdown: string,
    held: { readonly ids?: readonly string[]; readonly listed?: readonly ListedBlock[] } = {}
  ): ParsedText | ParserRefusal {
    if (held.ids === undefined)
      throw new ParserFailed("dispatch-blocks blocks exited 1: the planted failure");
    return super.blocks(markdown, held);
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
    new FailingCapturedReads(parser.binary, parser.commit, parser.glue, parser.docsGlue)
  );
  const pointing = planServing(present);
  const failure = new ParserFailed("dispatch-blocks blocks exited 1: the planted failure");
  await expect(upload(writes, pointing)).rejects.toThrow(failure);
  expect(holds(writes, "plan-md")).toBe(false);

  const child = { project: "DEMO", title: "A child", parent: "DEMO-21", actor };
  await expect(
    send(writes, "POST", "/api/v1/issues", { ...child, spec: pointing })
  ).rejects.toThrow(failure);
  expect(writes.read("/api/v1/issues/DEMO-30", new URLSearchParams())).toBeUndefined();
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

// Catches: a write a parser built with the docs glue's form for a commit before d25252d5b stores
// without the rule of a check block's own attributes not named, so a run's row counts none of
// them: a filing's spec or a new document that holds a check block (one under a new id), an edit
// that inserts one, or an upload over a document that changes one's attributes (the same id with
// other attributes); or one named that adds or changes no check block (an edit or an upload that
// changes the prose alone), or any named under the newer form, which holds every write to that rule.
// The parser named with the older form is the tests' own build, which answers each of these writes
// as a build at such a commit does: none of its check blocks carries `ci_check`, which that rule
// reads.
test("each stored write that adds or changes a check block names it under the docs glue's form before d25252d5b, and none under the newer", async () => {
  const olderDocs = new DispatchParser(
    parser.binary,
    parser.commit,
    parser.glue,
    "SeedText's and ReplaceText's steps"
  );
  const named = async (built: DispatchParser) => {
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
  expect(await named(olderDocs)).toEqual([["k1"], ["k2"], ["k3"], undefined, ["k2"], undefined]);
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

// Catches: an edit's ops applied otherwise than Dispatch applies them, or its answer reporting
// otherwise: an op anchored on a block by the id its opener writes as `id="t1"` refused, a
// paragraph inserted after an item of a loose list landed inside the list, or the read-back
// (`written`), the ops that changed nothing (`unchanged_ops`) or the text it leaves other than
// Dispatch's. Dispatch's answer, which the case's parser gives (dispatch-blocks.go `edit`):
// pmdoc/directive.go parseDirectiveAttributes reads `id="t1"` as the block's id; docs/edits.go
// applyOperation `insert` lands a paragraph anchored in a list at the document-level boundary of
// the block holding its anchor, after the whole list (ValidDocument.BlockBoundary); applyBatch
// names each op that left the tree as it was; and editBatch.readBack reads back what the batch
// wrote, a block it removed by its id and type.
test("an edit is applied and answered as Dispatch applies and answers it", async () => {
  const writes = replay(capture, { at });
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
    body: {
      applied: 3,
      changed: true,
      unchanged_ops: [2],
      written: "After the task.\n\nAfter the list.",
    },
  });
  expect(served(writes, `/api/v1/artifacts/${plan.id}/text`).body).toMatchObject({
    markdown:
      '# Plan\n\n:::plan_task{#t1 steps="implementer reviewer"}\nOn Claude.\n:::\n\nAfter the task.\n\n- One.\n\n- Two.\n\nAfter the list.\n',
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
    markdown: "# Plan\n\nAfter the task.\n\n- One.\n\n- Two.\n\nAfter the list.\n",
  });
});

const specEdits = "/api/v1/artifacts/art-21/edits";
const staleToken = `sha256:${"b".repeat(64)}`;
/** An edit of DEMO-21's spec that Dispatch applies, which changes it. */
const reword = { op: "replace", find: "first rule", with: "only rule" };

/** The type and the id of each block a read of a document's blocks the run's writes answer from
 *  the capture (capturedBlocks) lists, at `path`, or undefined where they answer none. */
function capturedBlockIds(writes: ReplayWrites, path: string): [string, string][] | undefined {
  const url = new URL(path, "http://127.0.0.1");
  const answer = writes.capturedBlocks(url.pathname, url.searchParams);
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
  const answer = writes.capturedBlocks(url.pathname, url.searchParams);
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
// every read gives the row's artifact_id (at a18c9c02d65f and 7083559792a0 too).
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
// (pmdoc.BlockPathOf, modelBlockPath), from the top-level block down; at a18c9c02d65f and
// 7083559792a0 too. The stand-in's answer comes from that same anchorBlock (dispatch-blocks.go
// `position`).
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
  expect(writes.read("/api/v1/issues/DEMO-21/comments", new URLSearchParams())).toBeUndefined();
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

// Catches: a read of a captured document's blocks that lists a table block without its rows, as
// the stand-in's own listing did, or a block other than a table with a `table`. Dispatch's answer:
// docs/mutation.go renderedBlocks puts `table` (blockTable, its rows and cells as pmdoc.TableRows
// places them) on every table block and on no other, which the stand-in takes from that same code
// (docs.documentBlocks, dispatch-blocks-docs.go SkillScenariosBlocks); read at 7083559.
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

// Catches: a read of a captured document's blocks that counts no comment anchored to a block, as
// the stand-in's listing did, or that counts one whose anchor names no block, names another
// document, or is held twice in the capture (an issue's comments and a comment's read) twice.
// Dispatch's answer: api/artifacts.go describeBlocks writes onto each block blockReferences' count
// of the rows of `comments` whose anchor's artifact_id is the document and whose block_id is
// neither null nor empty, whatever their issue, thread or state (and, for a table, its
// descendants'), and 0 asks where no ask is anchored; read at 7083559.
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
  expect(refused.capturedBlocks(url, new URLSearchParams())).toBeUndefined();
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
  expect(writes.read("/api/v1/issues/DEMO-30", new URLSearchParams())).toBeUndefined();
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
    document: Uploaded.parse(plan.body).version.token,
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
  expect(isRefusal(parser.blocks(refusedSpec))).toBe(true);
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

// Catches: a write that names something neither the run nor a captured read holds answered as
// though it stood: a comment anchored to a document its issue does not hold stored with the
// reference as its document and block_id null and answered 201, where Dispatch's anchored comment
// route loads the document first and answers 404 NOT_FOUND (api/anchors.go loadAnchorArtifact,
// its scan's pgx.ErrNoRows in writeHandlerError); and a comment, a message or an upload on an
// issue the capture holds no read of, a filing under such a parent, or a reply to a comment or an
// ask no read holds, each answered 201 where Dispatch answers 404 for one it does not hold, which
// the capture cannot tell from one it never read: those are not answered. The controls: the same
// writes naming what the capture or the run holds are answered 201.
test("a write naming what neither the run nor the capture holds is answered as Dispatch answers it, or not answered where the capture cannot tell", async () => {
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
  expect(writes.read("/api/v1/issues/DEMO-21/comments", new URLSearchParams())).toBeUndefined();
  const unknownReply = "0190a1b2-c3d4-4e5f-8a6b-7c8d9e0f1a2b";
  const notAnswered = [
    ["POST", "/api/v1/issues/DEMO-99/comments", { body: "Here.", actor }],
    ["POST", "/api/v1/issues/DEMO-99/messages", { body: "Here.", actor }],
    ["POST", "/api/v1/issues/DEMO-99/artifacts", { name: "plan.md", content: "# Plan\n", actor }],
    ["POST", "/api/v1/issues", { project: "DEMO", title: "A child", parent: "DEMO-99", actor }],
    ["POST", "/api/v1/issues/DEMO-21/comments", { body: "Yes.", reply_to: unknownReply, actor }],
    ["POST", "/api/v1/issues/DEMO-21/comments", { body: "Yes.", ask_id: unknownReply, actor }],
  ] as const;
  const refused = [];
  for (const [method, path, body] of notAnswered) {
    const sent = await send(writes, method, path, body);
    refused.push([path, sent.status, sent.answered, sent.reason]);
  }
  const cannotTell = (what: string) =>
    `neither the run nor a captured read holds ${what} ${unknownReply} of DEMO-21, so the stand-in cannot tell the reply's answer`;
  expect(refused).toEqual([
    [
      "/api/v1/issues/DEMO-99/comments",
      403,
      false,
      "the capture holds no read of DEMO-99, so the stand-in cannot answer its comment",
    ],
    [
      "/api/v1/issues/DEMO-99/messages",
      403,
      false,
      "the capture holds no read of DEMO-99, so the stand-in cannot answer its message",
    ],
    [
      "/api/v1/issues/DEMO-99/artifacts",
      403,
      false,
      "the capture holds no read of DEMO-99, so the stand-in cannot answer its upload",
    ],
    [
      "/api/v1/issues",
      403,
      false,
      "the capture holds no read of DEMO-99, so the stand-in cannot answer its child's filing",
    ],
    ["/api/v1/issues/DEMO-21/comments", 403, false, cannotTell("comment")],
    ["/api/v1/issues/DEMO-21/comments", 403, false, cannotTell("ask")],
  ]);

  // The controls: each names what the capture or the run holds.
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

// Catches: the pointers a write named left off its line of dispatch-writes.jsonl, a line that
// names them twice, or a line of a write that introduced none given the record.
test("the stand-in keeps the pointers an answered write named on its line of dispatch-writes.jsonl", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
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
  writes.read(`/api/v1/issues/DEMO-21/artifacts/${slug}`, new URLSearchParams()) !== undefined;

/** A check block of id `id`. */
const check = (id: string, text = "The check.") => `:::check{#${id}}\n${text}\n:::`;

// Catches: a text that names one block id on two blocks stored, as an upload or as an edit's
// insert, where Dispatch refuses it, refused with another status, code or words, stored in part,
// or its refusal left off the write's outcome. Dispatch's answer, which the case's parser gives
// (dispatch-blocks.go `seed`, `edit`): pmdoc/block_ids.go RepeatedBlockID, which pmdoc/parse.go
// parseForWriteHolding makes an ErrSchema refusal of a new document's text; docs/tree.go
// uploadedInput names it ErrInvalidMarkdown and api/handler_errors.go writeHandlerError answers it
// 400 INVALID_MARKDOWN (api/testdata/text-refusals.json, "a block id named on two blocks"). An
// insert that names an id the document holds is refused after its splice, docs/edits.go
// applyOperation `insert` (RepeatedBlockID, ErrInvalidOp on `markdown`), which writeHandlerError
// answers 400 INVALID_OP.
test("a write that names one block id on two blocks is refused as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const twice = await upload(writes, `# Plan\n\n${check("c1")}\n\n${check("c1", "Again.")}\n`);
  const repeated =
    'block id "c1" would name two blocks; give one of them another id, or omit {#c1} to have one minted';
  expect([twice.status, twice.body, twice.dispatchRefusal]).toEqual(
    refusedWith(400, "INVALID_MARKDOWN", `${notAProofDocument}${repeated}`)
  );
  expect(holds(writes, "plan-md")).toBe(false);
  const plan = await uploaded(writes, `# Plan\n\n${check("c1")}\n`);
  const edits = `/api/v1/artifacts/${plan.id}/edits`;
  const textPath = `/api/v1/artifacts/${plan.id}/text`;
  const before = served(writes, textPath).body;
  const inserted = await send(writes, "POST", edits, {
    ops: [{ op: "insert", after: "end", markdown: check("c1", "Again.") }],
    actor,
  });
  expect([inserted.status, inserted.body, inserted.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_OP",
      `operation 0: invalid document operation field "markdown": ${repeated}`
    )
  );
  // The refused insert stores nothing: the document's text and version are as before it.
  expect(served(writes, textPath).body).toEqual(before);
  expect(before).toMatchObject({ version: 1 });
});

// Catches: a `:::` line Dispatch reads as no typed block (a Pandoc fenced div, an opening line whose
// attributes it cannot read) stored, where Dispatch refuses the text, or refused with another
// status, code or words; such a line refused inside a fenced code block, where it is code; or a
// filing whose spec holds one given its key, which Dispatch leaves untaken. Dispatch's answer,
// which the case's parser gives (dispatch-blocks.go `seed`): pmdoc/directive.go
// unsupportedDirectiveParser opens on the line, and unsupportedDirectiveReason names it
// malformedDirectiveReason; pmdoc/refusals.go blockRefusal makes that an ErrSchema refusal,
// docs/tree.go uploadedInput names it ErrInvalidMarkdown, and api/handler_errors.go
// writeHandlerError answers it 400 INVALID_MARKDOWN, a spec's as an upload's (api/issue_create.go,
// docs/mutation.go SeedText).
test("a malformed ::: line is refused as Dispatch refuses it, and one in code is not", async () => {
  const writes = replay(capture, { at, filed: ["DEMO-30"] });
  const malformed = refusedWith(
    400,
    "INVALID_MARKDOWN",
    `${notAProofDocument}typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported`
  );
  for (const content of [
    "# Plan\n\n::: note\nA Pandoc div.\n:::\n",
    '# Plan\n\n:::plan_task{id=t1 steps="implementer reviewer"}\nOn Claude.\n:::\n',
  ]) {
    const sent = await upload(writes, content);
    expect([sent.status, sent.body, sent.dispatchRefusal]).toEqual(malformed);
  }
  expect(holds(writes, "plan-md")).toBe(false);
  const quoted = await uploaded(writes, "# Plan\n\n```md\n::: note\nA Pandoc div.\n:::\n```\n");
  expect(quoted.dispatchRefusal).toBeUndefined();
  const child = { project: "DEMO", title: "A child", actor };
  const spec = await send(writes, "POST", "/api/v1/issues", { ...child, spec: "::: note\n:::\n" });
  expect([spec.status, spec.body, spec.dispatchRefusal]).toEqual(malformed);
  const filed = await send(writes, "POST", "/api/v1/issues", child);
  expect([filed.status, Filed.parse(filed.body).key]).toEqual([201, "DEMO-30"]);
});

// Catches: a typed block no line closes stored at the top level of a text, as an upload or an
// edit's insert, where Dispatch refuses it, or refused with another status, code or words.
// Dispatch's answer, which the case's parser gives (dispatch-blocks.go `seed`, `edit`):
// pmdoc/refusals.go typedDirectiveRefusal refuses a typed block at the document's level that is not
// Closed (pmdoc/directive.go typedDirectiveParser.Continue closes one at a line of at least its
// colons); an upload answers it 400 INVALID_MARKDOWN (docs/tree.go uploadedInput,
// api/handler_errors.go writeHandlerError), an insert 400 INVALID_OP on its `markdown`
// (docs/edits.go applyOperation `insert`, parseFragmentInput, invalidMarkdownOp).
test("a typed block left open at the top level is refused as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const open = await upload(
    writes,
    '# Plan\n\n:::plan_task{#t1 steps="implementer reviewer"}\nOn Claude.\n'
  );
  expect([open.status, open.body, open.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_MARKDOWN",
      `${notAProofDocument}typed block "plan_task" is unclosed at document level`
    )
  );
  expect(holds(writes, "plan-md")).toBe(false);
  const inserted = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "insert", after: "end", markdown: ":::check{#c1}\nThe check.\n" }],
    actor,
  });
  expect([inserted.status, inserted.body, inserted.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_OP",
      `operation 0: invalid document operation field "markdown": ${notAProofDocument}typed block "check" is unclosed at document level`
    )
  );
  expect(served(writes, "/api/v1/artifacts/art-21/text").body).toMatchObject({
    markdown: "# Spec of DEMO-21\n\nThe first rule.\n",
    version: 1,
  });
});

// Catches: a typed block of a type the schema does not declare stored, as an upload or a retype,
// where Dispatch refuses it, or refused with other words than Dispatch's, which name the types the
// schema declares, or a retype to it refused for its block first. Dispatch's answer, which the
// case's parser gives (dispatch-blocks.go `seed`, `edit`): pmdoc/refusals.go typedDirectiveRefusal
// refuses it naming pmdoc/schema.go typedBlockNames (the words pmdoc/typed_blocks_test.go holds for
// this schema), answered 400 INVALID_MARKDOWN as above; pmdoc/retype.go RetypeBlock refuses a
// retype to it (ErrUnknownBlockType) before it looks its block up, which docs/edits.go
// applyOperation `retype` answers 400 INVALID_OP on its `type`.
test("a typed block of a type the schema does not declare is refused as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const note = await upload(writes, "# Notes\n\n:::note{#n1}\nA note.\n:::\n", "notes.md");
  expect([note.status, note.body, note.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_MARKDOWN",
      `${notAProofDocument}unknown typed block "note" (known types: ask, callout, check, decision, plan_role, plan_task, reading, requirement)`
    )
  );
  expect(holds(writes, "notes-md")).toBe(false);
  const retyped = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "retype", block: "nowhere", type: "note" }],
    actor,
  });
  expect([retyped.status, retyped.body, retyped.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_OP",
      'operation 0: invalid document operation field "type": outside Proof schema: unknown typed block "note"'
    )
  );
});

// Catches: a typed block that names an attribute its type does not declare stored, as an upload or
// as an edit's insert, where Dispatch refuses it: a refusal the stand-in's own copy of Dispatch's
// parser never made. Dispatch's answer, which the case's parser gives (dispatch-blocks.go `seed`,
// `edit`): pmdoc/node.go undeclaredAttributes, which validateTypedBlock runs on each typed block a
// parse makes, an ErrSchema refusal of an element this build does not know; an upload answers it
// 400 INVALID_MARKDOWN (docs/tree.go uploadedInput), an insert 400 INVALID_OP on its `markdown`
// (docs/edits.go invalidMarkdownOp).
test("a typed block naming an attribute its type does not declare is refused as Dispatch refuses it", async () => {
  const writes = replay(capture, { at });
  const colored = ':::plan_task{#t1 color="red" steps="implementer reviewer"}\nOn Claude.\n:::';
  const undeclaredAttribute = 'typed block "plan_task" does not declare attribute "color"';
  const sent = await upload(writes, `# Plan\n\n${colored}\n`);
  expect([sent.status, sent.body, sent.dispatchRefusal]).toEqual(
    refusedWith(400, "INVALID_MARKDOWN", `${notAProofDocument}${undeclaredAttribute}`)
  );
  expect(holds(writes, "plan-md")).toBe(false);
  const inserted = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
    ops: [{ op: "insert", after: "end", markdown: colored }],
    actor,
  });
  expect([inserted.status, inserted.body, inserted.dispatchRefusal]).toEqual(
    refusedWith(
      400,
      "INVALID_OP",
      `operation 0: invalid document operation field "markdown": ${notAProofDocument}${undeclaredAttribute}`
    )
  );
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
  const atCommit = replay([...capture, capturedAnswer(BLOCK_SCHEMA_ROUTE, caseSchema)], { at });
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

// Catches: a write the stand-in answered with a refusal Dispatch's own code made kept on its line of
// dispatch-writes.jsonl without the refusal, or as a write the stand-in refused, or a line of a
// write it stored given one.
test("the stand-in names on a write's line of dispatch-writes.jsonl the refusal Dispatch's own code made", async () => {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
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
      "answered" in line && line.answered,
      "status" in line && line.status,
      "dispatchRefusal" in line ? line.dispatchRefusal?.code : "none",
    ])
  ).toEqual([
    [true, 400, "INVALID_MARKDOWN"],
    [true, 201, "none"],
  ]);
});
