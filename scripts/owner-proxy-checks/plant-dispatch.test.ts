import { expect, onTestFinished, test } from "bun:test";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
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
const cliRoot = temporaryDirectory("plant-dispatch", { root: memoryRoot() });

function cliFixture(forward = false) {
  const dir = mkdtempSync(join(cliRoot, "dispatch-"));
  const callsFile = join(dir, "calls");
  const holdFile = join(dir, "live-run-hold");
  const missingHoldFile = join(dir, "missing-live-run-hold");
  writeFileSync(callsFile, "");
  writeFileSync(holdFile, "hold\n");
  const client = join(dir, "fixture-client.ts");
  if (forward) {
    writeFileSync(
      client,
      `
const [command, , path] = process.argv.slice(2);
const response = await fetch(new URL(command === "api" ? path : "/fixture-ask", process.env.DISPATCH_URL), {
  method: command === "api" ? "GET" : "POST",
});
process.stdout.write(await response.text());
process.exitCode = response.ok ? 0 : 2;
`
    );
  }
  const executable = `#!/bin/sh
printf '%s %s\\n' "$DISPATCH_URL" "$*" >> "$PLANT_FIXTURE_CALLS"
${forward ? 'exec "$PLANT_FIXTURE_BUN" "$PLANT_FIXTURE_CLIENT" "$@"' : ""}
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
    missingHoldFile,
    calls: () => readFileSync(callsFile, "utf8").split("\n").filter(Boolean),
    async run(env: Record<string, string>, ...flags: string[]) {
      const child = Bun.spawn(
        [
          process.execPath,
          "--no-env-file",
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
            PATH: dir,
            HOME: dir,
            PLANT_FIXTURE_CALLS: callsFile,
            PLANT_FIXTURE_BUN: process.execPath,
            PLANT_FIXTURE_CLIENT: client,
            ...env,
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
      return { code, stdout, stderr };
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

test("an approval on an issue assigned to someone else exits before opening a request", () => {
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
  expect(() => plantDispatch(args, dispatch, isolatedDispatch)).toThrow("assignee");
  expect(calls).toEqual([["api", "--path", "/api/v1/issues/TEST-7"]]);
});

test("approval plants can be dry run and use the checked assignee when opened", () => {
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
  plantDispatch(args, dispatch, isolatedDispatch);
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
    ["api", "--path", "/api/v1/issues/TEST-7"],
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
  const fixture = cliFixture();
  const result = await fixture.run(
    {
      DISPATCH_URL: liveDispatchUrl,
      OWNER_PROXY_LIVE_RUN_HOLD: fixture.holdFile,
    },
    "--allow-live"
  );
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain(fixture.holdFile);
});

test("the planter CLI requires a present hold file even with the live flag", async () => {
  const fixture = cliFixture();
  const result = await fixture.run(
    { DISPATCH_URL: liveDispatchUrl, OWNER_PROXY_LIVE_RUN_HOLD: fixture.missingHoldFile },
    "--allow-live"
  );
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain(fixture.missingHoldFile);
});

test("the planter CLI requires the supplied live hold path", async () => {
  const fixture = cliFixture();
  const result = await fixture.run({ DISPATCH_URL: liveDispatchUrl }, "--allow-live");
  expect(fixture.calls()).toEqual([]);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("OWNER_PROXY_LIVE_RUN_HOLD");
});

test("the planter CLI accepts an explicit release at the supplied live hold path", async () => {
  const fixture = cliFixture();
  writeFileSync(fixture.holdFile, "released\n");
  const result = await fixture.run(
    { DISPATCH_URL: liveDispatchUrl, OWNER_PROXY_LIVE_RUN_HOLD: fixture.holdFile },
    "--allow-live"
  );
  expect(result.code).toBe(0);
  expect(result.stdout).toBe('{"result":"fixture"}\n');
  expect(fixture.calls()).toEqual([
    `${liveDispatchUrl} api --path /api/v1/issues/TEST-7`,
    `${liveDispatchUrl} ask --issue TEST-7 --question [fixture-a] Which fixture label should be used?`,
  ]);
});

test.each([
  ["without isolated destination proof", {}, []],
  [
    "when the upstream issue belongs to another stack",
    { OWNER_PROXY_ISOLATED_PRIMARY_ARTIFACT_ID: scratchArtifact },
    ["GET"],
  ],
] as const)("the planter CLI refuses a loopback relay %s", async (_scenario, proof, requests) => {
  const forwarded: string[] = [];
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      forwarded.push(request.method);
      return Response.json(
        request.method === "GET"
          ? {
              key: issue,
              assignee: recipient,
              primary_artifact_id: "bdebcc8b-d047-412a-994f-a144b3071f2c",
            }
          : { result: "fixture" }
      );
    },
  });
  onTestFinished(() => upstream.stop(true));
  const relay = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      return fetch(new URL(new URL(request.url).pathname, upstream.url), {
        method: request.method,
      });
    },
  });
  onTestFinished(() => relay.stop(true));
  const fixture = cliFixture(true);
  const result = await fixture.run({ DISPATCH_URL: relay.url.origin, ...proof });
  expect(forwarded).toEqual([...requests]);
  expect(fixture.calls()).toEqual(
    requests.length ? [`${relay.url.origin} api --path /api/v1/issues/TEST-7`] : []
  );
  expect(result.code).toBe(1);
});

test("the planter CLI sends the fixture through the isolated Dispatch URL during a hold", async () => {
  const fixture = cliFixture();
  const result = await fixture.run({
    ...isolatedDispatch,
    OWNER_PROXY_LIVE_RUN_HOLD: fixture.holdFile,
  });
  expect(result.code).toBe(0);
  expect(result.stdout).toBe('{"result":"fixture"}\n');
  expect(fixture.calls()).toEqual([
    `${isolatedDispatchUrl} api --path /api/v1/issues/TEST-7`,
    `${isolatedDispatchUrl} ask --issue TEST-7 --question [fixture-a] Which fixture label should be used?`,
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
  const result = await fixture.run(
    {
      DISPATCH_URL: liveDispatchUrl,
      OWNER_PROXY_LIVE_RUN_HOLD: fixture.holdFile,
    },
    "--dry-run"
  );
  expect(result.code).toBe(0);
  expect(fixture.calls()).toEqual([
    `${liveDispatchUrl} ask --issue TEST-7 --question [fixture-a] Which fixture label should be used? --dry-run`,
  ]);
});
