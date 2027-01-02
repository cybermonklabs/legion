import { afterEach, beforeAll, expect, test } from "bun:test";
import { mkdir, readFile } from "node:fs/promises";
import { DISPATCH_AS_OF_HEADER, DISPATCH_ASKS_HEADER } from "@legion/contracts/dispatch-api-limits";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { z } from "zod";
import type { DispatchBlocks } from "./dispatch-blocks";
import { captureDispatch, presentRead } from "./dispatch-capture";
import {
  builtParserCheck,
  dispatchIssue,
  documentsAtV2,
  repositoryParser,
  sentForDocument,
} from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import type { CapturedRead } from "./owner-cases-contracts";
import { capturedBody, caseWorldReads } from "./planning-capture";
import { rebuild } from "./rebuild";
import { RebuildCase, StagedCase } from "./rebuild-case";
import { ReplayWrites } from "./replay-writes";
import { onScenarioClock, PARSER_BUILD } from "./test-limit";

let parser: DispatchBlocks;
beforeAll(
  onScenarioClock(() => {
    parser = repositoryParser();
  }, PARSER_BUILD),
  965_000
);

const fresh = temporaryDirectories("skill-stage-reads");
const servers: Server<undefined>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});
const at = "2026-01-01T00:00:00Z";
const input = RebuildCase.parse({
  id: "planning-capture",
  issue: { key: "DEMO-21", repository: "cybermonklabs/legion" },
  commit: "c".repeat(40),
  at,
  session: { path: "/sessions/example.jsonl", entry: "task" },
  world: {
    role: "architect",
    moment: "planning",
    steps: ["implementer", "reviewer"],
    github: [],
    owner: "DEMO-20",
    plans: ["DEMO-21", "DEMO-22"],
    wrote: ["DEMO-24"],
    writes: "answered",
    filed: ["DEMO-22"],
  },
});
const markdown = "# Spec of DEMO-21\n\nThe first rule.\n";
const token = `sha256:${"a".repeat(64)}`;
const blocks = [
  { id: "b-dispatch-title", type: "heading", from: 0, to: 17 },
  { id: "b-dispatch-rule", type: "paragraph", from: 19, to: 34 },
];
const document = (id: string, kind = "doc") => ({
  id,
  kind,
  slug: "spec-md",
  name: "spec.md",
  versions: [{ number: 1 }],
});

function world(): Map<string, unknown> {
  const answers = new Map<string, unknown>();
  for (const [key, parent, artifacts] of [
    ["DEMO-21", "DEMO-20", [document("art-21"), document("file-21", "file")]],
    ["DEMO-20", "DEMO-1", [document("art-20")]],
    ["DEMO-24", "DEMO-2", [document("art-24")]],
    ["DEMO-1", null, [document("ancestor-document")]],
    ["DEMO-2", null, []],
  ] as const) {
    const route = `/api/v1/issues/${key}`;
    answers.set(
      route,
      dispatchIssue(key, parent, {
        artifacts,
        last_seq: 0,
        created_at: "2025-12-01T00:00:00Z",
      })
    );
    answers.set(`${route}/comments`, []);
    answers.set(`${route}/asks`, [{ id: `ask-${key}`, state: "answered" }]);
    answers.set(`${route}/artifacts`, artifacts);
    answers.set(`${route}/events?after=0&limit=10`, []);
    answers.set(`${route}/events`, []);
  }
  answers.set("/api/v1/issues/DEMO-99/comments", []);
  answers.set("/api/v1/issues/DEMO-99/asks", [{ id: "outside-ask", state: "open" }]);
  for (const id of ["art-21", "art-20", "art-24", "ancestor-document", "outside"]) {
    const route = `/api/v1/artifacts/${id}/text`;
    const text = { markdown, token, version: 1, asks: [] };
    answers.set(route, text);
    answers.set(`${route}?blocks=true`, { ...text, blocks });
  }
  answers.set("/api/v1/artifacts/file-21", document("file-21", "file"));
  answers.set("/api/v1/artifacts/file-21/versions/1", { markdown: "File content." });
  return answers;
}

async function stage(dispatchReads: string[] = []) {
  const directory = fresh();
  const answers = world();
  const requested: { route: string; at: string | null; asks: string | null }[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const cut = url.searchParams.get("as_of");
      url.searchParams.delete("as_of");
      const route = `${url.pathname}${url.search}`;
      requested.push({ route, at: cut, asks: request.headers.get(DISPATCH_ASKS_HEADER) });
      if (url.pathname === "/api/v2/projects/DEMO/plans") {
        return Response.json({ items: [], total: 0, limit: 20, offset: 0 });
      }
      const held = Object.fromEntries(answers);
      const answer = url.pathname.startsWith("/api/v2/") ? documentsAtV2(route, held) : held[route];
      return Response.json(answer ?? [], {
        headers: cut === null ? {} : { [DISPATCH_AS_OF_HEADER]: cut },
      });
    },
  });
  servers.push(server);
  let bundle: StagedCase | undefined;
  await rebuild(
    { ...input, dispatchReads },
    directory,
    {
      SKILL_REBUILD_AS_OF: "query",
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: fixtureSecret("dispatch"),
      HOME: directory,
    },
    {
      parser: async (commit) => builtParserCheck(commit),
      fetchCommits: async (_commits, repository) => {
        await mkdir(repository);
      },
      mainAt: async () => {
        throw new Error("unexpected read of main's history");
      },
      blockSchema: async () =>
        readFile(
          new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
          "utf8"
        ),
      dispatch: captureDispatch,
      present: async () => {
        throw new Error("unexpected read of Dispatch's present");
      },
      async *transcript() {
        yield JSON.stringify({
          type: "message",
          id: "task",
          timestamp: at,
          message: { role: "user", content: "Plan it." },
        });
      },
      repositoryId: async () => {
        throw new Error("unexpected GitHub read");
      },
      scan: async () => "clean",
      scanCredentials: async () => {
        throw new Error("unexpected credentials scan");
      },
      staging: {
        put: async (_object, file) => {
          bundle = StagedCase.parse(JSON.parse(await readFile(file, "utf8")));
        },
        delete: async () => {},
      },
      runJobs: async () => {},
    }
  );
  if (bundle === undefined) throw new Error("no staged bundle");
  return { bundle, requested };
}

// If this test fails because it is brittle, delete it.
test("the stage captures each followed document's blocks and each followed issue's asks at the turn start", async () => {
  const { bundle, requested } = await stage();
  const kept = [
    ...["art-21", "art-20", "art-24", "ancestor-document"].map(
      (id) => `/api/v1/artifacts/${id}/text?blocks=true`
    ),
    ...["DEMO-21", "DEMO-20", "DEMO-24", "DEMO-1", "DEMO-2"].map(
      (key) => `/api/v1/issues/${key}/asks`
    ),
  ];
  const added = requested.filter(
    ({ route }) => route.endsWith("?include=text%2Cblocks") || route.endsWith("/asks")
  );
  expect(added.map(({ route }) => route).sort()).toEqual(
    kept.flatMap((route) => sentForDocument(route, {})).sort()
  );
  for (const read of added) {
    expect(read.at).toBe(at);
    if (read.route.includes("?include=")) expect(read.asks).toBe("1");
  }
  for (const route of kept) {
    const captured = bundle.dispatch.find(({ path }) => path === route);
    expect({ route, body: capturedBody(captured) }).toEqual({ route, body: world().get(route) });
  }
  expect(requested.some(({ route }) => route.includes("file-21?include="))).toBe(false);
  expect(requested.some(({ route }) => /^\/api\/v[12]\/issues\/DEMO-22/.test(route))).toBe(false);
});

test("the stage captures each read issue's documents list and bare events, and each walked ancestor's documents' texts", async () => {
  const { bundle } = await stage();
  const keys = ["DEMO-21", "DEMO-20", "DEMO-24", "DEMO-1", "DEMO-2"];
  for (const route of [
    ...keys.flatMap((key) => [`/api/v1/issues/${key}/artifacts`, `/api/v1/issues/${key}/events`]),
    "/api/v1/artifacts/ancestor-document/text",
    "/api/v1/artifacts/ancestor-document/text?blocks=true",
  ]) {
    const captured = bundle.dispatch.find(({ path }) => path === route);
    expect({ route, body: capturedBody(captured) }).toEqual({ route, body: world().get(route) });
  }
});

test("the stage closes turn-specific reads over outside-fixed-set document blocks and issue asks", async () => {
  const reads = [
    "/api/v1/artifacts/outside/text",
    "/api/v1/issues/DEMO-99/comments",
    "/api/v1/artifacts/art-21/text",
  ];
  const { bundle, requested } = await stage(reads);
  for (const route of [
    "/api/v1/artifacts/outside/text?blocks=true",
    "/api/v1/issues/DEMO-99/asks",
  ]) {
    const [sent] = sentForDocument(route, {});
    expect(requested.filter((read) => read.route === sent)).toEqual([
      { route: sent ?? "", at, asks: route.includes("/text?") ? "1" : null },
    ]);
    const captured = bundle.dispatch.find(({ path }) => path === route);
    expect({ route, body: capturedBody(captured) }).toEqual({ route, body: world().get(route) });
  }
  expect(
    requested.filter(({ route }) => route === "/api/v2/artifacts/art-21?include=text%2Cblocks")
  ).toHaveLength(1);
  expect(requested.some(({ route }) => route === "/api/v1/issues/DEMO-99")).toBe(false);
  expect(requested.some(({ route }) => route === "/api/v2/artifacts/outside")).toBe(false);
});

function production(answers: Readonly<Record<string, unknown>>) {
  const sent: string[] = [];
  const present: string[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const cut = url.searchParams.get("as_of");
      url.searchParams.delete("as_of");
      const route = `${url.pathname}${url.search}`;
      sent.push(route);
      if (cut === null) present.push(route);
      const answer = answers[route];
      const headers: Record<string, string> = cut === null ? {} : { [DISPATCH_AS_OF_HEADER]: cut };
      if (answer instanceof Uint8Array)
        return new Response(answer, { headers: { ...headers, "content-type": "image/png" } });
      if (answer !== undefined) return Response.json(answer, { headers });
      const error = `no answer for ${url.pathname}`;
      return Response.json(
        { type: "about:blank", title: "Not Found", status: 404, error, code: "ARTIFACT_NOT_FOUND" },
        { status: 404, headers }
      );
    },
  });
  servers.push(server);
  const env = {
    SKILL_REBUILD_AS_OF: "query",
    DISPATCH_URL: server.url.origin,
    DISPATCH_TOKEN: fixtureSecret("dispatch"),
    HOME: fresh(),
  };
  return { sent, present, env };
}

const rowV2 = (id: string, slug: string, name: string, kind = "doc") => ({
  id,
  slug,
  name,
  kind,
  latest_version: 2,
  latest_version_at: at,
  latest_version_size: 7,
  version_count: 2,
  unsettled: null,
});
const versionsV2 = (id: string) => `/api/v2/artifacts/${id}/versions?limit=200&offset=0`;
const pageOf = (items: readonly unknown[], total = items.length) => ({ items, total });

test("a capture stores a list of documents whole, in the form of /api/v1, each with its versions", async () => {
  const versions = [{ number: 1 }, { number: 2 }];
  const list = "/api/v2/issues/DEMO-1/artifacts?limit=200";
  const { sent, env } = production({
    [`${list}&offset=0`]: pageOf([rowV2("art-1", "spec", "spec.md")], 2),
    [`${list}&offset=1`]: pageOf([rowV2("art-2", "dot-png", "dot.png", "image")], 2),
    [versionsV2("art-1")]: pageOf(versions),
    [versionsV2("art-2")]: pageOf(versions),
  });
  const route = "/api/v1/issues/DEMO-1/artifacts";
  const { answers } = await captureDispatch(env, [route, `${route}?versions=latest`], at);
  expect(answers.map(({ path, contentType }) => [path, contentType])).toEqual([
    [route, "application/json"],
    [`${route}?versions=latest`, "application/json"],
  ]);
  expect(capturedBody(answers[0])).toEqual([
    { id: "art-1", slug: "spec", name: "spec.md", kind: "doc", versions },
    { id: "art-2", slug: "dot-png", name: "dot.png", kind: "image", versions },
  ]);
  expect(capturedBody(answers[1])).toMatchObject([
    { id: "art-1", versions: [{ number: 2 }], version_count: 2 },
    { id: "art-2", versions: [{ number: 2 }], version_count: 2 },
  ]);
  expect(sent.every((route) => route.startsWith("/api/v2/"))).toBe(true);
});

test("a capture finds a document by its slug before one with that file name, and keeps a missing one as 404", async () => {
  const list = (slug: string) =>
    `/api/v2/projects/DEMO/artifacts?slug=${slug}&issue=none&limit=200&offset=0`;
  const { env } = production({
    [list("notes")]: pageOf([rowV2("art-3", "notes-2", "notes"), rowV2("art-4", "notes", "n.md")]),
    [list("n.md")]: pageOf([rowV2("art-4", "notes", "n.md")]),
    [list("none")]: pageOf([]),
    "/api/v2/artifacts/art-4?include=text": { ...rowV2("art-4", "notes", "n.md"), markdown: "N" },
  });
  const routes = ["notes", "n.md", "none"].map(
    (slug) => `/api/v1/projects/DEMO/artifacts/${slug}/text`
  );
  const { answers } = await captureDispatch(env, [...routes, "/api/v1/artifacts/gone"], at);
  expect(answers.slice(0, 2).map(capturedBody)).toEqual([
    { markdown: "N", unsettled: null, version: null },
    { markdown: "N", unsettled: null, version: null },
  ]);
  expect(answers.slice(2)).toEqual([
    {
      path: routes[2] ?? "",
      status: 404,
      contentType: "application/json",
      body: JSON.stringify({ error: "artifact not found", code: "ARTIFACT_NOT_FOUND" }),
    },
    {
      path: "/api/v1/artifacts/gone",
      status: 404,
      contentType: "application/json",
      body: JSON.stringify({
        error: "no answer for /api/v2/artifacts/gone",
        code: "ARTIFACT_NOT_FOUND",
      }),
    },
  ]);
});

test("a capture refuses the text of a picture, which has none", async () => {
  const { env } = production({
    "/api/v2/artifacts/art-5?include=text": rowV2("art-5", "dot-png", "dot.png", "image"),
  });
  await expect(captureDispatch(env, ["/api/v1/artifacts/art-5/text"], at)).rejects.toThrow(
    "Dispatch GET /api/v2/artifacts/art-5 answered no text"
  );
});

test("a capture reads a document's version at the cut, with its blocks where the read asks for them", async () => {
  const typed = [{ id: "b-1", type: "heading", from: 0, to: 6 }];
  const answer = {
    ...rowV2("art-8", "plan-md", "plan.md"),
    markdown: "# Plan\n",
    selected_version: { number: 1, created_at: at },
  };
  const { present, env } = production({
    "/api/v2/artifacts/art-8?version=1&include=text": answer,
    "/api/v2/artifacts/art-8?version=1&include=text%2Cblocks": { ...answer, blocks: typed },
  });
  const route = "/api/v1/artifacts/art-8/versions/1";
  const { answers } = await captureDispatch(env, [route, `${route}?blocks=true`], at);
  const version = { markdown: "# Plan\n", number: 1, created_at: at };
  expect(answers.map(capturedBody)).toEqual([version, { ...version, blocks: typed }]);
  expect(present).toEqual([]);
});

test("a capture keeps the bytes of a file that stood at the cut, and never a 404 for one removed since", async () => {
  const bytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0xff]);
  const picture = (number: number) => ({
    ...rowV2("art-9", "dot-png", "dot.png", "image"),
    selected_version: { number },
  });
  const { present, env } = production({
    "/api/v2/artifacts/art-9?version=1&include=text": picture(1),
    "/api/v2/artifacts/art-9?version=2&include=text": picture(2),
    "/api/v2/artifacts/art-9/versions/1": bytes,
  });
  const route = (number: number) => `/api/v1/artifacts/art-9/versions/${number}`;
  const { answers, uncaptured } = await captureDispatch(env, [route(1), route(2), route(3)], at);
  expect(answers).toMatchObject([
    {
      path: route(1),
      status: 200,
      contentType: "image/png",
      bodyBase64: Buffer.from(bytes).toString("base64"),
    },
    { path: route(3), status: 404 },
  ]);
  expect(uncaptured).toEqual([{ path: route(2), code: "AS_OF_NOT_SERVED" }]);
  expect(present).toEqual([1, 2].map((number) => `/api/v2/artifacts/art-9/versions/${number}`));
});

test("a capture finds an agent's file in the present list and reads it at the cut", async () => {
  const list = (slug: string) => `/api/v2/agents/ses-1/artifacts?slug=${slug}&limit=200&offset=0`;
  const row = rowV2("art-10", "dot-png", "dot.png", "image");
  const versions = [{ number: 1 }, { number: 2 }];
  const { present, env } = production({
    [list("dot-png")]: pageOf([row]),
    [list("none")]: pageOf([]),
    "/api/v2/artifacts/art-10": row,
    [versionsV2("art-10")]: pageOf(versions),
  });
  const files = "/api/v1/agents/ses-1/artifacts";
  const { answers, uncaptured } = await captureDispatch(
    env,
    [`${files}/dot-png`, `${files}/none`, files],
    at
  );
  expect(answers.map(({ path, status }) => [path, status])).toEqual([
    [`${files}/dot-png`, 200],
    [`${files}/none`, 404],
  ]);
  expect(capturedBody(answers[0])).toMatchObject({ id: "art-10", versions });
  expect(uncaptured).toEqual([{ path: files, code: "AS_OF_NOT_SERVED" }]);
  expect(present).toEqual([list("dot-png"), list("none")]);
});

test("a read of Dispatch's present finds a version by its document's slug at /api/v2", async () => {
  const version = { markdown: "# Plan\n", number: 2, created_at: at };
  const { sent, env } = production({
    "/api/v2/issues/DEMO-1/artifacts?slug=plan-md&limit=200&offset=0": pageOf([
      rowV2("art-6", "plan-md", "plan.md"),
    ]),
    "/api/v2/artifacts/art-6?version=2&include=text": {
      ...rowV2("art-6", "plan-md", "plan.md"),
      markdown: "# Plan\n",
      selected_version: { number: 2, created_at: at },
    },
  });
  const read = (number: number) =>
    presentRead(env, `/api/v1/issues/DEMO-1/artifacts/plan-md/versions/${number}`);
  expect(await read(2)).toEqual({ status: 200, body: JSON.stringify(version) });
  expect((await read(3)).status).toBe(404);
  expect(sent.every((route) => route.startsWith("/api/v2/"))).toBe(true);
});

test("the stage follows a document's text only from an artifact read Dispatch answered 200", () => {
  const artifact = (id: string, status: number): CapturedRead => ({
    path: `/api/v1/artifacts/${id}`,
    status,
    contentType: "application/json",
    body: JSON.stringify({ id, kind: "doc" }),
  });
  const reads = caseWorldReads(input, [artifact("answered", 200), artifact("unanswered", 404)]);
  expect(reads).toContain("/api/v1/artifacts/answered/text?blocks=true");
  expect(reads).not.toContain("/api/v1/artifacts/unanswered/text?blocks=true");
});

test("a staged blocks read names Dispatch's blocks and an edit anchored on those ids succeeds", async () => {
  const { bundle } = await stage();
  const writes = new ReplayWrites(bundle.dispatch, { at }, parser);
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads: bundle.dispatch,
    withheld: [],
    at,
    session: "ses-owner",
    writes,
    onFault(fault) {
      throw new Error(fault.fault);
    },
  });
  servers.push(server);
  const route = "/api/v1/artifacts/art-21";
  const read = await fetch(
    new URL(`${route}/text?blocks=true&as_of=${encodeURIComponent(at)}`, server.url)
  );
  expect(read.status).toBe(200);
  expect(read.headers.get(DISPATCH_AS_OF_HEADER)).toBe(at);
  expect(z.looseObject({ blocks: z.unknown() }).parse(await read.json()).blocks).toEqual(blocks);
  const listed = await fetch(new URL(`${route}/blocks`, server.url));
  const listedIds = z
    .array(z.looseObject({ id: z.string() }))
    .parse(await listed.json())
    .map((block) => block.id);
  expect(listedIds).toEqual(blocks.map(({ id }) => id));
  const edited = await fetch(new URL(`${route}/edits`, server.url), {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      ops: [{ op: "delete", block: "b-dispatch-rule" }],
      summary: "Remove the rule.",
      actor: { kind: "session", id: "ses-owner" },
    }),
  });
  expect(edited.status).toBe(200);
  expect(await edited.json()).toMatchObject({ applied: 1, changed: true });
  const after = await fetch(new URL(`${route}/text?blocks=true`, server.url));
  expect(await after.json()).toMatchObject({
    markdown: "# Spec of DEMO-21\n",
    version: 2,
    blocks: [{ id: "b-dispatch-title" }],
  });
});
