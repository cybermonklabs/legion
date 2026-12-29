import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DispatchRecorder } from "./record-dispatch.ts";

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

function request(id: string, judge_session: string, at: string) {
  return {
    id,
    judge_session,
    phase: "response",
    service: "dispatch",
    route: "/api/v1/asks/{id}/answer",
    method: "POST",
    status: 200,
    idempotency_replayed: false,
    item,
    reply: { schema: "dispatch-answer", item, at },
  };
}

test("captures an exact native replacement without changing the waiting-item lifecycle", async () => {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-answer-replacements-"));
  const configPath = join(dir, "recorder.json");
  const expectedPath = join(dir, "expected.json");
  const requestsPath = join(dir, "requests.jsonl");
  const before = [
    opened(101, 1, item, "2026-01-01T00:00:01Z"),
    answered(108, 2, item, original),
    opened(115, 3, otherItem, "2026-01-01T00:00:03Z"),
    answered(119, 4, otherItem, { ...original, at: "2026-01-01T00:00:04Z" }),
  ];
  const changed = answered(132, 5, item, replacement, original);
  let events = [...before, changed];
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
      if (req.method !== "GET" || req.headers.get("authorization") !== `Bearer ${token}`) {
        return new Response(null, { status: 403 });
      }
      const url = new URL(req.url);
      if (url.pathname === "/api/v1/whoami") return Response.json({ kind: "user", login: owner });
      if (url.pathname === `/api/v1/issues/${issue}/events`) {
        const ids = url.searchParams.get("ids")?.split(",").map(Number);
        if (ids?.length === 2) return Response.json(events.filter((row) => ids.includes(row.id)));
      }
      if (url.pathname === "/api/v1/events/log") {
        const after = Number(url.searchParams.get("after"));
        return Response.json(events.filter((row) => row.id > after));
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
  const writeRequests = (...requests: object[]) =>
    writeFileSync(requestsPath, requests.map((row) => JSON.stringify(row)).join("\n"));
  async function capture(name: string, scope: object = expected, allowUnrecorded = false) {
    writeFileSync(expectedPath, JSON.stringify(scope));
    const path = join(dir, `${name}.json`);
    const proc = Bun.spawn(
      [
        process.execPath,
        new URL("./dispatch-answer-replacements.ts", import.meta.url).pathname,
        configPath,
        expectedPath,
        path,
        ...(allowUnrecorded ? ["--allow-unrecorded"] : [requestsPath]),
      ],
      { env: { ...process.env, [tokenEnv]: token }, stdout: "pipe", stderr: "pipe" }
    );
    const [code, stdout, stderr] = await Promise.all([
      proc.exited,
      new Response(proc.stdout).text(),
      new Response(proc.stderr).text(),
    ]);
    for (const secret of [originalBody.trim(), replacementBody.trim(), token]) {
      expect(stdout + stderr).not.toContain(secret);
    }
    return { code, stderr, path };
  }
  async function rejects(name: string, error: RegExp, scope: object = expected) {
    const result = await capture(name, scope);
    expect(result.code).toBe(2);
    expect(result.stderr).toMatch(error);
    expect(existsSync(result.path)).toBe(false);
  }
  try {
    writeFileSync(configPath, JSON.stringify({ dispatch: config }));
    const firstRequest = request(originalRequest, judge, originalAt);
    const repairRequest = request(replacementRequest, repairer, replacementAt);
    writeRequests(firstRequest, repairRequest);
    const population = [
      ["101", "arrival"],
      ["108", "close"],
      ["115", "arrival"],
      ["119", "close"],
    ];
    expect(await lifecycle()).toEqual(population);
    const captured = await capture("complete");
    expect({ code: captured.code, stderr: captured.stderr }).toEqual({ code: 0, stderr: "" });
    expect(statSync(captured.path).mode & 0o777).toBe(0o600);
    expect(JSON.parse(readFileSync(captured.path, "utf8"))).toMatchObject({
      issue,
      item,
      original: {
        event_id: 108,
        event_at: originalAt,
        actor: { kind: "user", id: owner, act: originalAct },
        answer: original,
        request: { id: originalRequest, judge_session: judge },
      },
      replacement: {
        event_id: 132,
        event_at: replacementAt,
        actor: { kind: "user", id: owner, act: replacementAct },
        answer: replacement,
        request: { id: replacementRequest, judge_session: repairer },
      },
    });
    writeRequests(firstRequest);
    await rejects("missing-repair-request", /matching recorded request/);
    await rejects("omitted-repair-request-id", /two distinct recorder request IDs/, {
      ...expected,
      replacement: { event_id: 132 },
    });
    writeRequests({ ...firstRequest, judge_session: null }, repairRequest);
    await rejects("missing-session", /matching recorded request/);
    writeRequests(firstRequest, { ...repairRequest, idempotency_replayed: true });
    await rejects("replayed-repair", /matching recorded request/);
    writeRequests(firstRequest, repairRequest);

    const nativeOnly = await capture(
      "native-only",
      { ...expected, original: { event_id: 108 }, replacement: { event_id: 132 } },
      true
    );
    expect(nativeOnly.code).toBe(0);
    expect(JSON.parse(readFileSync(nativeOnly.path, "utf8"))).toMatchObject({
      original: { event_id: 108, request: null },
      replacement: { event_id: 132, request: null },
    });

    await rejects("other-ask", /replacement event/, {
      ...expected,
      replacement: { ...expected.replacement, event_id: 119 },
    });
    events = [...before, answered(132, 5, item, replacement)];
    await rejects("nonreplacement", /replacement event/);
    events = [...before, changed];
    await rejects("wrong-request", /matching recorded request/, {
      ...expected,
      replacement: { event_id: 132, request_id: otherItem },
    });
    writeRequests(firstRequest, { ...repairRequest, judge_session: judge });
    await rejects("wrong-sender", /matching recorded request/);
    writeRequests(firstRequest, repairRequest);
    events = [
      ...before,
      answered(132, 5, item, replacement, { ...original, text: "different predecessor" }),
    ];
    await rejects("wrong-original", /original answer/);
    events = before;
    await rejects("omitted", /replacement event/);
    expect(await lifecycle()).toEqual(population);
    events = [];
    await rejects("empty", /no events/i);
  } finally {
    server.stop(true);
    if (savedToken === undefined) delete process.env[tokenEnv];
    else process.env[tokenEnv] = savedToken;
  }
});
