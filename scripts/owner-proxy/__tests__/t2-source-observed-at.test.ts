import { expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../../../packages/envoy-client/src/dispatch-cli.ts";
import { createDispatchKindSources } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import { readAsDispatchOwner } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type {
  SourceResult,
  SourceScope,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  newEntry,
  parseEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readMarkedEntries } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const arrived = "2026-12-29T09:00:00Z";
const sourceTime = "2026-12-29T09:01:02.123456Z";
const fullSourceTime = "2026-12-29T09:02:59.654321Z";
const replyTime = "2026-12-29T09:00:30.000042Z";
const workerStart = "2026-12-29T09:02:00.000Z";
const workerFinish = "2026-12-29T09:03:00.000Z";
const whoami = { kind: "user", login: "owner@example.org" };
const config = {
  owner: { email: whoami.login },
  credentials: { dispatch: { read: "READER" }, grant_ttl: 60_000 },
} as SourceScope["config"];
const ask = {
  id: "dd644a53-7d4d-44ed-bf53-6dee0a80bcd0",
  kind: "question",
  project: "TEST",
  issue_key: "TEST-1",
  created_at: arrived,
  edited_at: null,
  revision: 1,
  state: "open",
  waiting_on: "human",
  last_reply: { author: { kind: "user", id: whoami.login }, created_at: replyTime },
};
const inbox = "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200&project=TEST";
const inboxPage = { items: [ask], total: 1, limit: 200, offset: 0 };
const historicalAsk = `/api/v2/asks/${ask.id}?as_of=${encodeURIComponent(sourceTime)}`;
const empty: SourceResult = { ok: true, count: 0, items: [], emptyConfirmed: true };

const directory = temporaryDirectory("t2-source-observed-at");
const dispatchCli = new URL("../../../packages/envoy-client/bin/dispatch.ts", import.meta.url)
  .pathname;
const fixtureToken = "fixture-owner-bearer";

async function withDispatchBroker(origin: string, command: string, run: () => Promise<void>) {
  const bin = mkdtempSync(join(directory, "bin-"));
  writeFileSync(
    join(bin, "agent-secrets"),
    `#!/bin/sh
[ "$1" = READER=DISPATCH_TOKEN ] || exit 91
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$1" = -- ] && [ "$2" = dispatch ] || exit 92
shift 2
${command}
`,
    { mode: 0o700 }
  );
  const restore = captureEnvironment([
    "PATH",
    "DISPATCH_URL",
    "DISPATCH_API_RESPONSE_TIME",
    "FIXTURE_OWNER_READ_BUN",
    "FIXTURE_OWNER_READ_CLI",
  ]);
  try {
    process.env.PATH = `${bin}:${process.env.PATH}`;
    process.env.DISPATCH_URL = origin;
    delete process.env.DISPATCH_API_RESPONSE_TIME;
    process.env.FIXTURE_OWNER_READ_BUN = process.execPath;
    process.env.FIXTURE_OWNER_READ_CLI = dispatchCli;
    await run();
  } finally {
    restore();
  }
}

async function withDispatchResponse(
  respond: (path: string) => Response,
  run: (requests: readonly string[]) => Promise<void>,
  identity: Readonly<Record<string, string>> = whoami
) {
  const requests: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const { pathname, search } = new URL(request.url);
      const path = `${pathname}${search}`;
      requests.push(`${request.method} ${path}`);
      if (request.headers.get("Authorization") !== `Bearer ${fixtureToken}`)
        return new Response(null, { status: 401 });
      return path === "/auth/whoami" ? Response.json(identity) : respond(path);
    },
  });
  try {
    await withDispatchBroker(
      server.url.origin,
      `[ "$1" = api ] && [ "$2" = --expect-owner ] && [ "$3" = '${whoami.login}' ] || exit 93
DISPATCH_TOKEN=${fixtureToken} exec "$FIXTURE_OWNER_READ_BUN" "$FIXTURE_OWNER_READ_CLI" "$@"`,
      () => run(requests)
    );
  } finally {
    await server.stop(true);
  }
}

async function wake(options: Pick<WakeRuntime, "sources" | "githubDelivery">) {
  let clock = new Date(workerStart);
  const advance = () => {
    clock = new Date(workerFinish);
  };
  const records: WakeEntry[] = [{ kind: "proxy", type: "start", id: "start", at: arrived }];
  const result = await runWake({
    ...options,
    sources: options.sources.map((source) => ({
      ...source,
      waiting: async (...args) => {
        const result = await source.waiting(...args);
        advance();
        return result;
      },
      namedRead:
        source.namedRead &&
        ((delivery) => {
          const named = source.namedRead?.(delivery);
          return (
            named && {
              ...named,
              read: async (...args) => {
                const result = await named.read(...args);
                advance();
                return result;
              },
            }
          );
        }),
    })),
    now: new Date(workerStart),
    clock: () => clock,
    records,
    append: async (fields) => {
      const stamped = { ...fields, at: clock.toISOString(), actor: "fixture", session: "fixture" };
      if (fields.type !== "found") {
        const entry = { ...stamped, id: String(records.length) };
        records.push(entry);
        return entry;
      }
      const entry = newEntry(stamped);
      const markdown = `## ${entry.kind}\n\n${renderEntry(entry)}\n`;
      const decoded = readMarkedEntries(markdown, entry.kind, parseEntry);
      expect(decoded.bad).toEqual([]);
      expect(decoded.entries).toHaveLength(1);
      const [saved] = decoded.entries;
      if (!saved) throw new Error("Ledger did not reload the entry");
      records.push(saved);
      return saved;
    },
    report: async () => ({ ownerDelivered: true, pending: [], errors: [] }),
    alwaysAsk: [],
  });
  return { result, records };
}

test("the scoped Dispatch Inbox read preserves its precise timestamp through the found row and WorkItem", async () => {
  let responseTime = sourceTime;
  let fullRead: SourceResult | undefined;
  await withDispatchResponse(
    (path) => {
      if (path !== inbox) throw new Error(`Unexpected Dispatch read ${path}`);
      return Response.json(inboxPage, {
        headers: { "Dispatch-As-Of": responseTime },
      });
    },
    async (requests) => {
      const [, source] = createDispatchKindSources(readAsDispatchOwner);
      const scope = { config, projects: ["TEST"] };
      const { result, records } = await wake({
        sources: [
          {
            kind: source.kind,
            mode: () => "shadow",
            waiting: () => source.readWaiting(scope),
            full: async () => {
              responseTime = fullSourceTime;
              fullRead = await source.readFull(scope);
              return fullRead;
            },
          },
        ],
      });
      expect(requests).toEqual([
        "GET /auth/whoami",
        `GET ${inbox}`,
        "GET /auth/whoami",
        `GET ${inbox}`,
      ]);
      expect(result.sources.questions?.at).toBe(workerFinish);
      expect(result.work).toHaveLength(1);
      expect(result.work[0]).toMatchObject({
        source_observed_at: sourceTime,
        last_reply_at: replyTime,
      });
      expect(fullRead).toMatchObject({
        ok: true,
        items: [{ source_observed_at: fullSourceTime, last_reply_at: replyTime }],
      });
      expect(records.find(({ type }) => type === "found")).toMatchObject({
        at: workerFinish,
        found_at: workerFinish,
        arrived,
        source_observed_at: sourceTime,
        last_reply_at: replyTime,
      });
    }
  );
});

test.each([
  ["a different user", { kind: "user", login: "other@example.org" }, "other@example.org"],
  ["a session identity", { kind: "session", id: "fixture-session" }, "no person login"],
] as const)(
  "the Inbox reader refuses %s before reading the waiting asks",
  async (_, identity, login) => {
    await withDispatchResponse(
      () => Response.json(inboxPage),
      async (requests) => {
        const [, source] = createDispatchKindSources(readAsDispatchOwner);
        const scope = { config, projects: ["TEST"] };
        const result = await source.readWaiting(scope);
        const refusal = {
          ok: false as const,
          error: expect.stringContaining(
            `Dispatch owner identity mismatch: expected ${whoami.login}, got ${login}`
          ),
        };
        expect(requests).toEqual(["GET /auth/whoami"]);
        expect(result).toEqual(refusal);
      },
      identity
    );
  }
);

test("scoped Dispatch event detail uses the response time instead of the event time", async () => {
  const route = "/api/v2/events/42?assignee=me&kind=ask&project=TEST";
  await withDispatchResponse(
    (path) => {
      if (path !== route) throw new Error(`Unexpected Dispatch read ${path}`);
      return Response.json(
        {
          id: 42,
          type: "ask.opened",
          project: "TEST",
          created_at: arrived,
          payload: ask,
        },
        { headers: { Date: "Tue, 29 Dec 2026 09:01:02 GMT" } }
      );
    },
    async () => {
      const [, source] = createDispatchKindSources(readAsDispatchOwner);
      const event = await source.fromEvents?.(
        { id: 42, project: "TEST", type: "ask.opened", kind: "question" },
        { config, projects: ["TEST"] }
      );
      expect(event).toMatchObject({
        at: arrived,
        item: { source_observed_at: "2026-12-29T09:01:02.000Z" },
      });
    }
  );
});

test.each([
  ["accepts the exact response cut", sourceTime, ask, [sourceTime]],
  ["refuses a response cut one microsecond away", "2026-12-29T09:01:02.123457Z", undefined, []],
] as const)("the scoped Dispatch read %s", async (_, cut, body, timestamps) => {
  await withDispatchResponse(
    (path) => {
      if (path !== historicalAsk) throw new Error(`Unexpected Dispatch read ${path}`);
      return Response.json(ask, { headers: { "Dispatch-As-Of": cut } });
    },
    async () => {
      const observed: string[] = [];
      expect(
        await readAsDispatchOwner(config, historicalAsk, sourceTime, (at) => observed.push(at))
      ).toEqual(body);
      expect(observed).toEqual([...timestamps]);
    }
  );
});

test("the scoped Dispatch read uses its confirmed cut when the CLI omits the response time", async () => {
  await withDispatchBroker(
    "http://127.0.0.1:1",
    `[ "$#" -eq 5 ] && [ "$1" = api ] && [ "$5" = '${historicalAsk}' ] || exit 93
[ "$DISPATCH_API_RESPONSE_TIME" = 1 ] || exit 94
printf '%s\\n' '${JSON.stringify(ask)}'
printf '%s\\n' 'Left out at ${sourceTime}: nothing' >&2`,
    async () => {
      const observed: string[] = [];
      expect(
        await readAsDispatchOwner(config, historicalAsk, sourceTime, (at) => observed.push(at))
      ).toEqual(ask);
      expect(observed).toEqual([sourceTime]);
    }
  );
});

test("the scoped Dispatch read rejects malformed JSON even when there is no confirmed cut", async () => {
  await withDispatchBroker(
    "http://127.0.0.1:1",
    `[ "$#" -eq 5 ] && [ "$1" = api ] && [ "$5" = '${historicalAsk}' ] || exit 93
printf '%s\\n' '{"id":'`,
    async () => {
      const observed: string[] = [];
      await expect(
        readAsDispatchOwner(config, historicalAsk, sourceTime, (at) => observed.push(at))
      ).rejects.toThrow("Dispatch owner read did not return JSON");
      expect(observed).toEqual([]);
    }
  );
});

test.each([
  ["observed source", "2026-12-29T09:01:02.000Z"],
  ["legacy source", undefined],
] as const)(
  "the scoped GitHub delivery preserves observation metadata for a %s",
  async (_, expected) => {
    const delivery = {
      repository: "example/queue",
      number: 7,
      at: arrived,
      action: "review_requested",
    };
    const { result, records } = await wake({
      githubDelivery: delivery,
      sources: [
        {
          kind: "code_owner_reviews",
          mode: () => "shadow",
          waiting: async () => empty,
          full: async () => empty,
          namedRead(event) {
            expect(event).toEqual(delivery);
            const item = {
              item: "https://github.com/example/queue/pull/7",
              project: "TEST",
              revision: "12345",
              arrived,
              ...(expected && { source_observed_at: expected }),
            };
            return { item: item.item, read: async () => ({ item }) };
          },
        },
      ],
    });
    expect(result.work).toHaveLength(1);
    const found = records.find(({ type }) => type === "found");
    expect(found).toMatchObject({ at: workerFinish, found_at: workerFinish, arrived });
    for (const row of [result.work[0], found]) {
      expect(row?.source_observed_at).toBe(expected);
      expect(Object.hasOwn(row ?? {}, "source_observed_at")).toBe(expected !== undefined);
    }
  }
);

test.each([
  [
    "prefers Dispatch-As-Of",
    { "Dispatch-As-Of": sourceTime, Date: "Tue, 29 Dec 2026 09:01:02 GMT" },
    sourceTime,
    true,
  ],
  [
    "uses response Date",
    { Date: "Tue, 29 Dec 2026 09:01:02 GMT" },
    "2026-12-29T09:01:02.000Z",
    true,
  ],
  ["keeps absent metadata absent", {}, undefined, true],
  [
    "keeps default CLI output unchanged",
    { Date: "Tue, 29 Dec 2026 09:01:02 GMT" },
    undefined,
    false,
  ],
] as const)("the Dispatch API source receipt %s", async (_, headers, timestamp, optIn) => {
  let stdout = "";
  let stderr = "";
  const requested: string[] = [];
  const code = await runDispatchCli(
    ["api", "--expect-owner", whoami.login, "--path", inbox],
    {
      DISPATCH_URL: "https://dispatch.invalid",
      DISPATCH_TOKEN: "fixture-token",
      ...(optIn && { DISPATCH_API_RESPONSE_TIME: "1" }),
    },
    {
      cwd: process.cwd(),
      readText: (path) => {
        throw new Error(`Unexpected file read ${path}`);
      },
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      nearestAncestorNamed: () => undefined,
      fetchImpl: (async (input, init) => {
        const target = new URL(new Request(input, init).url);
        const path = `${target.pathname}${target.search}`;
        requested.push(path);
        if (path === "/auth/whoami") {
          return Response.json(whoami, { headers: { Date: "Tue, 29 Dec 2026 09:00:00 GMT" } });
        }
        if (path === inbox) return Response.json(inboxPage, { headers });
        throw new Error(`Unexpected request ${path}`);
      }) as typeof fetch,
    }
  );
  expect(code, stdout + stderr).toBe(0);
  expect(requested).toEqual(["/auth/whoami", inbox]);
  expect(JSON.parse(stdout)).toEqual(inboxPage);
  expect(stderr.split("\n").filter((line) => line.startsWith("Dispatch response time: "))).toEqual(
    timestamp ? [`Dispatch response time: ${timestamp}`] : []
  );
});
