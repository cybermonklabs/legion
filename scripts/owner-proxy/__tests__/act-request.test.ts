import { expect, test } from "bun:test";
import {
  authenticatedAct,
  writeRefusal,
} from "../../../skills/owner-proxy/scripts/lib/act-request.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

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
