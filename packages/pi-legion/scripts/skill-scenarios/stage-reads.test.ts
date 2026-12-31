import { afterEach, beforeAll, expect, test } from "bun:test";
import { mkdir, readFile } from "node:fs/promises";
import { DISPATCH_AS_OF_HEADER, DISPATCH_ASKS_HEADER } from "@legion/contracts/dispatch-api-limits";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { z } from "zod";
import type { DispatchBlocks } from "./dispatch-blocks";
import { captureDispatch } from "./dispatch-capture";
import {
  builtParserCheck,
  dispatchIssue,
  repositoryParser,
  servedToday,
} from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import type { CapturedRead } from "./owner-cases-contracts";
import { caseWorldReads } from "./planning-capture";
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

const keptRoute = (route: string) =>
  route.replace("/api/v2/", "/api/v1/").replace("?include=text%2Cblocks", "/text?blocks=true");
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
  answers.set("/api/v1/artifacts/file-21/versions/1", { markdown: "File content." });
  return answers;
}

async function stage(dispatchReads: string[] = []) {
  const directory = fresh();
  const answers = Object.fromEntries(world());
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
      const answer = servedToday(answers, route);
      return Response.json(answer ?? { error: "not found", code: "NOT_FOUND" }, {
        status: answer === undefined ? 404 : 200,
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
  const added = requested.filter(
    ({ route }) => route.endsWith("?include=text%2Cblocks") || route.endsWith("/asks")
  );
  expect(added.map(({ route }) => route).sort()).toEqual(
    [
      ...["art-21", "art-20", "art-24", "ancestor-document"].map(
        (id) => `/api/v2/artifacts/${id}?include=text%2Cblocks`
      ),
      ...["DEMO-21", "DEMO-20", "DEMO-24", "DEMO-1", "DEMO-2"].map(
        (key) => `/api/v1/issues/${key}/asks`
      ),
    ].sort()
  );
  for (const read of added) {
    expect(read.at).toBe(at);
    if (read.route.includes("include=text")) expect(read.asks).toBe("1");
    const kept = keptRoute(read.route);
    const captured = bundle.dispatch.find(({ path }) => path === kept);
    expect(captured).toMatchObject({ status: 200, body: JSON.stringify(world().get(kept)) });
  }
  expect(requested.some(({ route }) => route.includes("file-21?include=text"))).toBe(false);
  expect(requested.some(({ route }) => route.startsWith("/api/v1/issues/DEMO-22"))).toBe(false);
});

test("the stage captures each read issue's documents list and bare events, and each walked ancestor's documents' texts", async () => {
  const { bundle } = await stage();
  const bodyAt = (route: string) => {
    const read = bundle.dispatch.find(({ path }) => path === route);
    return read?.status === 200 && "body" in read ? JSON.parse(read.body) : undefined;
  };
  const keys = ["DEMO-21", "DEMO-20", "DEMO-24", "DEMO-1", "DEMO-2"];
  for (const route of [
    ...keys.flatMap((key) => [`/api/v1/issues/${key}/artifacts`, `/api/v1/issues/${key}/events`]),
    "/api/v1/artifacts/ancestor-document/text",
    "/api/v1/artifacts/ancestor-document/text?blocks=true",
  ]) {
    expect({ route, body: bodyAt(route) }).toMatchObject({ route, body: world().get(route) });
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
    "/api/v2/artifacts/outside?include=text%2Cblocks",
    "/api/v1/issues/DEMO-99/asks",
  ]) {
    expect(requested.filter((read) => read.route === route)).toEqual([
      { route, at, asks: route.includes("include=text") ? "1" : null },
    ]);
    const kept = keptRoute(route);
    expect(bundle.dispatch.find((read) => read.path === kept)).toMatchObject({
      status: 200,
      body: JSON.stringify(world().get(kept)),
    });
  }
  expect(
    requested.filter(({ route }) => route === "/api/v2/artifacts/art-21?include=text%2Cblocks")
  ).toHaveLength(1);
  expect(requested.some(({ route }) => route === "/api/v1/issues/DEMO-99")).toBe(false);
  expect(requested.some(({ route }) => route === "/api/v2/artifacts/outside")).toBe(false);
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
