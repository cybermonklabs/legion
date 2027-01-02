import { expect, onTestFinished, test } from "bun:test";
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runReplacementCommand } from "./dispatch-answer-replacements.ts";
import { DispatchRecorder } from "./record-dispatch.ts";

const directory = temporaryDirectory("dispatch-answer-replacements", { root: memoryRoot() });

const issue = "CHECK-14";
const owner = "owner@example.invalid";
const item = "11111111-1111-4111-8111-111111111111";
const otherItem = "22222222-2222-4222-8222-222222222222";
const judge = "33333333-3333-4333-8333-333333333333";
const repairer = "44444444-4444-4444-8444-444444444444";
const originalRequest = "55555555-5555-4555-8555-555555555555";
const replacementRequest = "66666666-6666-4666-8666-666666666666";
const token = "fixture-read-bearer";
const tokenEnv = "OWNER_REPLACEMENT_FIXTURE_TOKEN";
const start = "2026-01-01T00:00:00Z";
const originalAt = "2026-01-01T00:00:02.111111Z";
const replacementAt = "2026-01-01T00:00:05.222222Z";
const originalBody = "Original private answer.\n";
const replacementBody = "Corrected private answer.\n";
const originalAct = { token_id: "fixture-original-token-id", scopes: ["person"] };
const replacementAct = { session: repairer, session_proven: true };
const original = {
  user: owner,
  selected: ["Ship"],
  text: originalBody,
  at: originalAt,
  act: originalAct,
};
const replacement = {
  user: owner,
  selected: ["Hold"],
  text: replacementBody,
  at: replacementAt,
  act: replacementAct,
};

function event(
  id: number,
  seq: number,
  type: string,
  created_at: string,
  actor: object,
  payload: object
) {
  return {
    id,
    seq,
    issue_key: issue,
    artifact_id: null,
    project: "CHECK",
    type,
    actor,
    notify: true,
    created_at,
    payload,
  };
}

function opened(id: number, seq: number, ask: string, at: string) {
  return event(
    id,
    seq,
    "ask.opened",
    at,
    { kind: "session", id: judge, proven: true },
    {
      id: ask,
      issue_key: issue,
      kind: "question",
      state: "open",
      created_at: at,
      waiting_on: "human",
      waiting_on_person: owner,
    }
  );
}

function answered(
  id: number,
  seq: number,
  ask: string,
  answer: typeof original | typeof replacement,
  previous?: typeof original
) {
  return event(
    id,
    seq,
    "ask.answered",
    answer.at,
    { kind: "user", id: owner, proven: true, act: answer.act },
    {
      id: ask,
      issue_key: issue,
      kind: "question",
      state: "answered",
      answer,
      ...(previous && { previous_answer: previous }),
    }
  );
}

function request(id: string, judge_session: string, at: string, eventId: string) {
  return {
    id,
    judge_session,
    phase: "response",
    service: "dispatch",
    route: "/api/v2/answers",
    method: "POST",
    status: 201,
    idempotency_replayed: false,
    item,
    reply: { schema: "dispatch-answer", item, at, event_ids: [eventId] },
  };
}

test("captures an exact native replacement without changing the waiting-item lifecycle", async () => {
  const dir = directory;
  const configPath = join(dir, "recorder.json");
  const prior = answered(108, 2, item, original);
  const before = [
    opened(101, 1, item, "2026-01-01T00:00:01Z"),
    prior,
    opened(115, 3, otherItem, "2026-01-01T00:00:03Z"),
    answered(119, 4, otherItem, { ...original, at: "2026-01-01T00:00:04Z" }),
  ];
  const changed = answered(132, 5, item, replacement, original);
  let events = [...before, changed];
  const captureEvents = new Map<string, { sourceEvents: typeof events; scopedReply: unknown }>();
  const scopedPage = { total: null, next: null };
  const expected = {
    issue,
    item,
    original: { event_id: 108, request_id: originalRequest },
    replacement: { event_id: 132, request_id: replacementRequest },
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(req) {
      const authorization = req.headers.get("authorization") ?? "";
      const capture = captureEvents.get(authorization);
      const visibleEvents = authorization === `Bearer ${token}` ? events : capture?.sourceEvents;
      if (req.method !== "GET" || !visibleEvents) {
        return new Response(null, { status: 403 });
      }
      const url = new URL(req.url);
      if (url.pathname.startsWith("/api/v1/")) return new Response(null, { status: 410 });
      if (url.pathname === "/api/v2/me")
        return Response.json({ kind: "agent", person: owner, cut: null });
      if (url.pathname === "/api/v2/events") {
        const limit = Number(url.searchParams.get("limit"));
        if (capture) {
          const ids = url.searchParams.get("ids")?.split(",").map(Number);
          if (url.searchParams.get("issue") !== issue || ids?.length !== 2 || limit !== 2)
            return new Response(null, { status: 400 });
          const items = visibleEvents.filter((row) => ids.includes(row.id));
          return Response.json(capture.scopedReply ?? { ...scopedPage, items });
        }
        const after = Number(url.searchParams.get("after"));
        const items = visibleEvents.filter((row) => row.id > after).slice(0, limit);
        return Response.json({ items, total: null, next: null });
      }
      return new Response(null, { status: 404 });
    },
  });
  const config = { url: `http://127.0.0.1:${server.port}`, owner, token_env: tokenEnv };
  const savedToken = process.env[tokenEnv];
  process.env[tokenEnv] = token;
  const recorder = new DispatchRecorder(config);
  const lifecycle = async () => {
    const cursor = {
      dispatch: 0,
      dispatch_at: null,
      github: 0,
      github_stream: null,
      github_through: null,
      github_offset: 0,
    };
    const { events } = await recorder.poll(cursor, new Map(), start, null);
    return events.map((row) => [row.event_id, row.action]);
  };
  const firstRequest = request(originalRequest, judge, originalAt, "108");
  const repairRequest = request(replacementRequest, repairer, replacementAt, "132");
  const stateRepair = {
    ...repairRequest,
    route: "/api/v2/asks/{id}/state",
    method: "PUT",
    status: 200,
    reply: { ...repairRequest.reply, event_ids: ["132"] },
  };
  const controller = new AbortController();
  onTestFinished(() => controller.abort());

  interface CaptureOptions {
    scope?: object;
    requests?: object[];
    sourceEvents?: typeof events;
    scopedReply?: unknown;
    allowUnrecorded?: boolean;
    inProcess?: boolean;
  }

  async function capture(
    name: string,
    {
      scope = expected,
      requests = [firstRequest, repairRequest],
      sourceEvents = events,
      scopedReply,
      allowUnrecorded = false,
      inProcess = false,
    }: CaptureOptions = {}
  ) {
    controller.signal.throwIfAborted();
    const expectedPath = join(dir, `${name}.expected.json`);
    const requestsPath = join(dir, `${name}.requests.jsonl`);
    writeFileSync(expectedPath, JSON.stringify(scope));
    if (!allowUnrecorded)
      writeFileSync(requestsPath, requests.map((row) => JSON.stringify(row)).join("\n"));
    const path = join(dir, `${name}.json`);
    const captureToken = `${token}-${name}`;
    const authorization = `Bearer ${captureToken}`;
    captureEvents.set(authorization, { sourceEvents, scopedReply });
    const captureConfig = inProcess ? join(dir, `${name}.config.json`) : configPath;
    const captureTokenEnv = inProcess ? `${tokenEnv}_${name.replaceAll("-", "_")}` : tokenEnv;
    const args = [
      captureConfig,
      expectedPath,
      path,
      ...(allowUnrecorded ? ["--allow-unrecorded"] : [requestsPath]),
    ];
    try {
      const { code, stdout, stderr } = await (inProcess
        ? executeInProcess()
        : executeInChild()
      ).finally(() => controller.signal.throwIfAborted());
      for (const secret of [originalBody.trim(), replacementBody.trim(), token]) {
        expect(stdout + stderr).not.toContain(secret);
      }
      return { code, stderr, path };
    } finally {
      captureEvents.delete(authorization);
    }

    async function executeInProcess() {
      writeFileSync(
        captureConfig,
        JSON.stringify({ dispatch: { ...config, token_env: captureTokenEnv } })
      );
      const saved = process.env[captureTokenEnv];
      process.env[captureTokenEnv] = captureToken;
      let stdout = "";
      let stderr = "";
      try {
        const code = await runReplacementCommand(args, {
          log: (message) => {
            stdout += `${message}\n`;
          },
          error: (message) => {
            stderr += `${message}\n`;
          },
        });
        return { code, stdout, stderr };
      } finally {
        if (saved === undefined) delete process.env[captureTokenEnv];
        else process.env[captureTokenEnv] = saved;
      }
    }

    async function executeInChild() {
      const proc = Bun.spawn(
        [
          process.execPath,
          new URL("./dispatch-answer-replacements.ts", import.meta.url).pathname,
          ...args,
        ],
        {
          env: { ...process.env, [tokenEnv]: captureToken },
          signal: controller.signal,
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [code, stdout, stderr] = await Promise.all([
        proc.exited,
        new Response(proc.stdout).text(),
        new Response(proc.stderr).text(),
      ]);
      return { code, stdout, stderr };
    }
  }

  async function rejects(name: string, error: RegExp, options?: CaptureOptions) {
    const result = await capture(name, {
      ...options,
      inProcess: name !== "missing-repair-request",
    });
    expect(result.code, name).toBe(2);
    expect(result.stderr, name).toMatch(error);
    expect(existsSync(result.path), name).toBe(false);
  }
  try {
    writeFileSync(configPath, JSON.stringify({ dispatch: config }));
    const population = [
      ["101", "arrival"],
      ["108", "close"],
      ["115", "arrival"],
      ["119", "close"],
    ];
    expect(await lifecycle()).toEqual(population);
    const [captured, withStateWrite, nativeOnly] = await Promise.all([
      capture("complete"),
      capture("complete-with-state-write", {
        requests: [
          {
            ...firstRequest,
            route: "/api/v2/artifacts/{id}/reviews",
            item: otherItem,
            reply: { ...firstRequest.reply, artifact_id: otherItem },
          },
          stateRepair,
        ],
        inProcess: true,
      }),
      capture("native-only", {
        scope: { ...expected, original: { event_id: 108 }, replacement: { event_id: 132 } },
        allowUnrecorded: true,
      }),
    ]);
    expect({ code: captured.code, stderr: captured.stderr }).toEqual({ code: 0, stderr: "" });
    expect(statSync(captured.path).mode & 0o777).toBe(0o600);
    expect(JSON.parse(readFileSync(captured.path, "utf8"))).toMatchObject({
      issue,
      item,
      original: {
        event_id: 108,
        event_at: originalAt,
        seq: 2,
        actor: { kind: "user", id: owner, act: originalAct },
        answer: original,
        request: { id: originalRequest, judge_session: judge },
      },
      replacement: {
        event_id: 132,
        event_at: replacementAt,
        seq: 5,
        actor: { kind: "user", id: owner, act: replacementAct },
        answer: replacement,
        request: { id: replacementRequest, judge_session: repairer },
      },
    });
    expect({ code: withStateWrite.code, stderr: withStateWrite.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(JSON.parse(readFileSync(withStateWrite.path, "utf8"))).toMatchObject({
      replacement: { event_id: 132, request: { id: replacementRequest, judge_session: repairer } },
    });
    expect(nativeOnly.code).toBe(0);
    expect(JSON.parse(readFileSync(nativeOnly.path, "utf8"))).toMatchObject({
      original: { event_id: 108, request: null },
      replacement: { event_id: 132, request: null },
    });

    const cases: [string, RegExp, CaptureOptions?][] = [
      ["missing-repair-request", /matching recorded request/, { requests: [firstRequest] }],
      [
        "omitted-repair-request-id",
        /two distinct recorder request IDs/,
        { scope: { ...expected, replacement: { event_id: 132 } }, requests: [firstRequest] },
      ],
      [
        "missing-session",
        /matching recorded request/,
        { requests: [{ ...firstRequest, judge_session: null }, repairRequest] },
      ],
      [
        "wrong-state-event",
        /matching recorded request/,
        {
          requests: [
            firstRequest,
            { ...stateRepair, reply: { ...stateRepair.reply, event_ids: ["108"] } },
          ],
        },
      ],
      [
        "wrong-answer-event",
        /matching recorded request/,
        {
          requests: [
            firstRequest,
            { ...repairRequest, reply: { ...repairRequest.reply, event_ids: ["108"] } },
          ],
        },
      ],
      [
        "replayed-repair",
        /matching recorded request/,
        { requests: [firstRequest, { ...repairRequest, idempotency_replayed: true }] },
      ],
      [
        "identical-without-write",
        /matching recorded request/,
        { requests: [firstRequest, { ...repairRequest, status: 200 }] },
      ],
      [
        "wrong-method",
        /matching recorded request/,
        { requests: [firstRequest, { ...repairRequest, method: "PUT" }] },
      ],
      [
        "obsolete-route",
        /matching recorded request/,
        { requests: [firstRequest, { ...repairRequest, route: "/api/v2/asks/{id}/answer" }] },
      ],
      [
        "receipt-for-a-different-ask",
        /matching recorded request/,
        {
          requests: [
            firstRequest,
            { ...repairRequest, reply: { ...repairRequest.reply, item: otherItem } },
          ],
        },
      ],
      [
        "other-ask",
        /replacement event/,
        { scope: { ...expected, replacement: { ...expected.replacement, event_id: 119 } } },
      ],
      [
        "nonreplacement",
        /replacement event/,
        { sourceEvents: [...before, answered(132, 5, item, replacement)] },
      ],
      [
        "wrong-request",
        /matching recorded request/,
        { scope: { ...expected, replacement: { event_id: 132, request_id: otherItem } } },
      ],
      [
        "wrong-sender",
        /matching recorded request/,
        { requests: [firstRequest, { ...repairRequest, judge_session: judge }] },
      ],
      [
        "wrong-original",
        /original answer/,
        {
          sourceEvents: [
            ...before,
            answered(132, 5, item, replacement, { ...original, text: "different predecessor" }),
          ],
        },
      ],
      ["omitted", /replacement event/, { sourceEvents: before }],
      ["empty", /no events/i, { sourceEvents: [] }],
      ["old-event-array", /did not contain an object/, { scopedReply: [prior, changed] }],
      [
        "unexpected-event-id",
        /unexpected/,
        { scopedReply: { ...scopedPage, items: [prior, { ...changed, id: 133 }] } },
      ],
      [
        "duplicate-event-id",
        /duplicate|did not advance in source order/,
        { scopedReply: { ...scopedPage, items: [prior, prior] } },
      ],
      [
        "extra-page",
        /returned another page/,
        {
          scopedReply: {
            ...scopedPage,
            items: [prior, changed],
            next: "/api/v2/events?issue=CHECK-14&ids=108,132&limit=2&after_seq=5",
          },
        },
      ],
      [
        "foreign-issue",
        /expected issue/,
        { sourceEvents: [prior, { ...changed, issue_key: "OTHER-14" }] },
      ],
      [
        "nonascending-sequence",
        /did not match the original answer/,
        { sourceEvents: [prior, { ...changed, seq: 2 }] },
      ],
    ];
    const concurrentCaptures = 4;
    for (let first = 0; first < cases.length; first += concurrentCaptures) {
      const completed = await Promise.allSettled(
        cases
          .slice(first, first + concurrentCaptures)
          .map(([name, error, options]) => rejects(name, error, options))
      );
      for (const result of completed) if (result.status === "rejected") throw result.reason;
    }
    events = before;
    expect(await lifecycle()).toEqual(population);
  } catch (error) {
    if (!controller.signal.aborted || error !== controller.signal.reason) throw error;
  } finally {
    server.stop(true);
    if (savedToken === undefined) delete process.env[tokenEnv];
    else process.env[tokenEnv] = savedToken;
  }
});
