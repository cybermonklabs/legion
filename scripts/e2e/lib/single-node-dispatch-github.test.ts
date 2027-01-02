import { expect, test } from "bun:test";
import { generateKeyPairSync, sign } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fixtureApp, fixtureClientId } from "./single-node-dispatch-github";

const repo = "example/widgets";
const local = "http://127.0.0.1:8080";
const key = generateKeyPairSync("rsa", { modulusLength: 2048 });
const scratch = temporaryDirectories("single-node-dispatch-github");
const opaqueBearer = "fixture.v2~opaque+/=";
const providerReadMarker = "test provider read";

async function startWithBearer(
  token: string,
  { expiresIn = 3_600_000, repositories = [repo] } = {}
) {
  const dir = scratch();
  const publicKey = join(dir, "public.pem");
  const preload = join(dir, "provider.ts");
  await Promise.all([
    writeFile(publicKey, key.publicKey.export({ type: "spki", format: "pem" })),
    writeFile(join(dir, "agent-secrets"), "#!/bin/sh\nprintf '%s\\n' \"$FIXTURE_RELEASE\"\n", {
      mode: 0o700,
    }),
    writeFile(
      preload,
      `
const token = JSON.parse(process.env.FIXTURE_RELEASE).installations.example.token;
let checked = false;
globalThis.fetch = async (url, options) => {
  if (String(url) !== "https://api.github.com/installation/repositories?per_page=2" ||
      new Headers(options.headers).get("Authorization") !== "Bearer " + token) {
    throw new Error("the adapter changed the provider request");
  }
  checked = true;
  process.stderr.write(${JSON.stringify(`${providerReadMarker}\n`)});
  return Response.json(JSON.parse(process.env.FIXTURE_REPOSITORIES));
};
Bun.serve = () => {
  if (!checked) throw new Error("the adapter listened before verifying its repository");
  return { port: 8080 };
};
`
    ),
  ]);
  const proc = Bun.spawn(
    [
      process.execPath,
      "--preload",
      preload,
      join(import.meta.dir, "single-node-dispatch-github.ts"),
      repo,
      "FIXTURE_READ",
      publicKey,
    ],
    {
      env: {
        PATH: `${dir}:${process.env.PATH}`,
        FIXTURE_REPOSITORIES: JSON.stringify({
          total_count: repositories.length,
          repositories: repositories.map((full_name, i) => ({ full_name, id: 99 + i })),
        }),
        FIXTURE_RELEASE: JSON.stringify({
          installations: {
            example: {
              installation_id: 7,
              token,
              expires_at: new Date(Date.now() + expiresIn).toISOString(),
            },
          },
        }),
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: 5_000,
    }
  );
  const [status, stdout, stderr] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  return { status, stdout, stderr };
}

test("starts with an opaque broker bearer after verifying its exact repository", async () => {
  const { status, stdout, stderr } = await startWithBearer(opaqueBearer);
  expect(status, stderr).toBe(0);
  expect(stderr).toContain(providerReadMarker);
  expect(stdout).toContain("single-node Dispatch GitHub adapter on 127.0.0.1:");
});

test.each([
  ["empty", ""],
  ["whitespace", "fixture bearer"],
  ["control", "fixture\x7fbearer"],
  ["proxy placeholder", `agent-secrets-placeholder-${"a".repeat(32)}`],
])("refuses a broker release with a %s bearer", async (_description, token) => {
  const { status, stdout, stderr } = await startWithBearer(token);
  expect(status).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).not.toContain(providerReadMarker);
});

test("refuses an expired broker release before reading GitHub", async () => {
  const { status, stdout, stderr } = await startWithBearer(opaqueBearer, { expiresIn: -1 });
  expect(status).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).not.toContain(providerReadMarker);
});

test.each([
  ["another repository", ["example/other"]],
  ["more than one repository", [repo, "example/other"]],
])("does not listen when the broker token can read %s", async (_description, repositories) => {
  const { status, stdout, stderr } = await startWithBearer(opaqueBearer, { repositories });
  expect(status).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).toContain(providerReadMarker);
});

const placeholder = `agent-secrets-placeholder-${"Ab3".repeat(10)}xy`;
const airlockProxy = "http://127.0.0.1:9";

async function startAirlock(
  value: string | undefined,
  { proxy = airlockProxy as string | null, repositories = [repo] } = {}
) {
  const dir = scratch();
  const publicKey = join(dir, "public.pem");
  const preload = join(dir, "provider.ts");
  await Promise.all([
    writeFile(publicKey, key.publicKey.export({ type: "spki", format: "pem" })),
    writeFile(join(dir, "agent-secrets"), "#!/bin/sh\necho 'agent-secrets called' >&2\nexit 9\n", {
      mode: 0o700,
    }),
    writeFile(
      preload,
      `
let checked = false;
globalThis.fetch = async (url, options) => {
  if (String(url) !== "https://api.github.com/installation/repositories?per_page=2" ||
      new Headers(options.headers).get("Authorization") !== "Bearer " + process.env.FIXTURE_READ) {
    throw new Error("the adapter changed the provider request");
  }
  checked = true;
  process.stderr.write(${JSON.stringify(`${providerReadMarker}\n`)});
  return Response.json(JSON.parse(process.env.FIXTURE_REPOSITORIES));
};
Bun.serve = () => {
  if (!checked) throw new Error("the adapter listened before verifying its repository");
  return { port: 8080 };
};
`
    ),
  ]);
  const env: Record<string, string> = {
    PATH: `${dir}:${process.env.PATH}`,
    FIXTURE_REPOSITORIES: JSON.stringify({
      total_count: repositories.length,
      repositories: repositories.map((full_name, i) => ({ full_name, id: 99 + i })),
    }),
  };
  if (value !== undefined) env.FIXTURE_READ = value;
  if (proxy !== null) env.HTTPS_PROXY = proxy;
  const proc = Bun.spawn(
    [
      process.execPath,
      "--preload",
      preload,
      join(import.meta.dir, "single-node-dispatch-github.ts"),
      "--airlock",
      repo,
      "FIXTURE_READ",
      publicKey,
    ],
    { env, stdout: "pipe", stderr: "pipe", timeout: 5_000 }
  );
  const [status, stdout, stderr] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  return { status, stdout, stderr };
}

test("in an airlock run it starts with the run's placeholder after verifying its exact repository", async () => {
  const { status, stdout, stderr } = await startAirlock(placeholder);
  expect(status, stderr).toBe(0);
  expect(stderr).toContain(providerReadMarker);
  expect(stderr).not.toContain("agent-secrets called");
  expect(stdout).toContain("single-node Dispatch GitHub adapter on 127.0.0.1:");
});

test.each([
  ["an opaque bearer", opaqueBearer],
  ["an empty value", ""],
  ["no value", undefined],
])("in an airlock run it refuses %s in place of a placeholder", async (_description, value) => {
  const { status, stdout, stderr } = await startAirlock(value);
  expect(status).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).toContain("no airlock placeholder");
  expect(stderr).not.toContain(providerReadMarker);
  if (value) expect(stderr).not.toContain(value);
});

test("in an airlock run it refuses to start with no HTTPS_PROXY to carry the placeholder", async () => {
  const { status, stdout, stderr } = await startAirlock(placeholder, { proxy: null });
  expect(status).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).toContain("HTTPS_PROXY");
  expect(stderr).not.toContain(providerReadMarker);
  expect(stderr).not.toContain(placeholder);
});

test("in an airlock run it does not listen when the placeholder can read another repository", async () => {
  const { status, stdout, stderr } = await startAirlock(placeholder, {
    repositories: ["example/other"],
  });
  expect(status).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).toContain(providerReadMarker);
  expect(stderr).toContain(`was not confined to ${repo}`);
});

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
