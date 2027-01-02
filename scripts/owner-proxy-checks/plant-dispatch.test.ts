import { expect, onTestFinished, test } from "bun:test";
import { randomUUID } from "node:crypto";
import fs, { mkdtempSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { plantDispatch } from "./plant-dispatch";

const issue = "TEST-7";
const recipient = "fixture@example.test";
const liveDispatchUrl =
  process.env.OWNER_PROXY_TEST_LIVE_DISPATCH_URL ?? "https://dispatch.example.invalid";
const isolatedDispatchUrl = "http://127.0.0.1:8766";
const scratchArtifact = "4d916a7e-1695-42b9-b3ac-614a3518f2b0";
const isolatedDispatch = {
  DISPATCH_URL: isolatedDispatchUrl,
  OWNER_PROXY_ISOLATED_PRIMARY_ARTIFACT_ID: scratchArtifact,
};
const canonicalHoldFile = "/work/.owner-proxy/live-run-hold";
const cliRoot = temporaryDirectory("plant-dispatch", { root: memoryRoot() });

type FixtureHoldProof = {
  endpoint: string;
  origin: string;
  token: string;
  secret: string;
};

function fixtureHoldProof(): FixtureHoldProof {
  const token = randomUUID();
  const secret = randomUUID();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      if (
        request.method === "GET" &&
        new URL(request.url).pathname === "/hold-proof" &&
        request.headers.get("authorization") === `Bearer ${token}`
      ) {
        return new Response(secret);
      }
      return new Response(null, { status: 403 });
    },
  });
  onTestFinished(() => server.stop(true));
  return {
    endpoint: new URL("/hold-proof", server.url).href,
    origin: server.url.origin,
    token,
    secret,
  };
}

async function verifyFixtureHold(
  { endpoint, token, secret }: FixtureHoldProof,
  expectedOrigin: string,
  dispatchUrl: string | undefined
) {
  const probe = new URL(endpoint);
  const destination = new URL(expectedOrigin);
  if (
    probe.protocol !== "http:" ||
    probe.hostname !== "127.0.0.1" ||
    destination.protocol !== "http:" ||
    destination.hostname !== "127.0.0.1" ||
    dispatchUrl !== destination.origin
  ) {
    throw new Error("The hold fixture requires its private loopback transport");
  }
  const reply = await fetch(probe, {
    headers: { Authorization: `Bearer ${token}` },
    proxy: "",
    redirect: "error",
  });
  if (reply.status !== 200 || (await reply.text()) !== secret) {
    throw new Error("The hold fixture endpoint did not prove its identity");
  }
}

function mapFixtureHold(
  filesystem: { lstatSync: typeof fs.lstatSync; readFileSync: typeof fs.readFileSync },
  canonicalPath: string,
  fixturePath: string
) {
  const { lstatSync, readFileSync } = filesystem;
  function redirect<T extends typeof lstatSync | typeof readFileSync>(method: T): T {
    return new Proxy(method, {
      apply(read, receiver, [path, ...options]) {
        return Reflect.apply(read, receiver, [
          path === canonicalPath ? fixturePath : path,
          ...options,
        ]);
      },
    });
  }
  filesystem.lstatSync = redirect(lstatSync);
  filesystem.readFileSync = redirect(readFileSync);
  return () => {
    filesystem.lstatSync = lstatSync;
    filesystem.readFileSync = readFileSync;
  };
}

async function plantWithReleasedHold(args: string[], dispatch: (args: string[]) => string) {
  const proof = fixtureHoldProof();
  await verifyFixtureHold(proof, proof.origin, proof.origin);
  const holdFile = join(mkdtempSync(join(cliRoot, "released-")), "live-run-hold");
  writeFileSync(holdFile, " released\n");
  const restore = mapFixtureHold(fs, canonicalHoldFile, holdFile);
  try {
    return plantDispatch(args, dispatch, { ...isolatedDispatch, DISPATCH_URL: proof.origin });
  } finally {
    restore();
  }
}

function cliFixture(hold?: "held" | "released" | "missing" | "symlink", relayUrl?: string) {
  const dir = mkdtempSync(join(cliRoot, "dispatch-"));
  const callsFile = join(dir, "calls");
  const holdFile = join(dir, "live-run-hold");
  writeFileSync(callsFile, "");
  if (hold === "symlink") {
    const release = join(dir, "released");
    writeFileSync(release, "released\n");
    symlinkSync(release, holdFile);
  } else if (hold === "held" || hold === "released") {
    writeFileSync(holdFile, hold === "released" ? " released\n" : "hold\n");
  }
  const client = join(dir, "fixture-client.ts");
  if (relayUrl) {
    writeFileSync(
      client,
      `
const [command, , path] = process.argv.slice(2);
const target = new URL(${JSON.stringify(relayUrl)});
if (target.protocol !== "http:" || target.hostname !== "127.0.0.1" || target.origin !== process.env.DISPATCH_URL) {
  throw new Error("The Dispatch fixture requires its private loopback relay");
}
target.pathname = command === "api" ? path : "/fixture-ask";
const response = await fetch(target, {
  method: command === "api" ? "GET" : "POST",
  proxy: "",
  redirect: "error",
});
(response.ok ? process.stdout : process.stderr).write(await response.text());
process.exitCode = response.ok ? 0 : 2;
`
    );
  }
  const executable = `#!/bin/sh
printf '%s %s\\n' "$DISPATCH_URL" "$*" >> "$PLANT_FIXTURE_CALLS"
${relayUrl ? 'exec "$PLANT_FIXTURE_BUN" --no-env-file "$PLANT_FIXTURE_CLIENT" "$@"' : ""}
case "$1" in
  api) printf '%s\\n' '{"key":"TEST-7","assignee":"fixture@example.test","primary_artifact_id":"${scratchArtifact}"}' ;;
  ask) printf '%s\\n' '{"result":"fixture"}' ;;
  *) exit 2 ;;
esac
`;
  writeFileSync(join(dir, "dispatch"), executable, { mode: 0o700 });
  const controller = new AbortController();
  onTestFinished(() => controller.abort());
  return {
    holdFile,
    calls: () => readFileSync(callsFile, "utf8").split("\n").filter(Boolean),
    async run(env: Record<string, string>, ...flags: string[]) {
      let dispatchUrl = env.DISPATCH_URL;
      const preloadArgs: string[] = [];
      if (hold) {
        const proof = fixtureHoldProof();
        const origin = relayUrl ?? proof.origin;
        dispatchUrl ??= origin;
        const preload = join(mkdtempSync(join(dir, "launch-")), "hold-preload.ts");
        writeFileSync(
          preload,
          `
import fs from "node:fs";
await (${verifyFixtureHold.toString()})(
  ${JSON.stringify(proof)}, ${JSON.stringify(origin)}, process.env.DISPATCH_URL
);
(${mapFixtureHold.toString()})(
  fs, ${JSON.stringify(canonicalHoldFile)}, ${JSON.stringify(holdFile)}
);
`,
          { mode: 0o600 }
        );
        preloadArgs.push("--preload", preload);
      }
      const child = Bun.spawn(
        [
          process.execPath,
          "--no-env-file",
          ...preloadArgs,
          join(import.meta.dir, "plant-dispatch.ts"),
          "question",
          "--issue",
          issue,
          "--recipient",
          recipient,
          "--marker",
          "fixture-a",
          "--text",
          "Which fixture label should be used?",
          ...flags,
        ],
        {
          cwd: dir,
          env: {
            ...env,
            ...(dispatchUrl === undefined ? {} : { DISPATCH_URL: dispatchUrl }),
            PATH: dir,
            HOME: dir,
            PLANT_FIXTURE_CALLS: callsFile,
            PLANT_FIXTURE_BUN: process.execPath,
            PLANT_FIXTURE_CLIENT: client,
          },
          signal: controller.signal,
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, stdout, stderr, url: dispatchUrl };
    },
  };
}

function dispatchFixture(assignee: string) {
  const calls: string[][] = [];
  const dispatch = (args: string[]) => {
    calls.push(args);
    return args[0] === "api" && args.length === 3
      ? JSON.stringify({ key: issue, assignee, primary_artifact_id: scratchArtifact })
      : '{"result":"fixture"}';
  };
  return { calls, dispatch };
}

test("the question dry-run uses the normal sender and puts the marker on the item", () => {
  const { calls, dispatch } = dispatchFixture("another@example.test");
  plantDispatch(
    [
      "question",
      "--issue",
      issue,
      "--recipient",
      recipient,
      "--marker",
      "fixture-a",
      "--text",
      "Which fixture label should be used?",
      "--option",
      "Alpha",
      "--option",
      "Beta",
      "--dry-run",
    ],
    dispatch
  );
  expect(calls).toEqual([
    [
      "ask",
      "--issue",
      "TEST-7",
      "--question",
      "[fixture-a] Which fixture label should be used?",
      "--options-json",
      '[{"label":"Alpha"},{"label":"Beta"}]',
      "--dry-run",
    ],
  ]);
});

test("an approval on an issue assigned to someone else exits before opening a request", async () => {
  const { calls, dispatch } = dispatchFixture("another@example.test");
  const args = [
    "approval",
    "--issue",
    issue,
    "--recipient",
    recipient,
    "--marker",
    "fixture-a",
    "--artifact",
    "fixture-md",
    "--text",
    "Alpha changed to Beta.",
  ];
  await expect(plantWithReleasedHold([...args, "--allow-live"], dispatch)).rejects.toThrow(
    "assignee"
  );
  expect(calls).toEqual([["api", "--path", "/api/v2/issues/TEST-7"]]);
});

test("approval plants can be dry run and use the checked assignee when opened", async () => {
  const { calls, dispatch } = dispatchFixture(recipient);
  const args = [
    "approval",
    "--issue",
    issue,
    "--recipient",
    recipient,
    "--marker",
    "fixture-a",
    "--artifact",
    "fixture-md",
    "--text",
    "Alpha changed to Beta.",
  ];
  plantDispatch([...args, "--dry-run"], dispatch);
  await plantWithReleasedHold([...args, "--allow-live"], dispatch);
  const approval = [
    "request-approval",
    "--issue",
    "TEST-7",
    "--artifact",
    "fixture-md",
    "--summary",
    "[fixture-a] Alpha changed to Beta.",
  ];
  expect(calls).toEqual([
    [...approval, "--dry-run"],
    ["api", "--path", "/api/v2/issues/TEST-7"],
    approval,
  ]);
});

test("the planter CLI refuses the live Dispatch URL before calling its client", async () => {
  const fixture = cliFixture();
  const result = await fixture.run({
    DISPATCH_URL: liveDispatchUrl,
    DISPATCH_PUBLIC_URL: isolatedDispatchUrl,
  });
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("--allow-live");
});

test("the explicit live flag cannot override a Dispatch hold", async () => {
  const fixture = cliFixture("held");
  const result = await fixture.run({}, "--allow-live");
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain(canonicalHoldFile);
});

test("the planter CLI refuses a caller-selected release while Dispatch is held", async () => {
  const fixture = cliFixture("held");

  const releasedFile = join(mkdtempSync(join(cliRoot, "caller-hold-")), "live-run-hold");
  writeFileSync(releasedFile, "released\n");
  const result = await fixture.run({ OWNER_PROXY_LIVE_RUN_HOLD: releasedFile }, "--allow-live");
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain(`fixture writes are held by ${canonicalHoldFile}`);
  expect(result.stderr).not.toContain(releasedFile);
});

test("the planter CLI refuses a missing canonical hold file", async () => {
  const fixture = cliFixture("missing");
  const result = await fixture.run({}, "--allow-live");
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain(`fixture writes are held by ${canonicalHoldFile}`);
});

test("the planter CLI refuses a symlink to a released hold file", async () => {
  const fixture = cliFixture("symlink");
  const result = await fixture.run({}, "--allow-live");
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("fixture writes are held");
});

test("the planter CLI permits a write when the owner has released the hold", async () => {
  const fixture = cliFixture("released");
  const result = await fixture.run({}, "--allow-live");
  expect(result.code).toBe(0);
  expect(result.stdout).toBe('{"result":"fixture"}\n');
  expect(fixture.calls()).toEqual([
    `${result.url} api --path /api/v2/issues/TEST-7`,
    `${result.url} ask --issue TEST-7 --question [fixture-a] Which fixture label should be used?`,
  ]);
});

function loopbackRelay(primaryArtifact: string) {
  const forwarded: string[] = [];
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      forwarded.push(request.method);
      const { pathname } = new URL(request.url);
      if (request.method === "GET" && pathname === "/api/v2/issues/TEST-7") {
        return Response.json({
          key: issue,
          assignee: recipient,
          primary_artifact_id: primaryArtifact,
        });
      }
      if (request.method === "POST" && pathname === "/fixture-ask") {
        return Response.json({ result: "fixture" });
      }
      return new Response(`Unexpected Dispatch fixture request: ${request.method} ${pathname}`, {
        status: 404,
      });
    },
  });
  onTestFinished(() => upstream.stop(true));
  const relay = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const target = new URL(upstream.url);
      target.pathname = new URL(request.url).pathname;
      return fetch(target, {
        method: request.method,
        proxy: "",
        redirect: "error",
      });
    },
  });
  onTestFinished(() => relay.stop(true));
  return { forwarded, url: relay.url.origin };
}

test.each([
  ["without isolated destination proof", undefined, []],
  ["when the upstream issue belongs to another stack", scratchArtifact, ["GET"]],
] as const)(
  "the planter CLI refuses a loopback relay %s",
  async (_scenario, artifact, requests) => {
    const { forwarded, url } = loopbackRelay("bdebcc8b-d047-412a-994f-a144b3071f2c");
    const fixture = cliFixture(artifact ? "released" : undefined, url);
    const result = artifact
      ? await fixture.run(
          {
            DISPATCH_URL: url,
            OWNER_PROXY_ISOLATED_PRIMARY_ARTIFACT_ID: artifact,
          },
          "--allow-live"
        )
      : await fixture.run({ DISPATCH_URL: url });
    expect(forwarded).toEqual([...requests]);
    expect(fixture.calls()).toEqual(
      requests.length ? [`${url} api --path /api/v2/issues/TEST-7`] : []
    );
    expect(result.code).toBe(1);
  }
);

test("the planter CLI refuses a held loopback relay with a matching issue artifact", async () => {
  const { forwarded, url } = loopbackRelay(scratchArtifact);
  const fixture = cliFixture("held", url);
  const env = {
    ...isolatedDispatch,
    DISPATCH_URL: url,
  };
  const result = await fixture.run(env);
  expect(forwarded).not.toContain("POST");
  expect(fixture.calls().filter((call) => !call.startsWith(`${url} api `))).toEqual([]);
  expect(result.code).toBe(1);
  const explicit = await fixture.run(env, "--allow-live");
  expect(explicit.code).toBe(1);
  expect(explicit.stderr).toContain("fixture writes are held");
  expect(forwarded).toEqual([]);
  expect(fixture.calls()).toEqual([]);
});

test("the planter CLI reads the v2 issue before sending a question", async () => {
  const { forwarded, url } = loopbackRelay(scratchArtifact);
  const fixture = cliFixture("released", url);
  const result = await fixture.run({ ...isolatedDispatch, DISPATCH_URL: url }, "--allow-live");
  expect(result.stderr).toBe("");
  expect(forwarded).toEqual(["GET", "POST"]);
  expect(result.code).toBe(0);
  expect(result.stdout).toBe('{"result":"fixture"}');
  expect(fixture.calls()).toEqual([
    `${url} api --path /api/v2/issues/TEST-7`,
    `${url} ask --issue TEST-7 --question [fixture-a] Which fixture label should be used?`,
  ]);
});

test("the planter CLI requires an explicit Dispatch destination for writes", async () => {
  const fixture = cliFixture();
  const result = await fixture.run({ DISPATCH_PUBLIC_URL: isolatedDispatchUrl });
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("DISPATCH_URL");
});

test("the planter CLI keeps the Dispatch dry-run available for a held live URL", async () => {
  const fixture = cliFixture();
  const result = await fixture.run({ DISPATCH_URL: liveDispatchUrl }, "--dry-run");
  expect(result.code).toBe(0);
  expect(fixture.calls()).toEqual([
    `${liveDispatchUrl} ask --issue TEST-7 --question [fixture-a] Which fixture label should be used? --dry-run`,
  ]);
});
