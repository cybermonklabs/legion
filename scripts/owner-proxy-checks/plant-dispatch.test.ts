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
const cliRoot = temporaryDirectory("plant-dispatch", { root: memoryRoot() });

function cliFixture() {
  const dir = mkdtempSync(join(cliRoot, "dispatch-"));
  const callsFile = join(dir, "calls");
  const holdFile = join(dir, "live-run-hold");
  writeFileSync(callsFile, "");
  writeFileSync(holdFile, "hold\n");
  const executable = `#!/bin/sh
printf '%s %s\\n' "$DISPATCH_URL" "$*" >> "$PLANT_FIXTURE_CALLS"
case "$1" in
  api) printf '%s\\n' '{"key":"TEST-7","assignee":"fixture@example.test"}' ;;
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
          env: { PATH: dir, HOME: dir, PLANT_FIXTURE_CALLS: callsFile, ...env },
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
      ? JSON.stringify({ key: issue, assignee })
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
  expect(() => plantDispatch(args, dispatch, { DISPATCH_URL: isolatedDispatchUrl })).toThrow(
    "assignee"
  );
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
  plantDispatch(args, dispatch, { DISPATCH_URL: isolatedDispatchUrl });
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
  const realHold = process.env.OWNER_PROXY_TEST_LIVE_HOLD_PATH;
  if (realHold !== undefined) expect(result.stderr).toContain(realHold);
});

test("the planter CLI sends the fixture through the isolated Dispatch URL during a hold", async () => {
  const fixture = cliFixture();
  const result = await fixture.run({
    DISPATCH_URL: isolatedDispatchUrl,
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
