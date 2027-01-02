import { expect, test } from "bun:test";
import { answerErrors, routeOf } from "@legion/envoy-client/test/route-answers";
import { capturedAnswer } from "./dispatch-fixtures";
import { STAND_INS } from "./dispatch-v2";
import {
  alice,
  askV2,
  at,
  blocks,
  comment,
  commentV2,
  event,
  handoff,
  issue,
  message,
  owner,
  page,
  plain,
  priorities,
  recording,
  specV2,
  standIn,
  token,
} from "./dispatch-v2-fixtures";
import { isJson, type Json } from "./replay-values";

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

test("the schema read is the recorded block schema with the recorded limits, or the run's own where none is recorded", async () => {
  const schema = { version: 26, nodes: [{ name: "doc" }], marks: [], types: [{ name: "check" }] };
  const blocks = capturedAnswer("/api/v1/schema/blocks", {
    ...schema,
    lens_kinds: [{ id: "map" }],
    store_types: [{ name: "check" }],
  });
  const limits = { ...STAND_INS.limits, block_units: 5, handoff_bytes: 8 };
  for (const [reads, held] of [
    [[blocks, capturedAnswer("/api/v1/limits", limits)], limits],
    [[blocks], STAND_INS.limits],
  ] as const) {
    await using server = await standIn([...reads]);
    const { status, body } = await server.get("/api/v2/schema");
    expect({ status, body }).toEqual({
      status: 200,
      body: {
        ...schema,
        lens_kinds: [],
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
    ask_id: "ask-1",
    ask_kind: "decision",
    ask_state: "answered",
    at,
    current: true,
    edited_at: null,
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
  expect(await body("/api/v2/me/answers")).toEqual(page([answered]));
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
    ask_id: "ask-1",
    ask_kind: "decision",
    ask_state: "answered",
    at,
    current: true,
    edited_at: null,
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

test("an answer keeps its recorded labels when the issue has different labels", async () => {
  const answer = {
    ask_id: "ask-1",
    ask_kind: "decision",
    ask_state: "answered",
    at,
    current: true,
    edited_at: null,
    kind: "answer",
    labels: ["Priority"],
    owner: { issue: { key: issue.key, title: issue.title } },
    question: "Ship it?",
    ref: "dispatch://DEMO-1/ask/ask-1",
  };
  await using server = await standIn([
    capturedAnswer("/api/v1/issues/DEMO-1", { ...issue, labels: ["Help"] }),
    capturedAnswer("/api/v1/me/answers?limit=50&offset=0", {
      rows: [answer],
      total: 1,
      limit: 50,
      offset: 0,
    }),
  ]);
  expect((await server.get("/api/v2/me/answers")).body).toEqual(page([answer]));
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
