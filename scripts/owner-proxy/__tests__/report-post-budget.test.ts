import { afterEach, beforeEach, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url).pathname;
const interval = 5 * 60_000;
const window = Math.floor(Date.now() / interval);
const pinned = window * interval + 1000;
const script = `import { captureCommand } from ${JSON.stringify(`${lib}commands.ts`)};
import { DispatchDestinationRefused } from ${JSON.stringify(`${lib}dispatch-visible-write.ts`)};
import { postLearningCreate } from ${JSON.stringify(`${lib}learning-dispatch-create.ts`)};
import { claimReportPost } from ${JSON.stringify(`${lib}report-post-budget.ts`)};
const [clock, attempts, mode, name] = process.argv.slice(2);
Date.now = () => Number(clock);
if (mode === "race") {
  process.send("ready");
  await Bun.stdin.text();
}
if (mode === "learning") {
  for (let slot = 0; slot < 3; slot++) {
    const reservation = await claimReportPost({ destination: "dispatch://PROBE-1" });
    if (!reservation.sent) throw Error("Fixture report slot unavailable");
  }
  const sendEdit = () => postLearningCreate(
    "/api/v1/artifacts/11111111-1111-4111-8111-111111111111/edits",
    { key: "owner-proxy:" + "a".repeat(64), ref: "dispatch://PROBE/artifact/spec-probe-md",
      operation: "learning_daily_edit" },
    { summary: "Apply the selected edit." }
  );
  const edit = await sendEdit();
  const ask = await postLearningCreate(
    "/api/v1/issues/PROBE-1/asks",
    { key: "owner-proxy:" + "b".repeat(64), ref: "dispatch://PROBE-1",
      operation: "learning_daily_ask" },
    { question: "Which edits do you approve?" }
  );
  process.env.DISPATCH_URL = "http://127.0.0.1:32112";
  try {
    await sendEdit();
    throw Error("The keyed edit accepted a different Dispatch origin");
  } catch (error) {
    if (!(error instanceof DispatchDestinationRefused)) throw error;
  }
  console.log(JSON.stringify([edit.status === "receipt" ? 0 : 1, ask.status === "receipt" ? 0 : 1]));
  process.exit(0);
}
const command = ["dispatch", "comment", "--ref", "dispatch://PROBE-1", "--body-file", "-"];
const results = [];
for (let i = 0; i < Number(attempts); i++) {
  const result = await captureCommand(command, { timeoutMs: 10000, stdin: name + "-" + i });
  results.push(result.code);
  if (result.code !== 0 && result.code !== 78) console.error(result.stderr);
}
console.log(JSON.stringify(results));
`;
const holderScript = `import { claimReportPost } from ${JSON.stringify(`${lib}report-post-budget.ts`)};
Date.now = () => Number(process.argv[2]);
const { sent } = await claimReportPost({ destination: "dispatch://PROBE-1" });
if (!sent) throw Error("Fixture holder did not get a reservation");
process.send("ready");
await Bun.stdin.text();
`;
let dir = "";

beforeEach(() => {
  dir = mkdtempSync(join(tmpdir(), "owner-proxy-post-budget-"));
  writeFileSync(join(dir, "posts.log"), "");
  writeFileSync(join(dir, "claim.ts"), script);
  writeFileSync(join(dir, "reserve.ts"), holderScript);
  writeFileSync(
    join(dir, "dispatch"),
    `#!/bin/sh\nprintf '%s\\n' "$(cat)" >> "$DIR/posts.log"\nif [ "$1" = api ]; then printf '%s\\n' '{"status":"created","receipt":{"id":"learning-fixture"}}'; fi\n`,
    { mode: 0o700 }
  );
});
afterEach(() => rmSync(dir, { recursive: true, force: true }));

function start(name: string, attempts: number, mode = "spawn", clock = pinned) {
  const ready = Promise.withResolvers<void>();
  const file = mode === "reserve" ? "reserve.ts" : "claim.ts";
  const child = Bun.spawn(
    [process.execPath, join(dir, file), `${clock}`, `${attempts}`, mode, name],
    {
      ipc: () => ready.resolve(),
      env: {
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: dir,
        DIR: dir,
        ...attestDispatchFixture(dir, "http://127.0.0.1:32111"),
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return {
    child,
    ready: () =>
      Promise.race([
        ready.promise,
        child.exited.then((code) => {
          throw new Error(`${name} exited ${code} before it was ready`);
        }),
      ]),
  };
}

async function finish(child: Bun.Subprocess<"pipe", "pipe", "pipe">) {
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code !== 0 || stderr) throw new Error(`claim exited ${code}: ${stdout}${stderr}`);
  return JSON.parse(stdout) as number[];
}

const claim = (...args: Parameters<typeof start>) => finish(start(...args).child);
const posted = () => readFileSync(join(dir, "posts.log"), "utf8").split("\n").filter(Boolean);
const journal = (type: string) =>
  readFileSync(join(dir, "legion", "owner-proxy", "reports.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line))
    .filter((row) => row.type === type);

test("the report ceiling leaves a keyed learning edit and ask eligible", async () => {
  expect(await claim("learning", 0, "learning")).toEqual([0, 0]);
  expect(posted().map((body) => JSON.parse(body))).toEqual([
    { summary: "Apply the selected edit." },
    { question: "Which edits do you approve?" },
  ]);
});

test("separate processes share three spawn-gate posts and publish one final overflow count", async () => {
  expect(await claim("review", 2)).toEqual([0, 0]);
  expect(await claim("report", 3)).toEqual([0, 78, 78]);
  expect(await claim("notice", 1)).toEqual([78]);
  expect(posted()).toEqual(["review-0", "review-1", "report-0"]);
  expect(journal("report_post_refused")).toMatchObject([
    { window, body: "report-1" },
    { window, body: "report-2" },
    { window, body: "notice-0" },
  ]);
  expect(await claim("later", 4, "spawn", pinned + interval)).toEqual([0, 0, 0, 78]);
  expect(posted().slice(3).sort()).toEqual([
    "3 additional owner proxy Dispatch posts were omitted in the previous reporting window.",
    "later-0",
    "later-1",
    "later-2",
  ]);
  expect(journal("report_posts_omitted")).toMatchObject([{ window, count: 3 }]);
}, 90_000);

test("racing processes claim exactly three posts under the shared lock", async () => {
  const names = Array.from({ length: 8 }, (_, index) => `racer-${index}`);
  const racers = names.map((name) => start(name, 1, "race"));
  try {
    await Promise.all(racers.map((racer) => racer.ready()));
    for (const racer of racers) racer.child.stdin.end();
    const results = (await Promise.all(racers.map((racer) => finish(racer.child))))
      .flat()
      .sort((a, b) => a - b);
    expect(results).toEqual([0, 0, 0, 78, 78, 78, 78, 78]);
    const refused = journal("report_post_refused").map((row) => row.body);
    expect([...posted(), ...refused].sort()).toEqual(names.map((name) => `${name}-0`).sort());
  } finally {
    for (const { child } of racers) if (child.exitCode === null) child.kill("SIGKILL");
    await Promise.all(racers.map(({ child }) => child.exited));
  }
}, 90_000);

test("a process killed after reservation keeps its slot and the next window is fresh", async () => {
  const holder = start("holder", 0, "reserve");
  try {
    await holder.ready();
    expect(await claim("during", 3)).toEqual([0, 0, 78]);
  } finally {
    holder.child.kill("SIGKILL");
    await holder.child.exited;
  }
  expect(holder.child.signalCode).toBe("SIGKILL");
  expect(await claim("after", 1)).toEqual([78]);
  expect(await claim("next", 4, "spawn", pinned + interval)).toEqual([0, 0, 0, 78]);
  expect(posted()).not.toContain("holder-0");
  expect(journal("report_posts_omitted")).toMatchObject([{ window, count: 2 }]);
  expect(journal("report_post_refused")).toMatchObject([
    { window, body: "during-2" },
    { window, body: "after-0" },
    { window: window + 1, body: "next-3" },
  ]);
}, 90_000);
