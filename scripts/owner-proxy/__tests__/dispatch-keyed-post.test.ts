import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { appendFile, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { collectProcess } from "../../../skills/owner-proxy/scripts/lib/command-process.ts";
import { dispatchKeyedRuntime } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import {
  createDispatchKeyedRuntime,
  type KeyedCommandRuntime,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-command.ts";
import {
  classifyDispatchKeyedPost,
  type DispatchKeyedPost,
  proxyDispatchKeyedPost,
  readDispatchProxyLogin,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-post.ts";
import { DispatchDestinationRefused } from "../../../skills/owner-proxy/scripts/lib/dispatch-visible-write.ts";

const comments = "/api/v2/comments";
const artifacts = "/api/v2/artifacts?issue=LAB-4";
const legacy = "/api/v1/issues/LAB-4/comments";
const key = "owner-proxy:saved-7";
const raw = '{ "issue":"LAB-4", "body": "Saved text" }\n';
const identity = {
  kind: "agent",
  person: "owner@example.test",
  session: "socket-session",
  service: null,
};
const credential =
  '{"kind":"agent","person":"owner@example.test","session":"socket-session","service":null}';
const origin = "http://127.0.0.1:43111";
const workerSource = new URL(
  "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-post.ts",
  import.meta.url
).pathname;

const proxy = `import { appendFile, chmod, readFile, writeFile } from "node:fs/promises";
const [command, flag, socket, separator, runtime, worker, socketAgain, timeout, mode, ...args] = process.argv.slice(2);
if (command !== "proxy" || flag !== "--socket" || separator !== "--" || socketAgain !== socket ||
    runtime !== process.execPath || worker !== process.env.FIXTURE_WORKER ||
    (mode === "login" ? args.length !== 0 : mode !== "post" || args.length !== 3) ||
    process.env.DISPATCH_TOKEN || process.env.DISPATCH_BROKER_TOKEN_FILE || process.env.DISPATCH_PROXY_SOCKET ||
    process.env.DISPATCH_URL !== process.env.FIXTURE_ORIGIN || process.env.DISPATCH_TOKEN_BROKER !== "1") process.exit(90);
await writeFile(process.env.FIXTURE_SOCKET_LOG, socket);
const status = Number(process.env.FIXTURE_STATUS);
const server = Bun.serve({
  unix: socket,
  async fetch(request) {
    const url = new URL(request.url);
    const body = await request.text();
    const hooks = await readFile(process.env.FIXTURE_HOOKS, "utf8").catch(() => "");
    await appendFile(process.env.FIXTURE_REQUEST_LOG, JSON.stringify({
      method: request.method, path: url.pathname + url.search,
      key: request.headers.get("Idempotency-Key"), body,
      authorization: request.headers.get("Authorization"), hooks,
    }) + "\\n");
    if (process.env.FIXTURE_MODE === "stall") return await new Promise(() => {});
    if (request.method === "GET" && url.pathname === "/api/v2/me") return Response.json(${JSON.stringify(identity)});
    if (status === 302) return new Response("redirect", { status, headers: { Location: "http://unwanted.example" } });
    return Response.json(JSON.parse(process.env.FIXTURE_REPLY), { status });
  },
});
await chmod(socket, 0o600);
if (process.env.FIXTURE_MODE === "lost") server.stop(true);
try {
  const child = Bun.spawn([runtime, worker, socketAgain, timeout, mode, ...args], {
    env: { ...process.env, DISPATCH_PROXY_SOCKET: socket },
    stdin: "inherit", stdout: "inherit", stderr: "inherit",
  });
  process.exitCode = await child.exited;
} finally {
  server.stop(true);
}
`;

interface FixtureOptions {
  status?: number;
  reply?: unknown;
  mode?: "lost" | "stall";
  legacyPaths?: readonly string[];
  attested?: boolean;
  dispatchOrigin?: string;
  runtime?: KeyedCommandRuntime;
}

interface Fixture {
  post: DispatchKeyedPost;
  readLogin(): Promise<string>;
  hooks: string;
  socketLog: string;
  requests: string;
}

async function fixture(options: FixtureOptions, check: (fixture: Fixture) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-keyed-post-test-"));
  const attestation = join(directory, "attestation");
  const hooks = join(directory, "hooks");
  const socketLog = join(directory, "socket");
  const requests = join(directory, "requests");
  try {
    if (options.attested !== false) await writeFile(attestation, `${origin}\n`, { mode: 0o600 });
    await writeFile(join(directory, "fake-proxy.ts"), proxy);
    await writeFile(
      join(directory, "dispatch"),
      '#!/bin/sh\nexec "$FIXTURE_BUN" "$FIXTURE_PROXY" "$@"\n',
      { mode: 0o700 }
    );
    const proxyOptions = {
      runtime: options.runtime ?? dispatchKeyedRuntime,
      timeoutMs: options.mode === "stall" ? 1_500 : 4_000,
      cwd: directory,
      legacyPaths: options.legacyPaths,
      beforeSpawn: () => appendFile(hooks, "factory\n"),
      env: {
        PATH: `${directory}:${process.env.PATH}`,
        DISPATCH_URL: options.dispatchOrigin ?? origin,
        DISPATCH_PROXY_SOCKET: "/untrusted/ambient.sock",
        DISPATCH_TOKEN: "ambient-fixture-token",
        DISPATCH_BROKER_TOKEN_FILE: "/untrusted/ambient-token",
        OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation,
        FIXTURE_BUN: process.execPath,
        FIXTURE_ORIGIN: options.dispatchOrigin ?? origin,
        FIXTURE_WORKER: workerSource,
        FIXTURE_PROXY: join(directory, "fake-proxy.ts"),
        FIXTURE_STATUS: String(options.status ?? 201),
        FIXTURE_REPLY: JSON.stringify(options.reply ?? { id: "saved-comment" }),
        FIXTURE_MODE: options.mode,
        FIXTURE_HOOKS: hooks,
        FIXTURE_SOCKET_LOG: socketLog,
        FIXTURE_REQUEST_LOG: requests,
      },
    };
    const send = proxyDispatchKeyedPost(proxyOptions);
    const post: DispatchKeyedPost = (request) =>
      send({
        login: credential,
        beforeSpawn: () => appendFile(hooks, "request\n", { flush: true }),
        ...request,
      });
    await check({
      post,
      readLogin: () => readDispatchProxyLogin(proxyOptions),
      hooks,
      socketLog,
      requests,
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

async function expectCleanSocket(socketLog: string) {
  const socket = await readFile(socketLog, "utf8");
  expect(existsSync(socket)).toBe(false);
  expect(existsSync(dirname(socket))).toBe(false);
}

test("a keyed comment sends the exact saved JSON and key once after both hooks", async () => {
  await fixture({}, async ({ post, readLogin, hooks, socketLog, requests }) => {
    const login = await readLogin();
    expect(login).toBe(credential);
    expect(
      await post({
        path: comments,
        key,
        body: raw,
        login,
        async beforeSpawn() {
          const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
          expect(sent.map((line) => JSON.parse(line).method)).toEqual(["GET", "GET"]);
          await appendFile(hooks, "request\n");
        },
      })
    ).toEqual({ status: 201, body: { id: "saved-comment" } });
    const sent = (await readFile(requests, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(sent).toEqual([
      { method: "GET", path: "/api/v2/me", key: null, body: "", authorization: null, hooks: "" },
      {
        method: "GET",
        path: "/api/v2/me",
        key: null,
        body: "",
        authorization: null,
        hooks: "factory\n",
      },
      {
        method: "POST",
        path: comments,
        key,
        body: raw,
        authorization: null,
        hooks: "factory\nrequest\n",
      },
    ]);
    await expectCleanSocket(socketLog);
  });
});

test.each([
  ["artifact", "11111111-1111-4111-8111-111111111111"],
  ["agent", "fixture-session"],
  ["reply_to", "22222222-2222-4222-8222-222222222222"],
  ["ask", "33333333-3333-4333-8333-333333333333"],
] as const)("the final comment route keeps its %s destination", async (field, target) => {
  await fixture({}, async ({ post, requests }) => {
    const body = { [field]: target, body: "Saved" };
    expect(await post({ path: comments, key, body })).toMatchObject({ status: 201 });
    const postLine = (await readFile(requests, "utf8")).trimEnd().split("\n").at(-1);
    expect(JSON.parse(postLine ?? "null")).toMatchObject({
      method: "POST",
      path: comments,
      key,
      body: JSON.stringify(body),
    });
  });
});

test("the keyed ask route retains the flat 201 reply and exact request on equal-key repeat", async () => {
  const path = "/api/v2/asks";
  const reply = { id: "00000000-0000-4000-8000-000000000007", question: "Proceed?" };
  const body =
    '{ "issue": "LAB-4", "question": "Proceed?", "options": [{ "label": "Yes" }], "actor": { "kind": "session", "id": "socket-session" } }\n';
  await fixture({ reply }, async ({ post, requests, hooks }) => {
    for (const expected of [["GET"], ["GET", "POST", "GET"]]) {
      expect(
        await post({
          path,
          key,
          body,
          async beforeSpawn() {
            const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
            expect(sent.map((line) => JSON.parse(line).method)).toEqual(expected);
            await appendFile(hooks, "ask started\n");
          },
        })
      ).toEqual({ status: 201, body: reply });
    }
    const posts = (await readFile(requests, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter((entry) => entry.method === "POST");
    expect(posts).toHaveLength(2);
    for (const entry of posts) expect(entry).toMatchObject({ path, key, body });
    expect(posts[1].hooks).toBe("factory\nask started\nfactory\nask started\n");
  });
});

test("the ask gate refuses neighbors, invalid owners and oversized choices before spawning", async () => {
  const path = "/api/v2/asks";
  const neighbor = "/api/v2/issues/LAB-4/asks";
  const old = "/api/v1/issues/LAB-4/asks";
  const body = { issue: "LAB-4", question: "Proceed?" };
  await fixture(
    { legacyPaths: [neighbor, old, `${path}?dry_run=true`] },
    async ({ post, socketLog }) => {
      for (const form of [
        { path: neighbor, body },
        { path: old, body },
        { path: "/api/v2/artifacts/00000000-0000-4000-8000-000000000008/approval-requests", body },
        { path: `${path}?dry_run=true`, body },
        { path, body: { question: "Proceed?" } },
        { path, body: { ...body, artifact: "00000000-0000-4000-8000-000000000008" } },
        {
          path,
          body: {
            ...body,
            options: Array.from({ length: 9 }, (_, index) => ({ label: String(index) })),
          },
        },
        { path, body: { kind: "question", question: "Proceed?", asked_of: "owner@example.test" } },
      ]) {
        await expect(post({ key, ...form })).rejects.toThrow("Unsupported");
      }
      expect(existsSync(socketLog)).toBe(false);
    }
  );
});

test("an ask naming a different session stops after login and before the durable start", async () => {
  await fixture({}, async ({ post, requests }) => {
    let starts = 0;
    await expect(
      post({
        path: "/api/v2/asks",
        key,
        body: {
          issue: "LAB-4",
          question: "Proceed?",
          actor: { kind: "session", id: "other-session" },
        },
        async beforeSpawn() {
          starts++;
        },
      })
    ).rejects.toThrow("no HTTP reply");
    expect(starts).toBe(0);
    const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
    expect(sent.map((line) => JSON.parse(line).method)).toEqual(["GET"]);
  });
});

test.each([
  ["session:fixture-session", 201, { id: "attempt-2" }],
  ["role%3aowner-proxy", 422, { code: "KEY_REUSED", error: "Fixture refusal" }],
] as const)("a keyed delivery attempt preserves %s on the wire", async (target, status, reply) => {
  const colon = target.startsWith("role") ? "%3A" : ":";
  const path = `/api/v2/deliveries/11111111-1111-4111-8111-111111111111${colon}${target}/attempts`;
  const body = '{ "delivery": "aside", "actor": { "kind": "session", "id": "socket-session" } }\n';
  await fixture({ status, reply }, async ({ post, hooks, requests }) => {
    expect(
      await post({
        path,
        key,
        body,
        async beforeSpawn() {
          const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
          expect(sent.map((line) => JSON.parse(line).method)).toEqual(["GET"]);
          await appendFile(hooks, "request\n");
        },
      })
    ).toEqual({ status, body: reply, ...("code" in reply && { code: reply.code }) });
    const sent = (await readFile(requests, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(sent).toHaveLength(2);
    expect(sent[1]).toEqual({
      method: "POST",
      path,
      key,
      body,
      authorization: null,
      hooks: "factory\nrequest\n",
    });
  });
});

test("delivery neighbors and malformed IDs cannot be added via legacyPaths", async () => {
  const base = "/api/v2/deliveries/11111111-1111-4111-8111-111111111111";
  const invalid = [
    `${base}:session:s/state`,
    `${base}:person:s/attempts`,
    `${base}:session:/attempts`,
    `${base}:session:a%2Fb/attempts`,
    `${base}:role:owner-proxy/attempts?extra=1`,
    `/api/v2/deliveries/11111111:session:s/attempts`,
  ];
  await fixture({ legacyPaths: invalid }, async ({ post, hooks, socketLog }) => {
    for (const path of invalid) {
      await expect(post({ path, key, body: { delivery: "aside" } })).rejects.toThrow("Unsupported");
    }
    expect(existsSync(hooks)).toBe(false);
    expect(existsSync(socketLog)).toBe(false);
  });
});

test.each([
  [410, "API_ROUTE_ENDED"],
  [422, "KEY_REUSED"],
  [405, "PROXY_METHOD_REFUSED"],
] as const)(
  "an explicitly selected old attempt keeps HTTP %i and its code",
  async (status, code) => {
    const body = { code, error: "Fixture refusal" };
    await fixture({ status, reply: body, legacyPaths: [legacy] }, async ({ post, requests }) => {
      expect(await post({ path: legacy, key, body: { body: "Saved" } })).toEqual({
        status,
        code,
        body,
      });
      expect((await readFile(requests, "utf8")).trimEnd().split("\n")).toHaveLength(2);
    });
  }
);

test("the comment proxy refuses document uploads before opening a socket", async () => {
  await fixture({}, async ({ post, socketLog }) => {
    const body = { name: "Report.md", content: "# Report\n" };
    await expect(post({ path: artifacts, key, body })).rejects.toThrow("Unsupported");
    expect(existsSync(socketLog)).toBe(false);
  });
});

test("a socket HTTP redirect is returned without following it", async () => {
  await fixture({ status: 302 }, async ({ post, requests }) => {
    expect(await post({ path: comments, key, body: raw })).toEqual({
      status: 302,
      body: "redirect",
    });
    expect((await readFile(requests, "utf8")).trimEnd().split("\n")).toHaveLength(2);
  });
});

test("invalid or unselected targets, keys and saved bodies never start the proxy", async () => {
  await fixture({}, async ({ post, hooks, socketLog }) => {
    await expect(post({ path: legacy, key, body: raw })).rejects.toThrow();
    await expect(
      post({ path: "//foreign.example/api/v2/comments", key, body: raw })
    ).rejects.toThrow();
    await expect(post({ path: comments, key: "\nunsafe", body: raw })).rejects.toThrow();
    await expect(post({ path: comments, key, body: "[]" })).rejects.toThrow();
    await expect(
      post({ path: comments, key, body: { issue: "LAB-4", agent: "another" } })
    ).rejects.toThrow();
    expect(existsSync(hooks)).toBe(false);
    expect(existsSync(socketLog)).toBe(false);
  });
});

test.each([
  [comments, raw],
  ["/api/v2/asks", '{"issue":"LAB-4","question":"Proceed?"}'],
  [
    "/api/v2/deliveries/11111111-1111-4111-8111-111111111111:session:socket-session/attempts",
    '{"delivery":"aside"}',
  ],
])("a keyed POST to %s requires a durable start callback", async (path, body) => {
  await fixture({}, async ({ post, requests }) => {
    const sent = await post({ path, key, body, beforeSpawn: undefined }).then(
      () => true,
      () => false
    );
    const wire = existsSync(requests) ? await readFile(requests, "utf8") : "";
    expect(wire).not.toContain('"method":"POST"');
    expect(sent).toBe(false);
  });
});

test("the visible-write gate refuses an unattested proxy before running the durable hook", async () => {
  await fixture({ attested: false }, async ({ post, hooks, socketLog, requests }) => {
    let starts = 0;
    await expect(
      post({
        path: comments,
        key,
        body: raw,
        async beforeSpawn() {
          starts++;
        },
      })
    ).rejects.toBeInstanceOf(DispatchDestinationRefused);
    expect(starts).toBe(0);
    expect(existsSync(hooks)).toBe(false);
    expect(existsSync(socketLog)).toBe(false);
    expect(existsSync(requests)).toBe(false);
  });
});

test("the admitted HTTPS proxy forwards a keyed comment through its private socket", async () => {
  const dispatchOrigin = "https://dispatch-fixture.invalid";
  const runtime = createDispatchKeyedRuntime({
    collectProcess,
    checkDeadline() {},
    remainingMs: () => 4_000,
    async withVisibleWrite(destination, run, env) {
      expect(destination).toBe("dispatch://LAB-4");
      expect(env.DISPATCH_URL).toBe(dispatchOrigin);
      return run();
    },
  });
  await fixture({ attested: false, dispatchOrigin, runtime }, async ({ post, requests }) => {
    expect(await post({ path: comments, key, body: raw })).toMatchObject({ status: 201 });
    const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
    expect(sent.map((line) => JSON.parse(line).path)).toEqual(["/api/v2/me", comments]);
  });
});

test("a failed durable hook stops a verified comment before the POST", async () => {
  await fixture({}, async ({ post, hooks, socketLog, requests }) => {
    await expect(
      post({
        path: comments,
        key,
        body: raw,
        async beforeSpawn() {
          throw new Error("Fixture journal write refused");
        },
      })
    ).rejects.toThrow("no HTTP reply");
    expect(await readFile(hooks, "utf8")).toBe("factory\n");
    const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
    expect(sent.map((line) => JSON.parse(line).method)).toEqual(["GET"]);
    await expectCleanSocket(socketLog);
  });
});

test.each(["lost", "stall"] as const)("a %s socket throws and is cleaned up", async (mode) => {
  await fixture({ mode }, async ({ post, socketLog }) => {
    await expect(post({ path: comments, key, body: raw })).rejects.toThrow();
    await expectCleanSocket(socketLog);
  });
});

test("a different comment credential cannot record the start or send the key", async () => {
  await fixture({}, async ({ post, requests }) => {
    const login =
      '{"kind":"agent","person":"owner@example.test","session":"different-session","service":null}';
    let starts = 0;
    await expect(
      post({
        path: comments,
        key,
        body: raw,
        login,
        async beforeSpawn() {
          starts++;
        },
      })
    ).rejects.toThrow();
    expect(starts).toBe(0);
    const sent = (await readFile(requests, "utf8")).trimEnd().split("\n");
    expect(sent.map((line) => JSON.parse(line).path)).toEqual(["/api/v2/me"]);
  });
});

test.each([
  [410, "API_ROUTE_ENDED", "route_ended"],
  [410, "API_V1_ENDED", "route_ended"],
  [409, "KEY_IN_FLIGHT", "in_flight"],
  [409, "KEY_COMMITTED", "committed_no_receipt"],
  [201, "ANSWER_NOT_KEPT", "committed_no_receipt"],
  [422, "KEY_REUSED", "key_held"],
  [409, "KEY_REUSED", "unknown"],
  [503, "KEY_REUSED", "unknown"],
  [403, "OAUTH_SCOPE_REQUIRED", "refused"],
  [401, "BROKER_TOKEN_NOT_ACTIVE", "unknown"],
  [408, "TRANSACTION_TIMEOUT", "unknown"],
  [429, "CAP_EXCEEDED", "unknown"],
  [405, "PROXY_METHOD_REFUSED", "unknown"],
] as const)("HTTP %i %s yields %s", (status, code, kind) => {
  const answer = { status, code, body: { code } };
  const outcome = classifyDispatchKeyedPost(answer);
  expect(outcome.kind).toBe(kind);
  expect(outcome.status).toBe(status);
  expect(outcome.code).toBe(code);
  expect(outcome.body).toEqual(answer.body);
});

test("a held key after a definite earlier refusal requires history for the receipt", () => {
  const first = { status: 403, code: "OAUTH_SCOPE_REQUIRED", body: {} };
  const repeat = { status: 422, code: "KEY_REUSED", body: {} } as const;
  expect(classifyDispatchKeyedPost(first).kind).toBe("refused");
  expect(classifyDispatchKeyedPost(repeat)).toEqual({ ...repeat, kind: "key_held" });
});

test("only a JSON success row gives a receipt", () => {
  const body = { id: "saved-comment" };
  expect(classifyDispatchKeyedPost({ status: 201, body })).toEqual({
    status: 201,
    body,
    kind: "receipt",
    receipt: body,
  });
  expect(classifyDispatchKeyedPost({ status: 201, body: "success" })).toEqual({
    status: 201,
    body: "success",
    kind: "unknown",
  });
  expect(classifyDispatchKeyedPost(undefined)).toEqual({ kind: "unknown" });
});
