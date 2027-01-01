import { expect, test } from "bun:test";
import { join } from "node:path";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { datedDispatchSource } from "../dispatch-principal";
import {
  type DispatchTrace,
  dispatchSocketReader,
  earlierRecords,
  makeDatedDispatch,
  makeReplayDispatch,
  replayOperation,
  servedValue,
  verifyJudgeReads,
} from "../judge-replay";

const requestedAt = "2026-02-01T00:00:00Z";
const fixedAt = "2026-02-02T00:00:00Z";
const path = "/api/v1/issues/TEST-1";
const route = `${path}?as_of=${encodeURIComponent(requestedAt)}`;
const item = { question: "Keep the cache?", options: ["Keep", "Remove"] };
const answer = "The tested owner picked the second proposal to reduce disk use.";
const argument = "The requester recommends keeping it because the workload spikes.";

function dispatchFor(text = "Requested issue before edits.") {
  return makeReplayDispatch({
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [{ operation: path, at: requestedAt, value: { text } }],
  });
}

test("the Dispatch command serves only a certified dated read", () => {
  const dispatch = dispatchFor();
  expect(dispatch(["api", "--path", route])).toEqual({ text: "Requested issue before edits." });
  expect(() => dispatch(["api", "--path", path])).toThrow(/as_of/);
  expect(() => dispatch(["api", "--path", `${path}?as_of=${encodeURIComponent(fixedAt)}`])).toThrow(
    /later/
  );
  expect(() => dispatch(["api", "--method", "POST", "--path", route])).toThrow(/read/);
  expect(() => dispatch(["api", "--path", route.replace("TEST-1", "TEST-2")])).toThrow(
    /No dated version/
  );
});

test("the decision reader cannot use recorded owner history without a native cut proof", () => {
  const operation = "/api/v1/me/answers?limit=50&offset=0&project=TEST";
  const earlier = "2026-01-31T23:59:59Z";
  const page = { rows: [{ at: earlier, id: "prior-decision" }], total: 1, offset: 0 };
  const dispatch = makeReplayDispatch({
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [{ operation, at: earlier, value: page }],
  });
  expect(() =>
    dispatch(["api", "--path", `${operation}&until=${encodeURIComponent(earlier)}`])
  ).toThrow(/No dated version/);
  expect(() =>
    dispatch(["api", "--path", `${operation}&until=${encodeURIComponent(fixedAt)}`])
  ).toThrow(/later/);
  expect(() => dispatch(["api", "--path", `${path}?until=${encodeURIComponent(earlier)}`])).toThrow(
    /as_of/
  );
});

test("the same checks observe verdict disclosure in a packet, a tool response and the early argument", () => {
  const audit = (packet: unknown, value: unknown, at = fixedAt) =>
    verifyJudgeReads({
      caseId: "case-1",
      requestedAt,
      fixedAt,
      packet,
      dispatch: [],
      tools: [
        { name: "owner_proxy_facts", at: fixedAt, value },
        { name: "owner_proxy_argument", at, value: { argument } },
      ],
      answer: [answer],
      argument: [argument],
    });
  expect(audit(item, item)).toHaveLength(2);
  expect(() => audit({ ...item, leak: answer }, item)).toThrow(/case-1: owner's answer/);
  expect(() => audit(item, { earlier: answer })).toThrow(/owner_proxy_facts: owner's answer/);
  expect(() => audit(item, item, requestedAt)).toThrow(/before first verdict/);
  expect(() => audit(item, { ...item, note: argument })).toThrow(
    /owner_proxy_facts: asker's argument/
  );
  expect(() => audit(item, { as_of: "2026-02-01T00:00:01Z" })).toThrow(/later/);
});

test("trace auditing refuses a later source version or an early argument in the same millisecond", () => {
  const cut = "2026-04-01T05:00:00.123455Z";
  const fixed = "2026-04-02T05:00:00.123455Z";
  const input = {
    caseId: "cut",
    requestedAt: cut,
    fixedAt: fixed,
    packet: {},
    dispatch: [
      { operation: path, servedAt: cut, versionAt: "2026-04-01T05:00:00.123454Z", value: {} },
    ],
    tools: [{ name: "owner_proxy_argument", at: fixed, value: {} }],
    answer: [],
    argument: [],
  };
  expect(verifyJudgeReads(input)).toHaveLength(1);
  const dispatch = [{ ...input.dispatch[0], versionAt: "2026-04-01T05:00:00.123456Z" }];
  expect(() => verifyJudgeReads({ ...input, dispatch })).toThrow("a served Dispatch read");
  const tools = [{ ...input.tools[0], at: "2026-04-02T05:00:00.123454Z" }];
  expect(() => verifyJudgeReads({ ...input, tools })).toThrow(
    "argument served before first verdict"
  );
});

const target = "da37d004-a24a-48f3-bcb6-ba7cb57305c4";
const sibling = "7aef4293-1111-4222-8333-944455556666";
const supportAt = "2026-01-31T23:59:59.999Z";
const priorAnswer = { at: "2026-01-20T00:00:00Z", user: "owner@example.test", text: "Keep it." };
const targetAsk = { id: target, issue_key: "TEST-1", question: argument, answer: null };
const siblingAsk = {
  id: sibling,
  issue_key: "TEST-1",
  question: "Old cache?",
  created_at: "2026-01-19T00:00:00Z",
  options: [{ label: "Keep", description: "Keeps the cache." }],
  answer: priorAnswer,
};

test("the replay serves sibling asks and never the ask under judgement", () => {
  const asks = `/api/v1/issues/TEST-1/asks`;
  const search = replayOperation("/api/v1/search?q=cache&project=TEST&kind=ask");
  const reads = [
    { operation: asks, at: supportAt, value: [targetAsk, siblingAsk] },
    {
      operation: search,
      at: supportAt,
      value: {
        results: [
          { kind: "ask", id: target, ask: { id: target } },
          { kind: "comment", id: "c-9", reply_block: { node: `ask/${target}#b1` } },
          { kind: "ask", id: sibling, ask: { id: sibling, answer: priorAnswer } },
        ],
      },
    },
  ];
  const at = `as_of=${encodeURIComponent(supportAt)}`;
  const open = makeReplayDispatch({ askedAt: supportAt, whoami: {}, reads });
  expect(JSON.stringify(open(["api", "--path", `${asks}?${at}`]))).toContain(argument);
  const withheld = makeReplayDispatch({
    askedAt: supportAt,
    whoami: {},
    reads,
    withheld: [target],
  });
  expect(withheld(["api", "--path", `${asks}?${at}`])).toEqual([siblingAsk]);
  expect(withheld(["api", "--path", `/api/v1/search?kind=ask&project=TEST&q=cache&${at}`])).toEqual(
    { results: [{ kind: "ask", id: sibling, ask: { id: sibling, answer: priorAnswer } }] }
  );
  for (const route of [`/api/v1/asks/${target}`, `/api/v1/asks/${target}/comments`]) {
    expect(() => withheld(["api", "--path", `${route}?${at}`])).toThrow(/withheld/);
  }
  expect(servedValue({ ask: targetAsk }, [target])).toEqual({ withheld: true });
  expect(servedValue({ first: targetAsk, total: 2 }, [target])).toEqual({ total: 2 });
  expect(servedValue(targetAsk, [target])).toEqual({ withheld: true });
  expect(servedValue({ ask: siblingAsk }, [])).toEqual({ ask: siblingAsk });
});

test("a dated tape miss reaches the dated source, and only a checked answer reaches the judge", async () => {
  const asks = "/api/v1/issues/TEST-1/asks";
  const at = `as_of=${encodeURIComponent(supportAt)}`;
  const search = "/api/v1/search?kind=ask&project=TEST&q=retention";
  const history = `/api/v1/me/answers?limit=50&project=TEST&until=${encodeURIComponent(supportAt)}`;
  const page = { rows: [{ at: priorAnswer.at, id: sibling }], total: 1 };
  const answered = { ask: { ...siblingAsk, answer: { ...priorAnswer, text: answer } } };
  const answers: Record<string, unknown> = {
    [`${search}&${at}`]: {
      results: [
        { kind: "ask", id: target, ask: targetAsk },
        { kind: "ask", id: sibling, ask: siblingAsk },
      ],
    },
    [history]: page,
    [`/api/v1/issues/TEST-7?${at}`]: { key: "TEST-7", description: answer },
    [`/api/v1/issues/TEST-8?${at}`]: {
      key: "TEST-8",
      asks: [{ id: "a-later", created_at: requestedAt, question: "Later?" }],
    },
    [`/api/v1/asks/${sibling}?${at}`]: answered,
  };
  const data = {
    askedAt: supportAt,
    whoami: {},
    reads: [{ operation: asks, at: supportAt, value: [targetAsk, siblingAsk] }],
    withheld: [target],
  };
  const guarded = {
    target: { id: target, issue: "TEST-1" },
    answer: [answer],
    argument: [argument],
    labels: ["Remove"],
  };
  const sent: string[] = [];
  const rows: DispatchTrace[] = [];
  const dated = makeDatedDispatch(data, {
    ...guarded,
    log: (row) => rows.push(row),
    readAt: async (path) => {
      sent.push(path);
      if (path in answers) return answers[path];
      throw new Error(`HTTP 404 for ${path}`);
    },
  });
  const read = (path: string) => dated.serve(["api", "--path", path]);

  expect(await read(`${asks}?${at}`)).toEqual([siblingAsk]);
  expect(await read(`/api/v1/search?q=retention&project=TEST&kind=ask&${at}`)).toEqual({
    results: [{ kind: "ask", id: sibling, ask: siblingAsk }],
  });
  expect(await read(history)).toEqual(page);
  expect(sent).toEqual([`${search}&${at}`, history]);
  for (const [path, refused] of [
    [`${search}&as_of=${encodeURIComponent(fixedAt)}`, /later than the decision request/],
    [`/api/v1/asks/${target}?${at}`, /withheld/],
    [`/api/v1/issues/TEST-1/../../asks/${target}?${at}`, /canonical path/],
    ["/api/v1/issues/TEST-9", /as_of/],
  ] as const) {
    await expect(read(path)).rejects.toThrow(refused);
  }
  expect(sent).toHaveLength(2);
  for (const path of [`/api/v1/issues/TEST-7?${at}`, `/api/v1/issues/TEST-8?${at}`]) {
    await expect(read(path)).rejects.toThrow("Dispatch could not serve the dated read");
  }
  await expect(read(`/api/v1/issues/TEST-404?${at}`)).rejects.toThrow(
    "Dispatch could not serve the dated read"
  );
  await expect(read(`/api/v1/projects?${at}`)).rejects.toThrow(/No dated version/);
  expect(sent).not.toContain(`/api/v1/projects?${at}`);
  expect(await read(`/api/v1/asks/${sibling}?${at}`)).toEqual(answered);

  expect(rows.map((row) => row.refusal ?? (row.read ? "dated" : "tape"))).toEqual([
    "tape",
    "dated",
    "dated",
    "later",
    "withheld",
    "request",
    "undated",
    "evidence",
    "postdated",
    "unavailable",
    "miss",
    "dated",
  ]);
  expect(rows).toContainEqual({
    operation: "/api/v1/issues/TEST-7",
    servedAt: supportAt,
    read: `/api/v1/issues/TEST-7?${at}`,
    refused: "/api/v1/issues/TEST-7: owner's answer in judge evidence",
    refusal: "evidence",
  });
  expect(rows).toContainEqual({
    operation: "/api/v1/issues/TEST-404",
    servedAt: supportAt,
    read: `/api/v1/issues/TEST-404?${at}`,
    refused: `HTTP 404 for /api/v1/issues/TEST-404?${at}`,
    refusal: "unavailable",
  });
  expect(rows).toContainEqual(
    expect.objectContaining({ operation: "/api/v1/projects", read: `/api/v1/projects?${at}` })
  );

  const audit = (earlier = dated.earlier) =>
    verifyJudgeReads({
      caseId: "dated",
      requestedAt: supportAt,
      fixedAt,
      packet: {},
      dispatch: rows,
      tools: [],
      answer: [answer],
      argument: [argument],
      labels: ["Remove"],
      earlier,
    });
  expect(audit()).toEqual([]);
  expect(() => audit([])).toThrow(/owner's answer/);

  const offline: DispatchTrace[] = [];
  const tapeOnly = makeDatedDispatch(data, { ...guarded, log: (row) => offline.push(row) });
  await expect(
    tapeOnly.serve(["api", "--path", `/api/v1/search?q=retention&project=TEST&kind=ask&${at}`])
  ).rejects.toThrow(/No dated version/);
  expect(offline).toEqual([
    {
      operation: search,
      servedAt: supportAt,
      read: `${search}&${at}`,
      refused: "No dated version at the requested time",
      refusal: "miss",
    },
  ]);
});

const socketPrefix = "dated-replay";
const socketName = "dispatch.sock";
const socketDirectory = temporaryDirectories(socketPrefix, {
  root: socketRoot("judge-replay's dated Dispatch socket", (root) =>
    socketPathRefusal(join(root, `${socketPrefix}-XXXXXX`, socketName))
  ),
});
const socketCut = "2026-02-01T00:00:00.123456789Z";
const earlierInstant = "2026-01-31T19:00:00.123456788-05:00";
const laterInstant = "2026-02-01T00:00:00.123456790Z";
const documentPath = "/api/v1/artifacts/5afa3ca2-02c3-4f67-afb8-b054651ec222";
const deletedDocument = {
  code: "ARTIFACT_DELETED",
  error: "artifact design was deleted; this Dispatch does not restore documents yet",
  deleted_at: earlierInstant,
  deleted_by: { kind: "user", id: "owner@example.test" },
};

async function readDatedSocket(
  operation: string,
  response?: Response,
  { ownerVerified = false, required = false }: { ownerVerified?: boolean; required?: boolean } = {}
) {
  const owner = "owner@example.test";
  const socket = join(socketDirectory(), socketName);
  const bound = operation.startsWith("/api/v1/me/") ? "until" : "as_of";
  const read = `${operation}?${bound}=${encodeURIComponent(socketCut)}`;
  const sent: string[] = [];
  const server =
    response &&
    Bun.serve({
      unix: socket,
      fetch(request) {
        const url = new URL(request.url);
        sent.push(`${request.method} ${url.pathname}${url.search}`);
        if (url.pathname === "/api/v1/whoami")
          return Response.json({
            kind: "user",
            member_kind: "full",
            login: owner,
            scopes: ["person"],
          });
        return response;
      },
    });
  try {
    const rows: DispatchTrace[] = [];
    const readAt = ownerVerified
      ? (await datedDispatchSource(socket, [owner], socketDirectory()))?.readAt
      : dispatchSocketReader(socket);
    const dated = makeDatedDispatch(
      { askedAt: fixedAt, whoami: {}, reads: [] },
      {
        target: { id: target },
        answer: [],
        argument: [],
        readAt,
        requiredRead: () => required,
        log: (row) => rows.push(row),
      }
    );
    const outcome = await dated.serve(["api", "--path", read]).then(
      (value) => ({ value }),
      (error: unknown) => ({ error })
    );
    const upstream = bound === "until" ? `${read}&as_of=${encodeURIComponent(socketCut)}` : read;
    expect(sent).toEqual(
      response ? [...(ownerVerified ? ["GET /api/v1/whoami"] : []), `GET ${upstream}`] : []
    );
    expect(rows).toHaveLength(1);
    return { outcome, trace: rows[0] };
  } finally {
    if (server) await server.stop(true);
  }
}

test.each(["answers", "reviews"])(
  "a native owner %s page needs an exact, complete as-of acknowledgement",
  async (resource) => {
    const route = `/api/v1/me/${resource}`;
    const prior = { rows: [{ at: earlierInstant, ask_state: "answered", current: true }] };
    expect(
      await readDatedSocket(
        route,
        Response.json(prior, { headers: { "Dispatch-As-Of": socketCut } })
      )
    ).toMatchObject({ outcome: { value: prior }, trace: { servedAt: socketCut } });
    const unproved: (HeadersInit | undefined)[] = [
      undefined,
      { "Dispatch-As-Of": laterInstant },
      { "Dispatch-As-Of": socketCut, "Dispatch-As-Of-Absent": "/rows/*/current" },
    ];
    for (const headers of unproved) {
      const present = { rows: [{ at: earlierInstant, ask_state: "resolved", current: false }] };
      const refused = await readDatedSocket(route, Response.json(present, { headers }));
      expect(refused.trace).toMatchObject({ refusal: "unavailable" });
      expect(refused.trace).not.toHaveProperty("value");
    }
  }
);

test("dated owner answers may omit an unset waiter and unknown token scopes", async () => {
  const nativeCutoff = "2026-02-01T00:00:00.123456Z";
  const value = { rows: [{ at: nativeCutoff, ask_state: "answered", current: true }] };
  const headers = {
    "Dispatch-As-Of": nativeCutoff,
    "Dispatch-As-Of-Absent": "/rows/*/through_token/scopes,/rows/*/waiting_on_person",
  };
  const { outcome } = await readDatedSocket(
    "/api/v1/me/answers",
    Response.json(value, { headers })
  );
  expect(outcome).toEqual({ value });
});

test("a native dated ask needs the exact cutoff and refuses missing wording", async () => {
  const route = `/api/v1/asks/${sibling}`;
  const value = {
    ask: {
      id: sibling,
      issue_key: "TEST-1",
      created_at: earlierInstant,
      question: "Keep the cache?",
      options: [{ label: "Keep" }],
      answer: { text: "Keep", answered_at: earlierInstant },
    },
  };
  expect((await readDatedSocket(route, Response.json(value))).trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringContaining("did not confirm"),
  });
  const metadata = [
    "/ask/answer/id",
    "/ask/options/*/id",
    "/ask/referenced_by_count",
    "/ask/revision",
    "/ask/rewrite",
    "/ask/waiting_on_person",
    "/route_holder",
  ];
  const headers = { "Dispatch-As-Of": socketCut, "Dispatch-As-Of-Absent": metadata.join(",") };
  expect((await readDatedSocket(route, Response.json(value, { headers }))).outcome).toEqual({
    value,
  });
  headers["Dispatch-As-Of-Absent"] = [...metadata, "/ask/question"].join(",");
  expect((await readDatedSocket(route, Response.json(value, { headers }))).trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringContaining("/ask/question"),
  });
});

test("native dated issue asks may omit row metadata but must give their options", async () => {
  const route = "/api/v1/issues/TEST-1/asks";
  const value = [{ id: sibling, question: "Keep the cache?", options: [{ label: "Keep" }] }];
  const metadata = [
    "/*/options/*/id",
    "/*/referenced_by_count",
    "/*/revision",
    "/*/rewrite",
    "/*/thread/route_status_reason",
    "/*/waiting_on_person",
  ];
  const headers = { "Dispatch-As-Of": socketCut, "Dispatch-As-Of-Absent": metadata.join(",") };
  expect((await readDatedSocket(route, Response.json(value, { headers }))).outcome).toEqual({
    value,
  });
  headers["Dispatch-As-Of-Absent"] = [...metadata, "/*/options"].join(",");
  expect((await readDatedSocket(route, Response.json(value, { headers }))).trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringMatching(/\/\*\/options$/),
  });
});

test("a partial dated issue response cannot qualify as covered", async () => {
  const headers = { "Dispatch-As-Of": socketCut, "Dispatch-As-Of-Absent": "/description" };
  const { trace } = await readDatedSocket(path, Response.json({ key: "TEST-1" }, { headers }));
  expect(trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringContaining("/description"),
  });
  expect(trace).not.toHaveProperty("value");
});

test("dated issue evidence for another issue is refused as a mismatch", async () => {
  const { outcome, trace } = await readDatedSocket(
    path,
    Response.json({ key: "TEST-2", created_at: earlierInstant })
  );
  expect(outcome).toMatchObject({ error: { message: "Dispatch returned a different item" } });
  expect(trace).toMatchObject({ refusal: "unavailable" });
  expect(trace).not.toHaveProperty("value");
});

test("a dated source HTTP 503 is distinguished from an unavailable object", async () => {
  const { trace } = await readDatedSocket(path, new Response(null, { status: 503 }));
  expect(trace).toMatchObject({ refusal: "unavailable", transient: true });
});

test.each([400, 401, 408, 409, 422, 429])(
  "a dated source HTTP %i remains retryable",
  async (status) => {
    const { trace } = await readDatedSocket(path, new Response(null, { status }));
    expect(trace).toMatchObject({
      refusal: "unavailable",
      refused: expect.stringContaining(`HTTP ${status}`),
      transient: true,
    });
  }
);

test("a dated source with malformed JSON remains retryable", async () => {
  const { trace } = await readDatedSocket(path, new Response("{"));
  expect(trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringContaining("invalid JSON"),
    transient: true,
  });
});

test("a dated source with no listening socket remains retryable", async () => {
  const { trace } = await readDatedSocket(path);
  expect(trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringContaining("could not reach"),
    transient: true,
  });
});

test("dated socket serves earlier timestamps, the exact cut, nullable fields and a scheduled due date", async () => {
  const value = {
    key: "TEST-1",
    created_at: earlierInstant,
    updated_at: socketCut,
    closed_at: null,
    due_date: "2026-02-02",
    snoozed_until: laterInstant,
    children: [{ due_date: null, takeable_at: laterInstant, from: 10, to: 20 }],
    open_asks: [{ asked_of_at: null, answer: { at: earlierInstant } }],
  };
  expect(await readDatedSocket(path, Response.json(value))).toMatchObject({
    outcome: { value },
    trace: { operation: path, servedAt: socketCut, versionAt: socketCut, value },
  });
});

test.each([
  ["a later at", "at", laterInstant],
  ["a later closed_at", "closed_at", laterInstant],
  ["a later resolved_at", "resolved_at", laterInstant],
  ["a later deleted_at", "deleted_at", laterInstant],
  ["a later asked_of_at", "asked_of_at", laterInstant],
  ["a later active_at", "active_at", laterInstant],
  ["an invalid takeable_at", "takeable_at", "later"],
  ["a later since", "since", laterInstant],
  ["a later phase_since", "phase_since", laterInstant],
  ["a later last_seen", "last_seen", laterInstant],
  ["a later when", "when", laterInstant],
  ["a later timestamp used as from", "from", laterInstant],
  ["a later timestamp used as to", "to", laterInstant],
  ["a timestamp without T", "created_at", "2026-01-31 23:59:59Z"],
  ["a timestamp with a lowercase z", "edited_at", "2026-01-31T23:59:59z"],
  ["a numeric epoch", "answered_at", 1_769_904_000],
  ["an array in a timestamp field", "updated_at", [earlierInstant]],
  ["a numeric due date", "due_date", 1_769_904_000],
  ["a timestamp instead of a calendar due date", "due_date", earlierInstant],
  ["a malformed calendar date", "due_date", "2025-02-29"],
  ["an impossible day in a timestamp", "created_at", "2025-02-29T00:00:00Z"],
] as const)("dated socket refuses %s anywhere in the reply", async (_label, key, badTime) => {
  const value = { rows: [{ created_at: earlierInstant }, { record: { [key]: badTime } }] };
  const { outcome, trace } = await readDatedSocket(path, Response.json(value));
  expect(outcome).toMatchObject({
    error: { refusal: "postdated", message: "Dispatch could not serve the dated read" },
  });
  expect(trace).toMatchObject({ operation: path, servedAt: socketCut, refusal: "postdated" });
  expect(trace).not.toHaveProperty("value");
});

test.each([
  [
    "/me/answers HTTP 403",
    "/api/v1/me/answers",
    403,
    { code: "OAUTH_SCOPE_REQUIRED", error: "person scope required" },
  ],
  [
    "/me/reviews HTTP 403",
    "/api/v1/me/reviews",
    403,
    { code: "OAUTH_SCOPE_REQUIRED", error: "person scope required" },
  ],
  ["API_V1_ENDED", path, 410, { code: "API_V1_ENDED", error: "the v1 API has ended" }],
  [
    "PAGE_TOKEN_EXPIRED",
    path,
    410,
    { code: "PAGE_TOKEN_EXPIRED", error: "the page token has expired" },
  ],
  ["an unknown HTTP 410 code", path, 410, { code: "OTHER_GONE", error: "Gone" }],
  ["an unknown HTTP 404 code", path, 404, { code: "OTHER_MISSING", error: "Not found" }],
  ["a non-JSON HTTP 404", path, 404, "404 page not found"],
  [
    "an unmatched v1 route",
    `/api/v1/comments/${sibling}/versions/1`,
    404,
    {
      code: "NOT_FOUND",
      error: `no route for GET /api/v1/comments/${sibling}/versions/1`,
      hint: "GET /api/v1 lists every route",
    },
  ],
  [
    "a generic missing response on a history route",
    "/api/v1/me/answers",
    404,
    { code: "NOT_FOUND", error: "not found" },
  ],
  ["a deletion after the cut", documentPath, 410, { ...deletedDocument, deleted_at: laterInstant }],
  [
    "an absence code under the wrong HTTP status",
    path,
    410,
    { code: "ISSUE_NOT_FOUND", error: "issue not found" },
  ],
  [
    "an absence code for a different resource",
    path,
    404,
    { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" },
  ],
  ["an absence code without a Dispatch error message", path, 404, { code: "ISSUE_NOT_FOUND" }],
  [
    "an issue absent or hidden from the viewer",
    path,
    404,
    { code: "ISSUE_NOT_FOUND", error: "issue not found" },
  ],
  [
    "an artifact absent or hidden from the viewer",
    documentPath,
    404,
    { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" },
  ],
  [
    "an ask absent or hidden from the viewer",
    `/api/v1/asks/${sibling}`,
    404,
    { code: "NOT_FOUND", error: "not found" },
  ],
] as const)("dated socket treats %s as unavailable", async (_label, operation, status, body) => {
  const response =
    typeof body === "string" ? new Response(body, { status }) : Response.json(body, { status });
  const { outcome, trace } = await readDatedSocket(operation, response);
  expect(outcome).toMatchObject({
    error: { refusal: "unavailable", message: "Dispatch could not serve the dated read" },
  });
  expect(trace).toMatchObject({
    operation,
    servedAt: socketCut,
    refusal: "unavailable",
    refused: expect.stringContaining(`HTTP ${status}`),
  });
  expect(trace).not.toHaveProperty("value");
  if (status === 403) expect(trace?.transient).toBe(true);
  else expect(trace).not.toHaveProperty("transient");
});

test("dated socket preserves a proved artifact deletion as a typed absence", async () => {
  const { outcome, trace } = await readDatedSocket(
    documentPath,
    Response.json(deletedDocument, { status: 410 })
  );
  expect(outcome).toMatchObject({
    error: { refusal: "source", message: "Dispatch: not found (HTTP 410)" },
  });
  expect(trace).toMatchObject({ operation: documentPath, servedAt: socketCut, refusal: "source" });
  expect(trace).not.toHaveProperty("value");
});

test("a typed 404 is an absence for a verified free read and a gap for a required read", async () => {
  const reply = () =>
    Response.json({ code: "ISSUE_NOT_FOUND", error: "issue not found" }, { status: 404 });
  const free = await readDatedSocket(path, reply(), { ownerVerified: true });
  expect(free.outcome).toMatchObject({
    error: { refusal: "source", message: "Dispatch: not found (HTTP 404)" },
  });
  const required = await readDatedSocket(path, reply(), { ownerVerified: true, required: true });
  expect(required.trace).toMatchObject({
    refusal: "unavailable",
    refused: expect.stringContaining("HTTP 404"),
  });
  expect(required.trace).not.toHaveProperty("transient");
  const unrelated = await readDatedSocket(documentPath, reply(), { ownerVerified: true });
  expect(unrelated.trace).toMatchObject({ refusal: "unavailable" });
});

test("earlier records come only from dated reads that show them before the request", () => {
  const comments = (at: string, value: unknown[]) => ({
    operation: "/api/v1/issues/TEST-1/comments",
    at,
    value,
  });
  const records = earlierRecords({
    target: { id: target, issue: "TEST-1" },
    requestedAt,
    sources: [
      comments(supportAt, [
        { id: "c-1", body: "Yes", created_at: "2026-01-10T00:00:00Z" },
        { id: "c-2", body: "Late", created_at: "2026-02-01T00:00:00Z" },
        { id: "c-3", body: "Target reply", created_at: "2026-01-10T00:00:00Z", ask_id: target },
        { id: "c-4", body: "Undated" },
      ]),
      comments("2026-01-05T00:00:00Z", [
        { id: "c-5", body: "Misdated", created_at: "2026-01-10T00:00:00Z" },
      ]),
    ],
    reads: [
      { operation: "/api/v1/issues/TEST-1/asks", at: supportAt, value: [targetAsk, siblingAsk] },
      {
        operation: `/api/v1/asks/${sibling}`,
        at: supportAt,
        value: {
          ask: { ...siblingAsk, answer: { ...priorAnswer, selected: ["Keep"] } },
          replies: [{ id: "r-1", body: "No, not yet.", created_at: "2026-01-19T01:00:00Z" }],
        },
      },
      {
        operation: "/api/v1/issues/TEST-1/asks",
        at: supportAt,
        value: [
          { ...siblingAsk, id: "a-late", answer: { ...priorAnswer, at: requestedAt } },
          { ...siblingAsk, id: "a-edited", edited_at: requestedAt },
          { ...siblingAsk, id: "a-new", created_at: requestedAt },
          { ...siblingAsk, id: "a-undated", created_at: undefined },
          { ...siblingAsk, id: "a-reply", ask_id: target },
        ],
      },
    ],
  });
  const pairs = records.map(({ link, text }) => `${link} ${text}`);
  const ask = `dispatch://TEST-1/ask/${sibling}`;
  for (const kept of [
    "dispatch://TEST-1/comment/c-1 Yes",
    `${ask} Old cache?`,
    `${ask} Keep`,
    `${ask} Keeps the cache.`,
    `${ask} Keep it.`,
    "record:r-1 No, not yet.",
    "dispatch://TEST-1/ask/a-late Old cache?",
  ])
    expect(pairs).toContain(kept);
  for (const dropped of [
    /c-2|c-3|c-4|c-5/,
    /a-late Keep it\./,
    /a-edited|a-new|a-undated|a-reply/,
    new RegExp(target),
  ])
    expect(pairs.filter((pair) => dropped.test(pair))).toEqual([]);
});

test("late labels guard early tool reads except the fixed instructions, and earlier records stay bound", () => {
  const audit = (tools: { name: string; at: string; value: unknown }[], answer: string[] = []) =>
    verifyJudgeReads({
      caseId: "label-case",
      requestedAt,
      fixedAt,
      packet: {},
      dispatch: [],
      tools,
      answer,
      argument: [],
      labels: ["Remove"],
      earlier: ["Yes", "Remove"].map((text) => ({
        link: "dispatch://TEST-1/comment/c-1",
        at: "2026-01-10T00:00:00Z",
        text,
      })),
    });
  const early = "2026-02-01T12:00:00Z";
  expect(() =>
    audit([{ name: "owner_proxy_facts", at: early, value: { note: "remove" } }])
  ).toThrow(/owner_proxy_facts: asker's argument before first verdict/);
  expect(
    audit([
      { name: "owner_proxy_facts", at: early, value: { note: "Removed twice." } },
      { name: "owner_proxy_instructions", at: early, value: { skill: "Remove nothing." } },
      { name: "owner_proxy_argument", at: fixedAt, value: { argument: "Remove" } },
    ])
  ).toHaveLength(3);
  const comment = (text: string, link = "dispatch://TEST-1/comment/c-1") => [
    { name: "owner_proxy_facts", at: early, value: { evidence: [{ link, text }] } },
  ];
  expect(audit(comment("Yes"), ["Yes"])).toHaveLength(1);
  expect(audit(comment("Remove"))).toHaveLength(1);
  expect(() => audit(comment("Remove", "dispatch://TEST-1/comment/c-2"))).toThrow(
    /owner_proxy_facts: asker's argument before first verdict/
  );
  expect(() => audit(comment("Yes", "dispatch://TEST-1/comment/c-2"), ["Yes"])).toThrow(
    /owner_proxy_facts: owner's answer/
  );
});

test("the exact fixed Spec read can be newer than the case while other future reads are refused", async () => {
  const specAt = "2026-06-01T03:00:00Z";
  const pin = `/api/v2/artifacts/aabb/versions/4?as_of=${encodeURIComponent(specAt)}`;
  const rows: DispatchTrace[] = [];
  const value = { markdown: "The approved retention policy." };
  const opts = {
    target: { id: "the-target" },
    answer: ["the held out answer"],
    argument: [],
    fixedSpec: { at: specAt, reads: new Map([[pin, value]]) },
    log: (row: DispatchTrace) => rows.push(row),
  };
  const tape = { askedAt: supportAt, whoami: {}, reads: [] };
  const dated = makeDatedDispatch(tape, opts);
  expect(await dated.serve(["api", "--path", pin])).toEqual(value);
  expect(rows[0]).toMatchObject({ read: pin, fixedSpec: true, servedAt: specAt });
  await expect(dated.serve(["api", "--path", `${path}?as_of=${specAt}`])).rejects.toThrow();
  await expect(dated.serve(["api", "--path", pin.replace("/4?", "/5?")])).rejects.toThrow();

  const leaking = makeDatedDispatch(tape, {
    ...opts,
    fixedSpec: {
      at: specAt,
      reads: new Map([[pin, { markdown: "He chose the held out answer." }]]),
    },
  });
  await expect(leaking.serve(["api", "--path", pin])).rejects.toThrow();
  expect(rows.at(-1)).toMatchObject({ read: pin, refusal: "evidence" });
});
