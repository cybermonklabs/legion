import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { answerErrors, routeOf } from "@legion/envoy-client/test/route-answers";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { bet992Refusal } from "./bet-992";
import { v1Routes, withV1Forms } from "./captured-v2";
import { capturedAnswer } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { declaredAt } from "./dispatch-v2";
import type { CapturedRead } from "./owner-cases-contracts";
import { RebuildCase, StagedCase } from "./rebuild-case";
import { isJson, type Json } from "./replay-values";
import { splitWorld } from "./split-world";

const fresh = temporaryDirectories("skill-scenarios-dispatch-v2");
const at = "2026-01-01T00:00:00Z";
const owner = { kind: "session", id: "ses-owner" };
const alice = { kind: "user", id: "alice" };
const token = `sha256:${"a".repeat(64)}`;

const spec = {
  created_at: at,
  created_by: owner,
  id: "art-1",
  issue_key: "DEMO-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "DEMO",
  ref_key: "DEMO-1/spec-md",
  session_id: null,
  slug: "spec-md",
  versions: [
    { authors: [owner], created_at: at, named: false, number: 1, size: 30, summary: null },
  ],
};
const ask = {
  anchor: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  answer: null,
  artifact_id: null,
  author: owner,
  block_id: null,
  created_at: at,
  edited_at: null,
  id: "ask-1",
  issue_key: "DEMO-1",
  kind: "decision",
  multiple: false,
  opened_event_id: 4,
  options: [{ id: "yes", label: "Yes" }],
  question: "Ship it?",
  state: "open",
  urgency: "blocking",
  waiting_on: "human",
};
const comment = {
  anchor: null,
  answers: null,
  artifact_id: null,
  ask_id: null,
  author: alice,
  body: "First.",
  created_at: at,
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "cmt-1",
  issue_key: "DEMO-1",
  mentions: [],
  reply_block: null,
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
};
const message = {
  author: alice,
  body: "Hello.",
  broadcast_id: null,
  created_at: at,
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "msg-1",
  in_reply_to: null,
  issue_key: "DEMO-1",
  reply_block: null,
  target: null,
};
const issue = {
  advances: [],
  advances_revision: 0,
  artifacts: [spec],
  assignee: null,
  blocked_by: [],
  blocks: ["DEMO-2"],
  children: [],
  claim: null,
  closed_at: null,
  comment_count: 1,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: at,
  created_by: owner,
  decisions_artifact_id: "",
  due_date: null,
  external_links: [],
  key: "DEMO-1",
  labels: [],
  last_seq: 3,
  needs: [],
  number: 1,
  open_asks: [ask],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "art-1",
  priority: null,
  priority_from: null,
  project: "DEMO",
  rank: "a",
  repo: null,
  resolved_priority: 2,
  resolved_repo: "cybermonklabs/legion",
  route: null,
  status: "todo",
  title: "Issue DEMO-1",
  updated_at: at,
  verification_artifact_id: "",
};
const blocks = [
  { from: 0, id: "b-1", references: { asks: 0, comments: 0 }, to: 6, token, type: "heading" },
];
const event = (seq: number) => ({
  actor: owner,
  artifact_id: null,
  created_at: at,
  id: 100 + seq,
  issue_key: "DEMO-1",
  notify: false,
  payload: {},
  project: "DEMO",
  seq,
  type: "issue.updated",
});
const handoff = (version: number) => ({
  author: owner,
  created_at: `2026-01-0${version}T00:00:00Z`,
  id: `hnd-${version}`,
  issue_key: "DEMO-1",
  phase: "implement",
  version,
});
const plan = {
  closed_at: at,
  duration_seconds: null,
  ended_at: null,
  experiment: null,
  failed_steps: 0,
  fixes: 0,
  issue: "DEMO-1",
  plan: null,
  ratings: [],
  set_model_steps: { off: 0, on: 0, unknown: 0 },
  started_at: null,
  title: "Issue DEMO-1",
  variant: null,
};

const recording: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-1", issue),
  capturedAnswer("/api/v1/issues/DEMO-1/artifacts", [spec]),
  capturedAnswer("/api/v1/issues/DEMO-1/artifacts/spec-md", spec),
  capturedAnswer("/api/v1/issues/DEMO-1/asks", [ask]),
  capturedAnswer("/api/v1/asks/ask-1", {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  }),
  capturedAnswer("/api/v1/issues/DEMO-1/comments", [comment]),
  capturedAnswer("/api/v1/comments/cmt-1", { comment, replies: [] }),
  capturedAnswer("/api/v1/issues/DEMO-1/messages", [{ message, replies: [] }]),
  capturedAnswer("/api/v1/issues/DEMO-1/events", [event(1), event(2), event(3)]),
  capturedAnswer("/api/v1/issues/DEMO-1/handoffs", [handoff(2), handoff(1)]),
  ...[1, 2].map((version) =>
    capturedAnswer(`/api/v1/handoffs/hnd-${version}`, {
      ...handoff(version),
      body: `handoff ${version}`,
    })
  ),
  capturedAnswer("/api/v1/artifacts/art-1", spec),
  capturedAnswer("/api/v1/artifacts/art-1/text?blocks=true", {
    asks: [],
    blocks,
    markdown: "# Spec\n",
    token,
    unsettled: false,
    version: 1,
  }),
  capturedAnswer("/api/v1/artifacts/art-1/versions/1?blocks=true", {
    ...spec.versions[0],
    blocks,
    markdown: "# Spec\n",
    sha256: "b".repeat(64),
  }),
  capturedAnswer("/api/v1/projects/DEMO/plans?limit=50", {
    issues: [plan],
    project: "DEMO",
    total: 1,
  }),
];

async function standIn(reads: readonly CapturedRead[], withheld: readonly string[] = []) {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    reads,
    withheld,
    at,
    session: "ses-run",
    issueReadCounts: true,
    onFault: ({ method, path: route, fault }) => {
      throw new Error(`the stand-in faulted on ${method} ${route}: ${fault}`);
    },
  });
  return {
    [Symbol.asyncDispose]: () => server.stop(true),
    get: async (route: string, init?: RequestInit) => {
      const answered = await fetch(new URL(route, server.url), init);
      const body: unknown = await answered.json();
      if (!isJson(body) && !Array.isArray(body)) throw new Error(`${route} answered no JSON`);
      return {
        status: answered.status,
        type: answered.headers.get("content-type"),
        cut: answered.headers.get(DISPATCH_AS_OF_HEADER),
        body,
      };
    },
    lines: () =>
      readFileSync(path.join(directory, "dispatch-reads.jsonl"), "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line): Json => JSON.parse(line)),
  };
}

const page = (items: readonly unknown[], limit = 50, total = items.length) => ({
  items,
  total,
  limit,
  offset: 0,
});
const { versions: _versions, ...specFacts } = spec;
const specV2 = {
  ...specFacts,
  latest_version: 1,
  latest_version_at: at,
  latest_version_size: 30,
  version_count: 1,
};
const askV2 = {
  ...ask,
  document: null,
  issue: { key: "DEMO-1", title: issue.title, status: "todo", assignee: null },
  priority: 2,
};
const {
  artifacts: _artifacts,
  blocks: _blocks,
  children: _children,
  comment_count: _count,
  open_asks: _asks,
  ...plain
} = issue;

const READS: readonly (readonly [v2: string, v1: string, answer: unknown])[] = [
  [
    "/api/v2/issues/DEMO-1?include=blocks,comment_count,open_asks,children",
    "/api/v1/issues/DEMO-1",
    { ...issue, artifacts: [specV2], open_asks: [askV2] },
  ],
  ["/api/v2/issues/DEMO-1?exclude=artifacts", "/api/v1/issues/DEMO-1", plain],
  ["/api/v2/issues/DEMO-1/artifacts", "/api/v1/issues/DEMO-1/artifacts", page([specV2])],
  [
    "/api/v2/issues/DEMO-1/artifacts?slug=spec-md&include=text",
    "/api/v1/issues/DEMO-1/artifacts/spec-md",
    page([{ ...specV2, markdown: "# Spec\n", token }]),
  ],
  ["/api/v2/issues/DEMO-1/asks", "/api/v1/issues/DEMO-1/asks", page([askV2])],
  [
    "/api/v2/asks/ask-1?include=thread",
    "/api/v1/asks/ask-1",
    { ...askV2, thread: { replies: [] } },
  ],
  ["/api/v2/issues/DEMO-1/comments", "/api/v1/issues/DEMO-1/comments", page([comment])],
  ["/api/v2/comments/cmt-1", "/api/v1/comments/cmt-1", { ...comment, replies: [] }],
  [
    "/api/v2/issues/DEMO-1/messages",
    "/api/v1/issues/DEMO-1/messages",
    page([{ ...message, replies: [] }]),
  ],
  [
    "/api/v2/issues/DEMO-1/events",
    "/api/v1/issues/DEMO-1/events",
    page([event(1), event(2), event(3)], 200),
  ],
  [
    "/api/v2/issues/DEMO-1/handoffs?include=body",
    "/api/v1/issues/DEMO-1/handoffs",
    page([
      { ...handoff(2), body: "handoff 2" },
      { ...handoff(1), body: "handoff 1" },
    ]),
  ],
  [
    "/api/v2/artifacts/art-1?include=text,blocks",
    "/api/v1/artifacts/art-1/text?blocks=true",
    { ...specV2, markdown: "# Spec\n", token, blocks },
  ],
  [
    "/api/v2/artifacts/art-1/versions/1?include=blocks",
    "/api/v1/artifacts/art-1/versions/1?blocks=true",
    { number: 1, markdown: "# Spec\n", blocks },
  ],
  ["/api/v2/projects/DEMO/plans?limit=50", "/api/v1/projects/DEMO/plans?limit=50", page([plan])],
];

test("a recording of /api/v1 reads answers each of them at /api/v2, in the /api/v2 form", async () => {
  await using server = await standIn(recording);
  const errors: string[] = [];
  for (const [v2, v1, answer] of READS) {
    const got = await server.get(v2);
    expect({ v2, status: got.status, body: got.body }).toMatchObject({
      v2,
      status: 200,
      body: answer as Json,
    });
    if (v2.includes("exclude=artifacts")) expect(got.body).not.toHaveProperty("artifacts");
    const route = routeOf("GET", v2.split("?")[0] ?? "") ?? v2;
    errors.push(...answerErrors(route, 200, got.body).map((error) => `${v2} ${error}`));
    expect((await server.get(v1)).status).toBe(200);
  }
  expect(errors).toEqual([]);
  expect(server.lines().map(({ path, status, captured }) => ({ path, status, captured }))).toEqual(
    READS.flatMap((read) => read.slice(0, 2)).map((path) => ({ path, status: 200, captured: true }))
  );
});

test("the block schema and an issue's comments, oldest first, are answered at both addresses", async () => {
  const schema = { types: [{ name: "plan_task", attributes: {} }] };
  const later = { ...comment, id: "cmt-2", body: "Second.", created_at: "2026-01-01T00:01:00Z" };
  await using server = await standIn([
    capturedAnswer("/api/v1/schema/blocks", schema),
    capturedAnswer("/api/v1/issues/DEMO-1/comments", [comment, later]),
  ]);
  const body = async (route: string) => (await server.get(route)).body;
  expect(await body("/api/v1/schema/blocks")).toEqual(schema);
  expect(await body("/api/v2/block-schema")).toEqual(schema);
  const comments = "issues/DEMO-1/comments";
  expect(await body(`/api/v1/${comments}`)).toEqual([comment, later]);
  expect(await body(`/api/v2/${comments}`)).toEqual(page([comment, later]));
  expect(await body(`/api/v2/${comments}?limit=1&offset=1`)).toEqual({
    items: [later],
    total: 2,
    limit: 1,
    offset: 1,
  });
});

test("the reads the skills name are answered from the addresses a recording holds, once the document declares them", async () => {
  const review = { id: "rev-2", artifact_id: "art-1", state: "approved", created_at: at };
  const answered = { ask_id: "ask-1", kind: "answer", at };
  const cut = "2026-01-02T00:00:00Z";
  const recorded = (rows: readonly unknown[]) => ({
    rows,
    total: rows.length,
    limit: 50,
    offset: 0,
  });
  const held = `project=DEMO&until=${cut}&through_token=no&limit=50&offset=0`;
  await using server = await standIn([
    capturedAnswer("/api/v1/issues/DEMO-1?referenced_by_count=none", issue),
    capturedAnswer("/api/v1/artifacts/art-1/reviews", [review, { ...review, id: "rev-1" }]),
    capturedAnswer("/api/v1/me/answers?limit=50&offset=0", recorded([answered])),
    capturedAnswer(`/api/v1/me/answers?${held}`, recorded([answered])),
    capturedAnswer(`/api/v1/me/reviews?${held}`, recorded([review])),
  ]);
  const body = async (route: string) => (await server.get(route)).body;
  expect(await body("/api/v2/issues/DEMO-1?exclude=artifacts")).toMatchObject({
    primary_artifact_id: "art-1",
  });
  expect(await body("/api/v2/artifacts/art-1/reviews?limit=200")).toEqual(
    page([review, { ...review, id: "rev-1" }], 200)
  );
  expect(await body("/api/v2/me/answers")).toEqual(page([answered]));
  for (const [name, row] of [
    ["answers", answered],
    ["reviews", review],
  ] as const) {
    const asked = (to: string) =>
      `/api/v2/me/${name}?project=DEMO&to=${to}&through_token=false&limit=50&offset=0`;
    const declared = declaredAt("GET", `/api/v2/me/${name}`)?.route[2].query;
    expect(await body(asked(cut))).toMatchObject(
      declared === undefined
        ? { code: "NO_ROUTE" }
        : declared.includes("to")
          ? page([row])
          : { code: "QUERY_KEY_UNKNOWN" }
    );
  }
});

test("a read at the case's cut is answered at /api/v2 as at /api/v1, and names the cut", async () => {
  await using server = await standIn(recording);
  for (const route of ["/api/v1/issues/DEMO-1/comments", "/api/v2/issues/DEMO-1/comments"]) {
    const plain = await server.get(route);
    expect(await server.get(`${route}?as_of=${at}`)).toEqual({ ...plain, cut: at });
    expect(plain).toMatchObject({ status: 200, cut: null });
  }
});

test("a page, a sort and a filter of /api/v2 are answered from the whole list the recording holds", async () => {
  await using server = await standIn(recording);
  const ids = async (route: string) => {
    const { body } = await server.get(route);
    return isJson(body) && Array.isArray(body.items)
      ? [body.total, ...body.items.map((item) => item.seq ?? item.version)]
      : body;
  };
  const issueRoute = "/api/v2/issues/DEMO-1";
  expect(await ids(`${issueRoute}/events?limit=2&offset=1`)).toEqual([3, 2, 3]);
  expect(await ids(`${issueRoute}/events?sort=-seq&limit=2`)).toEqual([3, 3, 2]);
  expect(await ids(`${issueRoute}/events?after=2`)).toEqual([1, 3]);
  expect(await ids(`${issueRoute}/events?before=3`)).toEqual([2, 2, 1]);
  expect(await ids(`${issueRoute}/handoffs?sort=version`)).toEqual([2, 1, 2]);
  expect(await ids(`${issueRoute}/handoffs?phase=review`)).toEqual([0]);
  expect(await ids(`${issueRoute}/artifacts?slug=plan-md`)).toEqual([0]);
});

test("a recorded query form that leaves nothing out answers the whole /api/v2 read, and a filter does not", async () => {
  const issueRoute = "/api/v1/issues/DEMO-1";
  await using server = await standIn([
    capturedAnswer(`${issueRoute}?versions=latest`, issue),
    capturedAnswer(`${issueRoute}/results?view=full`, { checks: [{ block_id: "build" }] }),
    capturedAnswer(`${issueRoute}/comments?author=ana`, [comment]),
  ]);
  const got = async (route: string) => (await server.get(`/api/v2/issues/DEMO-1${route}`)).body;
  expect(await got("")).toMatchObject({ key: "DEMO-1", artifacts: [specV2] });
  expect(await got("/checks")).toMatchObject({ items: [{ block_id: "build" }], total: 1 });
  expect(await got("/comments")).toMatchObject({ code: "REBUILD_NOT_CAPTURED" });
});

test("a recording of /api/v2 reads answers them at both addresses", async () => {
  await using recorded = await standIn(recording);
  const reads: CapturedRead[] = [];
  for (const [v2] of READS) reads.push(capturedAnswer(v2, (await recorded.get(v2)).body));
  const longer = { ...specV2, id: "art-9", latest_version: 5, version_count: 5 };
  reads.push(capturedAnswer("/api/v2/artifacts/art-9", longer));
  const formed = withV1Forms(reads);
  expect(withV1Forms(formed)).toEqual(formed);
  await using server = await standIn(formed);
  for (const [v2, v1] of READS) {
    expect({ v2, body: (await server.get(v2)).body }).toEqual({
      v2,
      body: (await recorded.get(v2)).body,
    });
    const want = (await recorded.get(v1)).body;
    const got = (await server.get(v1)).body;
    expect({ v1, status: 200, body: got }).toMatchObject({
      v1,
      body:
        v1 === "/api/v1/issues/DEMO-1/artifacts/spec-md" ? { id: "art-1" } : withoutVersions(want),
    });
  }
  for (const route of [
    "/api/v2/issues/DEMO-1?include=progress",
    "/api/v2/artifacts/art-9/versions",
  ])
    expect((await server.get(route)).body).toMatchObject({ code: "REBUILD_NOT_CAPTURED" });
});

function withoutVersions(value: unknown): Json {
  return JSON.parse(
    JSON.stringify(value, (member, held) =>
      member === "versions" || member === "sha256" ? undefined : held
    )
  );
}

test("a recorded /api/v2 list with a missing page gives no /api/v1 list", () => {
  const comments = "/api/v2/issues/DEMO-1/comments";
  const pages = [0, 1].map((offset) =>
    capturedAnswer(`${comments}?limit=1&offset=${offset}`, {
      items: [{ ...comment, id: `cmt-${offset}` }],
      total: 2,
      limit: 1,
      offset,
    })
  );
  expect(withV1Forms(pages.slice(1))).toEqual(pages.slice(1));
  expect(withV1Forms(pages).at(-1)).toEqual(
    capturedAnswer("/api/v1/issues/DEMO-1/comments", [
      { ...comment, id: "cmt-0" },
      { ...comment, id: "cmt-1" },
    ])
  );
});

test("a read /api/v2 refuses is refused in its form, and one the recording lacks is not captured", async () => {
  await using server = await standIn(
    [
      ...recording,
      {
        ...capturedAnswer("/api/v1/issues/DEMO-9", { code: "NOT_FOUND", error: "not found" }),
        status: 404,
      },
    ],
    ["/api/v1/issues/DEMO-3/comments"]
  );
  const refused: readonly (readonly [string, number, string, boolean])[] = [
    ["/api/v2/issues/DEMO-1?as_of=2025-12-31T00:00:00Z", 400, "QUERY_KEY_UNKNOWN", true],
    ["/api/v2/artifacts/art-1?blocks=true", 400, "QUERY_KEY_UNKNOWN", true],
    ["/api/v2/artifacts/art-1/text", 404, "NO_ROUTE", true],
    ["/api/v2/issues/DEMO-1/comments?limit=0", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/comments?offset=-1", 400, "INVALID_OFFSET", true],
    ["/api/v2/issues/DEMO-9", 404, "ISSUE_NOT_FOUND", true],
    ["/api/v2/issues/DEMO-2", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/issues/DEMO-3/comments", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/issues/DEMO-1/steps", 404, "REBUILD_NOT_CAPTURED", false],
  ];
  for (const [route, status, code] of refused) {
    const got = await server.get(route);
    expect({ route, ...got }).toMatchObject({
      route,
      status,
      type: "application/problem+json",
      body: { status, code, title: expect.any(String), detail: expect.any(String) },
    });
  }
  const write = { method: "POST", body: JSON.stringify({ body: "Noted." }) };
  expect(await server.get("/api/v2/issues/DEMO-1/comments", write)).toMatchObject({
    status: 403,
    type: "application/problem+json",
    body: { status: 403, code: "REBUILD_WRITE_RECORDED", detail: expect.any(String) },
  });
  expect(server.lines().map(({ path, captured, withheld }) => [path, captured, withheld])).toEqual(
    refused.map(([route, , , captured]) => [
      route,
      captured,
      route.includes("DEMO-3") ? true : undefined,
    ])
  );
});

test("a case takes /api/v2 paths for the reads it stages and holds", () => {
  const reads = RebuildCase.shape.dispatchReads;
  for (const [v2, v1] of [
    [
      "/api/v2/artifacts/art-1?include=text,blocks",
      [
        "/api/v1/artifacts/art-1",
        "/api/v1/artifacts/art-1/text",
        "/api/v1/artifacts/art-1/blocks",
        "/api/v1/artifacts/art-1/text?blocks=true",
      ],
    ],
    [
      "/api/v2/issues/DEMO-1/handoffs?phase=plan&sort=-version&limit=1&include=body",
      ["/api/v1/issues/DEMO-1/handoffs/plan/latest"],
    ],
    ["/api/v2/messages/msg-1", ["/api/v1/messages/msg-1"]],
    ["/api/v2/issues/DEMO-1/steps", []],
    ["/api/v2/issues/DEMO-1/tree", ["/api/v1/issues/DEMO-1/tree"]],
  ] as const) {
    const served = v1.every((route) => routeOf("GET", route.split("?")[0] ?? "") !== undefined);
    if (served && v1.length > 0) expect(reads.parse([v2])).toEqual([...v1]);
    else
      expect(() => reads.parse([v2])).toThrow(
        `${v2} has no /api/v1 read to capture at the case's time`
      );
  }
  const asTheyAre = ["/api/v1/issues/DEMO-1/comments", "/api/v2/me/inbox?state=unread"];
  expect(reads.parse(asTheyAre)).toEqual(asTheyAre);
  expect(StagedCase.shape.withheld.parse(["/api/v2/comments/cmt-1"])).toEqual([
    "/api/v2/comments/cmt-1",
    "/api/v1/comments/cmt-1",
  ]);
  const overridden = (path: string, answer: unknown) =>
    RebuildCase.safeParse({
      id: "override",
      issue: { key: "DEMO-1", repository: "sample/public-demo" },
      commit: "a".repeat(40),
      at,
      session: { path: "session.jsonl", entry: "entry-1" },
      world: {
        moment: "planning",
        role: "architect",
        steps: ["architect"],
        github: [],
        dispatch: [{ path, body: JSON.stringify(answer) }],
      },
    });
  const comments = "/api/v2/issues/DEMO-1/comments";
  expect(overridden(comments, page([comment])).data?.world.dispatch).toEqual([
    { path: "/api/v1/issues/DEMO-1/comments", body: JSON.stringify([comment]) },
  ]);
  expect(overridden("/api/v2/me/inbox?state=unread", page([])).data?.world.dispatch).toEqual([
    { path: "/api/v2/me/inbox?state=unread", body: JSON.stringify(page([])) },
  ]);
  expect(overridden(comments, page([comment], 50, 2)).error?.issues).toMatchObject([
    { message: `the Dispatch override of ${comments} gives no whole /api/v1 answer to stage` },
  ]);
});

test("a message a turn read at /api/v2 that holds a pasted run refuses its case", () => {
  const body = "Human: Start.\nAssistant: Started.\nHuman: Go on.\n";
  const route = "/api/v1/messages/msg-1";
  expect(
    bet992Refusal(
      [capturedAnswer(route, { message: { ...message, body }, replies: [] })],
      v1Routes("/api/v2/messages/msg-1")
    )
  ).toEqual({ path: route, why: "a post that holds a pasted run" });
});

test("a split case keeps no /api/v2 read of the children it turned into tasks", () => {
  const plan = { ...spec, id: "art-plan", name: "plan.md", primary: false, slug: "plan-md" };
  const child = { ...issue, key: "DEMO-2", title: "The child", artifacts: [], children: [] };
  const parent = {
    ...issue,
    artifacts: [spec, plan],
    children: [
      { key: "DEMO-2", status: "todo" },
      { key: "DEMO-3", status: "todo" },
    ],
    plan_artifact_id: "art-plan",
  };
  const answer = <T extends Pick<typeof issue, "artifacts">>({ artifacts, ...read }: T) => ({
    ...read,
    artifacts: artifacts.map(({ versions: _held, ...artifact }) => ({
      ...artifact,
      latest_version: 1,
    })),
  });
  const reads = [
    capturedAnswer("/api/v2/issues/DEMO-1?include=children", answer(parent)),
    capturedAnswer("/api/v2/issues/DEMO-2", answer({ ...child, primary_artifact_id: "" })),
    capturedAnswer("/api/v2/issues/DEMO-3", answer({ ...child, key: "DEMO-3" })),
    capturedAnswer("/api/v2/artifacts/art-plan?include=text", { ...plan, markdown: "# Plan\n" }),
    capturedAnswer("/api/v2/artifacts/art-1?include=text", { ...spec, markdown: "# Spec\n" }),
    capturedAnswer("/api/v2/block-schema", { types: [{ name: "plan_task" }] }),
  ];
  const { staged, tasks } = splitWorld(
    {
      case: "demo1",
      issue: "DEMO-1",
      owner: "DEMO-1",
      tree: "DEMO-1",
      plans: ["DEMO-1"],
      kind: "root",
      set: "split",
      links: [{ child: "DEMO-3", blocker: "DEMO-2" }],
    },
    {
      version: 1,
      id: "demo",
      issue: { key: "DEMO-1", repository: "sample/public-demo" },
      commit: "a".repeat(40),
      at,
      dispatch: withV1Forms(reads),
      withheld: [],
      world: { moment: "planning", role: "architect", steps: ["architect"], github: [] },
    }
  );
  expect(tasks.map(({ issue: key }) => key).sort()).toEqual(["DEMO-2", "DEMO-3"]);
  expect(staged.dispatch.map((read) => read.path)).toEqual([
    "/api/v1/issues/DEMO-1",
    "/api/v1/artifacts/art-plan",
    "/api/v1/artifacts/art-plan/text",
    "/api/v1/schema/blocks",
  ]);
});
