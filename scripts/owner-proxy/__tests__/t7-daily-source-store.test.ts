import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { ownerWords } from "../../../skills/owner-proxy/scripts/lib/learning-daily-sources.ts";
import {
  assertDailySourceCoverage,
  dailySourceThrough,
  readDailySourceStore,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-store.ts";
import {
  proxyAnswerEvents,
  verifiedOwnerActor,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-store-identity.ts";
import { nativeDailyWords } from "../../../skills/owner-proxy/scripts/lib/learning-daily-store-native.ts";

const bounds = {
  owner: "owner@example.test",
  from: new Date("2026-12-30T00:00:00.000Z"),
  to: new Date("2026-12-31T00:00:00.000Z"),
  after: 10,
  head: 14,
};
const readConfig = {
  path: "/fixture/owner-proxy.yaml",
  owner: { email: bounds.owner, github: "owner" },
};
const ask = "231ed017-ac56-4ae6-9b40-000000000013";
const row = {
  event_id: "13",
  issued_at: "2026-12-30 00:00:01.002",
  type: "ask.answered",
  project: "CASE",
  issue_key: "CASE-4",
  artifact_id: "",
  actor_kind: "user",
  actor_id: "owner@example.test",
  id: ask,
  body: "",
  question: "Which option should this project use?",
  answer: "Preserve the verified copy.",
  chose: ["Preserve"],
  review_artifact: "",
};
const directActor = { kind: "user", id: "owner@example.test", proven: true };
const event = {
  id: 13,
  created_at: "2026-12-30T00:00:01.002811Z",
  type: "ask.answered",
  project: "CASE",
  issue_key: "CASE-4",
  actor: directActor,
  payload: { id: ask },
};

function storeQuery(argv: string[], stdin: string | undefined, head = "14") {
  const [tool, command, ...args] = argv;
  expect([tool, command, args.pop()]).toEqual(["tq", "sql", "-"]);
  const parameters = new Map<string, string>();
  let format: string | undefined;
  while (args.length) {
    const [flag, value] = args.splice(0, 2);
    if (flag === "--format") format = value;
    else if (flag === "--param" && value) {
      const separator = value.indexOf("=");
      const name = value.slice(0, separator);
      if (separator < 1 || parameters.has(name)) throw new Error(`Invalid SQL binding ${value}`);
      parameters.set(name, value.slice(separator + 1));
    } else throw new Error(`Unexpected tq argument ${flag}`);
  }
  expect(format).toBe("JSONEachRow");
  expect(Object.fromEntries(parameters)).toEqual({
    owner: "owner@example.test",
    from: "2026-12-30 00:00:00.000",
    to: "2026-12-31 00:00:00.000",
    after: "10",
    head,
  });
  if (!stdin?.includes("FROM events.dispatch_events_public"))
    throw new Error("Expected a SQL query over the public Dispatch event view");
  return new Set(/\btype\s+IN\s*\(([^)]+)\)/i.exec(stdin)?.[1]?.match(/[\w.]+/g));
}

function decode(rows: object[], { code = 0, stderr = "", applyTypeFilter = false } = {}) {
  return readDailySourceStore(bounds, async (argv, { stdin }) => {
    const selected = storeQuery(argv, stdin);
    const result = applyTypeFilter
      ? rows.filter(
          (value) => "type" in value && typeof value.type === "string" && selected.has(value.type)
        )
      : rows;
    return {
      code,
      timedOut: false,
      stdout: result.map((value) => JSON.stringify(value)).join("\n"),
      stderr,
    };
  });
}

test("reconciles duplicate store deliveries with one exact native event", async () => {
  const stored = await decode([row, row]);
  expect(stored.size).toBe(1);
  expect(() => assertDailySourceCoverage(stored, [event], bounds)).not.toThrow();
});

test("reads owner comments, answers and requests for changes from the public event store", async () => {
  const comment = "231ed017-ac56-4ae6-9b40-000000000011";
  const artifact = "231ed017-ac56-4ae6-9b40-000000000012";
  const noAnswer = { question: "", answer: "", chose: [] };
  const stored = await decode(
    [
      {
        ...row,
        ...noAnswer,
        event_id: "11",
        type: "comment.created",
        id: comment,
        body: "Keep the backup.",
      },
      {
        ...row,
        ...noAnswer,
        event_id: "12",
        type: "artifact.changes_requested",
        id: "",
        review_artifact: artifact,
      },
      row,
      { ...row, ...noAnswer, event_id: "14", id: "", type: "artifact.approved" },
    ],
    { applyTypeFilter: true }
  );
  expect([...stored.keys()]).toEqual([11, 12, 13]);
  expect(() =>
    assertDailySourceCoverage(
      stored,
      [
        { ...event, id: 11, type: "comment.created", payload: { id: comment } },
        {
          ...event,
          id: 12,
          type: "artifact.changes_requested",
          payload: { artifact_id: artifact },
        },
        event,
      ],
      bounds
    )
  ).not.toThrow();
});

test.each([
  { event_id: "9007199254740993" },
  { event_id: "15" },
  { actor_id: "other@example.test" },
  { issued_at: "2026-12-31 00:00:00.001" },
  { chose: "Preserve" },
])("rejects a malformed or out-of-capture store row %j", async (bad) => {
  await expect(decode([{ ...row, ...bad }])).rejects.toThrow();
});

test("detects a partial store read and a row tied to a different native issue", async () => {
  const empty = await decode([]);
  expect(() => assertDailySourceCoverage(empty, [event], bounds)).toThrow();
  expect(() => assertDailySourceCoverage(empty, [], bounds)).not.toThrow();
  const stored = await decode([row]);
  expect(() =>
    assertDailySourceCoverage(stored, [{ ...event, issue_key: "CASE-9" }], bounds)
  ).toThrow();
  expect(() => assertDailySourceCoverage(stored, [], bounds)).toThrow();
});

test("requires the source at the cutoff and defers the next native microsecond", async () => {
  const boundary = { ...event, created_at: "2026-12-31T00:00:00.000000Z" };
  const deferred = { ...boundary, id: 14, created_at: "2026-12-31T00:00:00.000001Z" };
  const boundaryRow = { ...row, issued_at: "2026-12-31 00:00:00.000" };
  const stored = await decode([boundaryRow, { ...boundaryRow, event_id: "14" }]);

  expect(dailySourceThrough([boundary, deferred], bounds.to, 14, 10)).toBe(13);
  expect(() => assertDailySourceCoverage(stored, [boundary, deferred], bounds)).not.toThrow();
  expect(() => assertDailySourceCoverage(new Map(), [boundary, deferred], bounds)).toThrow();
  const settledRows = new Map(stored);
  settledRows.delete(14);
  expect(() => assertDailySourceCoverage(settledRows, [boundary, deferred], bounds)).not.toThrow();
  expect(() => assertDailySourceCoverage(stored, [boundary], bounds)).toThrow();
});

test("keeps an authorization failure distinct from a jointly confirmed empty window", async () => {
  await expect(decode([], { code: 2, stderr: "Unauthorized" })).rejects.toThrow();
  const empty = await decode([], { stderr: "tq: warning: last load from synthetic-host" });
  expect(() => assertDailySourceCoverage(empty, [], bounds)).not.toThrow();
});

test("admits a direct answer and excludes the proxy's exact receipt, a delegated actor and a learning ask", async () => {
  const samples = { asks: new Set<string>(), selected: new Set<string>(), lessons: new Map() };
  const answers = proxyAnswerEvents([
    {
      type: "confirmed",
      kind: "questions",
      judge_session: "proxy",
      token_id: "synthetic-token",
      source_id_kind: "event",
      source_id: "13",
      source_event_id: 13,
    },
    { type: "confirmed", kind: "code_owner_reviews", source_id_kind: "review", source_id: "14" },
  ]);
  const excluded = { ask: () => false, seen: new Set<string>(), answers };
  const directAnswer = {
    ...event,
    id: 14,
    payload: {
      id: ask,
      kind: "question",
      created_at: "2026-12-30T00:00:00Z",
      answer: { user: bounds.owner, text: "Preserve the verified copy.", at: event.created_at },
    },
  };
  const ref = `dispatch://CASE-4/ask/${ask}`;
  expect(await nativeDailyWords(directAnswer, readConfig, [], samples, excluded)).toMatchObject({
    eventId: 14,
    link: ref,
    text: "Preserve the verified copy.",
    at: event.created_at,
  });
  expect(
    await nativeDailyWords({ ...directAnswer, id: 13 }, readConfig, [], samples, excluded)
  ).toBeUndefined();
  expect(
    await nativeDailyWords(
      { ...directAnswer, actor: { ...directActor, act: { session: "proxy" } } },
      readConfig,
      [],
      samples,
      excluded
    )
  ).toBeUndefined();
  expect(
    await nativeDailyWords(directAnswer, readConfig, [], samples, {
      ...excluded,
      ask: (link) => link === ref,
    })
  ).toBeUndefined();
  expect(verifiedOwnerActor({ ...directActor, proven: false }, bounds.owner)).toBe(false);
});

test("uses the native standalone review reason and leaves a linked review to the ask answer", async () => {
  const artifact = "231ed017-ac56-4ae6-9b40-000000000017";
  const review = {
    ...event,
    type: "artifact.changes_requested",
    payload: {
      artifact_id: artifact,
      ask_id: null,
      reason: "Verify the rollback first.",
      version: 2,
    },
  };
  const samples = { asks: new Set<string>(), selected: new Set<string>(), lessons: new Map() };
  const excluded = { ask: () => false, seen: new Set<string>(), answers: new Set<number>() };
  const stored = await decode([
    {
      ...row,
      type: review.type,
      id: "",
      review_artifact: artifact,
      body: "Unverified store wording.",
      question: "",
      answer: "",
      chose: [],
    },
  ]);
  expect(() => assertDailySourceCoverage(stored, [review], bounds)).not.toThrow();
  expect(await nativeDailyWords(review, readConfig, [], samples, excluded)).toMatchObject({
    link: `dispatch://CASE-4/artifact/${artifact}@v2`,
    eventId: 13,
    text: "Verify the rollback first.",
  });
  expect(
    await nativeDailyWords(
      { ...review, payload: { ...review.payload, ask_id: ask } },
      readConfig,
      [],
      samples,
      excluded
    )
  ).toBeUndefined();
  expect(
    await nativeDailyWords({ ...review, artifact_id: ask }, readConfig, [], samples, excluded)
  ).toBeUndefined();
});

test("keeps the cursor before the first deferred event even if a higher ID was written before midnight", () => {
  const prefix = { ...event, id: 11 };
  const deferred = { ...event, id: 12, created_at: "2026-12-31T00:00:00.000001Z" };
  expect(dailySourceThrough([event, deferred, prefix], bounds.to, 13, 10)).toBe(11);
  expect(dailySourceThrough([event, prefix], bounds.to, 13, 10)).toBe(13);
  expect(dailySourceThrough([deferred], bounds.to, 12, undefined)).toBeUndefined();
});

test("daily source intake excludes proxy receipts and daily writes while admitting direct review comments", async () => {
  const writer = { kind: "session", id: "637a4544-a051-47a4-83ba-8542e0f0b905", proven: true };
  const otherWriter = { kind: "session", id: "c7739973-2675-4c75-b1a9-c0148bdd8c31", proven: true };
  const id = (number: number) => `231ed017-ac56-4ae6-9b40-${String(number).padStart(12, "0")}`;
  const at = (eventId: number) => `2026-12-30T00:00:01.002${String(eventId).padStart(3, "0")}Z`;
  const savedArtifact = id(101);
  const pendingArtifact = id(102);
  const reviewArtifact = id(103);

  function answer(eventId: number, askId: string, text: string, artifactId: string | null = null) {
    const issue = artifactId ? null : "CASE-4";
    const createdAt = at(eventId);
    return {
      id: eventId,
      seq: eventId,
      type: "ask.answered",
      actor: directActor,
      project: "CASE",
      issue_key: issue,
      artifact_id: artifactId,
      created_at: createdAt,
      notify: false,
      payload: {
        id: askId,
        issue_key: issue,
        artifact_id: artifactId,
        project: "CASE",
        state: "answered",
        kind: artifactId ? "approval" : "question",
        question: artifactId
          ? "Approve spec-rollout.md (version 3)?"
          : "Which option should we use?",
        created_at: "2026-12-30T00:00:00.000004Z",
        answer: { user: bounds.owner, text, selected: [], at: createdAt },
        ...(artifactId && {
          approval: { documents: [{ artifact_id: artifactId, version: 3, requested_version: 3 }] },
        }),
      },
    };
  }
  function comment(
    eventId: number,
    commentId: string,
    body: string,
    artifactId: string | null,
    askId: string | null
  ) {
    const issue = artifactId ? null : "CASE-4";
    const createdAt = at(eventId);
    return {
      id: eventId,
      seq: eventId,
      type: "comment.created",
      actor: directActor,
      project: "CASE",
      issue_key: issue,
      artifact_id: artifactId,
      created_at: createdAt,
      notify: false,
      payload: {
        id: commentId,
        body,
        issue_key: issue,
        artifact_id: artifactId,
        ask_id: askId,
        block_id: artifactId === reviewArtifact ? id(401) : null,
        project: "CASE",
        author: directActor,
        created_at: createdAt,
      },
    };
  }

  const proxy = answer(11, id(201), "Preserve the verified copy.");
  const dailyAsk = answer(12, id(202), "Use the first proposed edit.");
  const dailyAskReply = comment(13, id(301), "Apply the first proposed edit.", null, id(202));
  const saved = answer(14, id(203), "Use the revised rollout wording.", savedArtifact);
  const savedReply = comment(
    15,
    id(302),
    "Keep the existing rollout direction.",
    savedArtifact,
    id(203)
  );
  const notice = comment(
    16,
    id(303),
    "The rollout specification now requires a restore check.",
    null,
    null
  );
  const recovered = answer(18, id(204), "Use the daily run's rollback wording.", pendingArtifact);
  const ordinary = answer(20, id(205), "Keep a signed rollback copy.", pendingArtifact);
  const review = comment(
    21,
    id(304),
    "Require a restore check before every production rollout.",
    reviewArtifact,
    null
  );
  const scopedEvents = [recovered, ordinary].flatMap((answered, index) => {
    const actor = index === 0 ? writer : otherWriter;
    const openedId = answered.id - 1;
    return [
      {
        ...answered,
        id: openedId,
        seq: openedId,
        type: "ask.handed_back",
        actor,
        created_at: at(openedId),
        payload: { ...answered.payload, author: otherWriter, state: "open", answer: null },
      },
      answered,
    ];
  });
  const events = [
    proxy,
    dailyAsk,
    dailyAskReply,
    saved,
    savedReply,
    notice,
    ...scopedEvents,
    review,
  ];
  const head = review.id;
  const storeRows = [
    proxy,
    dailyAsk,
    dailyAskReply,
    saved,
    savedReply,
    notice,
    recovered,
    ordinary,
    review,
  ].map(({ id: eventId, type, issue_key, artifact_id, payload }) => ({
    ...row,
    event_id: String(eventId),
    type,
    issue_key: issue_key ?? "",
    artifact_id: artifact_id ?? "",
    id: payload.id,
    body: "body" in payload ? payload.body : "",
    question: "question" in payload ? payload.question : "",
    answer: "answer" in payload ? payload.answer.text : "",
    chose: [],
  }));
  const checkpoint = { kind: "proxy", session: writer.id, actor: `agent:${writer.id}` };
  const oldLedgerCopy = newEntry({
    type: "owner_answer",
    kind: "questions",
    session: writer.id,
    actor: `person:${bounds.owner}`,
    trigger: "direct",
    source: "github",
    mode: "shadow",
    revision: null,
    project: "CASE",
    item: `dispatch://CASE-4/ask/${id(206)}`,
    link: `dispatch://CASE-4/ask/${id(206)}#b-b3`,
    answered_at: "2026-12-30T00:00:01.002019Z",
    answer: "A saved Dispatch answer cannot replace the native event.",
  });
  const records = [
    newEntry({
      ...checkpoint,
      type: "confirmed",
      kind: "questions",
      mode: "decide",
      state: "confirmed",
      item: `dispatch://CASE-4/ask/${proxy.payload.id}`,
      project: "CASE",
      revision: null,
      at: "2026-12-30T00:00:02.002011Z",
      source_id_kind: "event",
      source_id: "11",
      source_event_id: 11,
      judge_session: writer.id,
      token_id: "synthetic-token",
    }),
    newEntry({
      ...checkpoint,
      type: "learning_batch",
      state: "open",
      batch_key: `owner-proxy:${"a".repeat(64)}`,
      ask_id: dailyAsk.payload.id,
      ask_ref: `dispatch://CASE-4/ask/${dailyAsk.payload.id}`,
      learning_issue: "CASE-4",
      opened_event_id: 8,
    }),
    newEntry({
      ...checkpoint,
      type: "learning_spec_followup",
      state: "receipt",
      followup_key: `owner-proxy:${"b".repeat(64)}`,
      write_operation: "learning_daily_approval",
      artifact_id: savedArtifact,
      approval_version: 3,
      receipt_id: saved.payload.id,
      opened_event_id: 9,
    }),
    newEntry({
      ...checkpoint,
      type: "learning_spec_followup",
      state: "sending",
      followup_key: "owner-proxy:7bb05ee4d13694fca2bcf8faf4e584d01b004482a480c0e85848a60f39161563",
      write_operation: "learning_daily_approval",
      artifact_id: pendingArtifact,
      approval_version: 3,
      after_seq: 16,
      message: "Verify the rollback copy.",
    }),
    newEntry({
      ...checkpoint,
      type: "learning_spec_followup",
      state: "delivered",
      followup_key: `owner-proxy:${"c".repeat(64)}`,
      write_operation: "learning_daily_notice",
      receipt_id: notice.payload.id,
      event_id: notice.id,
    }),
    oldLedgerCopy,
  ];

  const dir = await mkdtemp(join(tmpdir(), "t7-source-intake-"));
  const spawn = Bun.spawn;
  const originalStateHome = process.env.XDG_STATE_HOME;
  try {
    const configPath = join(dir, "proxy.yaml");
    await Bun.write(
      configPath,
      JSON.stringify({
        owner: { email: bounds.owner, github: "fixture-owner" },
        model: "fixture/model",
        ledger: "records.md",
        report_to: "file:reports.jsonl",
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
        learning: "propose",
        learning_to: "dispatch://CASE-4",
      })
    );
    process.env.XDG_STATE_HOME = dir;
    const config = loadConfig(configPath);
    const scopedRoot = `/api/v1/artifacts/${pendingArtifact}/events`;
    const scopedHead = `${scopedRoot}?order=desc&limit=1`;
    const scopedPage = `${scopedRoot}?after=16&order=asc&limit=100`;
    const reads: Record<string, unknown> = {
      "/api/v2/events?sort=id&after=10&before=22&limit=100": {
        items: events,
        limit: 100,
        offset: 0,
        total: null,
      },
      [scopedHead]: [ordinary],
      [scopedPage]: scopedEvents,
    };
    const paths: string[] = [];
    Bun.spawn = ((
      options: string[] | { cmd: string[]; stdin: Blob | "ignore" },
      flags?: unknown
    ) => {
      if (Array.isArray(options)) {
        expect(options).toEqual(["flock", "--exclusive", "--wait", "5", "0"]);
        return Reflect.apply(spawn, Bun, [options, flags]);
      }
      const { cmd, stdin } = options;
      const output = (async () => {
        if (cmd[0] === "tq") {
          if (!(stdin instanceof Blob)) throw new Error("Expected the daily source query");
          const types = storeQuery(cmd, await stdin.text(), "21");
          return storeRows
            .filter(({ type }) => types.has(type))
            .map((value) => JSON.stringify(value))
            .join("\n");
        }
        const path = cmd[3] ?? "";
        expect(cmd).toEqual(["dispatch", "api", "--path", path]);
        expect(stdin).toBe("ignore");
        if (!Object.hasOwn(reads, path)) throw new Error(`Unexpected Dispatch GET ${path}`);
        paths.push(path);
        return JSON.stringify(reads[path]);
      })();
      return {
        stdout: new ReadableStream({
          async start(controller) {
            controller.enqueue(new TextEncoder().encode(await output));
            controller.close();
          },
        }),
        stderr: new Response("").body,
        exited: output.then(
          () => 0,
          () => 1
        ),
      };
    }) as typeof Bun.spawn;

    const collect = (ledger: ProxyEntry[]) =>
      ownerWords(
        config,
        ledger,
        bounds.from,
        bounds.after,
        head,
        new Set(),
        (_project, _ref, error) => {
          throw error;
        },
        { ids: new Set(), unreadableRoots: [] },
        { storeFrom: bounds.from, storeTo: bounds.to }
      );

    expect((await collect([])).words.map(({ eventId }) => eventId)).toEqual([
      11, 12, 13, 14, 15, 16, 18, 20, 21,
    ]);
    paths.length = 0;
    const captured = await collect(records);
    expect(
      captured.words.map(({ link }) => link),
      "Dispatch words require a native event"
    ).not.toContain(oldLedgerCopy.link);
    const admitted = captured.words.map(({ eventId }) => eventId);
    for (const [eventId, label] of [
      [11, "proxy answer receipt"],
      [12, "daily learning ask answer"],
      [13, "daily learning ask comment"],
      [14, "saved daily approval answer"],
      [15, "saved daily approval comment"],
      [16, "daily notice receipt"],
      [18, "recovered daily approval answer"],
    ] as const) {
      expect(admitted, label).not.toContain(eventId);
    }
    expect(captured.words).toEqual([
      {
        project: "CASE",
        link: `dispatch://CASE/artifact/${pendingArtifact}/ask/${id(205)}`,
        text: "Keep a signed rollback copy.",
        at: "2026-12-30T00:00:01.002020Z",
        eventId: 20,
        context: "Approve spec-rollout.md (version 3)?",
        selected: [],
      },
      {
        project: "CASE",
        link: `dispatch://CASE/artifact/${reviewArtifact}/comment/${id(304)}`,
        text: "Require a restore check before every production rollout.",
        at: "2026-12-30T00:00:01.002021Z",
        eventId: 21,
        context: `dispatch://CASE/artifact/${reviewArtifact}`,
      },
    ]);
    expect(captured.through).toBe(21);
    expect(paths).toEqual([
      "/api/v2/events?sort=id&after=10&before=22&limit=100",
      scopedHead,
      scopedPage,
    ]);
  } finally {
    Bun.spawn = spawn;
    if (originalStateHome === undefined) delete process.env.XDG_STATE_HOME;
    else process.env.XDG_STATE_HOME = originalStateHome;
    await rm(dir, { recursive: true, force: true });
  }
});
