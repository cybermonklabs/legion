import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
