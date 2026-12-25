import { afterEach, expect, mock, test } from "bun:test";
import { createHash, randomUUID, sign, X509Certificate } from "node:crypto";
import { unlink } from "node:fs/promises";
import { join } from "node:path";
import { tokenFileClient } from "@legion/cipher-client/environment";
import { scrub, WITHHELD } from "@legion/contracts/held-secrets";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { gatewayCredential, serveModelGateway } from "../test/model-gateway-standin";
import { testCa, testServerTls, unrelatedTestCa } from "../test/model-gateway-test-tls";
import { buildModelGatewayFetch, installModelGatewaySigner } from "./model-gateway-signer";

const directory = temporaryDirectories("model-gateway-signer");
const stoppers: (() => Promise<void>)[] = [];
afterEach(async () => {
  for (const stop of stoppers.splice(0).reverse()) await stop();
});

const path = "/v1/messages";

async function rig(answer?: () => Response) {
  const root = directory();
  const credential = await gatewayCredential(root);
  const gateway = serveModelGateway(credential, answer);
  stoppers.push(gateway.stop);
  const env = { ...credential.env, MODEL_GATEWAY_ACTOR_URL: gateway.origin };
  return { root, credential, gateway, env, url: `${gateway.origin}${path}` };
}

function recordingFetch() {
  const fetch = mock(
    async (..._args: Parameters<typeof globalThis.fetch>) => new Response("other")
  );
  return Object.assign(fetch, { preconnect: mock((_url: string | URL) => {}) });
}

const logger = { warn: () => {} };

test("the TLS fixture issues a loopback server certificate under only its own CA", () => {
  const ca = new X509Certificate(testCa);
  const unrelated = new X509Certificate(unrelatedTestCa);
  const leaf = new X509Certificate(testServerTls.cert);
  expect(ca.ca).toBe(true);
  expect(unrelated.ca).toBe(true);
  expect(ca.verify(ca.publicKey)).toBe(true);
  expect(unrelated.verify(unrelated.publicKey)).toBe(true);
  expect(leaf.verify(ca.publicKey)).toBe(true);
  expect(leaf.verify(unrelated.publicKey)).toBe(false);
  expect(leaf.checkIP("127.0.0.1")).toBe("127.0.0.1");
  expect(leaf.checkHost("localhost", { subject: "never" })).toBe("localhost");
  expect(leaf.keyUsage).toEqual(["1.3.6.1.5.5.7.3.1"]);
});

test("the gateway verifier refuses a replay, a proof for another path and a stale proof", async () => {
  const { credential, gateway, url } = await rig();
  const proof = (htu: string, iat: number) => {
    const header = Buffer.from(
      JSON.stringify({ typ: "dpop+jwt", alg: "ES256", jwk: credential.publicJwk })
    ).toString("base64url");
    const payload = Buffer.from(
      JSON.stringify({
        htu,
        iat,
        htm: "POST",
        jti: randomUUID(),
        ath: createHash("sha256").update(credential.token).digest("base64url"),
      })
    ).toString("base64url");
    const input = `${header}.${payload}`;
    const signature = sign("sha256", Buffer.from(input), {
      key: credential.privateKey,
      dsaEncoding: "ieee-p1363",
    });
    return `${input}.${signature.toString("base64url")}`;
  };
  const send = (dpop: string) =>
    fetch(url, {
      method: "POST",
      headers: { authorization: `DPoP ${credential.token}`, dpop },
      tls: { ca: testCa },
    });
  const now = Math.floor(Date.now() / 1000);
  const current = proof(url, now);
  for (const [jwt, status] of [
    [current, 200],
    [current, 401],
    [proof(`${gateway.origin}/v1/other`, now), 401],
    [proof(url, now - 120), 401],
  ] as const) {
    const response = await send(jwt);
    expect(response.status).toBe(status);
    await response.text();
  }
  expect(gateway.attempts.map(({ verdict }) => verdict)).toEqual([
    { jti: expect.any(String) },
    { refusal: "proof_replayed" },
    { refusal: "invalid_proof" },
    { refusal: "invalid_proof" },
  ]);
});

test("POSTs carry fresh proofs and the renamed token but no provider credentials", async () => {
  const { credential, gateway, env, url } = await rig();
  const signed = buildModelGatewayFetch(fetch, {
    origin: gateway.origin,
    credentials: Promise.resolve({ ca: testCa, client: await tokenFileClient(env) }),
  });
  const providerCredential = fixtureSecret("model");
  const headers = {
    Authorization: `Bearer ${providerCredential}`,
    "Proxy-Authorization": providerCredential,
    "X-Api-Key": providerCredential,
    DPoP: providerCredential,
    Cookie: providerCredential,
    "X-Litellm-Api-Key": providerCredential,
    "Api-Key": providerCredential,
    "X-Goog-Api-Key": providerCredential,
    "Ocp-Apim-Subscription-Key": providerCredential,
  };
  const first = await signed(url, { method: "post", body: "first payload", headers });
  expect(first.status).toBe(200);
  expect(await first.text()).toBe("accepted");
  expect(scrub(credential.token)).toBe(WITHHELD);
  const initial = credential.token;
  await credential.replace();
  expect(credential.token === initial).toBe(false);
  const second = await signed(new URL(url), { method: "POST", body: "second payload", headers });
  expect(second.status).toBe(200);
  await second.text();
  expect(gateway.attempts).toEqual([
    {
      path,
      method: "POST",
      body: "first payload",
      hasProof: true,
      credentials: [],
      verdict: { jti: expect.any(String) },
    },
    {
      path,
      method: "POST",
      body: "second payload",
      hasProof: true,
      credentials: [],
      verdict: { jti: expect.any(String) },
    },
  ]);
  expect(gateway.attempts[0]?.verdict).not.toEqual(gateway.attempts[1]?.verdict);
});

test("a Request keeps its streamed body and takes explicit method, headers and signal overrides", async () => {
  const { gateway, env, url } = await rig();
  const target = { fetch };
  await installModelGatewaySigner(env, target, logger);
  const controller = new AbortController();
  const input = new Request(`${url}/%2F`, {
    method: "POST",
    headers: { "X-Api-Key": fixtureSecret("model") },
    body: new Blob(["part one", ":part two"]).stream(),
    signal: controller.signal,
  });
  const overridden = await target.fetch(input, {
    method: "PUT",
    headers: { Cookie: fixtureSecret("model") },
  });
  expect(overridden.status).toBe(200);
  await overridden.text();
  expect(gateway.attempts).toEqual([
    {
      path: `${path}/%2F`,
      method: "PUT",
      body: "part one:part two",
      credentials: [],
      hasProof: true,
      verdict: { jti: expect.any(String) },
    },
  ]);
  controller.abort(new Error("request cancelled"));
  const cancelled = new Request(url, { signal: controller.signal });
  await expect(target.fetch(cancelled)).rejects.toThrow("request cancelled");
  const replacement = await target.fetch(cancelled, { signal: new AbortController().signal });
  expect(replacement.status).toBe(200);
  await replacement.text();
  expect(gateway.attempts).toHaveLength(2);
});

test("the signed wire attempt keeps the URL, method and body supplied at the call", async () => {
  const { gateway, env, url } = await rig();
  const target = { fetch };
  await installModelGatewaySigner(env, target, logger);
  const address = new URL(url);
  const init = { method: "POST", body: "original" };
  const pending = target.fetch(address, init);
  address.pathname = "/v1/other";
  init.method = "PUT";
  init.body = "replacement";
  const response = await pending;
  expect(response.status).toBe(200);
  await response.text();
  expect(gateway.attempts).toEqual([
    expect.objectContaining({ path, method: "POST", body: "original" }),
  ]);
});

test("another origin keeps the exact arguments and the wrapper keeps preconnect", async () => {
  const { env } = await rig();
  const previous = recordingFetch();
  const target = { fetch: previous as typeof fetch };
  await installModelGatewaySigner(env, target, logger);
  const input = new Request("https://other.example/v1/messages");
  const init = { headers: { "x-api-key": fixtureSecret("model") } };
  expect(await (await target.fetch(input, init)).text()).toBe("other");
  expect(await (await target.fetch(input)).text()).toBe("other");
  expect(previous.mock.calls).toHaveLength(2);
  expect(previous.mock.calls[0]?.[0]).toBe(input);
  expect(previous.mock.calls[0]?.[1]).toBe(init);
  expect(previous.mock.calls[1]).toEqual([input]);
  expect(new Headers(init.headers).has("dpop")).toBe(false);
  target.fetch.preconnect(input.url);
  target.fetch.preconnect(env.MODEL_GATEWAY_ACTOR_URL);
  expect(previous.preconnect.mock.calls).toEqual([[input.url]]);
});

test("blank or unset settings leave fetch unchanged, and repeated installs keep one wrapper", async () => {
  const { env } = await rig();
  const previous = recordingFetch();
  const target = { fetch: previous as typeof fetch };
  await installModelGatewaySigner({}, target, logger);
  await installModelGatewaySigner({ MODEL_GATEWAY_ACTOR_URL: "  " }, target, logger);
  expect(target.fetch).toBe(previous);
  const installing = installModelGatewaySigner(env, target, logger);
  const wrapper = target.fetch;
  expect(wrapper).not.toBe(previous);
  await Promise.all([installing, installModelGatewaySigner(env, target, logger)]);
  expect(target.fetch).toBe(wrapper);
});

test("a gateway redirect cannot send the same proof to another path", async () => {
  const { gateway, env, url } = await rig(
    () => new Response(null, { status: 307, headers: { location: "/v1/other" } })
  );
  const target = { fetch };
  await installModelGatewaySigner(env, target, logger);
  await expect(target.fetch(url)).rejects.toThrow();
  expect(gateway.attempts.map(({ path }) => path)).toEqual(["/v1/messages"]);
});

test("the configured CA replaces caller trust and refuses an unrelated CA before HTTP", async () => {
  const { root, gateway, env, url } = await rig();
  const wrongCa = join(root, "unrelated-ca.pem");
  await Bun.write(wrongCa, unrelatedTestCa);
  const target = { fetch };
  await installModelGatewaySigner({ ...env, MODEL_GATEWAY_ACTOR_CA_FILE: wrongCa }, target, logger);
  await expect(
    target.fetch(url, { tls: { ca: testCa, rejectUnauthorized: false } })
  ).rejects.toThrow(/certificate/i);
  expect(gateway.attempts).toEqual([]);
});

test("the configured CA excludes a root trusted by ordinary fetch in the same process", async () => {
  const { root, gateway, env, url } = await rig();
  const wrongCa = join(root, "unrelated-ca.pem");
  await Bun.write(wrongCa, unrelatedTestCa);
  const child = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
      import { installModelGatewaySigner } from "./model-gateway-signer.ts";
      const url = ${JSON.stringify(url)};
      const ordinary = await fetch(url);
      if (ordinary.status !== 401) throw new Error("ordinary fetch did not reach the gateway");
      await ordinary.text();
      const target = { fetch };
      await installModelGatewaySigner(process.env, target, console);
      try { await target.fetch(url); } catch (error) {
        if (!/certificate/i.test(error.message)) throw error;
        console.log("ordinary fetch reached the gateway; pinned fetch refused its certificate");
        process.exit(0);
      }
      throw new Error("pinned fetch used the ordinary trust store");
    `,
    ],
    {
      cwd: import.meta.dir,
      env: {
        ...env,
        NODE_EXTRA_CA_CERTS: env.MODEL_GATEWAY_ACTOR_CA_FILE,
        MODEL_GATEWAY_ACTOR_CA_FILE: wrongCa,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  stoppers.push(async () => {
    if (child.exitCode === null) child.kill();
    await child.exited;
  });
  const [output, error, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ output: output.trim(), error, exit }).toEqual({
    output: "ordinary fetch reached the gateway; pinned fetch refused its certificate",
    error: "",
    exit: 0,
  });
  expect(gateway.attempts.map(({ verdict }) => verdict)).toEqual([{ refusal: "invalid_proof" }]);
});

for (const value of ["unparseable", "file:///model-gateway"] as const) {
  test(`a gateway URL with no origin (${value}) warns once and leaves fetch unchanged`, async () => {
    const env = { MODEL_GATEWAY_ACTOR_URL: value };
    const previous = recordingFetch();
    const target = { fetch: previous as typeof fetch };
    const warn = mock((_message: string) => {});
    await installModelGatewaySigner(env, target, { warn });
    await installModelGatewaySigner(env, target, { warn });
    const other = "https://other.example";
    expect(await (await target.fetch(other)).text()).toBe("other");
    expect(previous.mock.calls).toEqual([[other]]);
    expect(target.fetch).toBe(previous);
    expect(warn.mock.calls).toEqual([[expect.stringMatching(/MODEL_GATEWAY_ACTOR_URL.*origin/)]]);
  });
}

for (const [name, invalid, reason] of [
  [
    "origin with a path",
    { MODEL_GATEWAY_ACTOR_URL: "/extra" },
    /MODEL_GATEWAY_ACTOR_URL.*HTTPS origin/,
  ],
  [
    "origin with a query",
    { MODEL_GATEWAY_ACTOR_URL: "?" },
    /MODEL_GATEWAY_ACTOR_URL.*HTTPS origin/,
  ],
  [
    "origin with a fragment",
    { MODEL_GATEWAY_ACTOR_URL: "#" },
    /MODEL_GATEWAY_ACTOR_URL.*HTTPS origin/,
  ],
  [
    "origin with user info",
    { MODEL_GATEWAY_ACTOR_URL: "userinfo" },
    /MODEL_GATEWAY_ACTOR_URL.*HTTPS origin/,
  ],
  [
    "non-HTTPS origin",
    { MODEL_GATEWAY_ACTOR_URL: "http" },
    /MODEL_GATEWAY_ACTOR_URL.*HTTPS origin/,
  ],
  [
    "missing CA setting",
    { MODEL_GATEWAY_ACTOR_CA_FILE: undefined },
    /MODEL_GATEWAY_ACTOR_CA_FILE.*required/,
  ],
  [
    "missing CA file",
    { MODEL_GATEWAY_ACTOR_CA_FILE: "missing" },
    /cannot read.*MODEL_GATEWAY_ACTOR_CA_FILE/,
  ],
  [
    "invalid CA file",
    { MODEL_GATEWAY_ACTOR_CA_FILE: "invalid" },
    /MODEL_GATEWAY_ACTOR_CA_FILE.*PEM/,
  ],
  [
    "wrong identity mode",
    { AGENT_SECRETS_MACHINE_IDENTITY: "pane" },
    /AGENT_SECRETS_MACHINE_IDENTITY.*token-file/,
  ],
  ["missing token setting", { CIPHER_TOKEN_FILE: undefined }, /CIPHER_TOKEN_FILE.*required/],
  [
    "missing session setting",
    { AGENT_SECRETS_SESSION: undefined },
    /AGENT_SECRETS_SESSION.*required/,
  ],
  ["missing key setting", { AGENT_SECRETS_KEY_DIR: undefined }, /AGENT_SECRETS_KEY_DIR.*required/],
  ["missing key file", { AGENT_SECRETS_KEY_DIR: "missing" }, /AGENT_SECRETS_KEY_DIR.*ENOENT/],
  ["invalid key file", { AGENT_SECRETS_KEY_DIR: "invalid" }, /AGENT_SECRETS_KEY_DIR.*private key/],
] as const) {
  test(`${name} warns once and refuses before sending`, async () => {
    const { root, credential, env, gateway, url } = await rig();
    const broken: Record<string, string | undefined> = { ...env, ...invalid };
    const origin = broken.MODEL_GATEWAY_ACTOR_URL;
    let requestUrl = url;
    if (origin === "http") {
      broken.MODEL_GATEWAY_ACTOR_URL = gateway.origin.replace("https:", "http:");
      requestUrl = url.replace("https:", "http:");
    } else if (origin === "userinfo") {
      broken.MODEL_GATEWAY_ACTOR_URL = gateway.origin.replace("://", "://user:password@");
    } else if (origin?.startsWith("/") || origin === "?" || origin === "#") {
      broken.MODEL_GATEWAY_ACTOR_URL = `${gateway.origin}${origin}`;
    }
    const secret = fixtureSecret("invalid");
    if (broken.MODEL_GATEWAY_ACTOR_CA_FILE === "missing") {
      broken.MODEL_GATEWAY_ACTOR_CA_FILE = join(root, "missing.pem");
    } else if (broken.MODEL_GATEWAY_ACTOR_CA_FILE === "invalid") {
      await Bun.write(env.MODEL_GATEWAY_ACTOR_CA_FILE, secret);
      broken.MODEL_GATEWAY_ACTOR_CA_FILE = env.MODEL_GATEWAY_ACTOR_CA_FILE;
    }
    if (broken.AGENT_SECRETS_KEY_DIR === "missing") {
      await unlink(credential.keyFile);
      broken.AGENT_SECRETS_KEY_DIR = root;
    } else if (broken.AGENT_SECRETS_KEY_DIR === "invalid") {
      await Bun.write(credential.keyFile, secret);
      broken.AGENT_SECRETS_KEY_DIR = root;
    }
    const previous = recordingFetch();
    const target = { fetch: previous as typeof fetch };
    const warn = mock((_message: string) => {});
    await installModelGatewaySigner(broken, target, { warn });
    await installModelGatewaySigner(broken, target, { warn });
    expect(warn.mock.calls).toHaveLength(1);
    const warning = warn.mock.calls[0]?.[0];
    expect(warning).toMatch(reason);
    expect(warning?.includes(secret)).toBe(false);
    await expect(target.fetch(requestUrl)).rejects.toThrow(reason);
    expect(previous.mock.calls).toEqual([]);
    expect(await (await target.fetch("https://other.example")).text()).toBe("other");
  });
}

for (const failure of ["missing", "malformed", "expired", "wrong session"] as const) {
  test(`a ${failure} token file refuses without sending`, async () => {
    const { credential, env, url } = await rig();
    const previous = recordingFetch();
    const target = { fetch: previous as typeof fetch };
    const token = credential.token;
    if (failure === "missing") await unlink(env.CIPHER_TOKEN_FILE);
    else if (failure === "malformed") await Bun.write(env.CIPHER_TOKEN_FILE, token);
    else
      await Bun.write(
        env.CIPHER_TOKEN_FILE,
        JSON.stringify({
          access_token: token,
          token_type: "DPoP",
          expires_at: new Date(
            Date.now() + (failure === "expired" ? -60_000 : 60_000)
          ).toISOString(),
          session: failure === "wrong session" ? "another" : env.AGENT_SECRETS_SESSION,
        })
      );
    await installModelGatewaySigner(env, target, logger);
    const result = await target.fetch(url).catch((error: unknown) => error);
    expect(result).toBeInstanceOf(Error);
    const message = (result as Error).message;
    expect(message).toMatch(/CIPHER_TOKEN_FILE/);
    expect(message.includes(token)).toBe(false);
    expect(previous.mock.calls).toEqual([]);
  });
}
