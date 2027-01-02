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

test("a document's text is read by its id at /api/v2", async () => {
  const { fetch, sent } = fakeFetch(() => json({ id: "art-1", markdown: "# Spec\n" }));
  const dispatch = new ProductionDispatch(credentials, fetch, noSleep);
  expect((await dispatch.artifactText("art-1")).markdown).toBe("# Spec\n");
  expect(sent.map(({ url }) => `${url.pathname}${url.search}`)).toEqual([
    "/api/v2/artifacts/art-1?include=text",
  ]);
});

test("a project document is the one with the slug, not one with that file name", async () => {
  const row = (slug: string, name: string) => ({
    slug,
    name,
    created_at: "2026-12-01T00:00:00Z",
    latest_version_at: "2026-12-02T00:00:00Z",
  });
  const named = { ...row("notes-2", "notes"), markdown: "Another document.\n" };
  const document = { ...row("notes", "notes.md"), markdown: "The document.\n" };
  let items: unknown[] = [named, document];
  const { fetch, sent } = fakeFetch(() => json({ items, total: items.length }));
  const dispatch = new ProductionDispatch(credentials, fetch, noSleep);
  expect(await dispatch.projectDocument("ACME", "notes")).toEqual(document as never);
  expect(sent.map(({ url }) => `${url.pathname}${url.search}`)).toEqual([
    "/api/v2/projects/ACME/artifacts?issue=none&slug=notes&include=text",
  ]);
  for (items of [[], [named], [row("notes", "notes.png")]]) {
    const refusal = await dispatch.projectDocument("ACME", "notes").catch((error) => error);
    expect(refusal).toEqual(new Error("ACME has no project document with the slug notes"));
  }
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
