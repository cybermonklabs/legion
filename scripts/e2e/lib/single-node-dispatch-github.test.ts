import { expect, test } from "bun:test";
import { generateKeyPairSync, sign } from "node:crypto";
import { fixtureApp, fixtureClientId } from "./single-node-dispatch-github";

const repo = "example/widgets";
const local = "http://127.0.0.1:8080";
const key = generateKeyPairSync("rsa", { modulusLength: 2048 });

function jwt(privateKey = key.privateKey) {
  const encode = (value: unknown) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  const claims = `${encode({ alg: "RS256" })}.${encode({ iss: fixtureClientId, exp: now + 60, iat: now })}`;
  return `${claims}.${sign("RSA-SHA256", Buffer.from(claims), privateKey).toString("base64url")}`;
}

function adapter() {
  const seen: string[] = [];
  const fetch = fixtureApp(repo, 7, 99, key.publicKey, async (path) => {
    seen.push(path);
    return new Response('{"number":21,"merged":true}', {
      headers: { Link: '<https://api.github.com/repositories/99/pulls?page=2>; rel="next"' },
    });
  });
  const call = (path: string, auth: string, method = "GET", body?: unknown) =>
    fetch(
      new Request(`${local}${path}`, {
        method,
        headers: { Authorization: `Bearer ${auth}` },
        body: body === undefined ? undefined : JSON.stringify(body),
      })
    );
  return { seen, call };
}

test("the scratch App obtains a local read token and forwards the provider's response", async () => {
  const { seen, call } = adapter();
  expect((await call(`/repos/${repo}/installation`, jwt())).status).toBe(200);
  const mint = await call("/app/installations/7/access_tokens", jwt(), "POST", {
    permissions: { pull_requests: "read" },
  });
  expect(mint.status).toBe(201);
  const lease = (await mint.json()) as { token: string };
  const response = await call(`/repos/${repo}/pulls/21`, lease.token);
  expect(await response.json()).toEqual({ number: 21, merged: true });
  expect(response.headers.get("Link")).toBe(`<${local}/repos/${repo}/pulls?page=2>; rel="next"`);
  expect(seen).toEqual([`/repos/${repo}/pulls/21`]);
});

test("a bad signature, write grant, repository mismatch and downstream mutation make no provider call", async () => {
  const { seen, call } = adapter();
  const wrong = generateKeyPairSync("rsa", { modulusLength: 2048 });
  const mintPath = "/app/installations/7/access_tokens";
  expect(
    (await call(mintPath, jwt(wrong.privateKey), "POST", { permissions: { contents: "read" } }))
      .status
  ).toBe(401);
  expect((await call(mintPath, jwt(), "POST", { permissions: { contents: "write" } })).status).toBe(
    403
  );
  const mint = await call(mintPath, jwt(), "POST", { permissions: { contents: "read" } });
  const { token } = (await mint.json()) as { token: string };
  expect((await call("/repos/example/other/pulls/21", token)).status).toBe(404);
  expect((await call(`/repos/${repo}/merges`, token, "POST", {})).status).toBe(405);
  expect((await call(`/repos/${repo}/pulls/21`, "unissued")).status).toBe(401);
  expect(seen).toEqual([]);
});
