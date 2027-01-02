import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as inbox from "../../../skills/owner-proxy/scripts/lib/dispatch-inbox.ts";
import * as transport from "../../../skills/owner-proxy/scripts/lib/dispatch-list-transport.ts";
import {
  brokerDispatchListGet,
  cliDispatchListGet,
  DispatchHistoricalCliReadError,
  type DispatchListGet,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-list-transport.ts";
import {
  JudgeReadHttpAnswer,
  JudgeReadHttpFailure,
  UnreadableJudgeFact,
} from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";

const fixtureBearer = "local-reader-fixture";
const owner = "owner@example.test";
const list = "/api/v2/projects?limit=200";
const cut = "2026-11-10T12:00:00.123456Z";
const dated = `${list}&as_of=${encodeURIComponent(cut)}`;
const answer = { items: [{ key: "LAB" }], next: null, total: 1 };
const broker = `#!/bin/sh
[ "$1" = FIXTURE=DISPATCH_TOKEN ] && [ "$2" = --reason ] && [ "$3" = 'Read fixture projects.' ] || exit 91
[ "$4" = --ttl ] && [ "$5" = 10s ] && [ "$6" = --wait ] && [ "$7" = 0s ] || exit 92
[ "$8" = -- ] && [ "$9" = "$FIXTURE_BUN" ] && [ "\${10}" = "$FIXTURE_WORKER" ] || exit 93
[ "$PWD" = "$FIXTURE_CWD" ] && [ -z "$DISPATCH_TOKEN" ] || exit 94
shift 8
DISPATCH_TOKEN="$FIXTURE_BEARER" exec "$@"
`;

interface Fixture {
  person?: string;
  attested?: boolean;
  reply?(request: Request): Response;
}

async function fixture(
  options: Fixture,
  check: (get: DispatchListGet, reads: string[]) => Promise<void>
): Promise<void> {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-broker-list-"));
  const reads: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      reads.push(`${request.method} ${url.pathname}${url.search}`);
      if (request.headers.get("Authorization") !== `Bearer ${fixtureBearer}`)
        return new Response(null, { status: 401 });
      if (url.pathname === "/auth/whoami")
        return Response.json({ kind: "user", login: options.person ?? "OWNER@example.test" });
      return options.reply?.(request) ?? Response.json(answer);
    },
  });
  try {
    const attestation = join(directory, "attested-origin");
    if (options.attested !== false)
      await writeFile(attestation, `${server.url.origin}\n`, { mode: 0o600 });
    await writeFile(join(directory, "agent-secrets"), broker, { mode: 0o700 });
    const get = brokerDispatchListGet({
      origin: server.url.href,
      secret: "FIXTURE",
      expectedOwner: owner,
      grantTtlMs: 10_000,
      timeoutMs: 3_000,
      reason: "Read fixture projects.",
      cwd: directory,
      env: {
        PATH: `${directory}:${process.env.PATH}`,
        OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation,
        DISPATCH_TOKEN: "wrong-ambient-fixture",
        FIXTURE_BEARER: fixtureBearer,
        FIXTURE_BUN: process.execPath,
        FIXTURE_CWD: directory,
        FIXTURE_WORKER: new URL(
          "../../../skills/owner-proxy/scripts/lib/dispatch-list-transport.ts",
          import.meta.url
        ).pathname,
      },
    });
    return await check(get, reads);
  } finally {
    server.stop(true);
    await rm(directory, { recursive: true, force: true });
  }
}

test("the broker reader proves the owner, sends one cutoff, and returns both response headers", async () => {
  await fixture(
    {
      reply: () =>
        Response.json(answer, {
          headers: { "Dispatch-As-Of": cut, "Dispatch-As-Of-Absent": "/items/*/name" },
        }),
    },
    async (get, reads) => {
      const result = await get(dated, cut);
      expect(reads).toEqual(["GET /auth/whoami", `GET ${dated}`]);
      expect(result.body).toEqual(answer);
      expect(result.headers.get("Dispatch-As-Of")).toBe(cut);
      expect(result.headers.get("Dispatch-As-Of-Absent")).toBe("/items/*/name");
    }
  );
});

test("an authenticated different owner cannot reach the source read", async () => {
  await fixture({ person: "other@example.test" }, async (get, reads) => {
    await expect(get(list)).rejects.toBeInstanceOf(UnreadableJudgeFact);
    expect(reads).toEqual(["GET /auth/whoami"]);
  });
});

test("a redirect never receives the owner token at its destination", async () => {
  let redirected = 0;
  const destination = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      redirected++;
      return Response.json(answer);
    },
  });
  try {
    await fixture({ reply: () => Response.redirect(destination.url) }, async (get, reads) => {
      await expect(get(list)).rejects.toThrow("Dispatch broker request failed");
      expect(reads).toEqual(["GET /auth/whoami", `GET ${list}`]);
      expect(redirected).toBe(0);
    });
  } finally {
    destination.stop(true);
  }
});

test.each([
  ["missing", undefined],
  ["different", "2026-11-10T12:00:00.123457Z"],
] as const)("a %s cutoff acknowledgement is unavailable", async (_, observed) => {
  await fixture(
    {
      reply: () =>
        Response.json(answer, { headers: observed ? { "Dispatch-As-Of": observed } : {} }),
    },
    async (get, reads) => {
      await expect(get(list, cut)).rejects.toBeInstanceOf(UnreadableJudgeFact);
      expect(reads).toEqual(["GET /auth/whoami", `GET ${dated}`]);
    }
  );
});

test.each([404, 410, 503] as const)("source HTTP %i retains its typed outcome", async (status) => {
  await fixture({ reply: () => new Response(null, { status }) }, async (get) => {
    const error = await get(list).catch((failure: unknown) => failure);
    expect(error).toBeInstanceOf(status === 503 ? JudgeReadHttpFailure : JudgeReadHttpAnswer);
    expect(error).toMatchObject({ status });
  });
});

test("neither a foreign route nor an unattested HTTP origin can receive the released bearer", async () => {
  await fixture({}, async (get, reads) => {
    await expect(get("//other.example.test/api/v2/projects")).rejects.toThrow(
      "relative Dispatch route"
    );
    expect(reads).toEqual([]);
  });
  await fixture({ attested: false }, async (get, reads) => {
    await expect(get(list)).rejects.toThrow("attested loopback");
    expect(reads).toEqual([]);
  });
});

test("the current CLI reader refuses a cutoff embedded in its path before spawn", async () => {
  let started = false;
  const get = cliDispatchListGet({
    timeoutMs: 1000,
    beforeSpawn: async () => {
      started = true;
      throw new Error("The current-only adapter tried to spawn");
    },
  });
  await expect(get(dated)).rejects.toBeInstanceOf(DispatchHistoricalCliReadError);
  expect(started).toBe(false);
});

const firstList = "/api/v2/answers?ask=ask-1&type=answer&type=review&cursor=opaque0";
const nextList = "/api/v2/answers?type=answer&type=review&ask=ask-1&cursor=opaque%2B1";
const listScope: transport.DispatchProofScope = { ask: "ask-1", types: ["answer", "review"] };

async function collect<T>(pages: AsyncIterable<T>): Promise<T[]> {
  const collected: T[] = [];
  for await (const page of pages) collected.push(page);
  return collected;
}

test("a list walk preserves the headers, follows empty pages and stops at null", async () => {
  const firstHeaders = new Headers({
    "Dispatch-As-Of": cut,
    "Dispatch-As-Of-Absent": "/items/*/author",
  });
  const secondHeaders = new Headers({
    "Dispatch-As-Of": "2026-11-10T07:00:00.123456-05:00",
    "Dispatch-As-Of-Absent": "/items/*/subject",
  });
  const requests: [string, string | undefined][] = [];
  const seen = new Set<string>();
  const pages = await collect(
    transport.walkDispatchList(
      async (path, asOf) => {
        requests.push([path, asOf]);
        if (path === firstList)
          return { body: { items: [], next: nextList }, headers: firstHeaders };
        expect(path).toBe(nextList);
        return { body: { items: ["second page"], next: null }, headers: secondHeaders };
      },
      firstList,
      listScope,
      cut,
      { decode: (row, headers) => [row, headers.get("Dispatch-As-Of-Absent")], seen }
    )
  );
  expect(requests).toEqual([
    [firstList, cut],
    [nextList, cut],
  ]);
  expect(pages).toEqual([
    { items: [], next: nextList, path: firstList, headers: firstHeaders },
    {
      items: [["second page", "/items/*/subject"]],
      next: null,
      path: nextList,
      headers: secondHeaders,
    },
  ]);
  expect(pages[0]?.headers).toBe(firstHeaders);
  expect(pages[1]?.headers).toBe(secondHeaders);
  expect([...seen]).toEqual([firstList, nextList]);
});

test.each([
  ["missing next", { items: [] }],
  ["invalid envelope", { items: {}, next: null }],
  ["empty next", { items: [], next: "" }],
  [
    "absolute next without configured origin",
    { items: [], next: `https://dispatch.example.test${nextList}` },
  ],
  ["network-relative origin", { items: [], next: `//dispatch.example.test${nextList}` }],
  ["wrong route", { items: [], next: nextList.replace("/answers", "/asks") }],
  ["changed repeated filter", { items: [], next: nextList.replace("type=review", "type=decline") }],
  ["removed repeated filter", { items: [], next: nextList.replace("type=review&", "") }],
  ["dropped ask", { items: [], next: nextList.replace("ask=ask-1&", "") }],
  ["changed ask", { items: [], next: nextList.replace("ask=ask-1", "ask=ask-2") }],
  ["added filter value", { items: [], next: `${nextList}&ask=ask-2` }],
  ["ambiguous cursor", { items: [], next: `${nextList}&cursor=opaque2` }],
  ["offset next", { items: [], next: `${nextList}&offset=2` }],
  ["path loop", { items: [], next: firstList }],
] as const)("a list walk refuses %s before following the response", async (_, body) => {
  const requests: string[] = [];
  const seen = new Set<string>();
  const read = collect(
    transport.walkDispatchList(
      async (path) => {
        requests.push(path);
        return { body, headers: new Headers() };
      },
      firstList,
      listScope,
      undefined,
      { decode: (row) => row, seen }
    )
  );
  const error = await read.catch((failure: unknown) => failure);
  expect(error).toBeInstanceOf(transport.DispatchListReadError);
  expect(error).toMatchObject({ path: firstList, scope: listScope, asOf: undefined });
  expect(requests).toEqual([firstList]);
  expect([...seen]).toEqual([]);
});

test.each(["offset", "seen"] as const)(
  "a list walk refuses a %s first path before GET",
  async (kind) => {
    const path = kind === "offset" ? `${firstList}&offset=0` : firstList;
    const seen = new Set(kind === "seen" ? [path] : []);
    let requested = false;
    const read = collect(
      transport.walkDispatchList(
        async () => {
          requested = true;
          return { body: { items: [], next: null }, headers: new Headers() };
        },
        path,
        listScope,
        undefined,
        { decode: (row) => row, seen }
      )
    );
    const error = await read.catch((failure: unknown) => failure);
    expect(error).toBeInstanceOf(transport.DispatchListReadError);
    expect(error).toMatchObject({ path, scope: listScope });
    expect(requested).toBe(false);
  }
);

test("a list walk refuses a continuation seen by an earlier invocation", async () => {
  const seen = new Set([nextList]);
  const read = collect(
    transport.walkDispatchList(
      async (path) => {
        expect(path).toBe(firstList);
        return { body: { items: [], next: nextList }, headers: new Headers() };
      },
      firstList,
      listScope,
      undefined,
      { decode: (row) => row, seen }
    )
  );
  await expect(read).rejects.toBeInstanceOf(transport.DispatchListReadError);
  expect([...seen]).toEqual([nextList]);
});

test.each([
  ["missing", undefined],
  ["wrong", "2026-11-10T12:00:00.123457Z"],
] as const)("a list walk rejects a %s cutoff on a later page", async (_, observed) => {
  const seen = new Set<string>();
  const read = collect(
    transport.walkDispatchList(
      async (path, asOf) => {
        expect(asOf).toBe(cut);
        if (path === firstList)
          return {
            body: { items: [], next: nextList },
            headers: new Headers({ "Dispatch-As-Of": cut }),
          };
        expect(path).toBe(nextList);
        return {
          body: { items: ["unattested"], next: null },
          headers: new Headers(observed === undefined ? {} : { "Dispatch-As-Of": observed }),
        };
      },
      firstList,
      listScope,
      cut,
      {
        decode: () => {
          throw new Error("The walk decoded an unattested row");
        },
        seen,
      }
    )
  );
  const error = await read.catch((failure: unknown) => failure);
  expect(error).toBeInstanceOf(transport.DispatchListReadError);
  expect(error).toMatchObject({ path: nextList, scope: listScope, asOf: cut });
  expect(error).toHaveProperty(
    "cause.message",
    "Dispatch did not attest the requested historical cutoff"
  );
  expect([...seen]).toEqual([firstList]);
});

const inboxPath = "/api/v2/me/inbox?state=dismissed";
const origin = "https://dispatch.example.test";
const threadId = "01930000-0000-7000-8000-000000000005";
const node = `/issues/TEST-1/comments/${threadId}`;
const thread = {
  thread_id: threadId,
  kind: "comment",
  ref: node,
  subject: "A reply from the proxy",
  dismissed_at: cut,
  reply: {
    id: "01930000-0000-7000-8000-000000000006",
    kind: "reply",
    author: { id: "ada@example.test", kind: "user" },
    first_line: "A reply",
    created_at: "2026-11-10T12:00:00Z",
  },
  unread: false,
  unread_count: 0,
  resolved_priority: null,
  priority_from: null,
};
const dismissed = {
  kind: "thread" as const,
  type: "thread" as const,
  at: cut,
  labels: [],
  thread,
};
const inboxPage = (items: readonly unknown[], next: string | null = null) => ({
  items,
  next,
  total: null,
});

test.each([
  "cursor=older%2b1",
  "before=2026-11-10T12%3a00%3a00.123456Z%2c01930000-0000-7000-8000-000000000005",
])(
  "the dismissed inbox preserves the query of a same-origin next link with %s",
  async (position) => {
    const next = `/api/v2/me/inbox?state=dismissed&${position}`;
    const requests: string[] = [];
    const headers = new Headers({ "Dispatch-As-Of": cut });
    const result = await inbox.readDismissedInboxThreads(
      async (path, asOf) => {
        requests.push(path);
        expect(asOf).toBe(cut);
        if (path === inboxPath) return { body: inboxPage([], `${origin}${next}`), headers };
        expect(path).toBe(next);
        return { body: inboxPage([dismissed]), headers };
      },
      { asOf: cut, origin }
    );
    expect(requests).toEqual([inboxPath, next]);
    expect(result.total).toBeNull();
    expect(result.items).toEqual([
      { thread_id: threadId, type: "comment", node, dismissed_at: cut },
    ]);
    expect(result.pages.map(({ path }) => path)).toEqual(requests);
    expect(result.pages[1]?.headers).toBe(headers);
  }
);

test("the dismissed inbox gives a custom decoder the original row and actual headers", async () => {
  const headers = new Headers({ "Dispatch-As-Of-Absent": "/items/*/thread/read_through" });
  const result = await inbox.readDismissedInboxThreads(
    async (path) => {
      expect(path).toBe(inboxPath);
      return { body: inboxPage([dismissed]), headers };
    },
    {},
    {
      decode: (row, responseHeaders) => {
        expect(row).toBe(dismissed);
        expect(responseHeaders).toBe(headers);
        return [row.thread.subject, responseHeaders.get("Dispatch-As-Of-Absent")];
      },
    }
  );
  expect(result.items).toEqual([["A reply from the proxy", "/items/*/thread/read_through"]]);
});

test.each([
  ["origin without caller configuration", `${origin}${inboxPath}&cursor=1`, undefined],
  ["foreign origin", `https://other.example.test${inboxPath}&cursor=1`, origin],
  ["wrong route", `${origin}/api/v2/me/threads?state=dismissed&cursor=1`, origin],
  ["wrong state", `${origin}/api/v2/me/inbox?state=unread&cursor=1`, origin],
  ["added scope", `${origin}${inboxPath}&cursor=1&issue=TEST-1`, origin],
  ["duplicate state", `${origin}${inboxPath}&state=unread&cursor=1`, origin],
  [
    "same origin with credentials",
    `https://user@dispatch.example.test${inboxPath}&cursor=1`,
    origin,
  ],
] as const)(
  "the dismissed inbox refuses %s before making another GET",
  async (_, next, configuredOrigin) => {
    const requests: string[] = [];
    const read = inbox.readDismissedInboxThreads(
      async (path) => {
        requests.push(path);
        return { body: inboxPage([], next), headers: new Headers() };
      },
      configuredOrigin === undefined ? {} : { origin: configuredOrigin }
    );
    await expect(read).rejects.toBeInstanceOf(transport.DispatchListReadError);
    expect(requests).toEqual([inboxPath]);
  }
);

test.each([
  ["missing total", { items: [], next: null }],
  ["non-null total", { ...inboxPage([]), total: 0 }],
  ["offset envelope", { ...inboxPage([]), offset: 0 }],
  ["wrong kind", inboxPage([{ ...dismissed, kind: "ask" }])],
  ["wrong type", inboxPage([{ ...dismissed, type: "approval" }])],
  ["invalid labels", inboxPage([{ ...dismissed, labels: [17] }])],
  ["missing thread", inboxPage([{ ...dismissed, thread: undefined }])],
  ["missing thread ID", inboxPage([{ ...dismissed, thread: { ...thread, thread_id: undefined } }])],
  ["malformed thread type", inboxPage([{ ...dismissed, thread: { ...thread, kind: 42 } }])],
  ["malformed node ref", inboxPage([{ ...dismissed, thread: { ...thread, ref: "" } }])],
  [
    "malformed dismissal time",
    inboxPage([{ ...dismissed, thread: { ...thread, dismissed_at: "yesterday" } }]),
  ],
  ["mismatched dismissal clocks", inboxPage([{ ...dismissed, at: "2026-11-10T12:00:00Z" }])],
] as const)("the dismissed inbox refuses %s", async (_, body) => {
  const read = inbox.readDismissedInboxThreads(async () => ({ body, headers: new Headers() }), {});
  const error = await read.catch((failure: unknown) => failure);
  expect(error).toBeInstanceOf(transport.DispatchListReadError);
  expect(error).toMatchObject({ path: inboxPath, scope: {} });
});
