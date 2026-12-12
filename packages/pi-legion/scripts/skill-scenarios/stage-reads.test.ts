import { afterEach, beforeAll, expect, test } from "bun:test";
import { mkdir, readFile } from "node:fs/promises";
import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_ASKS_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { z } from "zod";
import type { DispatchBlocks } from "./dispatch-blocks";
import { captureDispatch } from "./dispatch-capture";
import { builtParserCheck, dispatchIssue, repositoryParser } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import type { CapturedRead } from "./owner-cases-contracts";
import { caseWorldReads } from "./planning-capture";
import { rebuild } from "./rebuild";
import { RebuildCase, StagedCase } from "./rebuild-case";
import { ReplayWrites } from "./replay-writes";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

/** The tests' parser (repositoryParser), built or opened in this file's beforeAll under one
 *  shared PARSER_BUILD allowance for the kept-build wait and any cold Go build after a holder dies.
 *  A run that selects no row of this file builds nothing. */
let parser: DispatchBlocks;
beforeAll(
  ...rowWithLimit(() => {
    parser = repositoryParser();
  }, PARSER_BUILD)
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

/** The same issue and document sets the stage already follows, including a file and an ancestor's
 *  document whose text it does not follow. The turn's own filing has no captured issue. */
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
  }
  answers.set("/api/v1/issues/DEMO-99/comments", []);
  answers.set("/api/v1/issues/DEMO-99/asks", [{ id: "outside-ask", state: "open" }]);
  for (const id of ["art-21", "art-20", "art-24", "outside"]) {
    const route = `/api/v1/artifacts/${id}/text`;
    const text = { markdown, token, version: 1, asks: [] };
    answers.set(route, text);
    answers.set(`${route}?blocks=true`, { ...text, blocks });
  }
  answers.set("/api/v1/artifacts/file-21/versions/1", { markdown: "File content." });
  return answers;
}

async function stage(dispatchReads: string[] = [], answers = world()) {
  const directory = fresh();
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
      if (url.pathname === "/api/v1/projects/DEMO/plans") {
        return Response.json({ issues: [], total: 0 });
      }
      const answer = answers.get(route);
      return answer instanceof Response
        ? answer
        : Response.json(answer ?? [], {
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
      blockSchema: async () =>
        readFile(
          new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
          "utf8"
        ),
      dispatch: captureDispatch,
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

// Catches missing reads, a present-time read, a lost blocks query, or a missing asks-reader header.
test("the stage captures each followed document's blocks and each followed issue's asks at the turn start", async () => {
  const { bundle, requested } = await stage();
  const added = requested.filter(
    ({ route }) => route.endsWith("?blocks=true") || route.endsWith("/asks")
  );
  expect(added.map(({ route }) => route).sort()).toEqual(
    [
      ...["art-21", "art-20", "art-24"].map((id) => `/api/v1/artifacts/${id}/text?blocks=true`),
      ...["DEMO-21", "DEMO-20", "DEMO-24", "DEMO-1", "DEMO-2"].map(
        (key) => `/api/v1/issues/${key}/asks`
      ),
    ].sort()
  );
  for (const read of added) {
    expect(read.at).toBe(at);
    if (read.route.includes("/text?")) expect(read.asks).toBe("1");
    const captured = bundle.dispatch.find(({ path }) => path === read.route);
    expect(captured).toMatchObject({ status: 200, body: JSON.stringify(world().get(read.route)) });
  }
  expect(requested.some(({ route }) => route.includes("ancestor-document/text"))).toBe(false);
  expect(requested.some(({ route }) => route.includes("file-21/text"))).toBe(false);
  expect(requested.some(({ route }) => route.startsWith("/api/v1/issues/DEMO-22"))).toBe(false);
});

// Catches an omitted historical kind refusing the issue, losing its other follow reads, or being
// treated as a document or a file. The same issue's known document must still be followed. Also
// catches a read answered from the run's writes dropping Dispatch-As-Of-Absent while the issue it
// serves still lacks the captured kind and role.
test("the stage keeps an issue's raw answer and other follow reads when an artifact kind is unknown", async () => {
  const answers = world();
  const issuePath = "/api/v1/issues/DEMO-21";
  const absent = "/artifacts/*/kind, /artifacts/*/role";
  const artifacts = [
    { id: "unknown-21", slug: "old-md", name: "old.md", versions: [{ number: 1 }] },
    document("art-21"),
    document("file-21", "file"),
  ];
  const issueBody = `${JSON.stringify(
    dispatchIssue("DEMO-21", "DEMO-20", {
      artifacts,
      last_seq: 17,
      created_at: "2025-12-01T00:00:00Z",
    }),
    null,
    2
  )}\n`;
  answers.set(
    issuePath,
    new Response(issueBody, {
      headers: {
        "content-type": "application/json",
        [DISPATCH_AS_OF_HEADER]: at,
        [DISPATCH_AS_OF_ABSENT_HEADER]: absent,
        "x-unrelated": "not-captured",
      },
    })
  );
  answers.set(`${issuePath}/artifacts`, artifacts);
  answers.set(`${issuePath}/events?after=7&limit=10`, []);
  const { bundle, requested } = await stage([], answers);
  expect(bundle.dispatch.find(({ path }) => path === issuePath)).toEqual({
    path: issuePath,
    status: 200,
    contentType: "application/json",
    asOfAbsent: absent,
    body: issueBody,
  });
  for (const route of [
    `${issuePath}/comments`,
    `${issuePath}/asks`,
    `${issuePath}/artifacts`,
    `${issuePath}/events?after=7&limit=10`,
    "/api/v1/issues/DEMO-20",
    "/api/v1/issues/DEMO-1/asks",
    "/api/v1/artifacts/art-21/text",
    "/api/v1/artifacts/art-21/text?blocks=true",
    "/api/v1/artifacts/file-21/versions/1",
  ]) {
    expect(requested.find((read) => read.route === route)?.at).toBe(at);
    expect(bundle.dispatch.find((read) => read.path === route)).toMatchObject({
      status: 200,
      body: JSON.stringify(answers.get(route)),
    });
  }
  expect(requested.some(({ route }) => route.includes("/unknown-21"))).toBe(false);
  const legacyRead = {
    path: "/api/v1/issues/DEMO-20",
    status: 200,
    // The fake answers it through Response.json, whose content type Bun writes with its charset.
    contentType: "application/json;charset=utf-8",
    body: JSON.stringify(answers.get("/api/v1/issues/DEMO-20")),
  };
  expect(bundle.dispatch.find(({ path }) => path === legacyRead.path)).toEqual(legacyRead);
  const writes = new ReplayWrites(bundle.dispatch, { at }, parser);
  const server = await dispatchReplayStandIn(fresh(), {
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
  for (const query of ["", `?as_of=${encodeURIComponent(at)}`]) {
    const replayed = await fetch(new URL(`${issuePath}${query}`, server.url));
    expect(replayed.status).toBe(200);
    expect(replayed.headers.get(DISPATCH_AS_OF_HEADER)).toBe(query === "" ? null : at);
    expect(replayed.headers.get(DISPATCH_AS_OF_ABSENT_HEADER)).toBe(absent);
    expect(await replayed.text()).toBe(issueBody);
    const legacy = await fetch(new URL(`${legacyRead.path}${query}`, server.url));
    expect(legacy.status).toBe(200);
    expect(legacy.headers.get(DISPATCH_AS_OF_HEADER)).toBe(query === "" ? null : at);
    expect(legacy.headers.get(DISPATCH_AS_OF_ABSENT_HEADER)).toBeNull();
    expect(await legacy.text()).toBe(legacyRead.body);
  }
  const updated = await fetch(new URL(issuePath, server.url), {
    method: "PATCH",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      title: "The run's title",
      actor: { kind: "session", id: "ses-owner" },
    }),
  });
  expect(updated.status).toBe(200);
  expect(updated.headers.get(DISPATCH_AS_OF_ABSENT_HEADER)).toBeNull();
  expect(await updated.json()).toMatchObject({ title: "The run's title" });
  const written = await fetch(new URL(`${issuePath}?as_of=${encodeURIComponent(at)}`, server.url));
  expect(written.status).toBe(200);
  expect(written.headers.get(DISPATCH_AS_OF_HEADER)).toBe(at);
  expect(written.headers.get(DISPATCH_AS_OF_ABSENT_HEADER)).toBe(absent);
  expect(await written.json()).toMatchObject({ title: "The run's title" });
});

test.each([null, 42])("a historical artifact kind of %j still refuses the issue", (kind) => {
  expect(() =>
    caseWorldReads(input, [
      {
        path: "/api/v1/issues/DEMO-21",
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ last_seq: 0, artifacts: [{ id: "invalid-kind", kind }] }),
      },
    ])
  ).toThrow("Dispatch GET /api/v1/issues/DEMO-21 answered no issue");
});

// Catches companion reads being restricted to fixed planning keys instead of the turn's own reads.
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
    expect(requested.filter((read) => read.route === route)).toEqual([
      { route, at, asks: route.includes("/text?") ? "1" : null },
    ]);
    expect(bundle.dispatch.find((read) => read.path === route)).toMatchObject({
      status: 200,
      body: JSON.stringify(world().get(route)),
    });
  }
  expect(
    requested.filter(({ route }) => route === "/api/v1/artifacts/art-21/text?blocks=true")
  ).toHaveLength(1);
  expect(requested.some(({ route }) => route === "/api/v1/issues/DEMO-99")).toBe(false);
  expect(requested.some(({ route }) => route === "/api/v1/artifacts/outside")).toBe(false);
});

// Catches a captured artifact read Dispatch answered otherwise than 200 read as the artifact, so
// a body that names a document's kind has the stage follow the text of an artifact Dispatch did
// not answer. The control is the same read answered 200.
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

// Catches a stage that leaves Dispatch's ids out, so an edit anchored on an earlier read misses.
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
