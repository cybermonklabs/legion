import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { answerErrors, routeOf } from "@legion/envoy-client/test/route-answers";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { bet992Refusal, withheldRead } from "./bet-992";
import { v1Routes } from "./captured-v2";
import { capturedAnswer } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { declaredAt, STAND_INS } from "./dispatch-v2";
import { includedAt } from "./dispatch-v2-reads";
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
const commentV2 = { ...comment, broadcast_id: null, direct_session_id: null };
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
  open_asks: [{ ...ask, last_reply: null }],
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
  capturedAnswer("/api/v1/issues/DEMO-1/asks", [{ ...ask, last_reply: null }]),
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
  capturedAnswer("/api/v1/search/results?q=stale", {
    results: [],
    total: 0,
    reachable: 0,
    limit: 20,
    offset: 0,
    took_ms: 1,
    query: { operators: [], broadened: false },
    filters: { project: "DEMO" },
  }),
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
  last_reply: null,
  priority: null,
  ref: "dispatch://DEMO-1/ask/ask-1",
  scope_artifact_id: "art-1",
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
    page([{ ...specV2, markdown: "# Spec\n", token }], 20),
  ],
  ["/api/v2/issues/DEMO-1/asks", "/api/v1/issues/DEMO-1/asks", page([askV2])],
  [
    "/api/v2/asks/ask-1?include=thread",
    "/api/v1/asks/ask-1",
    { ...askV2, thread: { replies: [] } },
  ],
  ["/api/v2/issues/DEMO-1/comments", "/api/v1/issues/DEMO-1/comments", page([commentV2])],
  ["/api/v2/comments/cmt-1", "/api/v1/comments/cmt-1", { ...commentV2, replies: [] }],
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
  ...(
    [
      ["", [event(1), event(2), event(3)], 200, null],
      ["&after_seq=1&limit=1", [event(2)], 1, "&after_seq=2&limit=1"],
      ["&after_seq=9&limit=10", [], 10, null],
    ] as const
  ).map(
    ([query, items, limit, next]) =>
      [
        `/api/v2/events?issue=DEMO-1${query}`,
        "/api/v1/issues/DEMO-1/events",
        {
          items,
          total: null,
          limit,
          offset: 0,
          next: next === null ? null : `/api/v2/events?issue=DEMO-1${next}`,
        },
      ] as const
  ),
  [
    "/api/v2/search?q=stale",
    "/api/v1/search/results?q=stale",
    { items: [], total: 0, reachable: 0, offset: 0, next: null, filters: { project: ["DEMO"] } },
  ],
  [
    "/api/v2/issues/DEMO-1/handoffs?include=body",
    "/api/v1/issues/DEMO-1/handoffs",
    page(
      [
        { ...handoff(2), body: "handoff 2" },
        { ...handoff(1), body: "handoff 1" },
      ],
      20
    ),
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

test("the schema read is the recorded block schema with its whole lens kinds and the recorded limits, or the run's own where none is recorded", async () => {
  const schema = { version: 26, nodes: [{ name: "doc" }], marks: [], types: [{ name: "check" }] };
  const blocks = (lens_kinds: readonly object[]) =>
    capturedAnswer("/api/v1/schema/blocks", {
      ...schema,
      lens_kinds,
      store_types: [{ name: "check" }],
    });
  const source = { id: "src-1", ref: "dispatch://constraint/src-1" };
  const whole = {
    id: "map",
    ref: "dispatch://lens_kind/map",
    words: "map: where each part is",
    sources: [{ ...source, standard: "A standard", reference: "https://example.com/standard" }],
  };
  const limits = { ...STAND_INS.limits, block_units: 5, handoff_bytes: 8 };
  for (const [reads, held, kinds] of [
    [[blocks([whole]), capturedAnswer("/api/v1/limits", limits)], limits, [whole]],
    [[blocks([{ ...whole, sources: null }])], STAND_INS.limits, [{ ...whole, sources: null }]],
    [[blocks([whole, { id: "risk" }])], STAND_INS.limits, []],
    [[blocks([{ ...whole, sources: [source] }])], STAND_INS.limits, []],
  ] as const) {
    await using server = await standIn([...reads]);
    const { status, body } = await server.get("/api/v2/schema");
    expect({ status, body }).toEqual({
      status: 200,
      body: {
        ...schema,
        lens_kinds: kinds,
        limits: {
          ...held,
          file_bytes: STAND_INS.fileBytes,
          file_too_large: STAND_INS.fileTooLarge,
        },
      },
    });
    expect(answerErrors("GET /api/v2/schema", 200, body)).toEqual([]);
  }
});

test("the block schema, the priorities and an issue's comments are answered at both addresses, each in its form", async () => {
  const schema = { types: [{ name: "plan_task", attributes: {} }] };
  const stored = { ...schema, lens_kinds: [{ id: "map" }], store_types: [{ name: "plan_task" }] };
  const second = { id: "cmt-2", body: "Second.", created_at: "2026-01-01T00:01:00Z" };
  const later = { ...comment, ...second };
  const laterV2 = { ...commentV2, ...second };
  await using server = await standIn([
    capturedAnswer("/api/v1/schema/blocks", stored),
    capturedAnswer("/api/v1/issues/DEMO-1/comments", [comment, later]),
    capturedAnswer("/api/v1/priorities", {
      ...priorities,
      priority_work_parked: { ...priorities.priority_work_parked, issues: [] },
      work_under_no_priority: { ...priorities.work_under_no_priority, issues: [] },
    }),
  ]);
  const body = async (route: string) => (await server.get(route)).body;
  expect(await body("/api/v1/schema/blocks")).toEqual(stored);
  expect(await body("/api/v2/block-schema")).toEqual(schema);
  const { priorities: none, ...work } = priorities;
  expect(await body("/api/v2/priorities")).toEqual({ ...page(none), ...work });
  const comments = "issues/DEMO-1/comments";
  expect(await body(`/api/v1/${comments}`)).toEqual([comment, later]);
  expect(await body(`/api/v2/${comments}`)).toEqual(page([commentV2, laterV2]));
  expect(await body(`/api/v2/${comments}?limit=1&offset=1`)).toEqual({
    items: [laterV2],
    total: 2,
    limit: 1,
    offset: 1,
  });
});

test("the reads the skills name are answered from the addresses a recording holds", async () => {
  const review = {
    actor: alice,
    artifact_id: "art-1",
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: at,
    id: "rev-2",
    kind: "person",
    reason: null,
    state: "approved",
    version: 1,
  };
  const listedReview = {
    ...review,
    document: { id: "art-1", name: "Spec", project: "DEMO", slug: "spec" },
    project: "DEMO",
    ref: "dispatch://DEMO-1/artifact/spec@v1",
    root: "DEMO-1",
  };
  const answered = {
    answer: { user: "alice", selected: [], text: "Yes.", at },
    ask_id: "ask-1",
    ask_kind: "decision",
    ask_state: "answered",
    at,
    current: true,
    edited_at: null,
    event_id: 7,
    kind: "answer",
    labels: ["dispatch"],
    owner: { issue: { key: "DEMO-1", title: "Issue DEMO-1" } },
    question: "Ship it?",
    ref: "dispatch://DEMO-1/ask/ask-1",
  };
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
    capturedAnswer(`/api/v1/me/reviews?${held}`, recorded([listedReview])),
  ]);
  const body = async (route: string) => (await server.get(route)).body;
  expect(await body("/api/v2/issues/DEMO-1?exclude=artifacts")).toMatchObject({
    primary_artifact_id: "art-1",
  });
  expect(await body("/api/v2/artifacts/art-1/reviews?limit=200")).toEqual(
    page([review, { ...review, id: "rev-1" }], 200)
  );
  const unstated = { agreement: null, through_token: null, waiting_on_person: null };
  expect(await body("/api/v2/me/answers")).toEqual(page([{ ...answered, ...unstated }]));
  for (const [name, row] of [
    ["answers", answered],
    ["reviews", listedReview],
  ] as const) {
    expect(
      await body(`/api/v2/me/${name}?project=DEMO&to=${cut}&through_token=false&limit=50&offset=0`)
    ).toMatchObject(page([row]));
  }
});

test("a recorded row without labels is refused, unless it stands in no issue", async () => {
  const answer = {
    answer: { user: "alice", selected: [], text: "Yes.", at },
    ask_id: "ask-1",
    ask_kind: "decision",
    ask_state: "answered",
    at,
    current: true,
    edited_at: null,
    event_id: 7,
    kind: "answer",
    question: "Ship it?",
    ref: "dispatch://DEMO-1/ask/ask-1",
  };
  const thread = {
    kind: "comment",
    priority_from: null,
    ref: "dispatch://DEMO-1/comment/com-1",
    reply: { author: owner, created_at: at, first_line: "Yes.", id: "com-2", kind: "comment" },
    resolved_priority: null,
    subject: "Ship it?",
    thread_id: "com-1",
    unread: false,
    unread_count: 0,
  };
  const inIssue = { issue: { key: "DEMO-1", title: "Issue DEMO-1" } };
  const inDocument = { document: { name: "Guide", project: "DEMO", slug: "guide" } };
  const notRecorded = { issue: { key: "DEMO-2", title: "Issue DEMO-2" } };
  const labels = ["dispatch"];
  const read = async (address: string, recordedAt: string, rows: readonly unknown[]) => {
    await using server = await standIn([
      capturedAnswer("/api/v1/issues/DEMO-1", issue),
      capturedAnswer(recordedAt, { as_of: at, rows, total: rows.length }),
    ]);
    return await server.get(address);
  };
  const refused = { status: 404, body: { code: "REBUILD_NOT_CAPTURED" } };
  for (const [address, recordedAt, rowIn] of [
    ["/api/v2/me/answers", "/api/v1/me/answers", (held: object) => ({ ...answer, owner: held })],
    ["/api/v2/me/threads", "/api/v1/me/replies", (held: object) => ({ ...thread, ...held })],
  ] as const) {
    expect(
      await read(address, recordedAt, [
        { ...rowIn(inIssue), labels },
        { ...rowIn(notRecorded), labels: [] },
        rowIn(inDocument),
      ])
    ).toMatchObject({ status: 200, body: { items: [{ labels }, { labels: [] }, { labels: [] }] } });
    for (const row of [
      rowIn(inIssue),
      rowIn(notRecorded),
      { ...rowIn(inDocument), ...inIssue, owner: inDocument },
      null,
    ]) {
      expect(await read(address, recordedAt, [row])).toMatchObject(refused);
    }
  }
  const ofAnIssuesDocument = { ...answer, owner: inDocument, root: "DEMO-1" };
  expect(
    await read("/api/v2/me/answers", "/api/v1/me/answers", [ofAnIssuesDocument])
  ).toMatchObject(refused);
});

test("a read at the case's cut names the cut at both addresses, where the route takes a time", async () => {
  await using server = await standIn(recording);
  for (const route of [
    "/api/v1/issues/DEMO-1/comments",
    "/api/v2/issues/DEMO-1",
    "/api/v2/artifacts/art-1",
  ]) {
    const plain = await server.get(route);
    expect(await server.get(`${route}?as_of=${at}`)).toEqual({ ...plain, cut: at });
    expect(plain).toMatchObject({ status: 200, cut: null });
  }
  expect(await server.get("/api/v2/artifacts/art-1?as_of=2025-12-31T00:00:00Z")).toMatchObject({
    status: 404,
    body: { code: "REBUILD_NOT_CAPTURED" },
  });
  expect(await server.get(`/api/v2/issues/DEMO-1/comments?as_of=${at}`)).toMatchObject({
    status: 400,
    body: { code: "QUERY_KEY_UNKNOWN" },
  });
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
  const result = {
    actor: owner,
    check_artifact_id: "art-1",
    check_block_id: "build",
    check_issue_key: "DEMO-1",
    check_sha256: "",
    check_version: 1,
    commit_sha: "",
    created_at: at,
    excluded: 0,
    failed: 0,
    id: "res-1",
    issue_key: "DEMO-1",
    negative_control: "",
    observed: "It built.",
    role: "tester",
    run: "bun test",
    screenshots: [],
    session: "ses-owner",
    skipped: 0,
    surface: "cli",
    verdict: "pass",
  };
  const check = {
    artifact_id: "art-1",
    block_id: "build",
    compared_with: [],
    issue_key: "DEMO-1",
    negative_control: "",
    pass_stands: { answer: "no", reason: "no_result" },
    ref: "dispatch://DEMO-1/artifact/spec-md#build",
    results: [result],
    run: "bun test",
    sha256: "",
    surface: "cli",
    text: "It builds.",
    version: 1,
    when: "",
  };
  await using server = await standIn([
    capturedAnswer(`${issueRoute}?versions=latest`, issue),
    capturedAnswer(`${issueRoute}/results?view=full`, {
      issue: "DEMO-1",
      verification_artifact_id: "art-1",
      checks: [
        {
          ...check,
          compared_nothing: "no_pull_request_or_branch",
          results: [{ ...result, currency: "current" }],
        },
      ],
    }),
    capturedAnswer(`${issueRoute}/comments?author=ana`, [comment]),
  ]);
  const got = async (route: string) => (await server.get(`/api/v2/issues/DEMO-1${route}`)).body;
  expect(await got("")).toMatchObject({ key: "DEMO-1", artifacts: [specV2] });
  expect(await got("/checks")).toEqual({
    issue: "DEMO-1",
    items: [{ ...check, compared_nothing: "no_pull_request" }],
    limit: expect.any(Number),
    offset: 0,
    total: 1,
    verification_artifact_id: "art-1",
  });
  expect(await got("/comments")).toMatchObject({ code: "REBUILD_NOT_CAPTURED" });
});

test("a read recorded at /api/v2 is served as it was recorded, and gives no /api/v1 read", async () => {
  const recorded = { ...specV2, latest_version: 5, version_count: 5 };
  await using server = await standIn([
    capturedAnswer("/api/v2/artifacts/art-1", recorded),
    capturedAnswer("/api/v2/me/inbox", { items: [] }),
  ]);
  expect((await server.get("/api/v2/artifacts/art-1")).body).toEqual(recorded);
  expect((await server.get("/api/v2/me/inbox")).body).toEqual({ items: [] });
  expect((await server.get("/api/v1/artifacts/art-1")).body).toMatchObject({
    code: "REBUILD_NOT_CAPTURED",
  });
});

const replaced = (route: string, body?: unknown): CapturedRead[] => [
  ...recording.filter((read) => read.path !== route),
  ...(body === undefined ? [] : [capturedAnswer(route, body)]),
];
const issueRoute = "/api/v1/issues/DEMO-1";
const askThread = {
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
};
const documentAsks = "/api/v1/artifacts/art-1/asks";
const need = { issue: "DEMO-2", reference: "dispatch://DEMO-2/artifact/plan-md#b-1", task: "one" };
const counted = {
  ...issue,
  design_gates: [],
  plan_needs: [need],
  progress: { children: null, tasks: null },
  referenced_by_count: 3,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};
const events = (count: number) => Array.from({ length: count }, (_, seq) => event(seq + 1));
const priorities = {
  priorities: [],
  priority_work_parked: { count: 0, by_priority: {} },
  work_under_no_priority: { count: 0, by_project: {} },
};
const suggested = (accepted: boolean | null) => ({
  comment: { ...comment, suggestion: { accepted, replace_with: "Second." } },
  replies: [],
});
const issueRow = { ...counted, open_asks: 1 };
const laterIssueRow = { ...issueRow, key: "DEMO-2" };
const listed = { issues: [issueRow], total: 1, limit: 50, offset: 0 };
const openAsks = {
  as_of: at,
  asks: [{ ...ask, last_reply: null, ref: "/issues/DEMO-1/asks/ask-1" }],
  count: 1,
  waiting_on_agent: 0,
  waiting_on_human: 1,
};
const project = {
  created_at: at,
  gated_steps: [],
  key: "DEMO",
  name: "Demo",
  open_asks: 1,
  proven_sessions: false,
};

const refusal = (path: string, status: number, code: string, error: string): CapturedRead => ({
  ...capturedAnswer(path, { code, error }),
  status,
});
const ended = (path: string) => refusal(path, 410, "API_V1_ENDED", "it has ended");
const resolvedAsk = {
  ...ask,
  id: "ask-2",
  last_reply: null,
  resolution: { actor: owner, at, kind: "withdrawn", reason: "Decided elsewhere." },
  state: "resolved",
};
const GAPS: readonly {
  readonly read: string;
  readonly partial: readonly CapturedRead[];
  readonly whole?: readonly CapturedRead[];
  readonly answer?: Json;
}[] = [
  {
    read: "/api/v2/asks/ask-1",
    partial: replaced(issueRoute),
    whole: recording,
    answer: { issue: { key: "DEMO-1", title: "Issue DEMO-1", status: "todo", assignee: null } },
  },
  {
    read: "/api/v2/artifacts/art-1/asks",
    partial: [...replaced("/api/v1/asks/ask-1"), capturedAnswer(documentAsks, [ask])],
    whole: [
      ...replaced("/api/v1/asks/ask-1", {
        ...askThread,
        replies: [{ ...comment, ask_id: "ask-1", created_at: "2026-01-01T00:05:00Z" }],
      }),
      capturedAnswer(documentAsks, [ask]),
    ],
    answer: { items: [{ last_reply: { author: alice, created_at: "2026-01-01T00:05:00Z" } }] },
  },
  {
    read: "/api/v2/issues/DEMO-1/asks",
    partial: replaced(`${issueRoute}/asks`, [
      { ...ask, last_reply: null, opened_event_id: undefined },
    ]),
    whole: recording,
  },
  ...["design_gates", "plan_needs", "referenced_by_count"].map((include) => ({
    read: `/api/v2/issues/DEMO-1?include=${include}`,
    partial: recording,
    whole: replaced(issueRoute, counted),
    answer: { [include]: Object.entries(counted).find(([member]) => member === include)?.[1] },
  })),
  {
    read: "/api/v2/issues/DEMO-1?include=referenced_by_count",
    partial: replaced(issueRoute, { ...counted, referenced_by_count: null }),
  },
  {
    read: "/api/v2/issues/DEMO-1?include=blocks",
    partial: replaced(issueRoute, { ...issue, blocks: undefined }),
    whole: replaced(issueRoute, { ...issue, blocks: [] }),
    answer: { blocks: [] },
  },
  {
    read: "/api/v2/issues/DEMO-1",
    partial: replaced(issueRoute, { ...issue, artifacts: undefined }),
    whole: recording,
  },
  { read: "/api/v2/issues/DEMO-1?include=blocker_evidence", partial: recording },
  {
    read: "/api/v2/issues/DEMO-1",
    partial: replaced(issueRoute, { ...issue, blocked_by: ["DEMO-6", "DEMO-7"] }),
    whole: [
      ...replaced(issueRoute, { ...issue, blocked_by: ["DEMO-6", "DEMO-7"] }),
      capturedAnswer("/api/v1/issues/DEMO-6", { ...issue, key: "DEMO-6", status: "done" }),
      capturedAnswer("/api/v1/issues/DEMO-7", { ...issue, key: "DEMO-7" }),
    ],
    answer: { eligible: false, unmet_blockers: ["DEMO-7"] },
  },
  {
    read: "/api/v2/issues/DEMO-1?include=legion",
    partial: [
      ...recording,
      capturedAnswer(`${issueRoute}/legion`, { issue: "DEMO-1", configured: true, state: null }),
    ],
  },
  { read: "/api/v2/asks/ask-1?include=thread,mark", partial: recording },
  {
    read: "/api/v2/issues?include=steps",
    partial: [...recording, capturedAnswer("/api/v1/issues?limit=20&offset=0", listed)],
  },
  {
    read: "/api/v2/issues/DEMO-1/events",
    partial: replaced(`${issueRoute}/events`, events(200)),
    whole: replaced(`${issueRoute}/events`, events(199)),
    answer: { total: 199, limit: 200 },
  },
  {
    read: "/api/v2/issues/DEMO-1/events?exclude_types=issue.updated",
    partial: recording,
    whole: [...recording, capturedAnswer(`${issueRoute}/events?exclude_types=issue.updated`, [])],
    answer: { items: [], total: 0 },
  },
  {
    read: "/api/v2/issues/DEMO-1/events?exclude_types=issue.updated&exclude_types=comment.created",
    partial: [
      ...recording,
      capturedAnswer(
        `${issueRoute}/events?exclude_types=issue.updated&exclude_types=comment.created`,
        events(3)
      ),
    ],
  },
  {
    read: "/api/v2/issues?q=nothing-matches-this",
    partial: [
      ...recording,
      capturedAnswer("/api/v1/issues?q=nothing-matches-this", listed),
      capturedAnswer("/api/v1/issues?q=nothing-matches-this&limit=50", listed),
    ],
  },
  ...(
    [
      ["/api/v1/issues?limit=50", { ...listed, issues: [issueRow, laterIssueRow], total: 2 }],
      ["/api/v1/issues?limit=1", { ...listed, total: 2, limit: 1 }],
      ["/api/v1/issues?limit=1", [issueRow]],
    ] as const
  ).map(([path, more]) => ({
    read: "/api/v2/issues?limit=1",
    partial: [capturedAnswer(path, more)],
    whole: [capturedAnswer(path, listed)],
    answer: { items: [{ key: "DEMO-1" }], total: 1, limit: 1, next: null },
  })),
  {
    read: "/api/v2/issues?limit=1&offset=1",
    partial: [capturedAnswer("/api/v1/issues?limit=1", { ...listed, total: 2, limit: 1 })],
    whole: [
      capturedAnswer("/api/v1/issues?limit=50", {
        ...listed,
        issues: [issueRow, laterIssueRow],
        total: 2,
      }),
    ],
    answer: { items: [{ key: "DEMO-2" }], total: 2, offset: 1, next: null },
  },
  {
    read: "/api/v2/lens-kinds",
    partial: [ended("/api/v1/lens-kinds")],
  },
  {
    read: "/api/v2/artifacts/art-1/versions/1",
    partial: [...recording, ended("/api/v1/artifacts/art-1/versions/1")],
  },
  {
    read: "/api/v2/issues?ref=DEMO-1",
    partial: [...recording, ended("/api/v1/issues/resolve?ref=DEMO-1")],
  },
  {
    read: "/api/v2/issues/DEMO-1/messages",
    partial: [
      ...replaced(`${issueRoute}/messages`),
      refusal(`${issueRoute}/messages`, 400, "INVALID_QUERY", "a query of /api/v1"),
    ],
  },
  ...(
    [
      ["/issues/DEMO-1/asks", ask],
      ["/artifacts/art-1/asks", { ...ask, artifact_id: "art-1", issue_key: null }],
    ] as const
  ).map(([path, open]) => ({
    read: `/api/v2${path}?state=resolved`,
    partial: [
      ...replaced(`/api/v1${path}`),
      capturedAnswer(`/api/v1${path}?state=open`, [{ ...open, last_reply: null }]),
    ],
    whole: replaced(`/api/v1${path}`, [
      { ...open, last_reply: null },
      { ...open, ...resolvedAsk, artifact_id: open.artifact_id, issue_key: open.issue_key },
    ]),
    answer: { items: [{ id: "ask-2", state: "resolved" }], total: 1 },
  })),
  {
    read: "/api/v2/asks?from=2026-02-01T00:00:00Z",
    partial: [
      ...recording,
      capturedAnswer("/api/v1/asks/open", openAsks),
      capturedAnswer("/api/v1/asks/open?since=2026-02-01T00%3A00%3A00Z", openAsks),
    ],
  },
  {
    read: "/api/v2/asks",
    partial: replaced("/api/v1/asks/ask-1"),
    whole: [...recording, capturedAnswer("/api/v1/asks/open", openAsks)],
    answer: {
      count: 1,
      items: [{ id: "ask-1", ref: "dispatch://DEMO-1/ask/ask-1", scope_artifact_id: "art-1" }],
      total: 1,
    },
  },
  {
    read: "/api/v2/projects/DEMO/artifacts?slug=spec-md&issue=none&include_deleted=true",
    partial: [capturedAnswer("/api/v1/projects/DEMO/artifacts?include_deleted=true", [spec])],
    whole: [
      capturedAnswer("/api/v1/projects/DEMO/artifacts?include_deleted=true&unlinked=true", [
        { ...spec, id: "art-2", issue_key: null },
      ]),
    ],
    answer: { items: [{ id: "art-2" }], total: 1 },
  },
  {
    read: "/api/v2/comments/cmt-1/corrections",
    partial: [
      capturedAnswer("/api/v1/comments/cmt-1/history", {
        deleted_at: null,
        deleted_by: null,
        entries: [{ body: "Frist.", edited_at: at, edited_by: alice }],
      }),
    ],
    whole: [
      capturedAnswer("/api/v1/comments/cmt-1/history", {
        deleted_at: null,
        deleted_by: null,
        entries: [],
      }),
    ],
    answer: { items: [], total: 0 },
  },
  {
    read: "/api/v2/comments/cmt-1",
    partial: [capturedAnswer("/api/v1/comments/cmt-1", suggested(true))],
    whole: [capturedAnswer("/api/v1/comments/cmt-1", suggested(null))],
  },
  {
    read: "/api/v2/priorities?include=fault_issues",
    partial: [capturedAnswer("/api/v1/priorities", priorities)],
    whole: [
      capturedAnswer("/api/v1/priorities", {
        ...priorities,
        priority_work_parked: { ...priorities.priority_work_parked, issues: [] },
        work_under_no_priority: { ...priorities.work_under_no_priority, issues: [] },
      }),
    ],
    answer: { priority_work_parked: { issues: [] }, work_under_no_priority: { issues: [] } },
  },
  {
    read: "/api/v2/projects?include=default_assignee",
    partial: [
      capturedAnswer("/api/v1/projects", [project]),
      capturedAnswer("/api/v1/settings/project-default-assignees", []),
    ],
    whole: [
      capturedAnswer("/api/v1/projects", [project]),
      capturedAnswer("/api/v1/settings/project-default-assignees", [
        { project: "DEMO", assignee: "alice" },
      ]),
    ],
    answer: { items: [{ default_assignee: "alice" }] },
  },
  {
    read: "/api/v2/artifacts/art-1?include=text",
    partial: recording.filter(({ path }) => path.startsWith("/api/v1/artifacts/art-1/text")),
    whole: recording,
    answer: { name: "spec.md", markdown: "# Spec\n", unsettled: false },
  },
  { read: "/api/v2/artifacts/art-1?version=1", partial: recording },
  { read: "/api/v2/artifacts/art-1?include=text&version=1", partial: recording },
  { read: "/api/v2/artifacts/art-1?include=blocks,task_identities", partial: recording },
  {
    read: "/api/v2/artifacts/art-1/versions/1?include=blocks",
    partial: replaced("/api/v1/artifacts/art-1/versions/1?blocks=true", {
      ...spec.versions[0],
      markdown: "# Spec\n",
    }),
    whole: recording,
  },
];

test.each(GAPS.map((gap) => [gap.read, gap] as const))(
  "%s of which the capture holds a part is not captured, and the whole capture answers it",
  async (read, { partial, whole, answer }) => {
    await using lacking = await standIn(partial);
    expect((await lacking.get(read)).body).toMatchObject({
      code: "REBUILD_NOT_CAPTURED",
      status: 404,
    });
    if (whole === undefined) return;
    await using held = await standIn(whole);
    const { status, body } = await held.get(read);
    expect({ status, body }).toMatchObject({ status: 200, body: answer ?? {} });
    expect(answerErrors(routeOf("GET", read.split("?")[0] ?? "") ?? read, 200, body)).toEqual([]);
  }
);

test("each include value the document declares names a member of the route's answer", () => {
  interface Declared {
    readonly $ref?: string;
    readonly items?: Declared & { readonly enum?: readonly string[] };
    readonly properties?: Readonly<Record<string, Declared>>;
  }
  const { paths, components } = JSON.parse(
    readFileSync(
      new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url),
      "utf8"
    )
  );
  const members = (schema: Declared | undefined): Readonly<Record<string, Declared>> =>
    schema?.$ref === undefined
      ? (schema?.properties ?? {})
      : members(components.schemas[schema.$ref.split("/").at(-1) ?? ""]);
  const named: string[] = [];
  for (const [route, { get }] of Object.entries<Json>(paths)) {
    if (!isJson(get) || !Array.isArray(get.parameters)) continue;
    const includes = get.parameters.find(({ name }) => name === "include")?.schema.items.enum ?? [];
    if (includes.length === 0) continue;
    const body = members(
      Object(get.responses)["200"].content["application/json"].schema as Declared
    );
    for (const include of includes)
      for (const at of includedAt(include)) {
        const [first = "", ...rest] = at;
        const from = first in body ? body : members(body.items?.items);
        const held = rest.reduce<Declared | undefined>(
          (schema, member) => members(schema)[member],
          from[first]
        );
        named.push(`${route}?include=${include}`);
        expect({ route, include, declared: held !== undefined }).toEqual({
          route,
          include,
          declared: true,
        });
      }
  }
  expect(named).toContain("/api/v2/priorities?include=fault_issues");
});

test("an issue's decisions hold the entries and the open questions only where include asks for them", async () => {
  await using server = await standIn([
    capturedAnswer("/api/v1/issues/DEMO-1/decisions", {
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    }),
  ]);
  const page = { items: [], total: 0, limit: 50, offset: 0, document: null };
  const read = async (query: string) =>
    (await server.get(`/api/v2/issues/DEMO-1/decisions${query}`)).body;
  expect(await read("")).toEqual(page);
  expect(await read("?include=entries,open_questions")).toEqual({
    ...page,
    entries: [],
    open_questions: [],
  });
});

test("a member that no /api/v1 answer holds is derived from the capture, or stands in and keeps the answer whole", async () => {
  const who = {
    cut: null,
    kind: "agent",
    owner: "alice",
    project: null,
    scopes: ["read"],
    service: null,
    session: "ses-run",
    sign_in_required: false,
  };
  const limits = {
    approval_summary_units: 1,
    ask_options: 2,
    ask_question_units: 3,
    ask_units: 4,
    block_units: 5,
    document_bytes: 6,
    event_body_units: 7,
    handoff_bytes: 8,
    item_blocks: 9,
    request_bytes: 10,
  };
  const deleted = { ...spec, versions: [{ ...spec.versions[0], number: 4 }] };
  const ofDocument = {
    ...ask,
    artifact_id: "art-2",
    issue_key: null,
    last_reply: null,
  };
  const sent = { ...commentV2, id: "cmt-2", broadcast_id: "brd-1" };
  const { ask: _ask, ...unreplied } = askThread;
  const thread = { ...unreplied, replies: [comment, sent] };
  await using server = await standIn([
    capturedAnswer("/api/v1/issues?limit=50&offset=0", listed),
    capturedAnswer("/api/v1/issues/resolve?ref=DEMO-1", { key: "DEMO-1" }),
    capturedAnswer("/api/v1/events/log", [event(1)]),
    capturedAnswer(issueRoute, counted),
    capturedAnswer("/api/v1/whoami", who),
    capturedAnswer("/api/v1/limits", limits),
    capturedAnswer("/api/v1/artifacts/art-1", deleted),
    capturedAnswer("/api/v1/artifacts/art-1/references", {
      outgoing: [],
      referenced_by: [
        { kind: "artifact", id: "art-2", issue_key: null, project: "DEMO", excerpt: "See it." },
      ],
    }),
    capturedAnswer("/api/v1/artifacts/art-2", {
      ...spec,
      id: "art-2",
      issue_key: null,
      name: "notes.md",
      project: "DEMO",
      slug: "notes-md",
    }),
    capturedAnswer("/api/v1/artifacts/art-2/asks", [ofDocument]),
    capturedAnswer("/api/v1/artifacts/art-3", { ...spec, id: "art-3", kind: "image" }),
    capturedAnswer("/api/v1/comments/cmt-1", { comment, replies: [comment, sent] }),
    capturedAnswer("/api/v1/artifacts/art-1/comments", [comment, sent]),
    capturedAnswer("/api/v1/asks/ask-1", { ask, ...thread }),
    capturedAnswer(`${issueRoute}/asks?thread=1`, [{ ...ask, last_reply: null, thread }]),
  ]);
  const wanted: readonly (readonly [string, Json])[] = [
    ["/api/v2/issues", { items: [{ key: "DEMO-1", last_event_id: null }], total: 1, next: null }],
    [
      "/api/v2/issues?ref=DEMO-1",
      {
        items: [{ key: "DEMO-1", open_asks: 1, eligible: true, unmet_blockers: [] }],
        total: 1,
        next: null,
      },
    ],
    ["/api/v2/events", { items: [{ seq: 1 }], total: null }],
    ["/api/v2/me", { person: "alice", session: "ses-run", admin: false }],
    ["/api/v2/limit-set", { ...limits, file_bytes: 25 * 2 ** 20 }],
    ["/api/v2/artifacts/art-1", { latest_version: 4, version_count: 1, unsettled: null }],
    ["/api/v2/artifacts/art-3?include=text,blocks", { id: "art-3", kind: "image" }],
    ["/api/v2/artifacts/art-1/references", { items: [{ id: "art-2" }], total: 1 }],
    [
      "/api/v2/artifacts/art-2/asks",
      {
        items: [
          {
            document: { name: "notes.md", project: "DEMO", slug: "notes-md" },
            issue: null,
            ref: "dispatch://DEMO/artifact/notes-md/ask/ask-1",
          },
        ],
      },
    ],
    ["/api/v2/comments/cmt-1", { ...commentV2, replies: [commentV2, sent] }],
    ["/api/v2/artifacts/art-1/comments", { items: [commentV2, sent] }],
    ["/api/v2/asks/ask-1?include=thread", { thread: { replies: [commentV2, sent] } }],
    [
      "/api/v2/issues/DEMO-1/asks?include=thread",
      { items: [{ thread: { replies: [commentV2, sent] } }] },
    ],
  ];
  for (const [read, answer] of wanted) {
    const { status, body } = await server.get(read);
    expect({ read, status, body }).toMatchObject({ read, status: 200, body: answer });
    expect({
      read,
      errors: answerErrors(routeOf("GET", read.split("?")[0] ?? "") ?? read, 200, body),
    }).toEqual({
      read,
      errors: [],
    });
  }
});

test.each([
  [
    "a session whose token lost its project",
    {
      cut: "2026-11-19T08:30:00.123456Z",
      kind: "agent",
      owner: "ada@example.com",
      project: null,
      scopes: ["person", "read"],
      service: null,
      session: "ses-run",
      member_kind: "full",
      project_scope: "named",
      project_lost: true,
      sign_in_required: false,
      origins: ["https://dispatch.example.com", "https://old.example.com"],
    },
    {
      kind: "agent",
      person: "ada@example.com",
      session: "ses-run",
      service: null,
      project: null,
      project_scope: "named",
      project_lost: true,
      scopes: ["person", "read"],
      cut: "2026-11-19T08:30:00.123456Z",
      member_kind: "full",
      sign_in_required: false,
      admin: false,
      origins: ["https://dispatch.example.com", "https://old.example.com"],
    },
  ],
  [
    "a person's sign-in",
    { kind: "user", login: "ada@example.com", scopes: [], member_kind: "full" },
    {
      kind: "user",
      person: "ada@example.com",
      session: null,
      service: null,
      project: null,
      project_scope: null,
      scopes: [],
      cut: null,
      member_kind: "full",
      sign_in_required: false,
      admin: false,
    },
  ],
  [
    "an answer that names no scopes",
    { kind: "agent", owner: null },
    {
      kind: "agent",
      person: null,
      session: null,
      service: null,
      project: null,
      project_scope: null,
      scopes: null,
      cut: null,
      member_kind: null,
      sign_in_required: false,
      admin: false,
    },
  ],
])("GET /api/v2/me holds every member of the recorded whoami answer: %s", async (_, who, me) => {
  await using server = await standIn([capturedAnswer("/api/v1/whoami", who)]);

  const { status, body } = await server.get("/api/v2/me");

  expect({ status, body }).toEqual({ status: 200, body: me });
  expect(answerErrors("GET /api/v2/me", 200, body)).toEqual([]);
});

test("a read /api/v2 refuses is refused in its form, and one the recording lacks is not captured", async () => {
  await using server = await standIn(
    [
      ...recording,
      {
        ...capturedAnswer("/api/v1/issues/DEMO-9", { code: "NOT_FOUND", error: "not found" }),
        status: 404,
      },
      capturedAnswer("/api/v1/issues/DEMO-9/comments", []),
      {
        ...capturedAnswer("/api/v1/artifacts/art-9/versions/2", {
          code: "NOT_FOUND",
          error: "not found",
        }),
        status: 404,
      },
      {
        ...capturedAnswer("/api/v1/comments/first", {
          code: "COMMENT_ID_INPUT",
          error: "comment id must be a UUID",
        }),
        status: 400,
      },
      refusal(
        "/api/v1/issues/resolve?ref=nowhere",
        400,
        "INVALID_ISSUE_REF",
        "nowhere is no reference"
      ),
      refusal(
        "/api/v1/artifacts/art-7/asks",
        400,
        "ARTIFACT_LINKED",
        "use /api/v1/issues/DEMO-1/asks"
      ),
      refusal("/api/v1/artifacts/art-8/comments", 410, "ARTIFACT_DELETED", "it is deleted"),
    ],
    ["/api/v1/issues/DEMO-3/comments"]
  );
  const refused: readonly (readonly [string, number, string, boolean])[] = [
    ["/api/v2/issues/DEMO-1/handoffs?as_of=2025-12-31T00:00:00Z", 400, "QUERY_KEY_UNKNOWN", true],
    ["/api/v2/artifacts/art-1?blocks=true", 400, "QUERY_KEY_UNKNOWN", true],
    ["/api/v2/artifacts/art-1/text", 404, "NO_ROUTE", true],
    ["/api/v2/issues/DEMO-1/comments?limit=0", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/comments?offset=-1", 400, "INVALID_OFFSET", true],
    ["/api/v2/issues/DEMO-1?include=bogus", 400, "INVALID_QUERY", true],
    ["/api/v2/asks/ask-1?include=thread,bogus", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/asks?state=closed", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/events?sort=id", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/handoffs?include=body&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/artifacts?include=text,blocks&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues?include=steps&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/asks?include=thread&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/events?after=x", 400, "POSITION_INVALID", true],
    ["/api/v2/issues/DEMO-1/events?after=4", 400, "POSITION_INVALID", true],
    ["/api/v2/issues/DEMO-1/events?ids=101,abc", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/events?sort=seq&sort=seq", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/handoffs?phase=plan&phase=plan", 400, "INVALID_QUERY", true],
    ["/api/v2/projects/DEMO/plans?from=yesterday", 400, "INVALID_QUERY", true],
    ["/api/v2/artifacts/art-1/versions/9999", 404, "VERSION_NOT_FOUND", true],
    ["/api/v2/artifacts/art-1/versions/abc", 404, "VERSION_NOT_FOUND", true],
    ["/api/v2/artifacts/art-9/versions/2", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/comments/first", 404, "COMMENT_NOT_FOUND", true],
    ["/api/v2/issues?ref=nowhere", 400, "INVALID_ISSUE_REF", true],
    ["/api/v2/artifacts/art-7/asks", 400, "ARTIFACT_LINKED", true],
    ["/api/v2/artifacts/art-7/asks?include=thread", 400, "ARTIFACT_LINKED", true],
    ["/api/v2/artifacts/art-1/asks?include=thread", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/artifacts/art-8/comments", 410, "ARTIFACT_DELETED", true],
    ["/api/v2/issues/DEMO-9", 404, "ISSUE_NOT_FOUND", true],
    ["/api/v2/issues/DEMO-9/comments", 404, "ISSUE_NOT_FOUND", true],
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
  const detail = async (route: string) => (await server.get(route)).body;
  expect(await detail("/api/v2/issues/DEMO-1/asks?state=closed")).toMatchObject({
    detail: 'state takes all, open, answered, resolved; "closed" is none of them',
  });
  expect(await detail("/api/v2/artifacts/art-7/asks")).toMatchObject({
    detail: "use /api/v2/issues/DEMO-1/asks",
  });
  for (const [query, said] of [
    ["after=x", 'after reads this log\'s seq, an integer of 0 or more; "x" is none'],
    ["after=4", "after is 4, above this log's last seq, 3: no seq above it has been written"],
    ["ids=101,abc", "ids must be an integer of 1 or more"],
    ["sort=seq&sort=seq", "sort is given 2 times; it takes one value"],
  ])
    expect(await detail(`/api/v2/issues/DEMO-1/events?${query}`)).toMatchObject({ detail: said });
  expect(await detail("/api/v2/issues/DEMO-1/events?sort=id")).toMatchObject({
    detail: "sort takes one of seq, each ascending, or descending after a -",
  });
  expect(
    await detail("/api/v2/issues/DEMO-1/artifacts?include=blocks,text&limit=21")
  ).toMatchObject({
    detail:
      "limit must be one integer from 1 to 20 with include=text and include=blocks, which render each listed row",
  });
  const write = { method: "POST", body: JSON.stringify({ body: "Noted." }) };
  expect(await server.get("/api/v2/issues/DEMO-1/comments", write)).toMatchObject({
    status: 403,
    type: "application/problem+json",
    body: { status: 403, code: "REBUILD_WRITE_RECORDED", detail: expect.any(String) },
  });
  const trip = {
    body: JSON.stringify({ markdown: "# Plan" }),
    headers: { "content-type": "text/plain" },
  };
  expect(
    await server.get("/api/v2/markdown-round-trips", { method: "POST", ...trip })
  ).toMatchObject({ status: 415, body: { status: 415, code: "JSON_CONTENT_TYPE" } });
  const lines = server.lines().slice(0, refused.length);
  expect(lines.map(({ path, captured, withheld }) => [path, captured, withheld])).toEqual(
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
  for (const path of ["/api/v1/issues/DEMO-1/comments", "/api/v2/me/inbox?state=unread"])
    expect(overridden(path, []).data?.world.dispatch).toEqual([{ path, body: "[]" }]);
  expect(overridden("/api/v2/asks/ask-1", askV2).error?.issues).toMatchObject([
    {
      path: ["world", "dispatch"],
      message: "the Dispatch override of /api/v2/asks/ask-1 must name the /api/v1 read it replaces",
    },
  ]);
});

test("a document a case names at /api/v2 ends as the /api/v1 reads the pasted-run scan covers, though its route takes a time", () => {
  const read = "/api/v2/artifacts/art-1?include=text";
  expect(declaredAt("GET", "/api/v2/artifacts/art-1")?.route[2].query.has("as_of")).toBe(true);
  const staged = RebuildCase.shape.dispatchReads.parse([read]);
  const markdown = "Human: Start.\nAssistant: Started.\nHuman: Go on.\n";
  const reads = staged.map((route) => capturedAnswer(route, { markdown }));
  expect(reads.map((each) => [each.path, withheldRead(each)])).toContainEqual([
    "/api/v1/artifacts/art-1/text",
    "holds a pasted run",
  ]);
});

test("the /api/v1 reads a case stages for a /api/v2 read are enough to answer it", async () => {
  const { ask: _ask, ...thread } = askThread;
  const indexed = {
    blocks: [],
    indexed: true,
    item: {
      changed_at: null,
      changed_by: [],
      id: "cmt-1",
      kind: "comment",
      made_at: at,
      made_by: [owner],
      parent: null,
      parent_version: null,
    },
  };
  const held: readonly CapturedRead[] = [
    ...recording,
    ...["text", "blocks"].map((part) =>
      capturedAnswer(
        `/api/v1/artifacts/art-1/${part}`,
        part === "blocks" ? blocks : { asks: [], markdown: "# Spec\n", token, version: 1 }
      )
    ),
    capturedAnswer("/api/v1/artifacts/art-1/asks", [
      { ...ask, artifact_id: "art-1", issue_key: null, last_reply: null },
    ]),
    capturedAnswer("/api/v1/artifacts/art-1/references", { outgoing: [], referenced_by: [] }),
    capturedAnswer("/api/v1/asks/open", openAsks),
    capturedAnswer("/api/v1/comments/cmt-1/blocks", indexed),
    capturedAnswer("/api/v1/issues/DEMO-1", counted),
    capturedAnswer("/api/v1/issues/DEMO-1/asks?thread=1", [{ ...ask, last_reply: null, thread }]),
    capturedAnswer("/api/v1/issues/DEMO-1/decisions", {
      decisions: [],
      document: null,
      entries: [],
      open_questions: [{ ...ask, last_reply: null }],
    }),
    capturedAnswer("/api/v1/issues/DEMO-1/handoffs/implement/latest", {
      ...handoff(2),
      body: "handoff 2",
    }),
    capturedAnswer("/api/v1/issues/DEMO-1/results", {
      issue: "DEMO-1",
      verification_artifact_id: "art-1",
      checks: [],
    }),
    capturedAnswer("/api/v1/issues/resolve?ref=DEMO-1", { key: "DEMO-1" }),
    capturedAnswer("/api/v1/issues?limit=50", listed),
    capturedAnswer("/api/v1/messages/msg-1", { message, replies: [] }),
    capturedAnswer("/api/v1/messages/msg-1/blocks", indexed),
    capturedAnswer("/api/v1/priorities", priorities),
    capturedAnswer("/api/v1/projects", [project]),
    capturedAnswer("/api/v1/projects/DEMO/artifacts", [spec]),
    capturedAnswer("/api/v1/projects/DEMO/artifacts/spec-md", spec),
    capturedAnswer("/api/v1/projects/DEMO/artifacts/spec-md/text", {
      asks: [],
      markdown: "# Spec\n",
      token,
      version: 1,
    }),
    capturedAnswer("/api/v2/projects/DEMO/plans?limit=20", page([plan], 20)),
    capturedAnswer("/api/v1/settings/project-default-assignees", [
      { project: "DEMO", assignee: "alice" },
    ]),
  ];
  const issueAt = "/api/v2/issues/DEMO-1";
  const reads = [
    issueAt,
    `${issueAt}/artifacts`,
    `${issueAt}/artifacts?slug=spec-md`,
    `${issueAt}/asks`,
    `${issueAt}/asks?include=thread`,
    `${issueAt}/checks`,
    `${issueAt}/comments`,
    `${issueAt}/decisions?include=open_questions`,
    `${issueAt}/asks?state=resolved`,
    "/api/v2/events?issue=DEMO-1",
    "/api/v2/events?issue=DEMO-1&after_seq=1&limit=10",
    "/api/v2/events?issue=DEMO-1&sort=-id",
    `${issueAt}/events`,
    `${issueAt}/events?after=1&sort=-seq`,
    `${issueAt}/events?after=1&before=3`,
    `${issueAt}/events?sort=-seq`,
    `${issueAt}/handoffs`,
    `${issueAt}/handoffs?phase=implement&sort=-version`,
    `${issueAt}/handoffs?phase=implement&sort=-version&limit=1&include=body`,
    `${issueAt}/messages`,
    "/api/v2/artifacts/art-1",
    "/api/v2/artifacts/art-1?include=text,blocks",
    "/api/v2/artifacts/art-1/asks",
    "/api/v2/artifacts/art-1/asks?state=resolved",
    "/api/v2/artifacts/art-1/references?direction=out",
    "/api/v2/artifacts/art-1/versions",
    "/api/v2/artifacts/art-1/versions/1?include=blocks",
    "/api/v2/comments/cmt-1?include=blocks",
    "/api/v2/issues",
    "/api/v2/issues?ref=DEMO-1",
    "/api/v2/messages/msg-1?include=blocks",
    "/api/v2/priorities",
    "/api/v2/projects?include=default_assignee",
    "/api/v2/projects/DEMO/artifacts?slug=spec-md",
    "/api/v2/projects/DEMO/artifacts?slug=spec-md&issue=none&include=text",
    "/api/v2/projects/DEMO/plans?limit=20",
  ];
  const unanswered: unknown[] = [];
  for (const read of reads) {
    const staged = RebuildCase.shape.dispatchReads.parse([read]);
    const answers = held.filter(
      (each, index) =>
        staged.includes(each.path) && !held.slice(index + 1).some(({ path }) => path === each.path)
    );
    await using server = await standIn(answers);
    const { status, body } = await server.get(read);
    if (status !== 200) unanswered.push({ read, staged, status, body });
  }
  expect(unanswered).toEqual([]);
  for (const [read, needs] of [
    [`${issueAt}/handoffs?include=body`, "the body of each handoff"],
    ["/api/v2/issues?ref=https://github.com/acme/widgets/pull/1", "the issue"],
    ["/api/v2/projects/DEMO/artifacts?slug=spec-md&include=text", "the text of each document"],
    ["/api/v2/asks", "each ask and its issue"],
    ["/api/v2/artifacts/art-1/asks?include=thread", "the thread of each ask"],
  ] as const)
    expect(() => RebuildCase.shape.dispatchReads.parse([read])).toThrow(
      `${read} also needs ${needs}, which only its answer names`
    );
  for (const [read, key] of [
    ["/api/v2/issues?q=nothing-matches-this", "q"],
    ["/api/v2/issues?key=DEMO-2", "key"],
    ["/api/v2/projects/DEMO/artifacts?issue=DEMO-9", "issue"],
    ["/api/v2/projects/DEMO/artifacts?reference=out", "reference"],
    [
      `${issueAt}/events?exclude_types=issue.updated&exclude_types=comment.created`,
      "exclude_types",
    ],
    [`${issueAt}/events?ids=1&ids=2`, "ids"],
  ] as const)
    expect(() => RebuildCase.shape.dispatchReads.parse([read])).toThrow(
      `${read} needs ${key}, which the /api/v1 read it is made of ignores`
    );
});

test("a message a turn read at /api/v2 that holds a pasted run refuses its case", () => {
  const body = "Human: Start.\nAssistant: Started.\nHuman: Go on.\n";
  const thread = { message: { ...message, body }, replies: [] };
  for (const [read, held] of [
    ["messages/msg-1", thread],
    ["issues/DEMO-1/messages", [thread]],
  ] as const) {
    const route = `/api/v1/${read}`;
    expect(bet992Refusal([capturedAnswer(route, held)], v1Routes(`/api/v2/${read}`))).toEqual({
      path: route,
      why: "a post that holds a pasted run",
    });
  }
});

test("a split case keeps no /api/v2 read of the children it turned into tasks, and each row of the project's plans", () => {
  const plansRead = capturedAnswer(
    "/api/v2/projects/DEMO/plans?limit=20",
    page([plan, { ...plan, issue: "DEMO-2", title: "The child" }], 20)
  );
  const document = { ...spec, id: "art-plan", name: "plan.md", primary: false, slug: "plan-md" };
  const child = { ...issue, key: "DEMO-2", title: "The child", artifacts: [], children: [] };
  const parent = {
    ...issue,
    artifacts: [spec, document],
    children: [
      { key: "DEMO-2", status: "todo" },
      { key: "DEMO-3", status: "todo" },
    ],
    plan_artifact_id: "art-plan",
  };
  const reads = [
    capturedAnswer("/api/v1/issues/DEMO-1", parent),
    capturedAnswer("/api/v1/issues/DEMO-2", { ...child, primary_artifact_id: "" }),
    capturedAnswer("/api/v1/issues/DEMO-3", { ...child, key: "DEMO-3" }),
    capturedAnswer("/api/v1/artifacts/art-plan", document),
    capturedAnswer("/api/v1/artifacts/art-plan/text", { markdown: "# Plan\n" }),
    capturedAnswer("/api/v1/artifacts/art-1/text", { markdown: "# Spec\n" }),
    capturedAnswer("/api/v1/schema/blocks", { types: [{ name: "plan_task" }] }),
    capturedAnswer("/api/v2/issues/DEMO-2", { key: "DEMO-2" }),
    plansRead,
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
      dispatch: reads,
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
    "/api/v2/projects/DEMO/plans?limit=20",
  ]);
  expect(staged.dispatch.at(-1)).toEqual(plansRead);
});
