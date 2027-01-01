import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import {
  authenticatedAct,
  writeRefusal,
} from "../../../skills/owner-proxy/scripts/lib/act-request.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const config = { owner: { github: "expected", email: "expected@example.com" } } as ProxyConfig;

test("the broker-released credential supplies both the identity read and the actual write", async () => {
  const requests: { path: string; method?: string; authorization: string; worker: string }[] = [];
  const send = Object.assign(
    async (target: URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      requests.push({
        path: target.pathname,
        method: init?.method,
        authorization: headers.get("authorization") ?? "",
        worker: headers.get("x-owner-proxy-judge-session") ?? "",
      });
      return Response.json({ login: target.pathname === "/user" ? "expected" : "" });
    },
    { preconnect: fetch.preconnect }
  );
  const auth = await authenticatedAct(
    config,
    "github",
    "fixture-personal-token",
    "fixture-judge",
    send as typeof fetch
  );
  const write = {
    method: "POST" as const,
    path: "/repos/demo/sample/pulls/7/reviews",
    body: { event: "APPROVE" },
  };
  await auth.request(write.path, write);
  expect(requests).toEqual([
    {
      path: "/user",
      method: undefined,
      authorization: `Bearer ${"fixture-personal-token"}`,
      worker: "fixture-judge",
    },
    {
      path: write.path,
      method: "POST",
      authorization: `Bearer ${"fixture-personal-token"}`,
      worker: "fixture-judge",
    },
  ]);
  expect(() => auth.request("//unrelated.invalid/api", write)).toThrow("source origin");
  expect(requests).toHaveLength(2);
  expect(auth.tokenId).toMatch(/^sha256:[a-f0-9]{64}$/);
  const wrong = Object.assign(async () => Response.json({ login: "different" }), {
    preconnect: fetch.preconnect,
  });
  await expect(
    authenticatedAct(config, "github", "ambient-token", "fixture-judge", wrong as typeof fetch)
  ).rejects.toThrow("different owner");
});

test("a Dispatch write credential stays on its privately attested origin", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-act-origin-"));
  const restore = captureEnvironment(["DISPATCH_URL", "OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION"]);
  const requests: string[] = [];
  const send = Object.assign(
    async (target: URL) => {
      requests.push(target.href);
      return Response.json({ login: config.owner.email, token_id: "fixture-token-id" });
    },
    { preconnect: fetch.preconnect }
  ) as typeof fetch;
  const origin = "http://127.0.0.1:31847";
  const authenticate = () =>
    authenticatedAct(config, "dispatch", "fixture-personal-token", "fixture-judge", send);
  try {
    process.env.DISPATCH_URL = origin;
    delete process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
    await expect(authenticate()).rejects.toThrow("attested Dispatch origin");
    expect(requests).toEqual([]);

    Object.assign(process.env, attestDispatchFixture(directory, origin));
    const auth = await authenticate();
    const path = "/api/v1/asks/example/answer";
    const write = { method: "POST" as const, body: '{"text":"fixture"}', key: "saved-key" };
    await auth.request(path, write);
    process.env.DISPATCH_URL = "https://unrelated.invalid";
    expect(() => auth.request(path, write)).toThrow("attested Dispatch origin");
    expect(requests).toEqual([`${origin}/auth/whoami`, `${origin}${path}`]);
  } finally {
    restore();
    await rm(directory, { recursive: true, force: true });
  }
});

test("an attested HTTPS Dispatch origin accepts the keyed request", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-live-act-origin-"));
  const restore = captureEnvironment([
    "DISPATCH_URL",
    "OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION",
    "OWNER_PROXY_LIVE_DISPATCH_ATTESTATION",
    "OWNER_PROXY_SHADOW_DISPATCH_ORIGIN",
  ]);
  const requests: { url: string; key: string | null }[] = [];
  const send = Object.assign(
    async (target: URL, init?: RequestInit) => {
      requests.push({ url: target.href, key: new Headers(init?.headers).get("idempotency-key") });
      return Response.json({ login: config.owner.email, token_id: "fixture-token-id" });
    },
    { preconnect: fetch.preconnect }
  ) as typeof fetch;
  const origin = "https://dispatch.example.test";
  const receipt = join(directory, "live-origin");
  const authenticate = () =>
    authenticatedAct(config, "dispatch", "fixture-personal-token", "fixture-judge", send);
  const path = "/api/v1/asks/example/answer";
  const write = { method: "POST" as const, body: '{"text":"fixture"}', key: "saved-key" };
  try {
    delete process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
    delete process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN;
    process.env.OWNER_PROXY_LIVE_DISPATCH_ATTESTATION = receipt;
    process.env.DISPATCH_URL = origin;
    await expect(authenticate()).rejects.toThrow("attested Dispatch origin");
    expect(requests).toEqual([]);

    await writeFile(receipt, `${origin}\n`, { mode: 0o600 });
    const auth = await authenticate();
    await auth.request(path, write);
    process.env.DISPATCH_URL = "https://unrelated.invalid";
    await expect(authenticate()).rejects.toThrow("attested Dispatch origin");
    expect(() => auth.request(path, write)).toThrow("attested Dispatch origin");
    process.env.DISPATCH_URL = origin;
    process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION = join(directory, "isolated-origin");
    await expect(authenticate()).rejects.toThrow("attested Dispatch origin");
    expect(() => auth.request(path, write)).toThrow("attested Dispatch origin");
    expect(requests).toEqual([
      { url: `${origin}/auth/whoami`, key: null },
      { url: `${origin}${path}`, key: write.key },
    ]);
  } finally {
    restore();
    await rm(directory, { recursive: true, force: true });
  }
});

test("a source compare-and-set refusal differs from an ambiguous write failure", async () => {
  for (const code of ["ASK_EDITED", "REVIEW_VERSION_MOVED"]) {
    expect(await writeRefusal(Response.json({ code }, { status: 409 }))).toBe(code);
  }
  expect(
    await writeRefusal(Response.json({ code: "REVIEW_VERSION_MOVED" }, { status: 500 }))
  ).toBeUndefined();
  expect(
    await writeRefusal(Response.json({ code: "SOME_CONFLICT" }, { status: 409 }))
  ).toBeUndefined();
});
