import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  checkoutAbove,
  type DispatchCredentials,
  type Fetch,
  ProductionDispatch,
} from "./production-dispatch";
import { fileRowLimit } from "./test-limit";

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

const DISPATCH_TOKEN = fixtureSecret("dsp");
const credentials: DispatchCredentials = {
  url: "http://dispatch.test",
  credential: bearerCredential(DISPATCH_TOKEN),
};
const noSleep = async () => {};

test("a read is one GET with the bearer and nothing else", async () => {
  const { fetch, sent } = fakeFetch(() => json([{ id: "c1" }]));
  const dispatch = new ProductionDispatch(credentials, fetch, noSleep);
  expect(await dispatch.comments("ACME-1")).toEqual([{ id: "c1" }] as never);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.url.toString()).toBe("http://dispatch.test/api/v1/issues/ACME-1/comments");
  expect(sent[0]?.init.method).toBe("GET");
  expect(sent[0]?.init.body).toBeUndefined();
  expect(sent[0]?.init.redirect).toBe("manual");
  expect(sent[0]?.init.headers).toEqual({
    Accept: "application/json",
    Authorization: `Bearer ${DISPATCH_TOKEN}`,
  });
});

test("the issues are read from every page of the list", async () => {
  const rows = [{ key: "ACME-1" }, { key: "ACME-2" }, { key: "OTHER-1" }];
  const second = "/api/v2/issues?limit=250&sort=created&page_token=p2";
  const { fetch, sent } = fakeFetch(() =>
    sent.length === 1
      ? json({ items: rows.slice(0, 2), next: second, total: 3 })
      : json({ items: rows.slice(2), next: null, total: 3 })
  );
  const dispatch = new ProductionDispatch(credentials, fetch, async () => {});
  expect(await dispatch.issues()).toEqual(rows as never);
  expect(sent.map(({ url }) => `${url.pathname}${url.search}`)).toEqual([
    "/api/v2/issues?sort=created&limit=250",
    second,
  ]);
});

test("an answer that is no page of issues is refused", async () => {
  const { fetch } = fakeFetch(() => json([{ key: "ACME-1" }]));
  const dispatch = new ProductionDispatch(credentials, fetch, async () => {});
  await expect(dispatch.issues()).rejects.toThrow("something other than a page of issues");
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
    expect(requests).toEqual(["/api/v2/issues"]);
    expect(waits).toEqual([]);
    expect(refusal).toEqual(
      new Error(
        "GET /api/v2/issues?sort=created&limit=250 answered 302; redirects are not followed"
      )
    );
  } finally {
    server.stop(true);
  }
});

test.each([408])("a read answered %i is read again", async (status) => {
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

test("a path below a git or jj checkout names the checkout; a path outside names none", () => {
  const git = dir("git-checkout");
  mkdirSync(path.join(git, ".git"));
  writeFileSync(path.join(git, ".git", "HEAD"), "ref: refs/heads/main\n");
  const jj = dir("jj-checkout");
  mkdirSync(path.join(jj, ".jj", "repo"), { recursive: true });
  const worktree = dir("git-worktree");
  writeFileSync(path.join(worktree, ".git"), "gitdir: /elsewhere\n");
  expect(checkoutAbove(path.join(git, "a", "b"))).toBe(git);
  expect(checkoutAbove(jj)).toBe(jj);
  expect(checkoutAbove(path.join(worktree, "out"))).toBe(worktree);
  expect(checkoutAbove(path.join(dir("plain"), "out"))).toBeUndefined();
  const empty = dir("empty-markers");
  mkdirSync(path.join(empty, ".git"));
  mkdirSync(path.join(empty, ".jj"));
  expect(checkoutAbove(path.join(empty, "out"))).toBeUndefined();
  const inner = path.join(git, "inner");
  mkdirSync(path.join(inner, ".git"), { recursive: true });
  expect(checkoutAbove(path.join(inner, "out"))).toBe(git);
  const linked = dir("linked-marker");
  symlinkSync(dir("empty-target"), path.join(linked, ".git"));
  expect(checkoutAbove(path.join(linked, "out"))).toBe(linked);
});
