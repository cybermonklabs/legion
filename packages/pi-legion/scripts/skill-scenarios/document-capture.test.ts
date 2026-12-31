import { afterEach, expect, setDefaultTimeout, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER, DISPATCH_ASKS_HEADER } from "@legion/contracts/dispatch-api-limits";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { captureDispatch } from "./dispatch-capture";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { fileRowLimit } from "./test-limit";

setDefaultTimeout(fileRowLimit());

const fresh = temporaryDirectories("skill-document-capture");
const servers: Server<undefined>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const at = "2026-01-01T00:00:00Z";
const instant = "2025-12-01T00:00:00Z";
type Row = Readonly<Record<string, unknown>>;

const count = (length: number) => Array.from({ length }, (_, index) => index + 1);
const author = { kind: "session", id: "ses-owner" };
const version = (number: number): Row => ({
  number,
  named: false,
  summary: null,
  authors: [author],
  created_at: instant,
  size: number * 10,
});
const versionRows = (length: number) => count(length).map(version);
const document = (id: string, slug: string, versions: number, more: Row = {}): Row => ({
  id,
  issue_key: "DEMO-9",
  project: "DEMO",
  session_id: null,
  ref_key: `DEMO-9/${slug}`,
  kind: "doc",
  primary: false,
  slug,
  name: slug.replace(/-md$/, ".md"),
  created_by: author,
  created_at: instant,
  latest_version: versions,
  latest_version_at: instant,
  latest_version_size: versions * 10,
  version_count: versions,
  unsettled: null,
  ...more,
});
const comment = (id: string): Row => ({
  id,
  issue_key: "DEMO-9",
  artifact_id: "plan",
  author,
  body: "A comment.",
  anchor: null,
  reply_to: null,
  answers: null,
  ask_id: null,
  turn: null,
  resolved: false,
  resolved_by: null,
  resolved_at: null,
  edited_at: null,
  deleted_at: null,
  deleted_by: null,
  suggestion: null,
  created_at: instant,
  mentions: [],
  deliveries: [],
  reply_block: null,
});
const issue = { key: "DEMO-9", title: "Read documents", status: "todo", assignee: null };
const ask = (id: string): Row => ({
  id,
  issue_key: "DEMO-9",
  artifact_id: "plan",
  block_id: null,
  author,
  kind: "decision",
  question: "Ship it?",
  options: [],
  multiple: false,
  urgency: "blocking",
  anchor: null,
  state: "open",
  answer: null,
  created_at: instant,
  edited_at: null,
  asked_of: null,
  asked_of_by: null,
  asked_of_at: null,
  opened_event_id: 4,
  ref: `dispatch://DEMO-9/ask/${id}`,
  issue,
  document: null,
  priority: 2,
  last_reply: null,
  scope_artifact_id: "plan",
});
const event = (seq: number): Row => ({
  id: 100 + seq,
  issue_key: null,
  artifact_id: "doc-7",
  project: "DEMO",
  seq,
  type: "artifact.updated",
  actor: author,
  notify: false,
  created_at: instant,
  payload: {},
});

const plan = document("plan", "plan-md", 201);
const deleted = document("old", "old-md", 1, { deleted_at: instant });
const picture = document("picture", "shot-png", 1, { kind: "image" });
const projectDocuments = count(201).map((number) =>
  document(`doc-${number}`, `doc-${number}`, 1, { issue_key: null })
);
const live = {
  markdown: "# Plan\n",
  token: `sha256:${"a".repeat(64)}`,
  version: 201,
  unsettled: false,
  delete_count: 1,
  asks: [],
};
const blocks = [{ id: "h-1", type: "heading", from: 0, to: 6 }];
const pictureBytes = new Uint8Array([0x89, 0x50, 0xff, 0x00]);

const LISTS: Readonly<Record<string, readonly Row[]>> = {
  "/api/v2/issues/DEMO-8/artifacts": ["shared-1", "shared-2"].map((slug) =>
    document(slug, slug, 1, { name: "shared.md" })
  ),
  "/api/v2/issues/DEMO-9/artifacts": [plan, deleted, picture],
  "/api/v2/projects/DEMO/artifacts": projectDocuments,
  "/api/v2/artifacts/plan/versions": versionRows(201),
  "/api/v2/artifacts/picture/versions": versionRows(1),
  "/api/v2/artifacts/plan/comments": count(201).map((id) => comment(`c-${id}`)),
  "/api/v2/artifacts/plan/asks": count(3).map((id) => ask(`a-${id}`)),
  ...Object.fromEntries(
    projectDocuments.map(({ id }) => [`/api/v2/artifacts/${id}/versions`, versionRows(1)])
  ),
};
const BODIES: Readonly<Record<string, unknown>> = {
  "/api/v2/artifacts/plan": plan,
  "/api/v2/artifacts/plan?include=text": { ...plan, ...live },
  "/api/v2/artifacts/plan?include=text%2Cblocks": { ...plan, ...live, blocks },
  "/api/v2/artifacts/plan?include=blocks": { ...plan, blocks },
  "/api/v2/artifacts/plan/versions/2": { ...version(2), markdown: "# Plan\n" },
  "/api/v2/artifacts/plan/versions/2?include=blocks": {
    ...version(2),
    markdown: "# Plan\n",
    blocks,
  },
  "/api/v2/artifacts/doc-7/events?after=4&limit=200": {
    items: [event(5), event(6)],
    limit: 200,
    offset: 0,
    total: 2,
  },
  "/api/v2/artifacts/doc-7/events?before=7&limit=2&sort=-seq": {
    items: [event(6), event(5)],
    limit: 2,
    offset: 0,
    total: 6,
  },
  "/api/v1/issues/DEMO-9": { ...issue, priority: 2 },
};

function answerOf(url: URL): Response {
  const cut = url.searchParams.get("as_of");
  url.searchParams.delete("as_of");
  const headers: Record<string, string> = cut === null ? {} : { [DISPATCH_AS_OF_HEADER]: cut };
  const query = url.searchParams;
  const list = LISTS[url.pathname];
  if (list !== undefined) {
    const slug = query.get("slug");
    const reference = query.get("reference");
    const project = url.pathname.startsWith("/api/v2/projects/");
    if (project && query.get("issue") !== "none") return new Response(null, { status: 500 });
    if (query.has("versions")) return new Response(null, { status: 400 });
    const rows = list.filter(
      (row) =>
        (slug === null || row.slug === slug || row.name === slug) &&
        (reference === null || [row.id, row.slug, row.name].includes(reference)) &&
        (row.deleted_at === undefined || query.get("include_deleted") === "true")
    );
    const limit = Number(query.get("limit") ?? 50);
    const offset = Number(query.get("offset") ?? 0);
    if (limit > 200) return new Response(null, { status: 400 });
    const items = rows.slice(offset, offset + limit);
    return Response.json({ items, limit, offset, total: rows.length }, { headers });
  }
  if (url.pathname === "/api/v2/artifacts/picture/versions/1") {
    return new Response(pictureBytes, { headers: { ...headers, "content-type": "image/png" } });
  }
  const body = BODIES[`${url.pathname}${url.search}`];
  return body === undefined
    ? new Response(null, { status: 500 })
    : Response.json(body, { headers });
}

async function capture(paths: readonly string[]) {
  const requests: string[] = [];
  const asks: string[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const answer = answerOf(url);
      requests.push(`${url.pathname}${url.search}`);
      if (request.headers.get(DISPATCH_ASKS_HEADER) === "1") {
        asks.push(`${url.pathname}${url.search}`);
      }
      return answer;
    },
  });
  servers.push(server);
  const env = {
    SKILL_REBUILD_AS_OF: "query",
    DISPATCH_URL: server.url.origin,
    DISPATCH_TOKEN: fixtureSecret("dispatch"),
    HOME: fresh(),
  };
  return { requests, asks, ...(await captureDispatch(env, paths, at)) };
}

test("a capture reads documents on /api/v2 alone, each list to its end, and its replay answers what the server answered", async () => {
  const paths = [
    "/api/v1/issues/DEMO-9",
    "/api/v1/issues/DEMO-9/artifacts",
    "/api/v1/issues/DEMO-9/artifacts?versions=latest",
    "/api/v1/issues/DEMO-9/artifacts?include_deleted=true",
    "/api/v1/issues/DEMO-9/artifacts/plan-md",
    "/api/v1/issues/DEMO-9/artifacts/plan.md/text",
    "/api/v1/issues/DEMO-9/artifacts/none-md",
    "/api/v1/projects/DEMO/artifacts?unlinked=true",
    "/api/v1/artifacts/plan",
    "/api/v1/artifacts/plan/text",
    "/api/v1/artifacts/plan/text?blocks=true",
    "/api/v1/artifacts/plan/blocks",
    "/api/v1/artifacts/plan/versions/2",
    "/api/v1/artifacts/plan/versions/2?blocks=true",
    "/api/v1/artifacts/picture/versions/1",
    "/api/v1/artifacts/plan/comments",
    "/api/v1/artifacts/plan/asks",
    "/api/v1/artifacts/doc-7/events?after=4&limit=200",
    "/api/v1/artifacts/doc-7/events?before=7&limit=2&order=desc",
  ];
  const { answers, uncaptured, requests, asks } = await capture(paths);
  expect(uncaptured).toEqual([]);
  expect(answers.map((read) => read.path)).toEqual(paths);
  expect(requests.filter((route) => !route.startsWith("/api/v2/"))).toEqual([
    "/api/v1/issues/DEMO-9",
  ]);
  expect(new Set(requests).size).toBe(requests.length);
  expect(asks.sort()).toEqual([
    "/api/v2/artifacts/plan?include=text",
    "/api/v2/artifacts/plan?include=text%2Cblocks",
  ]);

  const replay = await dispatchReplayStandIn(fresh(), {
    issueReadCounts: true,
    reads: answers,
    withheld: [],
    at,
    session: "ses-owner",
    onFault(fault) {
      throw new Error(fault.fault);
    },
  });
  servers.push(replay);
  for (const route of [
    "/api/v2/issues/DEMO-9/artifacts?limit=200&offset=0",
    "/api/v2/issues/DEMO-9/artifacts?include_deleted=true&limit=200&offset=0",
    "/api/v2/issues/DEMO-9/artifacts?include_deleted=true&slug=plan-md&limit=200&offset=0",
    "/api/v2/issues/DEMO-9/artifacts?include_deleted=true&slug=none-md&limit=200&offset=0",
    "/api/v2/projects/DEMO/artifacts?issue=none&limit=200&offset=0",
    "/api/v2/projects/DEMO/artifacts?issue=none&limit=200&offset=199",
    "/api/v2/projects/DEMO/artifacts?issue=none&reference=doc-7&limit=200&offset=0",
    "/api/v2/artifacts/plan",
    "/api/v2/artifacts/plan?include=text",
    "/api/v2/artifacts/plan?include=blocks",
    "/api/v2/artifacts/plan?include=text%2Cblocks",
    "/api/v2/artifacts/plan/versions?limit=200&offset=0",
    "/api/v2/artifacts/plan/versions?limit=200&offset=199",
    "/api/v2/artifacts/plan/versions/2",
    "/api/v2/artifacts/plan/versions/2?include=blocks",
    "/api/v2/artifacts/plan/comments?limit=200&offset=199",
    "/api/v2/artifacts/plan/asks?limit=200&offset=0",
    "/api/v2/artifacts/doc-7/events?after=4&limit=200",
  ]) {
    const replayed = await fetch(new URL(route, replay.url));
    expect([route, replayed.status, await replayed.json()]).toEqual([
      route,
      200,
      await answerOf(new URL(route, "http://localhost")).json(),
    ]);
  }
  const named = "/api/v1/artifacts/doc-7/events?before=7&limit=2&order=desc";
  expect(await (await fetch(new URL(named, replay.url))).json()).toEqual([event(6), event(5)]);
  const bytes = await fetch(new URL("/api/v2/artifacts/picture/versions/1", replay.url));
  expect([bytes.headers.get("content-type"), await bytes.bytes()]).toEqual([
    "image/png",
    pictureBytes,
  ]);
});

test("a capture asks nothing for an old document route that answers at no cut, and names it uncaptured", async () => {
  const paths = [
    "/api/v1/artifacts/plan/spec-form",
    "/api/v1/projects/DEMO/artifacts/doc-1/summary",
    "/api/v1/block-links",
    "/api/v1/me/definitions",
  ];
  const { answers, uncaptured, requests } = await capture(paths);
  expect(answers).toEqual([]);
  expect(uncaptured).toEqual(paths.map((path) => ({ path, code: "AS_OF_NOT_SERVED" })));
  expect(requests).toEqual([]);
});

test("a capture keeps no answer for a name that two documents of an issue share", async () => {
  const path = "/api/v1/issues/DEMO-8/artifacts/shared.md";
  const { answers, uncaptured } = await capture([path]);
  expect({ answers, uncaptured }).toEqual({
    answers: [],
    uncaptured: [{ path, code: "ARTIFACT_REFERENCE_AMBIGUOUS" }],
  });
});
