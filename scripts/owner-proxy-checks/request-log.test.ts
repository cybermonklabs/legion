import { expect, onTestFinished, test } from "bun:test";
import assert from "node:assert/strict";
import { once } from "node:events";
import { readFileSync, watch } from "node:fs";
import { mkdtemp, readFile, stat, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { type AddressInfo, connect } from "node:net";
import { dirname, join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { declaredOperations } from "./declared-operations";
import { requestLogFetch } from "./request-log";

const keyA = "fixture-private-ingress-a";
const keyB = "fixture-private-ingress-b";
const authorization = ["Bearer", "fixture-private-credential"].join(" ");
const proof = "fixture-private-dpop";
const queryToken = "fixture-private-query";
const requestPayload = "fixture-private-request-body";
const responsePayload = "fixture-private-response-body";
const approvalId = "93e57aef-a0e2-4579-975a-18f948164a6a";
const questionId = "f85127b2-dfc0-4764-af10-62d153dfd4da";
const brokerId = "b1c022ea-e936-44d6-9384-d33c17b5b704";
const grantId = "d1536560-84ac-4428-a3e2-db068c82d27e";
const firstJudge = "93e57aef-a0e2-7579-975a-18f948164a6a";
const secondJudge = "f85127b2-dfc0-7764-af10-62d153dfd4da";
const credentials = [{ id: "shared-credential", service: "dispatch", env: "FIXTURE_BEARER" }];
const workers = [
  { worker: "worker-a", session: "session-a", ingressKeyEnv: "FIXTURE_INGRESS_A" },
  { worker: "worker-b", session: "session-b", ingressKeyEnv: "FIXTURE_INGRESS_B" },
];

const loopback = { hostname: "127.0.0.1", port: 0 } as const;
const fixtureRoot = temporaryDirectory("owner-proxy-request-log", { root: memoryRoot() });

interface RunningRecorder {
  cli: Bun.Subprocess<"ignore", "pipe", "pipe">;
  log: string;
  url: string;
}

async function launch(
  upstreams: Record<string, { origin: string; proxyEnv?: string; caFileEnv?: string }>,
  extra = {},
  environment: Record<string, string> = {},
  signal?: AbortSignal
): Promise<RunningRecorder> {
  signal?.throwIfAborted();
  const scratch = await mkdtemp(join(fixtureRoot, "request-log-"));
  const log = join(scratch, "requests.jsonl");
  const config = join(scratch, "config.json");
  await writeFile(config, JSON.stringify({ log, upstreams, workers, credentials, ...extra }));
  signal?.throwIfAborted();
  const cli = Bun.spawn(
    [process.execPath, join(import.meta.dir, "request-log.ts"), "--config", config],
    {
      env: {
        PATH: process.env.PATH,
        FIXTURE_INGRESS_A: keyA,
        FIXTURE_INGRESS_B: keyB,
        FIXTURE_BEARER: authorization.slice(7),
        ...environment,
      },
      signal,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const reader = cli.stdout.getReader();
  const decoder = new TextDecoder();
  let ready = "";
  try {
    while (!ready.includes("\n")) {
      const chunk = await reader.read();
      signal?.throwIfAborted();
      if (chunk.done) break;
      ready += decoder.decode(chunk.value, { stream: true });
    }
    expect(ready).toStartWith('{"url":"http://127.0.0.1:');
    return { cli, log, url: JSON.parse(ready).url as string };
  } catch (error) {
    cli.kill();
    await cli.exited;
    throw error;
  } finally {
    reader.releaseLock();
  }
}

function through(url: string, key: string, path: string, init: RequestInit = {}) {
  const headers = new Headers(init.headers);
  headers.set("x-request-log-key", key);
  headers.set("authorization", authorization);
  headers.set("dpop", proof);
  headers.set("x-envoy-session", "fixture-untrusted-session");
  return fetch(`${url}${path}`, { ...init, headers });
}

function evidenceRows(evidence: string) {
  return evidence
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

const credentialId = "00c6ea02-7b5b-4c32-a782-25f49ccbdadd";
const credentialOwner = "fixture-private-owner";
const credentialRepo = "fixture-private-repo";
const opaqueBrokerId = "fixture-private-broker-resource";
const brokerReplyRoutes = new Set(["/v1/requests", "/v1/requests/{id}"]);
const nonCredentialOperations = {
  dispatch: readFileSync(
    new URL("./non-credential-dispatch-operations.txt", import.meta.url),
    "utf8"
  )
    .trim()
    .split("\n"),
  broker: [
    "GET /.well-known/oauth-authorization-server",
    "GET /approve/assets/approve.css",
    "GET /healthz",
    "GET /v1/linux/ordinary/installs",
    "POST /v1/linux/ordinary/installs",
    "POST /v1/linux/ordinary/installs/retire-request",
    "POST /v1/linux/ordinary/installs/{admission}/retire",
    "GET /v1/linux/ordinary/installs/{admission}/observations/{observation}/runs",
    "POST /v1/linux/ordinary/installs/{admission}/observations/{observation}/import",
    "GET /v1/linux/ordinary/installs/{admission}/observations/{observation}/github/{path...}",
    "GET /v1/project-repositories",
    "GET /v1/nats-hold",
    "PUT /v1/nats-hold",
    "POST /v1/nats-hold/restore",
    "PUT /v1/nats-hold/records",
    "GET /v1/nats-hold/records",
    "DELETE /v1/nats-hold/records",
    "PUT /v1/nats-hold/cutover",
    "GET /v1/nats-hold/cutover",
    "GET /v1/nats/sessions/{session}/path",
    "PUT /v1/nats/sessions/{session}/path",
    "GET /v1/nats/sessions",
  ],
};
const retiredDispatchReads = new Set([
  "/api/v1/events/log",
  "/api/v1/inbox",
  "/api/v1/issues/{key}/events",
  "/api/v1/whoami",
]);
const retiredAskOperations: Readonly<Record<string, true>> = {
  "DELETE {id}/followers/{session_id}": true,
  "GET open": true,
  "GET {id}": true,
  "GET {id}/followers": true,
  "GET {id}/rewrites/stream": true,
  "PATCH {id}": true,
  "POST {id}/answer": true,
  "POST {id}/decline": true,
  "POST {id}/instructed-rewrites": true,
  "POST {id}/resolve": true,
  "PUT {id}/agreement": true,
  "PUT {id}/asked-of": true,
  "PUT {id}/followers/{session_id}": true,
};

function credentialCases(service: "dispatch" | "broker") {
  const listed = nonCredentialOperations[service];
  const requiredDeclarations = listed.filter(
    (operation) =>
      !operation.startsWith("? ") && (service === "broker" || !/ \/api\/v1(?:\/|$)/.test(operation))
  );
  const ordinary = new Set(listed.map((operation) => operation.replace(/^\? /, "")));
  const declared = declaredOperations(service);
  const operations = new Set(declared.map(({ method, route }) => `${method} ${route}`));
  assert.deepEqual(
    requiredDeclarations.filter((operation) => !operations.has(operation)),
    []
  );
  const credentials = declared.filter(({ method, route }) => {
    if (ordinary.has(`${method} ${route}`)) return false;
    if (service === "broker") return true;
    if (method === "GET" && retiredDispatchReads.has(route)) return false;
    const [, api, version, resource, ...suffix] = route.split("/");
    return (
      api !== "api" ||
      version !== "v1" ||
      resource !== "asks" ||
      !Object.hasOwn(retiredAskOperations, `${method} ${suffix.join("/")}`)
    );
  });
  assert(credentials.length > 0, `No protected ${service} operations`);
  return credentials.flatMap(({ method, route }) => {
    const carriesReceiptId =
      service === "broker" &&
      (route.startsWith("/v1/requests/{id}") || route === "/v1/grants/{id}/values");
    const inputs: Record<string, string> = {
      "{owner}": credentialOwner,
      "{repo}": credentialRepo,
    };
    return [false, true].map((encoded) => {
      const path = route
        .split("/")
        .map((segment) => {
          if (segment.startsWith("{")) {
            return inputs[segment] ?? (carriesReceiptId ? opaqueBrokerId : credentialId);
          }
          return encoded
            ? segment.replace(/[a-z]/i, (letter) => `%${letter.charCodeAt(0).toString(16)}`)
            : segment;
        })
        .join("/");
      return { method, path, route };
    });
  });
}

const requestsPerBatch = 12;
const credentialBatches = (["dispatch", "broker"] as const).flatMap((service) => {
  const cases = credentialCases(service);
  return Array.from({ length: Math.ceil(cases.length / requestsPerBatch) }, (_, index) => {
    const start = index * requestsPerBatch;
    return [service, index + 1, cases.slice(start, start + requestsPerBatch)] as const;
  });
});

test.each(credentialBatches)(
  "CLI names %s credential routes without retaining their inputs (batch %d)",
  async (service, _batch, cases) => {
    const controller = new AbortController();
    const { signal } = controller;
    onTestFinished(() => controller.abort());
    const numericCode = "97412345678913";
    const query = `?code=${queryToken}&after=${numericCode}`;
    const responseBody = JSON.stringify({ state: "pending", private: responsePayload });
    const pending = new Set(cases.map(({ method, path }) => `${method} ${path}${query}`));
    const ordinaryPath =
      service === "broker" ? "/v1/linux/ordinary/installs" : "/unrelated-fixture-path";
    pending.add(`GET ${ordinaryPath}${query}`);
    const upstream = Bun.serve({
      ...loopback,
      fetch(request) {
        const { pathname, search } = new URL(request.url);
        return pending.delete(`${request.method} ${pathname}${search}`)
          ? new Response(responseBody)
          : new Response(null, { status: 404 });
      },
    });
    let run: RunningRecorder | undefined;
    try {
      run = await launch(
        { [service]: { origin: upstream.url.origin } },
        { credentials: [] },
        {},
        signal
      );
      const { url, log } = run;
      const receipts = await Promise.all(
        cases.map(async ({ method, path }) => {
          const read = method === "GET" || method === "HEAD";
          const response = await through(url, keyA, `/${service}${path}${query}`, {
            method,
            signal,
            ...(read ? {} : { body: requestPayload }),
          }).finally(() => signal.throwIfAborted());
          expect(response.status, `${method} ${path}`).toBe(200);
          const body = await response.text().finally(() => signal.throwIfAborted());
          expect(body).toBe(method === "HEAD" ? "" : responseBody);
          return response.headers.get("x-request-log-id");
        })
      );
      const ordinary = await through(url, keyA, `/${service}${ordinaryPath}${query}`, {
        signal,
      }).finally(() => signal.throwIfAborted());
      expect(ordinary.status).toBe(200);
      await ordinary.text().finally(() => signal.throwIfAborted());
      const ordinaryReceipt = ordinary.headers.get("x-request-log-id");
      expect([...pending]).toEqual([]);
      const evidence = await readFile(log, "utf8").finally(() => signal.throwIfAborted());
      const rows = evidence
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      const names = cases.map(({ method, path, route }, index) => ({
        operation: `${method} ${path}`,
        expected: route,
        actual: rows.find((row) => row.phase === "response" && row.id === receipts[index])?.route,
      }));
      const exemptions =
        service === "dispatch" ? "non-credential-dispatch-operations.txt" : "request-log.test.ts";
      expect(
        names.filter(({ expected, actual }) => expected !== actual),
        `Name credential routes in request-evidence.ts. List non-credential ${service} operations in ${exemptions}.`
      ).toEqual([]);
      for (const [index, { method, route }] of cases.entries()) {
        const recorded = rows.filter((row) => row.id === receipts[index]);
        expect(recorded.map((row) => row.phase)).toEqual([
          "attempt",
          "forward",
          "upstream-headers",
          "response",
        ]);
        for (const row of recorded) {
          expect(row).toMatchObject({
            version: 2,
            service,
            method,
            route,
            params: {},
            redactedQueryCount: 2,
          });
          expect(row.params).toEqual({});
          expect(row.item).toBeUndefined();
        }
        if (service === "broker" && brokerReplyRoutes.has(route)) {
          expect(recorded.at(-1)?.reply, `${method} ${route}`).toMatchObject({
            schema: "broker-request",
            state: "pending",
          });
        } else {
          expect(recorded.at(-1)?.reply).toEqual({
            schema: method === "HEAD" ? "no-body" : "uninspected",
          });
        }
      }
      expect(
        rows.find((row) => row.phase === "response" && row.id === ordinaryReceipt)
      ).toMatchObject({
        version: 2,
        route: "other",
        params: {},
        redactedQueryCount: 2,
      });
      for (const secret of [
        credentialId,
        credentialOwner,
        credentialRepo,
        opaqueBrokerId,
        queryToken,
        numericCode,
        requestPayload,
        responsePayload,
      ]) {
        expect(evidence).not.toContain(secret);
      }
    } catch (error) {
      if (!signal.aborted || error !== signal.reason) throw error;
    } finally {
      run?.cli.kill();
      await run?.cli.exited;
      upstream.stop(true);
    }
  }
);

test.each([
  ["swapped judge IDs", true],
  ["correct judge IDs", false],
])("CLI joins concurrent writes under one credential: %s", async (_label, swapped) => {
  const firstReached = Promise.withResolvers<void>();
  const secondReached = Promise.withResolvers<void>();
  const answerAt = new Date().toISOString();
  const path = "/api/v2/answers";
  const writes = [
    {
      item: approvalId,
      request: JSON.stringify(
        {
          ask: approvalId,
          outcome: "changes_requested",
          expected_edited_at: null,
          artifacts: [{ id: grantId, version: 3 }],
          reason: requestPayload,
        },
        null,
        2
      ),
      reply: JSON.stringify({
        id: "48302",
        type: "answer",
        ask_id: approvalId,
        outcome: "changes_requested",
        created_at: answerAt,
        text: responsePayload,
        write_recipients: { known: true, items: [], event_ids: [48302, 48304] },
      }),
    },
    {
      item: questionId,
      request: JSON.stringify(
        { ask: questionId, outcome: "answered", expected_edited_at: null, text: requestPayload },
        null,
        2
      ),
      reply: JSON.stringify({
        id: "48303",
        type: "answer",
        ask_id: questionId,
        outcome: "answered",
        created_at: answerAt,
        text: responsePayload,
        write_recipients: { known: true, items: [], event_ids: [48303] },
      }),
    },
  ] as const;
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      const body = await request.text();
      if (
        request.method !== "POST" ||
        new URL(request.url).pathname !== path ||
        request.headers.get("authorization") !== authorization ||
        request.headers.get("dpop") !== proof ||
        request.headers.has("x-request-log-key") ||
        request.headers.has("X-Owner-Proxy-Judge-Session")
      )
        return new Response(null, { status: 400 });
      const write = writes.find((call) => call.request === body);
      if (!write) return new Response(null, { status: 400 });
      if (write.item === approvalId) {
        firstReached.resolve();
        await secondReached.promise;
      } else {
        secondReached.resolve();
      }
      return new Response(write.reply, {
        status: 201,
        headers: { "content-type": "application/json" },
      });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const { url } = run;
    const send = (body: string, judge: string) =>
      requestLogFetch({
        url,
        key: keyA,
        origins: { dispatch: upstream.url.origin },
      })(`${upstream.url.origin}${path}`, {
        method: "POST",
        body,
        headers: {
          "content-type": "application/json",
          authorization,
          dpop: proof,
          "x-envoy-session": "fixture-untrusted-session",
          "X-Owner-Proxy-Judge-Session": judge,
        },
        signal: AbortSignal.timeout(2000),
      });
    const first = send(writes[0].request, swapped ? secondJudge : firstJudge);
    await Promise.race([
      firstReached.promise,
      first.then(() => {
        throw new Error("first call missed upstream");
      }),
    ]);
    const second = send(writes[1].request, swapped ? firstJudge : secondJudge);
    const replies = await Promise.all([first, second]);
    expect(replies.map((reply) => reply.status)).toEqual([201, 201]);
    expect(await Promise.all(replies.map((reply) => reply.text()))).toEqual(
      writes.map((write) => write.reply)
    );
    const evidence = await readFile(run.log, "utf8");
    const rows = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    const attempts = rows.filter((row) => row.phase === "attempt");
    expect(attempts).toHaveLength(2);
    expect(new Set(attempts.map((row) => row.id)).size).toBe(2);
    for (const [index, { item }] of writes.entries()) {
      const requestId = replies[index]?.headers.get("x-request-log-id");
      const attempt = attempts.find((row) => row.id === requestId);
      expect(attempt).toMatchObject({
        worker: "worker-a",
        session: "session-a",
        credential: "shared-credential",
        route: "/api/v2/answers",
        method: "POST",
      });
      expect(Number.isFinite(Date.parse(attempt.at))).toBe(true);
      expect(rows.find((row) => row.id === requestId && row.phase === "forward")).toMatchObject({
        item,
      });
      expect(rows.find((row) => row.id === requestId && row.phase === "response")).toMatchObject({
        status: 201,
        item,
        reply: {
          schema: "dispatch-answer",
          item,
          at: answerAt,
          event_ids: item === approvalId ? ["48302", "48304"] : ["48303"],
        },
      });
    }
    const expected = join(dirname(run.log), "expected-judges.json");
    await writeFile(
      expected,
      JSON.stringify([
        {
          service: "dispatch",
          route: "/api/v2/answers",
          item: approvalId,
          credential: "shared-credential",
          judge_session: firstJudge,
        },
        {
          service: "dispatch",
          route: "/api/v2/answers",
          item: questionId,
          credential: "shared-credential",
          judge_session: secondJudge,
        },
      ])
    );
    const check = Bun.spawn(
      [process.execPath, join(import.meta.dir, "request-judge-check.ts"), expected, run.log],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [status, stdout] = await Promise.all([check.exited, new Response(check.stdout).text()]);
    expect(status).toBe(swapped ? 1 : 0);
    expect(JSON.parse(stdout)).toMatchObject({ checked: 2, mismatches: swapped ? 2 : 0 });
    expect((await stat(run.log)).mode & 0o777).toBe(0o600);
    for (const secret of [
      keyA,
      keyB,
      authorization.slice(7),
      proof,
      requestPayload,
      responsePayload,
      "fixture-untrusted-session",
    ]) {
      expect(evidence).not.toContain(secret);
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI joins a submitted GitHub review by native ID and authenticated writing session", async () => {
  const repository = "example/scratch";
  const route = "/repos/{repository}/pulls/{number}/reviews";
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      const ids: Record<string, number> = { "1": 99, "2": 43, "3": 44 };
      const pull = /^\/repos\/example\/scratch\/pulls\/([1-3])\/reviews$/.exec(
        new URL(request.url).pathname
      )?.[1];
      const review = pull && ids[pull];
      if (
        request.method !== "POST" ||
        !review ||
        request.headers.has("x-owner-proxy-judge-session")
      )
        return new Response(null, { status: 400 });
      return Response.json({ id: review, body: responsePayload }, { status: 201 });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin: upstream.url.origin } },
      {
        repositories: [repository],
        credentials: [{ service: "github", id: "shared-credential", env: "FIXTURE_BEARER" }],
      }
    );
    const expected = join(dirname(run.log), "expected-github-judges.json");
    await writeFile(
      expected,
      JSON.stringify(
        [
          { item: "1", review_id: "42" },
          { item: "2", review_id: "43" },
          { item: "3", review_id: "44" },
        ].map((review) => ({
          ...review,
          service: "github",
          repository,
          route,
          credential: "shared-credential",
          judge_session: firstJudge,
          session: "session-a",
        }))
      )
    );
    const { url } = run;
    const replies = await Promise.all(
      ["1", "2", "3"].map((pull) =>
        through(
          url,
          pull === "3" ? keyB : keyA,
          `/github/repos/${repository}/pulls/${pull}/reviews`,
          {
            method: "POST",
            headers: { "X-Owner-Proxy-Judge-Session": firstJudge },
          }
        )
      )
    );
    expect(replies.map((reply) => reply.status)).toEqual([201, 201, 201]);
    const check = Bun.spawn(
      [process.execPath, join(import.meta.dir, "request-judge-check.ts"), expected, run.log],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [status, stdout] = await Promise.all([check.exited, new Response(check.stdout).text()]);
    expect(status).toBe(1);
    expect(JSON.parse(stdout)).toEqual({
      checked: 3,
      mismatches: 2,
      failures: [
        { item: "1", reason: "response_count", responses: 0 },
        { item: "3", reason: "session", responses: 1 },
      ],
    });
    const evidence = await readFile(run.log, "utf8");
    const rows = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    const submitted = rows.find((row) => row.phase === "response" && row.item === "2");
    expect(submitted).toMatchObject({
      session: "session-a",
      judge_session: firstJudge,
      review_id: "43",
    });
    expect(evidence).not.toContain(responsePayload);
    expect(submitted?.reply).toEqual({ schema: "review" });
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI records the GitHub workflow run status filter", async () => {
  const repository = "example/widget";
  const path = `/repos/${repository}/actions/runs`;
  const runs = {
    waiting: { id: 92, status: "waiting", name: responsePayload },
    completed: { id: 93, status: "completed", name: responsePayload },
  };
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      const url = new URL(request.url);
      const status = url.searchParams.get("status");
      if (
        request.method !== "GET" ||
        url.pathname !== path ||
        url.searchParams.get("token") !== queryToken
      )
        return new Response(null, { status: 400 });
      if (status !== "waiting" && status !== "completed")
        return new Response(null, { status: 422 });
      return Response.json({ total_count: 1, workflow_runs: [runs[status]] });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin: upstream.url.origin } },
      {
        repositories: [repository],
        credentials: [{ service: "github", id: "shared-credential", env: "FIXTURE_BEARER" }],
      }
    );
    for (const status of ["waiting", "completed"] as const) {
      const response = await through(
        run.url,
        keyA,
        `/github${path}?status=${status}&token=${queryToken}`
      );
      expect(response.status).toBe(200);
      expect(await response.json()).toEqual({ total_count: 1, workflow_runs: [runs[status]] });
    }
    const invalid = await through(
      run.url,
      keyA,
      `/github${path}?status=${queryToken}&token=${queryToken}`
    );
    expect(invalid.status).toBe(422);
    const evidence = await readFile(run.log, "utf8");
    expect(evidence).not.toContain(queryToken);
    expect(evidence).not.toContain(responsePayload);
    expect(evidenceRows(evidence).filter((row) => row.phase === "response")).toMatchObject([
      {
        repository,
        route: "/repos/{repository}/actions/runs",
        params: { status: ["waiting"] },
        redactedQueryCount: 1,
        reply: { schema: "runs", count: 1 },
      },
      {
        repository,
        route: "/repos/{repository}/actions/runs",
        params: { status: ["completed"] },
        redactedQueryCount: 1,
        reply: { schema: "runs", count: 1 },
      },
      {
        repository,
        route: "/repos/{repository}/actions/runs",
        params: {},
        redactedQueryCount: 2,
        reply: { schema: "no-body" },
      },
    ]);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

function workflowRunReply(id: number, attempt: number | undefined, status = "waiting") {
  return Response.json({ id, status, run_attempt: attempt });
}

test("CLI checks the authenticated writing session for GitHub deployment decisions", async () => {
  const repository = "example/widget";
  const route = "/repos/{repository}/actions/runs/{id}/pending_deployments";
  const submissions = [
    { item: "91", key: keyA, session: "session-a" },
    { item: "92", key: keyB, session: "session-b" },
  ].map((submission) => ({
    ...submission,
    runPath: `/repos/${repository}/actions/runs/${submission.item}`,
  }));
  const payload = JSON.stringify({
    environment_ids: [7],
    state: "approved",
    comment: requestPayload,
  });
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      const pathname = new URL(request.url).pathname;
      if (request.method === "GET" && request.headers.get("authorization") === authorization) {
        const submission = submissions.find(({ runPath }) => runPath === pathname);
        if (submission) return workflowRunReply(Number(submission.item), 1);
      }
      if (
        request.method !== "POST" ||
        !submissions.some(({ runPath }) => `${runPath}/pending_deployments` === pathname) ||
        request.headers.get("authorization") !== authorization ||
        request.headers.has("x-owner-proxy-judge-session") ||
        (await request.text()) !== payload
      )
        return new Response(null, { status: 400 });
      return Response.json([{ id: 7, description: responsePayload }]);
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin: upstream.url.origin } },
      {
        repositories: [repository],
        credentials: [{ service: "github", id: "shared-credential", env: "FIXTURE_BEARER" }],
      }
    );
    const expected = join(dirname(run.log), "expected-deployment-judges.json");
    await writeFile(
      expected,
      JSON.stringify(
        submissions.map(({ item }) => ({
          service: "github",
          repository,
          route,
          item,
          run_attempt: 1,
          credential: "shared-credential",
          judge_session: firstJudge,
          session: "session-a",
        }))
      )
    );
    for (const { runPath, key } of submissions) {
      const response = await through(run.url, key, `/github${runPath}/pending_deployments`, {
        method: "POST",
        body: payload,
        headers: {
          "Content-Type": "application/json",
          "X-Owner-Proxy-Judge-Session": firstJudge,
        },
      });
      expect(response.status).toBe(200);
      expect(await response.json()).toEqual([{ id: 7, description: responsePayload }]);
    }
    const evidence = await readFile(run.log, "utf8");
    expect(evidenceRows(evidence).filter((row) => row.phase === "response")).toMatchObject(
      submissions.map(({ item, session }) => ({
        repository,
        route,
        item,
        session,
        credential: "shared-credential",
        judge_session: firstJudge,
        status: 200,
      }))
    );
    for (const privateValue of [authorization.slice(7), requestPayload, responsePayload]) {
      expect(evidence).not.toContain(privateValue);
    }
    const check = Bun.spawn(
      [process.execPath, join(import.meta.dir, "request-judge-check.ts"), expected, run.log],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [status, stdout] = await Promise.all([check.exited, new Response(check.stdout).text()]);
    expect(JSON.parse(stdout)).toEqual({
      checked: 2,
      mismatches: 1,
      failures: [{ item: "92", reason: "session", responses: 1 }],
    });
    expect(status).toBe(1);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI joins same-run GitHub deployment decisions by environment and authenticated session", async () => {
  const act = {
    service: "github",
    repository: "example/widget",
    route: "/repos/{repository}/actions/runs/{id}/pending_deployments",
    item: "92",
    credential: "shared-credential",
    judge_session: firstJudge,
  };
  const runPath = `/repos/${act.repository}/actions/runs/${act.item}`;
  const path = `${runPath}/pending_deployments`;
  const staging = { environmentId: 7, key: keyA, session: "session-a" };
  const production = { environmentId: 8, key: keyB, session: "session-b" };
  const payload = (environmentId: number) =>
    JSON.stringify({
      environment_ids: [environmentId],
      state: "approved",
      comment: requestPayload,
    });
  const allowedPayloads = [payload(7), payload(8)];
  const deploymentReply = [{ id: 301, description: responsePayload }];
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      if (
        request.method === "GET" &&
        new URL(request.url).pathname === runPath &&
        request.headers.get("authorization") === authorization
      )
        return workflowRunReply(92, 1);
      if (
        request.method !== "POST" ||
        new URL(request.url).pathname !== path ||
        request.headers.get("authorization") !== authorization ||
        request.headers.has("x-owner-proxy-judge-session") ||
        !allowedPayloads.includes(await request.text())
      )
        return new Response(null, { status: 400 });
      return Response.json(deploymentReply);
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin: upstream.url.origin } },
      {
        repositories: [act.repository],
        credentials: [{ service: "github", id: act.credential, env: "FIXTURE_BEARER" }],
      }
    );
    const expected = join(dirname(run.log), "expected-same-run-deployment-judges.json");
    await writeFile(
      expected,
      JSON.stringify(
        [staging, production].map(({ environmentId, session }) => ({
          ...act,
          environment_id: String(environmentId),
          run_attempt: 1,
          session,
        }))
      )
    );
    const captures = [];
    let capturedLength = 0;
    for (const swapped of [false, true]) {
      const submissions = [
        { gate: staging, sender: swapped ? production : staging },
        { gate: production, sender: swapped ? staging : production },
      ];
      for (const { gate, sender } of submissions) {
        const response = await through(run.url, sender.key, `/github${path}`, {
          method: "POST",
          body: payload(gate.environmentId),
          headers: {
            "Content-Type": "application/json",
            "X-Owner-Proxy-Judge-Session": firstJudge,
          },
        });
        expect(response.status).toBe(200);
        expect(await response.json()).toEqual(deploymentReply);
      }
      const recorded = await readFile(run.log, "utf8");
      const evidence = recorded.slice(capturedLength);
      capturedLength = recorded.length;
      const log = join(
        dirname(run.log),
        swapped ? "swapped-senders.jsonl" : "expected-senders.jsonl"
      );
      await writeFile(log, evidence, { mode: 0o600 });
      captures.push({ log, evidence, submissions, swapped });
    }
    const checks = await Promise.all(
      captures.map(async (capture) => {
        const check = Bun.spawn(
          [
            process.execPath,
            join(import.meta.dir, "request-judge-check.ts"),
            expected,
            capture.log,
          ],
          { stdout: "pipe", stderr: "pipe" }
        );
        const [status, stdout, stderr] = await Promise.all([
          check.exited,
          new Response(check.stdout).text(),
          new Response(check.stderr).text(),
        ]);
        return { ...capture, status, stdout, stderr };
      })
    );
    const sessionFailure = { item: "92", reason: "session", responses: 1 };
    for (const { evidence, submissions, swapped, status, stdout, stderr } of checks) {
      expect({ status, stderr }).toEqual({ status: swapped ? 1 : 0, stderr: "" });
      expect(JSON.parse(stdout)).toMatchObject({
        checked: 2,
        mismatches: swapped ? 2 : 0,
        failures: swapped
          ? [
              { ...sessionFailure, environment_id: "7" },
              { ...sessionFailure, environment_id: "8" },
            ]
          : [],
      });
      expect(evidenceRows(evidence).filter((row) => row.phase === "response")).toMatchObject(
        submissions.map(({ gate, sender }) => ({
          ...act,
          environment_ids: [String(gate.environmentId)],
          session: sender.session,
          status: 200,
        }))
      );
      for (const privateValue of [authorization.slice(7), requestPayload, responsePayload]) {
        expect(evidence).not.toContain(privateValue);
      }
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI joins GitHub deployment decisions to the native run attempt", async () => {
  const act = {
    service: "github",
    repository: "example/widget",
    route: "/repos/{repository}/actions/runs/{id}/pending_deployments",
    item: "92",
    environment_id: "7",
    credential: "shared-credential",
    judge_session: firstJudge,
    session: "session-a",
  };
  const runPath = `/repos/${act.repository}/actions/runs/${act.item}`;
  const payload = JSON.stringify({
    environment_ids: [7],
    state: "approved",
    comment: requestPayload,
  });
  const deploymentReply = [{ id: 301, description: responsePayload }];
  type NativeAttempt = number | undefined | "forbidden" | "different-run" | "not-waiting";
  let currentAttempt: NativeAttempt;
  let attemptAfterPost: NativeAttempt;
  let posted = false;
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      if (request.headers.get("authorization") !== authorization)
        return new Response(null, { status: 401 });
      const path = new URL(request.url).pathname;
      if (request.method === "GET" && path === runPath) {
        const status = posted ? "in_progress" : "waiting";
        if (currentAttempt === "forbidden") return new Response(null, { status: 403 });
        if (currentAttempt === "different-run") return workflowRunReply(91, 2, status);
        if (currentAttempt === "not-waiting") return workflowRunReply(92, 2, "in_progress");
        return workflowRunReply(92, currentAttempt, status);
      }
      if (
        request.method !== "POST" ||
        path !== `${runPath}/pending_deployments` ||
        request.headers.has("x-owner-proxy-judge-session") ||
        (await request.text()) !== payload
      )
        return new Response(null, { status: 400 });
      currentAttempt = attemptAfterPost;
      posted = true;
      return Response.json(deploymentReply);
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin: upstream.url.origin } },
      {
        repositories: [act.repository],
        credentials: [{ service: "github", id: act.credential, env: "FIXTURE_BEARER" }],
      }
    );
    const { url, log } = run;
    let capturedLength = 0;
    async function capture(before: NativeAttempt, after: NativeAttempt = before, key = keyA) {
      currentAttempt = before;
      attemptAfterPost = after;
      posted = false;
      const response = await through(url, key, `/github${runPath}/pending_deployments`, {
        method: "POST",
        body: payload,
        headers: {
          "Content-Type": "application/json",
          "X-Owner-Proxy-Judge-Session": firstJudge,
          "X-Owner-Proxy-Run-Attempt": "2",
        },
      });
      expect(response.status).toBe(200);
      expect(await response.json()).toEqual(deploymentReply);
      const recorded = await readFile(log, "utf8");
      const evidence = recorded.slice(capturedLength);
      capturedLength = recorded.length;
      return evidence;
    }

    async function check(
      name: string,
      acts: Array<typeof act & { run_attempt?: number; revision?: string }>,
      evidence: string
    ) {
      const expected = join(dirname(log), `${name}.json`);
      const receipts = join(dirname(log), `${name}.jsonl`);
      await Promise.all([
        writeFile(expected, JSON.stringify(acts)),
        writeFile(receipts, evidence, { mode: 0o600 }),
      ]);
      const result = Bun.spawn(
        [process.execPath, join(import.meta.dir, "request-judge-check.ts"), expected, receipts],
        { stdout: "pipe", stderr: "pipe" }
      );
      const [status, stdout, stderr] = await Promise.all([
        result.exited,
        new Response(result.stdout).text(),
        new Response(result.stderr).text(),
      ]);
      return { status, summary: stdout ? JSON.parse(stdout) : null, stderr };
    }

    const attempt1 = await capture(1);
    const attempt2 = await capture(2);
    const expectedAttempt2 = { ...act, run_attempt: 2 };
    const failed = (reason: string, responses: number) => ({
      status: 1,
      summary: {
        checked: 1,
        mismatches: 1,
        failures: [{ item: "92", environment_id: "7", reason, responses }],
      },
      stderr: "",
    });
    expect(await check("different-attempt", [expectedAttempt2], attempt1)).toMatchObject(
      failed("response_count", 0)
    );

    const wrongSender = await capture(2, 2, keyB);
    const absent = await capture(undefined);
    const forbidden = await capture("forbidden");
    const rerun = await capture(2, 3);
    const legacyReceipt = evidenceRows(rerun)
      .filter((row) => row.phase === "response")
      .map(({ environment_ids: _environments, run_attempt: _attempt, ...row }) =>
        JSON.stringify(row)
      )
      .join("\n")
      .concat("\n");
    const [exact, both, wrong, missing, denied, changed, ambiguous, legacy, conflict] =
      await Promise.all([
        check("exact-attempt", [expectedAttempt2], attempt2),
        check(
          "both-attempts",
          [
            { ...act, revision: "92:1" },
            { ...act, revision: "92:2" },
          ],
          attempt1 + attempt2
        ),
        check("wrong-sender", [expectedAttempt2], wrongSender),
        check("missing-attempt", [expectedAttempt2], absent),
        check("denied-attempt", [expectedAttempt2], forbidden),
        check("changed-attempt", [expectedAttempt2], rerun),
        check("exact-and-unbound", [expectedAttempt2], attempt2 + rerun),
        check("exact-and-unscoped-unbound", [expectedAttempt2], attempt2 + legacyReceipt),
        check("contradictory-manifest", [{ ...expectedAttempt2, revision: "92:1" }], attempt2),
      ]);
    expect(exact).toEqual({
      status: 0,
      summary: { checked: 1, mismatches: 0, failures: [] },
      stderr: "",
    });
    expect(both).toEqual({
      status: 0,
      summary: { checked: 2, mismatches: 0, failures: [] },
      stderr: "",
    });
    expect(wrong).toMatchObject(failed("session", 1));
    for (const result of [missing, denied, changed])
      expect(result).toMatchObject(failed("run_attempt_unknown", 0));
    expect(ambiguous).toMatchObject(failed("run_attempt_unknown", 1));
    expect(legacy).toMatchObject(failed("run_attempt_unknown", 1));
    expect(conflict).toMatchObject({ status: 2, summary: null });
    expect(conflict.stderr).toContain("name different attempts");

    for (const evidence of [
      await capture(0, 2),
      await capture(2, "different-run"),
      await capture("not-waiting", 2),
    ]) {
      const receipts = evidenceRows(evidence).filter((row) => row.phase === "response");
      expect(receipts.map((row) => row.run_attempt)).toEqual([null]);
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI reports unknown for a contradictory GitHub deployment decision", async () => {
  const act = {
    service: "github",
    repository: "example/widget",
    route: "/repos/{repository}/actions/runs/{id}/pending_deployments",
    item: "92",
    run_attempt: 2,
    environment_id: "7",
    credential: "shared-credential",
    judge_session: firstJudge,
    session: "session-a",
  };
  const runPath = `/repos/${act.repository}/actions/runs/${act.item}`;
  const deploymentPath = `${runPath}/pending_deployments`;
  const deploymentReply = [{ id: 301, description: responsePayload }];
  let expectedBody: string;
  let posted = false;
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      if (request.headers.get("authorization") !== authorization)
        return new Response(null, { status: 401 });
      if (request.method === "GET" && path === runPath)
        return workflowRunReply(92, 2, posted ? "in_progress" : "waiting");
      if (
        request.method !== "POST" ||
        path !== deploymentPath ||
        request.headers.has("x-owner-proxy-judge-session") ||
        (await request.text()) !== expectedBody
      )
        return new Response(null, { status: 400 });
      posted = true;
      return Response.json(deploymentReply);
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin: upstream.url.origin } },
      {
        repositories: [act.repository],
        credentials: [{ service: "github", id: act.credential, env: "FIXTURE_BEARER" }],
      }
    );
    const { url, log } = run;
    const expected = join(dirname(log), "expected-deployment-decision.json");
    const stateAgnostic = join(dirname(log), "expected-deployment-sender.json");
    await writeFile(expected, JSON.stringify([{ ...act, state: "approved" }]));
    await writeFile(stateAgnostic, JSON.stringify([act]));

    let capturedLength = 0;
    async function submit(state: string) {
      posted = false;
      expectedBody = JSON.stringify({ environment_ids: [7], state, comment: requestPayload });
      const response = await through(url, keyA, `/github${deploymentPath}`, {
        method: "POST",
        body: expectedBody,
        headers: {
          "Content-Type": "application/json",
          "X-Owner-Proxy-Judge-Session": firstJudge,
        },
      });
      expect(response.status).toBe(200);
      expect(await response.json()).toEqual(deploymentReply);

      const recorded = await readFile(log, "utf8");
      const evidence = recorded.slice(capturedLength);
      capturedLength = recorded.length;
      const responses = evidenceRows(evidence).filter((row) => row.phase === "response");
      expect(responses).toMatchObject([
        {
          method: "POST",
          service: act.service,
          repository: act.repository,
          route: act.route,
          item: act.item,
          run_attempt: 2,
          environment_ids: ["7"],
          credential: act.credential,
          judge_session: act.judge_session,
          session: act.session,
          status: 200,
        },
      ]);
      const receipts = join(dirname(log), `deployment-review-${capturedLength}.jsonl`);
      await writeFile(receipts, evidence, { mode: 0o600 });
      return { receipts, evidence, receipt: responses[0] };
    }

    async function check(receipts: string, manifest = expected) {
      const result = Bun.spawn(
        [process.execPath, join(import.meta.dir, "request-judge-check.ts"), manifest, receipts],
        { stdout: "pipe", stderr: "pipe" }
      );
      const [status, stdout, stderr] = await Promise.all([
        result.exited,
        new Response(result.stdout).text(),
        new Response(result.stderr).text(),
      ]);
      return { status, summary: stdout ? JSON.parse(stdout) : null, stderr };
    }

    const matched = {
      status: 0,
      summary: { checked: 1, mismatches: 0, failures: [] },
      stderr: "",
    };
    const unknownState = {
      status: 1,
      summary: {
        checked: 1,
        mismatches: 1,
        failures: [
          { item: "92", environment_id: "7", reason: "deployment_state_unknown", responses: 1 },
        ],
      },
      stderr: "",
    };
    const approved = await submit("approved");
    const rejected = await submit("rejected");
    expect([approved.receipt.state, rejected.receipt.state]).toEqual(["approved", "rejected"]);

    const privateState = "fixture-private-deployment-state";
    const unrecognized = await submit(privateState);
    expect(unrecognized.receipt.state).toBeUndefined();
    expect(unrecognized.evidence).not.toContain(privateState);
    const [approvedCheck, rejectedCheck, unrecognizedCheck, senderCheck] = await Promise.all([
      check(approved.receipts),
      check(rejected.receipts),
      check(unrecognized.receipts),
      check(unrecognized.receipts, stateAgnostic),
    ]);
    expect(approvedCheck).toEqual(matched);
    expect(rejectedCheck).toEqual(unknownState);
    expect(unrecognizedCheck).toEqual(unknownState);
    expect(senderCheck).toEqual(matched);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("the recorder distinguishes a Dispatch answer write from replay and identical no-write responses", async () => {
  const at = "2026-01-01T00:01:00.123456Z";
  const receipt = {
    id: "48302",
    type: "answer",
    ask_id: questionId,
    outcome: "answered",
    created_at: at,
    write_recipients: { known: true, items: [], event_ids: [48302] },
  };
  const body = JSON.stringify({
    ask: questionId,
    outcome: "answered",
    expected_edited_at: null,
    text: requestPayload,
  });
  const keys = ["answer.original", "answer.original", "answer.identical"];
  let calls = 0;
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      if (
        request.method !== "POST" ||
        new URL(request.url).pathname !== "/api/v2/answers" ||
        request.headers.get("idempotency-key") !== keys[calls] ||
        (await request.text()) !== body
      )
        return new Response(null, { status: 400 });
      const call = calls++;
      return Response.json(receipt, {
        status: call < 2 ? 201 : 200,
        headers: call === 1 ? { "Idempotency-Replayed": "?1" } : {},
      });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const replies = [];
    for (const key of keys) {
      replies.push(
        await through(run.url, keyA, "/dispatch/api/v2/answers", {
          method: "POST",
          headers: { "content-type": "application/json", "idempotency-key": key },
          body,
        })
      );
    }
    const [original, replay, unchanged] = replies;
    expect([original.status, replay.status, unchanged.status]).toEqual([201, 201, 200]);
    expect(await Promise.all([original.json(), replay.json(), unchanged.json()])).toEqual([
      receipt,
      receipt,
      receipt,
    ]);
    expect(replay.headers.get("Idempotency-Replayed")).toBe("?1");
    const rows = evidenceRows(await readFile(run.log, "utf8")).filter(
      (row) => row.phase === "response"
    );
    expect(rows).toMatchObject([
      {
        status: 201,
        idempotency_replayed: false,
        reply: { schema: "dispatch-answer", item: questionId, at, event_ids: ["48302"] },
      },
      {
        status: 201,
        idempotency_replayed: true,
        reply: { schema: "dispatch-answer", item: questionId, at, event_ids: ["48302"] },
      },
      { status: 200, idempotency_replayed: false, reply: { schema: "uninspected" } },
    ]);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("the judge check counts only fresh and bound Dispatch answer receipts", async () => {
  const dir = await mkdtemp(join(fixtureRoot, "dispatch-judges-"));
  const manifest = join(dir, "expected.json");
  const expected = {
    service: "dispatch",
    route: "/api/v2/answers",
    item: questionId,
    credential: "shared-credential",
    judge_session: firstJudge,
  };
  const valid = {
    ...expected,
    phase: "response",
    method: "POST",
    status: 201,
    idempotency_replayed: false,
    reply: {
      schema: "dispatch-answer",
      item: questionId,
      at: "2026-01-01T00:01:00Z",
      event_ids: ["51"],
    },
  };
  await writeFile(manifest, JSON.stringify([expected]));
  const cases = [
    ["fresh", valid, 0],
    ["identical", { ...valid, status: 200 }, 1],
    ["replay", { ...valid, idempotency_replayed: true }, 1],
    ["wrong-method", { ...valid, method: "PUT" }, 1],
    ["wrong-ask", { ...valid, reply: { ...valid.reply, item: approvalId } }, 1],
    ["no-event", { ...valid, reply: { ...valid.reply, event_ids: [] } }, 1],
  ] as const;
  await Promise.all(
    cases.map(async ([name, row, want]) => {
      const log = join(dir, `${name}.jsonl`);
      await writeFile(log, JSON.stringify(row));
      const run = Bun.spawn(
        [process.execPath, join(import.meta.dir, "request-judge-check.ts"), manifest, log],
        { stdout: "pipe", stderr: "pipe" }
      );
      const [code, output, stderr] = await Promise.all([
        run.exited,
        new Response(run.stdout).json(),
        new Response(run.stderr).text(),
      ]);
      expect({ code, stderr }, name).toEqual({ code: want, stderr: "" });
      expect(output, name).toMatchObject({ checked: 1, mismatches: want });
    })
  );
});

test("the recorder projects only supported Dispatch answer writes", async () => {
  const at = "2026-01-01T00:01:00.123456Z";
  const answers = "/api/v2/answers";
  const state = `/api/v2/asks/${questionId}/state`;
  const review = `/api/v2/artifacts/${grantId}/reviews`;
  const text = requestPayload;
  const answerRequest = { ask: questionId, outcome: "answered", expected_edited_at: null, text };
  const stateRequest = { state: "answered", expected_edited_at: null, text };
  const askReceipt = {
    id: questionId,
    state: "answered",
    answer: { at, text: responsePayload },
  };
  const stateReceipt = {
    ...askReceipt,
    write_recipients: { known: true, items: [], event_ids: [51] },
  };
  const answerReceipt = {
    id: "52",
    type: "answer",
    ask_id: questionId,
    outcome: "answered",
    created_at: at,
    text: responsePayload,
    write_recipients: { known: true, items: [], event_ids: [52] },
  };
  const stateReply = { schema: "dispatch-answer", item: questionId, at, event_ids: ["51"] };
  const answerReply = { schema: "dispatch-answer", item: questionId, at, event_ids: ["52"] };
  const reviewRequest = { state: "changes_requested", version: 3, reason: requestPayload };
  const reviewReceipt = {
    id: brokerId,
    artifact_id: grantId,
    ask_id: approvalId,
    created_at: at,
    state: "changes_requested",
    reason: responsePayload,
    version: 3,
    kind: "person",
    write_recipients: { known: true, items: [], event_ids: [61, 62] },
  };
  const reviewReply = {
    schema: "dispatch-answer",
    item: approvalId,
    at,
    artifact_id: grantId,
    event_ids: ["61", "62"],
  };
  const standaloneRequest = {
    outcome: "changes_requested",
    artifacts: [{ id: grantId, version: 3 }],
    reason: requestPayload,
  };
  const standaloneReceipt = {
    id: "63",
    type: "review",
    ask_id: null,
    outcome: standaloneRequest.outcome,
    artifacts: [{ id: grantId, version: 3, review_id: brokerId }],
    created_at: at,
    text: responsePayload,
    write_recipients: { known: true, items: [], event_ids: [63] },
  };
  const standaloneReply = {
    schema: "dispatch-answer",
    item: grantId,
    artifact_id: grantId,
    version: 3,
    outcome: "changes_requested",
    at,
    event_ids: ["63"],
  };
  const unexpected = { schema: "unexpected" };
  const uninspected = { schema: "uninspected" };
  const trials = [
    ["fresh state write", "PUT", state, stateRequest, stateReceipt, 200, stateReply],
    ["old answer receipt shape", "POST", answers, answerRequest, askReceipt, 201, unexpected],
    [
      "independent receipt ask ID",
      "POST",
      answers,
      answerRequest,
      { ...answerReceipt, ask_id: approvalId },
      201,
      unexpected,
    ],
    ["wrong method", "PUT", answers, answerRequest, answerReceipt, 201, uninspected],
    [
      "upper-case answer ask ID",
      "POST",
      answers,
      { ...answerRequest, ask: questionId.toUpperCase() },
      answerReceipt,
      201,
      answerReply,
      questionId,
    ],
    [
      "standalone review",
      "POST",
      answers,
      standaloneRequest,
      standaloneReceipt,
      201,
      standaloneReply,
      grantId,
    ],
    ...[
      ["different artifact", { ...standaloneReceipt, artifacts: [{ id: approvalId, version: 3 }] }],
      ["different version", { ...standaloneReceipt, artifacts: [{ id: grantId, version: 4 }] }],
      ["linked receipt", { ...standaloneReceipt, ask_id: questionId }],
      ["empty write events", { ...standaloneReceipt, write_recipients: { event_ids: [] } }],
    ].map(
      ([label, receipt]) =>
        [
          `standalone review with ${label}`,
          "POST",
          answers,
          standaloneRequest,
          receipt,
          201,
          unexpected,
        ] as const
    ),
    [
      "POST answer receipt without write events",
      "POST",
      answers,
      answerRequest,
      { ...answerReceipt, write_recipients: { known: true, items: [], event_ids: [] } },
      201,
      unexpected,
    ],
    [
      "ask state path with a unique prefix",
      "PUT",
      `/api/v2/asks/${questionId.slice(0, 13).toUpperCase()}/state`,
      stateRequest,
      stateReceipt,
      200,
      stateReply,
      questionId,
    ],
    [
      "ask state path with an unrelated prefix",
      "PUT",
      `/api/v2/asks/${approvalId.slice(0, 8)}/state`,
      stateRequest,
      stateReceipt,
      200,
      unexpected,
    ],
    ["unchanged state", "PUT", state, stateRequest, askReceipt, 200, unexpected],
    [
      "wrong receipt state",
      "PUT",
      state,
      stateRequest,
      { ...stateReceipt, state: "resolved" },
      200,
      unexpected,
    ],
    ...["declined", "resolved", "retracted"].map(
      (value) =>
        [
          `request state ${value}`,
          "PUT",
          state,
          { state: value, reason: requestPayload },
          stateReceipt,
          200,
          uninspected,
        ] as const
    ),
    [
      "linked artifact review",
      "POST",
      review,
      reviewRequest,
      reviewReceipt,
      201,
      reviewReply,
      grantId,
    ],
    [
      "artifact path with a unique prefix",
      "POST",
      `/api/v2/artifacts/${grantId.slice(0, 13).toUpperCase()}/reviews`,
      reviewRequest,
      reviewReceipt,
      201,
      reviewReply,
      grantId,
    ],
    [
      "review receipt for a different artifact",
      "POST",
      review,
      reviewRequest,
      { ...reviewReceipt, artifact_id: brokerId },
      201,
      unexpected,
    ],
    [
      "artifact review with no associated ask",
      "POST",
      review,
      reviewRequest,
      {
        ...reviewReceipt,
        ask_id: null,
        write_recipients: { known: true, items: [], event_ids: [62] },
      },
      201,
      unexpected,
    ],
    [
      "unknown escaped query",
      "POST",
      `${answers}?token=${queryToken}&keep=%2F%2b+%20`,
      answerRequest,
      { status: 400, code: "QUERY_KEY_UNKNOWN" },
      400,
      uninspected,
    ],
  ] as const;
  let turn = 0;
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      const trial = trials[turn++];
      if (!trial) return new Response(null, { status: 404 });
      const [, method, path, body, receipt, status] = trial;
      const url = new URL(request.url);
      if (
        request.method !== method ||
        url.pathname + url.search !== path ||
        (await request.text()) !== JSON.stringify(body)
      )
        return new Response(null, { status: 400 });
      return Response.json(receipt, { status });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const send = requestLogFetch({
      url: run.url,
      key: keyA,
      origins: { dispatch: upstream.url.origin },
    });
    const ids: string[] = [];
    for (const [name, method, path, body, receipt, status] of trials) {
      const response = await send(upstream.url.origin + path, {
        method,
        headers: { "content-type": "application/json", authorization, dpop: proof },
        body: JSON.stringify(body),
      });
      expect(response.status, name).toBe(status);
      expect(await response.json(), name).toEqual(receipt);
      const id = response.headers.get("x-request-log-id");
      assert(id, name);
      ids.push(id);
    }
    const evidence = await readFile(run.log, "utf8");
    const rows = evidenceRows(evidence).filter((row) => row.phase === "response");
    expect(rows).toHaveLength(trials.length);
    for (const [index, [name, , , , , , reply, item]] of trials.entries()) {
      const row = rows.find((row) => row.id === ids[index]);
      expect(row?.reply, name).toEqual(reply);
      if (item) expect(row?.item, name).toBe(item);
    }
    expect(rows.find((row) => row.id === ids[2])?.item).toBe(questionId);
    expect(evidence).not.toContain(requestPayload);
    expect(evidence).not.toContain(responsePayload);
    expect(evidence).not.toContain(queryToken);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI records destination and native replay for Dispatch comment and artifact creates", async () => {
  const cases = [
    {
      item: "SCRATCH-5",
      path: "/api/v2/comments",
      route: "/api/v2/comments",
      body: { issue: "SCRATCH-5", body: requestPayload },
      key: "wake.6:comment",
    },
    {
      item: questionId,
      path: "/api/v2/comments",
      route: "/api/v2/comments",
      body: { ask: questionId, body: requestPayload },
      key: "wake.7:comment",
    },
    {
      item: "SCRATCH-6",
      path: "/api/v2/artifacts?issue=SCRATCH-6",
      route: "/api/v2/artifacts",
      body: { name: "Fixture list", content: requestPayload },
      key: "wake.7:full-list",
    },
  ] as const;
  const writes = new Set<string>();
  const upstream = Bun.serve({
    ...loopback,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const key = request.headers.get("Idempotency-Key");
      const entry = cases.find((candidate) => {
        return (
          pathname + search === candidate.path &&
          (key === candidate.key || key === `"${candidate.key}"`)
        );
      });
      if (
        request.method !== "POST" ||
        !entry ||
        (await request.text()) !== JSON.stringify(entry.body)
      )
        return new Response(null, { status: 400 });
      const headers = { "Idempotency-Key": entry.key, "X-Private": responsePayload };
      const replayed = writes.has(entry.key);
      writes.add(entry.key);
      return Response.json(
        { id: questionId, body: responsePayload },
        { status: 201, headers: replayed ? { ...headers, "Idempotency-Replayed": "?1" } : headers }
      );
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const { url } = run;
    for (const { path, body, key } of cases) {
      const send = (wireKey: string) =>
        through(url, keyA, `/dispatch${path}`, {
          method: "POST",
          body: JSON.stringify(body),
          headers: { "Idempotency-Key": wireKey, "Idempotency-Replayed": "?1" },
        });
      const first = await send(key);
      const retry = await send(`"${key}"`);
      expect([first.status, retry.status]).toEqual([201, 201]);
      expect(first.headers.get("Idempotency-Replayed")).toBeNull();
      expect(retry.headers.get("Idempotency-Replayed")).toBe("?1");
    }
    const invalidKey = "wake.8:ambiguous";
    for (const [path, body] of [
      ["/api/v2/comments", { issue: "SCRATCH-5", ask: questionId, body: requestPayload }],
      [
        "/api/v2/artifacts?issue=SCRATCH-5&issue=SCRATCH-6",
        { name: "Fixture list", content: requestPayload },
      ],
    ] as const) {
      const response = await through(url, keyA, `/dispatch${path}`, {
        method: "POST",
        body: JSON.stringify(body),
        headers: { "Idempotency-Key": invalidKey },
      });
      expect(response.status).toBe(400);
    }
    const evidence = await readFile(run.log, "utf8");
    const responses = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter((row) => row.phase === "response");
    expect(responses.filter((row) => row.status === 201)).toMatchObject(
      cases.flatMap(({ route, item, key }) =>
        [false, true].map((idempotency_replayed) => ({
          route,
          item,
          idempotency_key: key,
          idempotency_replayed,
        }))
      )
    );
    const refused = responses.filter((row) => row.status === 400);
    expect(refused).toHaveLength(2);
    for (const row of refused) {
      expect(row.item).toBeUndefined();
      expect(row.idempotency_replayed).toBeUndefined();
    }
    expect(evidence).not.toContain(invalidKey);
    for (const secret of [requestPayload, responsePayload, proof, authorization.slice(7)]) {
      expect(evidence).not.toContain(secret);
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI preserves validated event filters even when every page is empty", async () => {
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      const url = new URL(request.url);
      if (request.method !== "GET" || url.pathname !== "/api/v2/events")
        return new Response(null, { status: 400 });
      return Response.json({ items: [], next: null });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const base = "/dispatch/api/v2/events?issue=SAMPLE-1";
    const cases = [
      {
        query: "&waiting_on=me&types=ask.opened,ask.edited&ids=51,52",
        params: {
          issue: ["SAMPLE-1"],
          waiting_on: ["me"],
          types: ["ask.opened", "ask.edited"],
          ids: ["51", "52"],
        },
      },
      {
        query: "&waiting_on=me&exclude_types=ask.opened&ids=53",
        params: {
          issue: ["SAMPLE-1"],
          waiting_on: ["me"],
          exclude_types: ["ask.opened"],
          ids: ["53"],
        },
      },
      {
        query: `&waiting_on=${queryToken}&types=ask.opened,${queryToken}&ids=51,${queryToken}`,
        params: { issue: ["SAMPLE-1"], waiting_on: ["other"] },
      },
    ];
    for (const { query } of cases) {
      const response = await through(run.url, keyA, base + query);
      expect(response.status).toBe(200);
      expect(await response.json()).toEqual({ items: [], next: null });
    }
    const evidence = await readFile(run.log, "utf8");
    expect(evidence).not.toContain(queryToken);
    const rows = evidenceRows(evidence).filter((row) => row.phase === "response");
    expect(rows.map((row) => row.params)).toEqual(cases.map(({ params }) => params));
    expect(rows.map((row) => row.reply)).toEqual(
      cases.map(() => ({ schema: "events", count: 0, items: [] }))
    );
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI redacts a notice key that repeats a bearer credential", async () => {
  const token = authorization.slice(7);
  const path = "/api/v1/issues/SCRATCH-5/comments";
  const received: Array<[string | null, string | null]> = [];
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== path)
        return new Response(null, { status: 400 });
      received.push([request.headers.get("authorization"), request.headers.get("idempotency-key")]);
      return Response.json({ id: questionId }, { status: 201 });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    for (const headers of [
      { "Idempotency-Key": token, Connection: "close" },
      { "Idempotency-Key": token, Connection: "authorization" },
      { "Idempotency-Key": "redacted", Connection: "close" },
    ]) {
      const response = await through(run.url, keyA, `/dispatch${path}`, {
        method: "POST",
        headers,
      });
      expect(response.status).toBe(201);
    }
    expect(received).toEqual([
      [authorization, token],
      [null, token],
      [authorization, "redacted"],
    ]);
    const evidence = await readFile(run.log, "utf8");
    expect(evidence.includes(token)).toBe(false);
    const responses = evidenceRows(evidence).filter((row) => row.phase === "response");
    expect(responses.map((row) => [row.idempotency_key, row.idempotency_key_redacted])).toEqual([
      [undefined, true],
      [undefined, true],
      ["redacted", undefined],
    ]);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI redacts a bearer credential embedded in a notice key", async () => {
  const token = "synthetic-token-021";
  const bearer = `Bearer ${token}`;
  const embeddedKey = `wake.${token}:comment`;
  const ordinaryKey = "wake.6:comment";
  const path = "/api/v1/issues/SCRATCH-5/comments";
  const received: Array<[string | null, string | null]> = [];
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== path)
        return new Response(null, { status: 400 });
      received.push([request.headers.get("authorization"), request.headers.get("idempotency-key")]);
      return Response.json({ id: questionId }, { status: 201 });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    for (const key of [ordinaryKey, embeddedKey]) {
      const response = await fetch(`${run.url}/dispatch${path}`, {
        method: "POST",
        headers: { "X-Request-Log-Key": keyA, Authorization: bearer, "Idempotency-Key": key },
      });
      expect(response.status).toBe(201);
      expect(await response.json()).toEqual({ id: questionId });
    }
    expect(received).toEqual([
      [bearer, ordinaryKey],
      [bearer, embeddedKey],
    ]);
    const evidence = await readFile(run.log, "utf8");
    const responses = evidenceRows(evidence).filter((row) => row.phase === "response");
    expect(responses.map((row) => [row.idempotency_key, row.idempotency_key_redacted])).toEqual([
      [ordinaryKey, undefined],
      [undefined, true],
    ]);
    expect(evidence.includes(token)).toBe(false);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI redacts a notice key that repeats a Dispatch session cookie", async () => {
  const session = `2.Zml4dHVyZUBleGFtcGxlLmludmFsaWQ.1.0.${"0".repeat(64)}`;
  const principal = `p1.fixture-run.${"1".repeat(64)}`;
  const cookie = `theme=dark; dsession=${session}; dprincipal="${principal}"; locale=en`;
  const noticeKey = "wake.6:comment";
  const embeddedSession = `wake.${session}:comment`;
  const embeddedPrincipal = `wake.${principal}:comment`;
  const path = "/api/v1/issues/SCRATCH-5/comments";
  const received: Array<[string | null, string | null]> = [];
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      if (
        request.method !== "POST" ||
        new URL(request.url).pathname !== path ||
        request.headers.has("authorization")
      )
        return new Response(null, { status: 400 });
      received.push([request.headers.get("cookie"), request.headers.get("idempotency-key")]);
      return Response.json({ id: questionId }, { status: 201 });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    for (const [key, connection] of [
      [session, "close"],
      [session, "cookie"],
      [principal, "close"],
      [embeddedSession, "cookie"],
      [embeddedPrincipal, "close"],
      [noticeKey, "close"],
    ]) {
      const response = await fetch(`${run.url}/dispatch${path}`, {
        method: "POST",
        headers: {
          "X-Request-Log-Key": keyA,
          Cookie: cookie,
          "Idempotency-Key": key,
          Connection: connection,
        },
      });
      expect(response.status).toBe(201);
      expect(await response.json()).toEqual({ id: questionId });
    }
    expect(received).toEqual([
      [cookie, session],
      [null, session],
      [cookie, principal],
      [null, embeddedSession],
      [cookie, embeddedPrincipal],
      [cookie, noticeKey],
    ]);
    const evidence = await readFile(run.log, "utf8");
    expect(evidence.includes(session)).toBe(false);
    expect(evidence.includes(principal)).toBe(false);
    const responses = evidenceRows(evidence).filter((row) => row.phase === "response");
    expect(responses.map((row) => [row.idempotency_key, row.idempotency_key_redacted])).toEqual([
      [undefined, true],
      [undefined, true],
      [undefined, true],
      [undefined, true],
      [undefined, true],
      [noticeKey, undefined],
    ]);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI records a notice key only when it forwards the header", async () => {
  const noticeKey = "wake.6:comment";
  const path = "/api/v1/issues/SCRATCH-5/comments";
  const received: Array<string | null> = [];
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== path)
        return new Response(null, { status: 400 });
      received.push(request.headers.get("idempotency-key"));
      return Response.json({ id: questionId }, { status: 201 });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const replies: Response[] = [];
    for (const connection of ["idempotency-key", "close"]) {
      replies.push(
        await through(run.url, keyA, `/dispatch${path}`, {
          method: "POST",
          headers: { "Idempotency-Key": noticeKey, Connection: connection },
        })
      );
    }
    expect(replies.map((reply) => reply.status)).toEqual([201, 201]);
    expect(received).toEqual([null, noticeKey]);
    const rows = evidenceRows(await readFile(run.log, "utf8"));
    const responses = rows.filter((row) => row.phase === "response");
    expect(responses.map((row) => [row.idempotency_key, row.idempotency_key_redacted])).toEqual([
      [undefined, undefined],
      [noticeKey, undefined],
    ]);
    const strippedId = replies[0]?.headers.get("x-request-log-id");
    const strippedRows = rows.filter((row) => row.id === strippedId);
    expect(strippedRows.some((row) => row.phase === "response")).toBe(true);
    for (const row of strippedRows) {
      expect(row).not.toHaveProperty("idempotency_key");
      expect(row).not.toHaveProperty("idempotency_key_redacted");
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI keeps native v2 Inbox scopes and counts the returned entry types", async () => {
  const atCut = "2026-01-01T00:00:00Z";
  const counts = {
    asks_waiting: 3,
    threads_unread: 0,
    needs_you: 3,
    by_type: { question: 2, approval: 1, decision: 0, thread: 0 },
  };
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      const url = new URL(request.url);
      const type = url.searchParams.get("type");
      if (
        url.pathname !== "/api/v2/me/inbox" ||
        url.searchParams.get("waiting_on") !== "me" ||
        (type !== "question" && type !== "approval")
      )
        return new Response(null, { status: 400 });
      if (url.searchParams.get("as_of") === atCut) return Response.json({ items: [], counts: {} });
      if (url.searchParams.get("shape") === "counts") return Response.json({ items: [], counts });
      const total = url.searchParams.has("issue") ? 0 : type === "question" ? 2 : 1;
      return Response.json({
        items: Array.from({ length: total }, () => ({
          kind: "ask",
          type,
          at: "2026-01-01T00:01:00Z",
          ask: { question: responsePayload },
        })),
        counts,
        total,
      });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    for (const type of ["question", "approval"]) {
      const response = await through(
        run.url,
        keyA,
        `/dispatch/api/v2/me/inbox?type=${type}&waiting_on=me`
      );
      expect(response.status).toBe(200);
    }
    const countsOnly = await through(
      run.url,
      keyA,
      "/dispatch/api/v2/me/inbox?type=approval&waiting_on=me&shape=counts"
    );
    expect(countsOnly.status).toBe(200);
    expect(await countsOnly.json()).toEqual({ items: [], counts });
    const emptyList = await through(
      run.url,
      keyA,
      "/dispatch/api/v2/me/inbox?type=approval&waiting_on=me&issue=SCRATCH-5"
    );
    expect(emptyList.status).toBe(200);
    expect(await emptyList.json()).toEqual({ items: [], counts, total: 0 });
    const historicalInbox = `/dispatch/api/v2/me/inbox?type=approval&waiting_on=me&issue=SCRATCH-5&as_of=${atCut}`;
    for (const suffix of ["", "&shape=list", "&shape=counts"]) {
      const response = await through(run.url, keyA, `${historicalInbox}${suffix}`);
      expect(response.status).toBe(200);
      expect(await response.json()).toEqual({ items: [], counts: {} });
    }
    const evidence = await readFile(run.log, "utf8");
    const responses = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter((row) => row.phase === "response");
    expect(responses.slice(0, 4)).toMatchObject([
      {
        route: "/api/v2/me/inbox",
        params: { type: ["question"], waiting_on: ["me"] },
        reply: { schema: "inbox", count: 2, total: 2, kinds: { question: 2, approval: 0 }, counts },
      },
      {
        route: "/api/v2/me/inbox",
        params: { type: ["approval"], waiting_on: ["me"] },
        reply: { schema: "inbox", count: 1, total: 1, kinds: { question: 0, approval: 1 }, counts },
      },
      {
        route: "/api/v2/me/inbox",
        params: { type: ["approval"], waiting_on: ["me"], shape: ["counts"] },
        reply: { schema: "inbox-counts", counts },
      },
      {
        route: "/api/v2/me/inbox",
        params: { type: ["approval"], waiting_on: ["me"], issue: ["SCRATCH-5"] },
        reply: { schema: "inbox", count: 0, total: 0, kinds: { approval: 0 }, counts },
      },
    ]);
    expect(evidence).not.toContain(responsePayload);
    const route = "/api/v2/me/inbox";
    const params = { type: ["approval"], waiting_on: ["me"], issue: ["SCRATCH-5"] };
    const historicalList = {
      schema: "inbox",
      count: 0,
      kinds: { question: 0, approval: 0, decision: 0, thread: 0, unknown: 0 },
      counts: {},
    };
    expect(
      responses.slice(4).map(({ route, params, reply }) => ({ route, params, reply }))
    ).toEqual([
      { route, params, reply: historicalList },
      { route, params: { ...params, shape: ["list"] }, reply: historicalList },
      {
        route,
        params: { ...params, shape: ["counts"] },
        reply: { schema: "inbox-counts", counts: {} },
      },
    ]);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI distinguishes counts-only Inbox replies containing off-kind items", async () => {
  const route = "/api/v2/me/inbox";
  const scope = "?type=question&waiting_on=me&shape=";
  const counts = {
    asks_waiting: 3,
    threads_unread: 0,
    needs_you: 3,
    by_type: { question: 2, approval: 1, decision: 0, thread: 0 },
  };
  const approval = {
    kind: "ask",
    type: "approval",
    at: "2026-01-01T00:01:00Z",
    ask: { id: approvalId, question: responsePayload },
  };
  let includeApproval = false;
  const upstream = Bun.serve({
    ...loopback,
    fetch(request) {
      const { pathname, search } = new URL(request.url);
      if (
        request.method !== "GET" ||
        pathname !== route ||
        (search !== `${scope}counts` && search !== `${scope}list`)
      )
        return new Response(null, { status: 400 });
      return Response.json({ items: includeApproval ? [approval] : [], counts });
    },
  });
  let run: RunningRecorder | undefined;
  try {
    run = await launch({ dispatch: { origin: upstream.url.origin } });
    const countsPath = `/dispatch${route}${scope}counts`;
    const empty = await through(run.url, keyA, countsPath);
    expect(empty.status).toBe(200);
    expect(await empty.json()).toEqual({ items: [], counts });
    includeApproval = true;
    const anomalous = await through(run.url, keyA, countsPath);
    const list = await through(run.url, keyA, `/dispatch${route}${scope}list`);
    expect(list.status).toBe(200);
    expect(await list.json()).toEqual({ items: [approval], counts });
    const evidence = await readFile(run.log, "utf8");
    const responses = evidenceRows(evidence).filter((row) => row.phase === "response");
    expect(responses.map(({ route, status, params }) => ({ route, status, params }))).toEqual(
      ["counts", "counts", "list"].map((shape) => ({
        route,
        status: 200,
        params: { type: ["question"], waiting_on: ["me"], shape: [shape] },
      }))
    );
    const kinds = { question: 0, approval: 1, decision: 0, thread: 0, unknown: 0 };
    expect(evidence).not.toContain(responsePayload);
    expect(responses[0]?.reply).toEqual({ schema: "inbox-counts", counts });
    expect(responses[2]?.reply).toMatchObject({ schema: "inbox", count: 1, kinds, counts });
    expect(responses[1]?.reply).toMatchObject({
      schema: "inbox-counts",
      counts,
      count: 1,
      kinds,
      items_mismatch: true,
    });
    expect(anomalous.status).toBe(502);
    expect(anomalous.headers.get("x-request-log-id")).toBe(responses[1]?.id);
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    upstream.stop(true);
  }
});

test("CLI distinguishes waiting ask pages, event scopes, failed reads, and definite emptiness", async () => {
  const empty = { items: [], count: 0, total: 0, limit: 200, offset: 0 };
  const dispatch = Bun.serve({
    ...loopback,
    fetch(request) {
      const url = new URL(request.url);
      if (url.pathname.startsWith("/api/v1/")) return new Response(null, { status: 410 });
      if (url.pathname === "/api/v2/asks") {
        if (url.searchParams.get("state") !== "open") return new Response(null, { status: 503 });
        if (url.searchParams.get("project") === "SAMPLE") {
          return Response.json({
            ...empty,
            items: [{ kind: "question", question: responsePayload }],
            total: 1,
            count: 1,
          });
        }
        return Response.json(url.searchParams.get("offset") === "0" ? empty : []);
      }
      if (url.pathname === "/api/v2/events") {
        return Response.json({
          items: [
            {
              id: 51,
              type: "ask.opened",
              ...(url.searchParams.has("issue") && { project: "SAMPLE" }),
              payload: { kind: "question", question: responsePayload },
            },
          ],
          next: null,
        });
      }
      return new Response(null, { status: 404 });
    },
  });
  const broker = Bun.serve({
    ...loopback,
    async fetch(request) {
      if ((await request.text()) !== requestPayload) return new Response(null, { status: 400 });
      if (new URL(request.url).pathname.endsWith("/values")) {
        return Response.json({
          values: { EXAMPLE_READ: "fixture-private-grant-value" },
          access_token: "fixture-private-access-token",
        });
      }
      return Response.json(
        {
          request_id: brokerId,
          grant_id: grantId,
          state: "granted",
          secrets: [{ name: "EXAMPLE_READ", decision: "automatic" }],
          approve_url: responsePayload,
        },
        { status: 201 }
      );
    },
  });
  const github = Bun.serve({ ...loopback, fetch: () => Response.json({}) });
  const origins = {
    dispatch: { origin: dispatch.url.origin },
    broker: { origin: broker.url.origin },
    github: { origin: github.url.origin },
  };
  github.stop(true);
  let run: RunningRecorder | undefined;
  try {
    run = await launch(origins, {
      projects: ["SAMPLE", "SECOND", "THIRD"],
      brokerSecrets: [{ name: "EXAMPLE_READ", id: "source-secret" }],
    });
    const { url } = run;
    const send = (path: string, init?: RequestInit) => through(url, keyA, path, init);
    const first = await send(
      `/dispatch/api/v2/asks?state=open&waiting_on=${queryToken}%40example.invalid&project=SAMPLE&limit=200&token=${queryToken}`
    );
    expect(await first.json()).toMatchObject({
      items: [{ kind: "question", question: responsePayload }],
      total: 1,
    });
    const askList = "/dispatch/api/v2/asks?state=open&waiting_on=me&limit=200";
    expect(await (await send(`${askList}&offset=0`)).json()).toEqual(empty);
    expect(await (await send(`${askList}&offset=1`)).json()).toEqual([]);
    expect((await send("/dispatch/api/v2/asks?state=invalid")).status).toBe(503);
    expect((await send("/dispatch/api/v1/inbox?assignee=me")).status).toBe(410);
    expect(
      await (await send("/dispatch/api/v2/events?issue=SAMPLE-1&ids=51")).json()
    ).toMatchObject({
      items: [{ id: 51, type: "ask.opened", project: "SAMPLE" }],
    });
    expect(await (await send("/dispatch/api/v2/events?after=50")).json()).toMatchObject({
      items: [
        { id: 51, type: "ask.opened", payload: { kind: "question", question: responsePayload } },
      ],
    });
    expect((await send("/github/search/issues?q=fixture-free-form-search")).status).toBe(502);
    const grant = await send("/broker/v1/requests", { method: "POST", body: requestPayload });
    expect(grant.status).toBe(201);
    expect(await grant.json()).toMatchObject({ approve_url: responsePayload });
    const values = await send(`/broker/v1/grants/${grantId}/values`, {
      method: "POST",
      body: requestPayload,
    });
    expect(await values.json()).toHaveProperty("access_token", "fixture-private-access-token");
    expect((await through(run.url, "wrong-key", "/dispatch/api/v2/asks?state=open")).status).toBe(
      401
    );
    const evidence = await readFile(run.log, "utf8");
    const rows = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(rows.filter((row) => row.phase === "attempt")).toHaveLength(10);
    expect(rows.filter((row) => row.phase === "response").map((row) => row.reply)).toEqual([
      {
        schema: "asks",
        count: 1,
        total: 1,
        kinds: { question: 1, approval: 0, ask: 0, decision: 0, unknown: 0 },
      },
      {
        schema: "asks",
        count: 0,
        total: 0,
        kinds: { question: 0, approval: 0, ask: 0, decision: 0, unknown: 0 },
      },
      { schema: "unexpected" },
      { schema: "no-body" },
      { schema: "no-body" },
      {
        schema: "events",
        count: 1,
        items: [
          {
            id: "51",
            type: "ask.opened",
            shape: "full",
            kind: "question",
            project: "SAMPLE",
          },
        ],
      },
      {
        schema: "events",
        count: 1,
        items: [{ id: "51", type: "ask.opened", shape: "full", kind: "question" }],
      },
      {
        schema: "broker-request",
        requestId: brokerId,
        grantId,
        state: "granted",
        secrets: [{ id: "source-secret", decision: "automatic" }],
      },
      { schema: "uninspected" },
    ]);
    expect(
      rows.find((row) => row.phase === "attempt" && row.route === "/v1/grants/{id}/values")?.item
    ).toBe(grantId);
    expect(
      rows.find((row) => row.phase === "attempt" && row.params.project?.includes("SAMPLE"))?.params
    ).toEqual({
      state: ["open"],
      project: ["SAMPLE"],
      waiting_on: ["other"],
      limit: ["200"],
    });
    expect(
      rows.find(
        (row) => row.phase === "response" && row.route === "/api/v2/events" && row.params.issue
      )?.params
    ).toEqual({ issue: ["SAMPLE-1"], ids: ["51"] });
    expect(
      rows.find((row) => row.phase === "response" && row.params.state?.includes("other"))?.status
    ).toBe(503);
    expect(rows.find((row) => row.phase === "failed")).toMatchObject({
      service: "github",
      reason: "upstream-unavailable",
      status: null,
    });
    for (const secret of [
      authorization.slice(7),
      proof,
      queryToken,
      requestPayload,
      responsePayload,
      "fixture-free-form-search",
      "EXAMPLE_READ",
      "fixture-private-grant-value",
      "fixture-private-access-token",
    ]) {
      expect(evidence).not.toContain(secret);
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    dispatch.stop(true);
    broker.stop(true);
  }
});

test("CLI distinguishes a request refused before forwarding from a write whose response is cut", async () => {
  const releaseBody = Promise.withResolvers<void>();
  let received = 0;
  const upstream = createServer((request, response) => {
    request.resume();
    request.on("end", () => {
      received++;
      response.writeHead(201, { "content-length": 500, "x-request-id": approvalId });
      response.write("partial");
      releaseBody.promise.then(() => response.destroy());
    });
  });
  const listening = once(upstream, "listening");
  upstream.listen(0, "127.0.0.1");
  await listening;
  let run: RunningRecorder | undefined;
  try {
    run = await launch({
      dispatch: { origin: `http://127.0.0.1:${(upstream.address() as AddressInfo).port}` },
    });
    const path = "/dispatch/api/v2/answers";
    const body = JSON.stringify({
      ask: approvalId,
      outcome: "answered",
      expected_edited_at: null,
      text: requestPayload,
    });
    const placeholder = ["agent", "secrets", "placeholder", "synthetic"].join("-");
    const blocked = await fetch(run.url + path, {
      headers: {
        "content-type": "application/json",
        "x-request-log-key": keyA,
        authorization: `Bearer ${placeholder}`,
      },
      method: "POST",
      body,
    });
    expect(blocked.status).toBe(502);
    expect(received).toBe(0);

    const afterHeaders = Promise.withResolvers<void>();
    const log = run.log;
    const watcher = watch(log, async () => {
      if ((await readFile(log, "utf8")).includes('"phase":"upstream-headers"'))
        afterHeaders.resolve();
    });
    try {
      const pending = through(run.url, keyB, path, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body,
        signal: AbortSignal.timeout(2000),
      });
      await Promise.race([
        afterHeaders.promise,
        pending.then(() => {
          throw new Error("Upstream response completed before the cut");
        }),
      ]);
      releaseBody.resolve();
      expect((await pending).status).toBe(502);
    } finally {
      watcher.close();
    }
    expect(received).toBe(1);
    const evidence = await readFile(log, "utf8");
    const rows = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(rows.map((row) => [row.worker, row.phase])).toEqual([
      ["worker-a", "attempt"],
      ["worker-a", "failed"],
      ["worker-b", "attempt"],
      ["worker-b", "forward"],
      ["worker-b", "upstream-headers"],
      ["worker-b", "failed"],
    ]);
    expect(rows[1]).toMatchObject({ reason: "airlock-route-required", status: null });
    expect(rows[5]).toMatchObject({
      reason: "upstream-body-unavailable",
      status: 201,
      upstreamRequestId: approvalId,
    });
    expect(evidence).not.toContain(placeholder);
  } finally {
    releaseBody.resolve();
    run?.cli.kill();
    await run?.cli.exited;
    upstream.closeAllConnections();
    upstream.close();
  }
});

test("CLI uses its configured proxy for the original HTTPS authority and records a pre-source tunnel refusal", async () => {
  const seen: string[] = [];
  const tunnel = createServer();
  tunnel.on("connect", (request, socket) => {
    seen.push(request.url ?? "");
    socket.end("HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n");
  });
  const listening = once(tunnel, "listening");
  tunnel.listen(0, "127.0.0.1");
  await listening;
  const origin = "https://request-log.test";
  let run: RunningRecorder | undefined;
  try {
    run = await launch(
      { github: { origin, proxyEnv: "FIXTURE_PROXY" } },
      { credentials: [] },
      {
        FIXTURE_PROXY: `http://127.0.0.1:${(tunnel.address() as AddressInfo).port}`,
        NO_PROXY: "*",
      }
    );
    const fetchThroughRecorder = requestLogFetch({
      url: run.url,
      key: keyA,
      origins: { github: origin },
    });
    const response = await fetchThroughRecorder(`${origin}/user`, { headers: { authorization } });
    expect(response.status).toBe(502);
    expect(seen).toEqual(["request-log.test:443"]);
    const evidence = await readFile(run.log, "utf8");
    const rows = evidence
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(rows.at(-1)).toMatchObject({
      route: "/user",
      phase: "failed",
      reason: "upstream-tunnel-refused",
      status: 407,
    });
    expect(evidence).not.toContain(authorization.slice(7));
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    tunnel.close();
  }
});

test("CLI redacts a configured upstream proxy password embedded in a notice key", async () => {
  const origin = "https://dispatch.approval.test";
  const path = "/api/v1/issues/SCRATCH-5/comments";
  const proxyPassword = "fixture-proxy-password-77";
  const proxyUsername = "fixture-proxy-user-77";
  const encodedPassword = "fixture-proxy%2Dpassword-77";
  const encodedUsername = "fixture%2Dproxy-user-77";
  const ordinaryKey = "wake.6:comment";
  const values = [proxyPassword, encodedPassword, proxyUsername, encodedUsername];
  const keys = [ordinaryKey, ...values.map((value) => `wake.${value}:comment`)];
  const cert = join(import.meta.dir, "fixtures", "approval-fixture-cert.pem");
  const received: Array<string | null> = [];
  const source = Bun.serve({
    ...loopback,
    tls: {
      cert: Bun.file(cert),
      key: Bun.file(join(import.meta.dir, "fixtures", "approval-fixture-key.pem")),
    },
    fetch(request) {
      if (
        request.method !== "POST" ||
        new URL(request.url).pathname !== path ||
        request.headers.get("authorization") !== authorization
      )
        return new Response(null, { status: 400 });
      received.push(request.headers.get("idempotency-key"));
      return Response.json({ id: questionId }, { status: 201 });
    },
  });
  const tunnels: string[] = [];
  const tunnel = createServer();
  tunnel.on("connect", (request, client, head) => {
    tunnels.push(request.url ?? "");
    const socket = connect(Number(source.url.port), "127.0.0.1", () => {
      client.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (head.length) socket.write(head);
      socket.pipe(client).pipe(socket);
    });
    socket.on("error", () => client.destroy());
    client.on("error", () => socket.destroy());
    client.on("close", () => socket.destroy());
  });
  let run: RunningRecorder | undefined;
  try {
    const listening = once(tunnel, "listening");
    tunnel.listen(0, "127.0.0.1");
    await listening;
    const { port } = tunnel.address() as AddressInfo;
    run = await launch(
      { dispatch: { origin, proxyEnv: "FIXTURE_PROXY", caFileEnv: "FIXTURE_CA" } },
      {},
      {
        FIXTURE_PROXY: `http://${encodedUsername}:${encodedPassword}@127.0.0.1:${port}`,
        FIXTURE_CA: cert,
        NO_PROXY: "*",
      }
    );
    const responses = [];
    for (const key of keys)
      responses.push(
        await through(run.url, keyA, `/dispatch${path}`, {
          method: "POST",
          headers: { "Idempotency-Key": key },
        })
      );
    const evidence = await readFile(run.log, "utf8");
    const recordedKeys = evidenceRows(evidence)
      .filter((row) => row.phase === "forward")
      .map((row) => [row.idempotency_key, row.idempotency_key_redacted]);
    expect(recordedKeys).toEqual([
      [ordinaryKey, undefined],
      ...values.map(() => [undefined, true]),
    ]);
    for (const value of values) expect(evidence.includes(value)).toBe(false);
    expect([...new Set(tunnels)]).toEqual(["dispatch.approval.test:443"]);
    expect(received).toEqual(keys);
    for (const response of responses) {
      expect(response.status).toBe(201);
      expect(await response.json()).toEqual({ id: questionId });
    }
  } finally {
    run?.cli.kill();
    await run?.cli.exited;
    source.stop(true);
    tunnel.close();
  }
});

test.each(["answers", "artifact"] as const)(
  "CLI records %s broker approval only when the per-call proxy and CA reach the source",
  async (form) => {
    const origin = "https://dispatch.approval.test";
    const final = form === "answers";
    const path = final ? "/api/v2/answers" : `/api/v2/artifacts/${approvalId}/reviews`;
    const route = final ? "/api/v2/answers" : "/api/v2/artifacts/{id}/reviews";
    const placeholder = `agent-secrets-placeholder-approve-${"B".repeat(32)}`;
    const proxyPassword = "fixture-per-call-proxy-password";
    const proxyBasic = btoa(`agent:${proxyPassword}`);
    const sourceReceipt = "f510e607-cfc5-4138-a9ea-f783d75f53d2";
    const matchingCert = join(import.meta.dir, "fixtures", "approval-fixture-cert.pem");
    const matchingCA = await readFile(matchingCert, "utf8");
    const mismatchedCA = await readFile(
      join(import.meta.dir, "fixtures", "approval-untrusted-cert.pem"),
      "utf8"
    );
    const body = JSON.stringify(
      final
        ? {
            ask: questionId,
            expected_edited_at: null,
            outcome: "approved",
            artifacts: [{ id: approvalId, version: 3 }],
            reason: requestPayload,
          }
        : { state: "approved", reason: requestPayload, version: 3 }
    );
    const at = "2026-01-01T00:01:00.123456Z";
    const receipt = {
      id: brokerId,
      ...(final
        ? { artifacts: [{ id: approvalId, version: 3, review_id: grantId }] }
        : { artifact_id: approvalId, state: "approved" }),
      ask_id: questionId,
      ...(final && { outcome: "approved" }),
      reason: responsePayload,
      kind: "person",
      version: 3,
      created_at: at,
      write_recipients: { known: true, items: [], event_ids: [51, 52] },
    };
    const accepted: string[] = [];
    const source = Bun.serve({
      ...loopback,
      tls: {
        cert: matchingCA,
        key: Bun.file(join(import.meta.dir, "fixtures", "approval-fixture-key.pem")),
      },
      async fetch(request) {
        if (
          request.method !== "POST" ||
          new URL(request.url).pathname !== path ||
          request.headers.get("host") !== "dispatch.approval.test" ||
          request.headers.get("authorization") !== `DPoP ${placeholder}` ||
          [...request.headers.keys()].some((name) => name.startsWith("x-request-log-")) ||
          request.headers.has("proxy-authorization") ||
          request.headers.has("x-owner-proxy-judge-session") ||
          (await request.text()) !== body
        )
          return new Response(null, { status: 400 });
        accepted.push(sourceReceipt);
        return Response.json(receipt, {
          status: 201,
          headers: { "x-request-id": sourceReceipt },
        });
      },
    });
    const tunnels: string[] = [];
    let authenticatedTunnels = 0;
    const relay = createServer();
    relay.on("connect", (request, client, head) => {
      tunnels.push(request.url ?? "");
      if (
        request.url !== "dispatch.approval.test:443" ||
        request.headers["proxy-authorization"] !== `Basic ${proxyBasic}`
      ) {
        client.end("HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n");
        return;
      }
      const socket = connect(Number(source.url.port), "127.0.0.1", () => {
        authenticatedTunnels++;
        client.write("HTTP/1.1 200 Connection Established\r\n\r\n");
        if (head.length) socket.write(head);
        socket.pipe(client).pipe(socket);
      });
      socket.on("error", () => client.destroy());
      client.on("error", () => socket.destroy());
      client.on("close", () => socket.destroy());
    });
    const listening = once(relay, "listening");
    relay.listen(0, "127.0.0.1");
    await listening;
    let run: RunningRecorder | undefined;
    try {
      const authority = `127.0.0.1:${(relay.address() as AddressInfo).port}`;
      const proxy = `http://agent:${proxyPassword}@${authority}`;
      run = await launch(
        { dispatch: { origin, proxyEnv: "FIXTURE_PROXY", caFileEnv: "FIXTURE_CA" } },
        { timeoutMs: 2000 },
        {
          FIXTURE_PROXY: `http://agent:invalid-static-password@${authority}`,
          FIXTURE_CA: matchingCert,
          NO_PROXY: "*",
        }
      );
      const unexpectedOrigin = "https://other.approval.test";
      for (const trial of [
        {
          proxy: undefined,
          ca: matchingCA,
          origin,
          status: 502,
          tunnels: 0,
          accepted: 0,
          reason: "approval-transport-required",
        },
        {
          proxy,
          ca: matchingCA,
          origin: unexpectedOrigin,
          status: 502,
          tunnels: 0,
          accepted: 0,
          reason: "upstream-origin-mismatch",
        },
        ...(final
          ? [
              {
                proxy,
                ca: matchingCA,
                origin,
                path: `/api/v1/artifacts/${approvalId}/versions/3/reviews`,
                status: 502,
                tunnels: 0,
                accepted: 0,
                reason: "approval-transport-required",
              },
              {
                proxy,
                ca: matchingCA,
                origin,
                body: JSON.stringify({
                  ask: questionId,
                  outcome: "answered",
                  text: requestPayload,
                }),
                status: 502,
                tunnels: 0,
                accepted: 0,
                reason: "approval-outcome-required",
              },
            ]
          : []),
        {
          proxy,
          ca: mismatchedCA,
          origin,
          status: 502,
          tunnels: 1,
          accepted: 0,
          reason: "upstream-unavailable",
        },
        { proxy, ca: matchingCA, origin, status: 201, tunnels: 2, accepted: 1 },
        {
          proxy,
          ca: mismatchedCA,
          origin,
          status: 502,
          tunnels: 3,
          accepted: 1,
          reason: "upstream-unavailable",
        },
      ]) {
        const send = requestLogFetch({
          url: run.url,
          key: keyA,
          origins: { dispatch: trial.origin },
        });
        const response = await send(`${trial.origin}${"path" in trial ? trial.path : path}`, {
          method: "POST",
          headers: {
            authorization: `DPoP ${placeholder}`,
            "x-owner-proxy-judge-session": firstJudge,
          },
          proxy: trial.proxy,
          tls: { ca: trial.ca },
          body: "body" in trial ? trial.body : body,
          signal: AbortSignal.timeout(4000),
        });
        expect(response.status).toBe(trial.status);
        expect(tunnels).toEqual(Array(trial.tunnels).fill("dispatch.approval.test:443"));
        expect(authenticatedTunnels).toBe(trial.tunnels);
        expect(accepted).toEqual(Array(trial.accepted).fill(sourceReceipt));
        const evidence = await readFile(run.log, "utf8");
        const id = response.headers.get("x-request-log-id");
        expect(id).toBeTruthy();
        const rows = evidence
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        const phases = rows.filter((row) => row.id === id);
        expect(phases[0]).toMatchObject({
          phase: "attempt",
          route: "path" in trial ? "/api/v1/artifacts/{id}/versions/{version}/reviews" : route,
          ...(!final || "path" in trial ? { item: approvalId } : {}),
          judge_session: firstJudge,
          transport: "broker-approval",
        });
        if (trial.status === 201) {
          expect(phases.at(-1)).toMatchObject({
            phase: "response",
            status: 201,
            upstreamRequestId: sourceReceipt,
          });
          expect(phases.at(-1)?.reply).toEqual({
            schema: "dispatch-answer",
            item: questionId,
            at,
            ...(!final && { artifact_id: approvalId }),
            event_ids: ["51", "52"],
          });
        } else {
          expect(phases.at(-1)).toMatchObject({
            phase: "failed",
            status: null,
            reason: trial.reason,
          });
        }
        for (const secret of [
          placeholder,
          proxyPassword,
          proxyBasic,
          matchingCA.split("\n")[1] as string,
          mismatchedCA.split("\n")[1] as string,
          requestPayload,
          responsePayload,
          keyA,
        ]) {
          expect(evidence).not.toContain(secret);
        }
      }
    } finally {
      run?.cli.kill();
      await run?.cli.exited;
      source.stop(true);
      relay.close();
    }
  }
);

test("Bun sender preload refuses to start without every credentialed source origin", async () => {
  const origins = {
    dispatch: "http://127.0.0.1:41001",
    github: "http://127.0.0.1:41002",
    broker: "http://127.0.0.1:41003",
  };
  const results = await Promise.all(
    Object.keys(origins).map(async (missing) => {
      const child = Bun.spawn(
        [
          process.execPath,
          "--preload",
          join(import.meta.dir, "request-log-preload.ts"),
          "-e",
          'console.log("sender started")',
        ],
        {
          env: {
            OWNER_PROXY_REQUEST_LOG_URL: "http://127.0.0.1:41000",
            OWNER_PROXY_REQUEST_LOG_KEY: keyA,
            OWNER_PROXY_REQUEST_LOG_ORIGINS: JSON.stringify(
              Object.fromEntries(Object.entries(origins).filter(([service]) => service !== missing))
            ),
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [status, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { missing, status, stdout, stderr };
    })
  );
  for (const { missing, status, stdout, stderr } of results) {
    expect({ missing, status, stdout }).toEqual({ missing, status: 1, stdout: "" });
    expect(stderr).toContain(missing);
  }
});

test("Bun sender preload records the configured API and leaves signed downloads unauthenticated", async () => {
  let sourceReads = 0;
  let downloads = 0;
  const github = Bun.serve({
    ...loopback,
    fetch(request) {
      if (
        new URL(request.url).pathname !== "/user" ||
        request.headers.get("authorization") !== authorization ||
        request.headers.has("x-request-log-key") ||
        request.headers.has("x-request-log-origin")
      )
        return new Response(null, { status: 400 });
      sourceReads++;
      return Response.json({ login: "fixture-owner" });
    },
  });
  const artifact = Bun.serve({
    ...loopback,
    fetch(request) {
      if (request.headers.has("authorization") || request.headers.has("x-request-log-key"))
        return new Response(null, { status: 400 });
      downloads++;
      return new Response("fixture-download");
    },
  });
  let run: RunningRecorder | undefined;
  const controller = new AbortController();
  const { signal } = controller;
  const senderExits: Promise<number>[] = [];
  onTestFinished(() => controller.abort());
  try {
    run = await launch(
      { github: { origin: github.url.origin } },
      { credentials: [{ service: "github", id: "owner-read", env: "FIXTURE_BEARER" }] },
      {},
      signal
    );
    const { url, log: logPath } = run;
    const sender = `
      if (process.env.FIXTURE_WAIT_TO_SEND === "1") await Bun.stdin.arrayBuffer();
      const [api, download] = await Promise.all([
        fetch(process.env.FIXTURE_API + "/user", {
          headers: { authorization: process.env.FIXTURE_AUTHORIZATION }, redirect: "manual",
        }),
        fetch(process.env.FIXTURE_DOWNLOAD),
      ]);
      if (api.status !== 200 || (await api.json()).login !== "fixture-owner"
          || download.status !== 200 || (await download.text()) !== "fixture-download")
        process.exit(1);
    `;
    const senders = [false, true].map((preload) => {
      const child = Bun.spawn(
        [
          process.execPath,
          ...(preload ? ["--preload", join(import.meta.dir, "request-log-preload.ts")] : []),
          "-e",
          sender,
        ],
        {
          env: {
            FIXTURE_API: github.url.origin,
            FIXTURE_AUTHORIZATION: authorization,
            FIXTURE_DOWNLOAD: artifact.url.origin,
            FIXTURE_WAIT_TO_SEND: preload ? "1" : "0",
            OWNER_PROXY_REQUEST_LOG_URL: url,
            OWNER_PROXY_REQUEST_LOG_KEY: keyA,
            OWNER_PROXY_REQUEST_LOG_ORIGINS: JSON.stringify({
              github: github.url.origin,
              dispatch: "https://dispatch.example.test",
              broker: "https://broker.example.test",
            }),
          },
          signal,
          stdin: "pipe",
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      senderExits.push(child.exited);
      return {
        preload,
        child,
        result: Promise.all([child.exited, new Response(child.stderr).text()]),
      };
    });
    for (const { preload, child, result } of senders) {
      if (preload) await child.stdin.end();
      const [status, stderr] = await result.finally(() => signal.throwIfAborted());
      expect({ status, stderr }).toEqual({ status: 0, stderr: "" });
      expect(sourceReads).toBe(preload ? 2 : 1);
      expect(downloads).toBe(preload ? 2 : 1);
      const log = await readFile(logPath, "utf8").finally(() => signal.throwIfAborted());
      if (preload) {
        const rows = log
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(rows.filter((row) => row.phase === "response")).toMatchObject([
          { service: "github", route: "/user", credential: "owner-read", status: 200 },
        ]);
      } else {
        expect(log).toBe("");
      }
    }
    const otherOrigin = "https://other-github.example.test";
    const misrouted = requestLogFetch({
      url,
      key: keyA,
      origins: { github: otherOrigin },
    });
    const refused = await misrouted(`${otherOrigin}/user`, {
      signal,
      headers: { authorization, "x-request-log-origin": github.url.origin },
    }).finally(() => signal.throwIfAborted());
    expect(sourceReads).toBe(2);
    expect(refused.status).toBe(502);
    const log = await readFile(logPath, "utf8").finally(() => signal.throwIfAborted());
    const rows = log
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(rows.filter((row) => row.id === refused.headers.get("x-request-log-id"))).toMatchObject([
      { phase: "attempt", service: "github", route: "/user" },
      { phase: "failed", reason: "upstream-origin-mismatch" },
    ]);
    expect(log).not.toContain(otherOrigin);
  } catch (error) {
    if (!signal.aborted || error !== signal.reason) throw error;
  } finally {
    controller.abort();
    await Promise.all(senderExits);
    run?.cli.kill();
    await run?.cli.exited;
    artifact.stop(true);
    github.stop(true);
  }
});
