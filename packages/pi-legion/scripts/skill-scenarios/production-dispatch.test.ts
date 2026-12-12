import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import pkg from "../../package.json";
import {
  checkoutAbove,
  type DispatchCredentials,
  type Fetch,
  inWindow,
  mapLimit,
  ProductionDispatch,
  parseInstant,
  parseWindow,
  resolveDispatch,
} from "./production-dispatch";
import { fileRowLimit } from "./test-limit";

// Each row reads and writes its files in this process, against a fake Dispatch, which a loaded
// machine stretches: each test and hook gets the limit test-limit.ts computes from the bounds of
// what they wait for.
setDefaultTimeout(fileRowLimit());

const scratch = temporaryDirectory("production-dispatch");

function dir(name: string): string {
  const made = path.join(scratch, name);
  mkdirSync(made, { recursive: true });
  return made;
}

interface Sent {
  readonly url: URL;
  readonly init: RequestInit;
}

/** A fake Dispatch: `answer` gives the response for each request, and every request is kept. */
function fakeFetch(answer: (url: URL) => Response): { fetch: Fetch; sent: Sent[] } {
  const sent: Sent[] = [];
  return {
    sent,
    fetch: async (input, init) => {
      const url = new URL(input);
      sent.push({ url, init });
      return answer(url);
    },
  };
}

function json(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), {
    status,
    headers: { "content-type": "application/json" },
  });
}

/** The Dispatch token every test hands the client: random, as a real one is, since the client
 * holds it (`@legion/contracts/held-secrets`). */
const DISPATCH_TOKEN = fixtureSecret("dsp");
const credentials: DispatchCredentials = {
  url: "http://dispatch.test",
  credential: bearerCredential(DISPATCH_TOKEN),
};
/** The credentials as these tests compare them: the bearer the credential presents. */
const presented = (found: DispatchCredentials) => ({
  url: found.url,
  token: found.credential.secret(),
});
const presentedCredentials = { url: "http://dispatch.test", token: DISPATCH_TOKEN };
const noSleep = async () => {};

test("DISPATCH_URL with DISPATCH_TOKEN gives the server and the token", async () => {
  const home = dir("home-variables");
  expect(
    presented(
      await resolveDispatch(
        { HOME: home, DISPATCH_URL: "http://dispatch.test/", DISPATCH_TOKEN },
        home
      )
    )
  ).toEqual(presentedCredentials);
});

test("the envoy.json ENVOY_CONFIG_FILE names gives the server and the token", async () => {
  const home = dir("home-file");
  const file = path.join(home, "envoy.json");
  writeFileSync(
    file,
    JSON.stringify({ dispatch: { serverUrl: "http://dispatch.test", token: DISPATCH_TOKEN } })
  );
  expect(presented(await resolveDispatch({ HOME: home, ENVOY_CONFIG_FILE: file }, home))).toEqual(
    presentedCredentials
  );
});

test("no Dispatch configuration stops the run and names what is missing", async () => {
  const home = dir("home-empty");
  const file = path.join(home, ".config", "legion", "envoy.json");
  await expect(resolveDispatch({ HOME: home }, home)).rejects.toThrow(
    `Dispatch is not configured: no envoy.json at ${file}: Dispatch is off`
  );
  await expect(
    resolveDispatch({ HOME: home, DISPATCH_URL: "http://dispatch.test" }, home)
  ).rejects.toThrow(
    "DISPATCH_URL is set and no token is: set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE"
  );
});

/** The headers a request sent, by lower-case name, as `Headers` keeps them. */
const sentHeaders = (sent: Sent | undefined) => Object.fromEntries(new Headers(sent?.init.headers));

test("a read is one GET with the bearer and the rig's own name, and follows no redirect", async () => {
  const { fetch, sent } = fakeFetch(() => json([{ id: "c1" }]));
  const dispatch = new ProductionDispatch(credentials, fetch, noSleep);
  expect(await dispatch.comments("ACME-1")).toEqual([{ id: "c1" }] as never);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.url.toString()).toBe("http://dispatch.test/api/v1/issues/ACME-1/comments");
  expect(sent[0]?.init.method).toBe("GET");
  expect(sent[0]?.init.body).toBeUndefined();
  expect(sent[0]?.init.redirect).toBe("manual");
  expect(sentHeaders(sent[0])).toEqual({
    accept: "application/json",
    authorization: `Bearer ${DISPATCH_TOKEN}`,
    "user-agent": `legion-skill-scenarios/${pkg.version}`,
  });
});

test("a credential's own User-Agent does not replace the rig's name", async () => {
  const bearer = bearerCredential(DISPATCH_TOKEN);
  const naming: DispatchCredentials = {
    url: "http://dispatch.test",
    credential: {
      ...bearer,
      headers: async (...args: Parameters<typeof bearer.headers>) => ({
        ...(await bearer.headers(...args)),
        "User-Agent": "Bun/1.3.4",
      }),
    },
  };
  const { fetch, sent } = fakeFetch(() => json([]));
  await new ProductionDispatch(naming, fetch, noSleep).comments("ACME-1");
  expect(sentHeaders(sent[0])["user-agent"]).toBe(`legion-skill-scenarios/${pkg.version}`);
});

test("the issue list is one GET with no query, and a paged answer is refused", async () => {
  const { fetch, sent } = fakeFetch(() => json([{ key: "ACME-1" }]));
  const dispatch = new ProductionDispatch(credentials, fetch, noSleep);
  expect((await dispatch.issues()).map((issue) => issue.key)).toEqual(["ACME-1"]);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.url.pathname).toBe("/api/v1/issues");
  expect(sent[0]?.url.search).toBe("");

  const paged = new ProductionDispatch(
    credentials,
    fakeFetch(() => json({ issues: [], total: 0, limit: 50, offset: 0 })).fetch,
    noSleep
  );
  await expect(paged.issues()).rejects.toThrow(
    "GET /api/v1/issues answered something other than a JSON array of issues"
  );
});

test("a 429 or a 5xx is read again, and another status fails naming the read", async () => {
  const statuses = [503, 429, 200];
  const { fetch, sent } = fakeFetch(() => {
    const status = statuses.shift() ?? 200;
    return status === 200 ? json({ markdown: "x", version: 1 }) : new Response("busy", { status });
  });
  const waits: number[] = [];
  const dispatch = new ProductionDispatch(credentials, fetch, async (ms) => {
    waits.push(ms);
  });
  expect((await dispatch.artifactText("art-1")).markdown).toBe("x");
  expect(sent).toHaveLength(3);
  expect(waits).toHaveLength(2);

  const missing = new ProductionDispatch(
    credentials,
    fakeFetch(() => json({ error: "issue not found", code: "NOT_FOUND" }, 404)).fetch,
    noSleep
  );
  await expect(missing.issue("ACME-9")).rejects.toThrow(
    "GET /api/v1/issues/ACME-9 answered 404 NOT_FOUND: issue not found"
  );
});

test("a redirect is refused once without sending a request to its destination", async () => {
  const requests: string[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const { pathname } = new URL(request.url);
      requests.push(pathname);
      if (pathname === "/redirected") return json([]);
      return Response.redirect(new URL("/redirected", request.url).toString(), 302);
    },
  });
  const waits: number[] = [];
  try {
    const dispatch = new ProductionDispatch(
      { ...credentials, url: server.url.origin },
      fetch,
      async (ms) => {
        waits.push(ms);
      }
    );
    const refusal = await dispatch.issues().catch((error: unknown) => error);
    expect(requests).toEqual(["/api/v1/issues"]);
    expect(waits).toEqual([]);
    expect(refusal).toEqual(
      new Error("GET /api/v1/issues answered 302; redirects are not followed")
    );
  } finally {
    server.stop(true);
  }
});

test("a redirect body is cancelled without reading or retrying it", async () => {
  let cancelled = false;
  let read = false;
  const body = new ReadableStream(
    {
      pull(controller) {
        read = true;
        controller.close();
      },
      cancel() {
        cancelled = true;
      },
    },
    { highWaterMark: 0 }
  );
  const { fetch, sent } = fakeFetch(() => new Response(body, { status: 307 }));
  const dispatch = new ProductionDispatch(credentials, fetch, noSleep);
  await expect(dispatch.issues()).rejects.toThrow(
    "GET /api/v1/issues answered 307; redirects are not followed"
  );
  expect(cancelled).toBe(true);
  expect(read).toBe(false);
  expect(sent).toHaveLength(1);
});

// An outage (`@legion/contracts/http-status`: a 5xx, a 408 or a 429) is no answer about the read:
// Dispatch, or a hop in front of it, may answer the same read the next time.
test.each([408, 429, 500, 501, 503])("a read answered %i is read again", async (status) => {
  let reads = 0;
  const { fetch, sent } = fakeFetch(() =>
    ++reads === 1 ? new Response("busy", { status }) : json({ markdown: "x", version: 1 })
  );
  const waits: number[] = [];
  const dispatch = new ProductionDispatch(credentials, fetch, async (ms) => {
    waits.push(ms);
  });
  expect((await dispatch.artifactText("art-1")).markdown).toBe("x");
  expect(sent).toHaveLength(2);
  expect(waits).toEqual([1000]);
});

/** A 200 whose body fails while it arrives: the connection closes after the headers. */
function brokenBody(): Response {
  return new Response(
    new ReadableStream({
      start(controller) {
        controller.error(new Error("socket closed after headers"));
      },
    }),
    { status: 200, headers: { "content-type": "application/json" } }
  );
}

test("a body that fails after its headers is read again, as a failed connection is", async () => {
  let reads = 0;
  const { fetch, sent } = fakeFetch(() => (++reads === 1 ? brokenBody() : json([{ id: "c1" }])));
  const waits: number[] = [];
  const dispatch = new ProductionDispatch(credentials, fetch, async (ms) => {
    waits.push(ms);
  });
  expect(await dispatch.comments("ACME-1")).toEqual([{ id: "c1" }] as never);
  expect(sent).toHaveLength(2);
  expect(waits).toHaveLength(1);

  const always = new ProductionDispatch(credentials, fakeFetch(brokenBody).fetch, noSleep);
  await expect(always.comments("ACME-1")).rejects.toThrow(
    "GET /api/v1/issues/ACME-1/comments failed: socket closed after headers on each of"
  );
});

test("a path below a git or jj checkout names the checkout; a path outside names none", () => {
  const git = dir("git-checkout");
  mkdirSync(path.join(git, ".git"));
  const jj = dir("jj-checkout");
  mkdirSync(path.join(jj, ".jj"));
  const worktree = dir("git-worktree");
  writeFileSync(path.join(worktree, ".git"), "gitdir: /elsewhere\n");
  expect(checkoutAbove(path.join(git, "a", "b"))).toBe(git);
  expect(checkoutAbove(jj)).toBe(jj);
  expect(checkoutAbove(path.join(worktree, "out"))).toBe(worktree);
  expect(checkoutAbove(path.join(dir("plain"), "out"))).toBeUndefined();
});

test("a window holds created_at from --since up to, and not at, --until, to the microsecond", () => {
  const window = parseWindow("2026-10-16T00:00:00Z", "2026-10-23T00:59:52Z");
  if (typeof window === "string") throw new Error(window);
  expect(inWindow(window, "2026-10-16T00:00:00Z")).toBe(true);
  expect(inWindow(window, "2026-10-15T23:59:59.999999Z")).toBe(false);
  expect(inWindow(window, "2026-10-23T00:59:51.999999Z")).toBe(true);
  expect(inWindow(window, "2026-10-23T00:59:52Z")).toBe(false);
  expect(inWindow(window, "2026-10-23T00:59:52.000001Z")).toBe(false);
  expect(inWindow(window, "2026-10-23T02:59:51+02:00")).toBe(true);
  expect(parseInstant("2026-10-16T17:53:32.037069Z")).toBeLessThan(
    parseInstant("2026-10-16T17:53:32.03707Z") ?? 0n
  );
  expect(parseWindow("2026-10-23", "2026-10-24T00:00:00Z")).toBe(
    "--since 2026-10-23 is not an RFC 3339 time, for example 2026-10-16T00:00:00Z"
  );
  expect(parseWindow("2026-10-24T00:00:00Z", "2026-10-23T00:00:00Z")).toBe(
    "--since 2026-10-24T00:00:00Z is not before --until 2026-10-23T00:00:00Z"
  );
});

test("mapLimit keeps the order and runs at most the limit at once", async () => {
  // The first three calls wait on gates that the test opens. The other calls do not wait.
  const gates = [1, 2, 3].map(() => Promise.withResolvers<void>());
  const started: number[] = [];
  let running = 0;
  let most = 0;
  const pending = mapLimit([1, 2, 3, 4, 5, 6, 7], 3, async (item) => {
    started.push(item);
    running++;
    most = Math.max(most, running);
    await gates[item - 1]?.promise;
    running--;
    return item * 10;
  });
  expect(started).toEqual([1, 2, 3]);
  for (const gate of [...gates].reverse()) gate.resolve();
  expect(await pending).toEqual([10, 20, 30, 40, 50, 60, 70]);
  expect(started.toSorted((a, b) => a - b)).toEqual([1, 2, 3, 4, 5, 6, 7]);
  expect(most).toBe(3);
});

test("a read hands the credential its share of the deadline its request runs on", async () => {
  // A broker credential waiting on a pod's missing registration stops at the deadline it is
  // given, naming the session; one given none waits until the registration lands. It is given
  // the request's deadline less the request's reserve (`credentialDeadline`), so one that hands
  // over its live token when its wait ends leaves the request that reserve.
  const given: (AbortSignal | undefined)[] = [];
  const bearer = bearerCredential(DISPATCH_TOKEN);
  const credential = {
    ...bearer,
    headers: (method: string, url: string, session?: string, signal?: AbortSignal) => {
      given.push(signal);
      return bearer.headers(method, url, session, signal);
    },
  };
  const { fetch, sent } = fakeFetch(() => json([{ id: "c1" }]));
  const dispatch = new ProductionDispatch({ ...credentials, credential }, fetch, noSleep);
  await dispatch.comments("ACME-1");
  expect(given[0], "the read handed its credential no deadline").toBeInstanceOf(AbortSignal);
  expect(sent[0]?.init.signal, "the request ran on no deadline").toBeInstanceOf(AbortSignal);
  expect(sent[0]?.init.signal).not.toBe(given[0]);
});
