import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { dispatchVisibleDestination } from "../../../skills/owner-proxy/scripts/lib/dispatch-visible-write.ts";

const commands = new URL("../../../skills/owner-proxy/scripts/lib/commands.ts", import.meta.url)
  .pathname;

async function fixture(
  isolated: boolean,
  includeAdditionalWrites = false,
  updateOrigin = false,
  wrapped = false,
  indirectMethod = false,
  extraCommands: string[][] = []
) {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-write-boundary-"));
  try {
    const log = join(dir, "dispatch.log");
    const originsPath = join(dir, "origins.log");
    const state = join(dir, "state");
    const script = join(dir, "run.ts");
    writeFileSync(
      join(dir, "dispatch"),
      '#!/bin/sh\nprintf "%s\\n" "$*" >> "$FIXTURE_LOG"\nprintf "%s\\n" "$DISPATCH_URL" >> "$FIXTURE_ORIGINS"\nprintf "{}\\n"\n',
      { mode: 0o700 }
    );
    writeFileSync(
      join(dir, "agent-secrets"),
      '#!/bin/sh\nwhile [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done\nshift\nexec "$@"\n',
      { mode: 0o700 }
    );
    writeFileSync(
      script,
      `import { captureCommand } from ${JSON.stringify(commands)};
Date.now = () => 1800000001000;
${updateOrigin ? 'process.env.DISPATCH_URL = "http://127.0.0.1:32111";' : ""}
const execute = (cmd) => captureCommand(cmd, {timeoutMs: 1000});
const run = async () => {
const results = [];
for (const command of [
  ["dispatch", "api", "--path", "/api/v1/issues/PROBE-1"],
  ["dispatch", "doc-edit", "--ref", "dispatch://PROBE/artifact/plain-md"],
  ["dispatch", "comment", "--ref", "dispatch://PROBE-1"],
  ["agent-secrets", "READER=DISPATCH_TOKEN", "--", "dispatch", "api", "--method=POST", "--path", "/api/v1/issues/PROBE-1/asks"],
  ["dispatch", "api", "--method", "GET", "--method", "POST", "--path", "/api/v1/issues/PROBE-1/comments"],
  ${wrapped ? '["/usr/bin/env", "dispatch", "comment", "--ref", "dispatch://PROBE-4"], ["agent-secrets", "READER=DISPATCH_TOKEN", "--", "/usr/bin/env", "dispatch", "comment", "--ref", "dispatch://PROBE-5"],' : ""}
  ${includeAdditionalWrites ? '["dispatch", "comment", "--ref", "dispatch://PROBE-2"], ["dispatch", "comment", "--ref", "dispatch://PROBE-3"],' : ""}
  ${indirectMethod ? '["dispatch", "api", "--method-file", "method.txt", "--path", "/api/v1/issues/PROBE-1/comments"], ["agent-secrets", "READER=DISPATCH_TOKEN", "--", "dispatch", "api", "--method-file=method.txt", "--path", "/api/v1/issues/PROBE-1/comments"],' : ""}
  ...${JSON.stringify(extraCommands)},
]) results.push((await execute(command)).code);
return results;
};
console.log(JSON.stringify(await run()));
`
    );
    const origin = isolated ? "http://127.0.0.1:32111" : "https://dispatch.example.invalid";
    const attestation = isolated ? attestDispatchFixture(dir, origin) : {};
    const child = Bun.spawnSync([process.execPath, script], {
      cwd: dir,
      env: {
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: state,
        FIXTURE_LOG: log,
        FIXTURE_ORIGINS: originsPath,
        ...attestation,
        DISPATCH_URL: updateOrigin ? "https://dispatch.example.invalid" : origin,
      },
    });
    expect(child.exitCode, child.stderr.toString()).toBe(0);
    const calls = readFileSync(log, "utf8").trimEnd().split("\n");
    const origins = readFileSync(originsPath, "utf8").trimEnd().split("\n");
    const codes = JSON.parse(child.stdout.toString());
    const journal = join(state, "legion", "owner-proxy", "reports.jsonl");
    const refusals = existsSync(journal)
      ? readFileSync(journal, "utf8")
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line))
      : [];
    return { calls, codes, origins, refusals };
  } finally {
    rmSync(dir, { recursive: true });
  }
}

test("the command boundary bars visible writes to an unattested Dispatch destination", async () => {
  const { calls, codes, refusals } = await fixture(false);
  expect(codes).toEqual([0, 0, 77, 77, 77]);
  expect(calls).toEqual([
    "api --path /api/v1/issues/PROBE-1",
    "doc-edit --ref dispatch://PROBE/artifact/plain-md",
  ]);
  expect(refusals).toMatchObject([
    { type: "destination_refused", destination: "dispatch://PROBE-1" },
    { type: "destination_refused", destination: "/api/v1/issues/PROBE-1/asks" },
    { type: "destination_refused", destination: "/api/v1/issues/PROBE-1/comments" },
  ]);
});

test("the same command boundary permits the explicit isolated comment and ask", async () => {
  const { calls, codes } = await fixture(true);
  expect(codes).toEqual([0, 0, 0, 0, 0]);
  expect(calls).toEqual([
    "api --path /api/v1/issues/PROBE-1",
    "doc-edit --ref dispatch://PROBE/artifact/plain-md",
    "comment --ref dispatch://PROBE-1",
    "api --method=POST --path /api/v1/issues/PROBE-1/asks",
    "api --method GET --method POST --path /api/v1/issues/PROBE-1/comments",
  ]);
});

test("attested command paths permit additional writes in the same five-minute window", async () => {
  const { calls, codes, refusals } = await fixture(true, true);
  expect(codes).toEqual([0, 0, 0, 0, 0, 0, 0]);
  expect(calls.slice(5)).toEqual([
    "comment --ref dispatch://PROBE-2",
    "comment --ref dispatch://PROBE-3",
  ]);
  expect(refusals).toEqual([]);
});

test("the subprocess uses the same updated origin that passed admission", async () => {
  const { codes, origins } = await fixture(true, false, true);
  expect(codes).toEqual([0, 0, 0, 0, 0]);
  expect(origins.slice(2)).toEqual([
    "http://127.0.0.1:32111",
    "http://127.0.0.1:32111",
    "http://127.0.0.1:32111",
  ]);
});

test("an unsupported wrapper cannot start a visible write directly or through the broker", async () => {
  const { calls, codes } = await fixture(false, false, false, true);
  expect(codes).toEqual([0, 0, 77, 77, 77, 77, 77]);
  expect(calls).toHaveLength(2);
});

test("the Dispatch command boundary refuses indirect method input before spawning", async () => {
  const { calls, codes } = await fixture(false, false, false, false, true);
  expect(codes).toEqual([0, 0, 77, 77, 77, 77, 77]);
  expect(calls).toEqual([
    "api --path /api/v1/issues/PROBE-1",
    "doc-edit --ref dispatch://PROBE/artifact/plain-md",
  ]);
});

test("only the exact Markdown round-trip POST runs without a report destination", async () => {
  const roundTrip = "/api/v1/markdown/round-trip";
  const fileRoundTrip = "/api/v1/markdown/file-round-trip";
  const { calls, codes, refusals } = await fixture(false, false, false, false, false, [
    ["dispatch", "api", "--method", "POST", "--path", roundTrip],
    ["dispatch", "api", "--method", "POST", "--path", fileRoundTrip],
    ["dispatch", "api", "--method", "PUT", "--path", roundTrip],
  ]);
  expect(codes).toEqual([0, 0, 77, 77, 77, 0, 77, 77]);
  expect(calls).toEqual([
    "api --path /api/v1/issues/PROBE-1",
    "doc-edit --ref dispatch://PROBE/artifact/plain-md",
    `api --method POST --path ${roundTrip}`,
  ]);
  expect(refusals.slice(-2)).toMatchObject([
    { type: "destination_refused", destination: fileRoundTrip },
    { type: "destination_refused", destination: roundTrip },
  ]);
});

test("the final methods classify their exact read-only path and visible issue or ask destination", () => {
  const post = (path: string) => [
    "dispatch",
    "api",
    "--method",
    "POST",
    "--path",
    path,
    "--body-file",
    "-",
  ];
  expect(dispatchVisibleDestination(post("/api/v2/markdown-round-trips"))).toBeUndefined();
  expect(dispatchVisibleDestination(post("/api/v2/markdown-round-trips?write=1"))).toBe(
    "/api/v2/markdown-round-trips"
  );
  expect(dispatchVisibleDestination(post("/api/v2/artifacts?issue=PROBE-7"))).toBe(
    "dispatch://PROBE-7"
  );
  expect(dispatchVisibleDestination(post("/api/v2/comments"), '{"issue":"PROBE-7"}')).toBe(
    "dispatch://PROBE-7"
  );
  expect(
    dispatchVisibleDestination(
      post("/api/v2/comments"),
      '{"ask":"843b4aec-2804-42a5-9459-c60603000001"}'
    )
  ).toBe("dispatch://ask/843b4aec-2804-42a5-9459-c60603000001");
  expect(dispatchVisibleDestination(post("/api/v2/comments"), "invalid")).toBe("/api/v2/comments");
});
