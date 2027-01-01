import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const owner = "owner@example.test";
const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const library = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const configText = (ledger: string, destination?: string) => `owner:
  email: ${owner}
  github: fixture-owner
model: example/model
ledger: ${ledger}
learning: propose
learning_to: dispatch://CASE-88
kinds:
  approvals: off
  questions: off
  code_owner_reviews: off
  deployments: off
${destination === undefined ? "" : `report_to: file:${destination}\n`}`;

function command(argv: string[], directory: string) {
  return Bun.spawn([process.execPath, ...argv], {
    env: {
      ...process.env,
      OMP_SESSION_ID: "fixture-report-guard",
      XDG_STATE_HOME: join(directory, "state"),
      PATH: `${directory}:${process.env.PATH}`,
      DISPATCH_URL: "http://127.0.0.1:1",
      T7_REPORT_FIXTURE_CALLS: join(directory, "dispatch-calls"),
    },
    stdout: "pipe",
    stderr: "pipe",
  });
}

test.each(["start", "daily-run"] as const)(
  "%s rejects a missing report_to before touching Dispatch or the ledger",
  async (entrypoint) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-report-guard-"));
    try {
      const ledger = join(directory, "ledger.md");
      const config = join(directory, "proxy.yaml");
      const before = "# 2026-12-30\n\n";
      await Promise.all([
        writeFile(ledger, before, { mode: 0o600 }),
        writeFile(config, configText(ledger), { mode: 0o600 }),
        writeFile(
          join(directory, "dispatch"),
          '#!/bin/sh\nprintf "%s\\n" "$*" >> "$T7_REPORT_FIXTURE_CALLS"\nexit 5\n',
          { mode: 0o700 }
        ),
      ]);
      const child = command([cli, entrypoint, "--config", config], directory);
      const [exit, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      expect(exit).not.toBe(0);
      expect(JSON.parse(stdout)).toMatchObject({ error: expect.stringContaining("report_to") });
      expect(stderr).toBe("");
      expect(await Bun.file(join(directory, "dispatch-calls")).exists()).toBe(false);
      expect(await Bun.file(ledger).text()).toBe(before);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("daily learning delivers a terminal read notice only to its configured file", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-report-file-"));
  const destination = join(directory, "notices.jsonl");
  const id = "331ed017-ac56-4ae6-9b40-65f4da98dd6b";
  const cutoff = "2026-12-29T23:00:00.000000Z";
  const path = `/api/v1/comments/${id}?as_of=${encodeURIComponent(cutoff)}`;
  const item = `dispatch://CASE-24/comment/${id}`;
  const healthy = "Keep a different fallback replica available.";
  try {
    await withDailyLearningFixture(
      async (fixture) => {
        await fixture.update({
          events: [
            {
              id: 12,
              at: "2026-12-29T23:00:00Z",
              commentAt: cutoff,
              text: "Missing words",
              excerpt: "Missing",
            },
            { id: 13, at: "2026-12-29T23:01:00Z", text: healthy },
          ],
          missingRead: { path, once: true },
          modelFault: "empty",
        });
        const result = await fixture.run();
        expect(result.exitCode, result.stderr).toBe(0);
        const state = await fixture.read();
        expect(state.requests?.some(({ argv }) => argv.includes(path))).toBe(true);
        expect(state.missingRead).toBeUndefined();
        expect(state.modelInputs).toEqual([[healthy]]);
        expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual([
          expect.objectContaining({ item, required_read: path }),
        ]);
        const notices = (await Bun.file(destination).text())
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(notices).toEqual([
          expect.objectContaining({
            failure: expect.objectContaining({
              item,
              type: "cannot_judge",
              message: expect.stringContaining(path),
            }),
          }),
        ]);
        expect(await fixture.reports()).toEqual([]);
        expect(state.calls.filter((call) => call.startsWith("POST "))).toEqual([]);
      },
      "propose",
      false,
      true,
      { reportTo: `file:${destination}` }
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("daily learning replays a report ledger append without repeating its durable file notice", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-report-replay-"));
  try {
    const ledger = join(directory, "ledger.md");
    const config = join(directory, "proxy.yaml");
    const destination = join(directory, "notices.jsonl");
    await writeFile(config, configText(ledger, destination), { mode: 0o600 });
    const imports = (name: string) => JSON.stringify(new URL(`${name}.ts`, library).href);
    const program = `
import { loadConfig } from ${imports("config")};
import { newEntry } from ${imports("entry")};
import { dailyReadKey } from ${imports("learning-daily-history-read")};
import { runDailyLearning } from ${imports("learning-daily")};
import { openLedger } from ${imports("ledger")};
const config = loadConfig(${JSON.stringify(config)});
const destination = ${JSON.stringify(destination)};
const ledger = openLedger(config.ledger);
const day = "2026-12-30";
const item = "dispatch://CASE-88/ask/861ed017-ac56-4ae6-9b40-000000000000";
const read = "/api/v1/asks/861ed017-ac56-4ae6-9b40-000000000000";
const reason = "Dispatch answered 404 for " + read;
const key = dailyReadKey(config.owner.email, item, 341, read);
const proxy = { kind: "proxy", actor: "agent:fixture", session: "fixture", mode: "shadow" };
await ledger.append(newEntry({ ...proxy, type: "learning_day", state: "final", day, revision: day,
  item: "dispatch://owner-proxy/daily-learning", arrived: day + "T00:10:00Z", learning_owner: config.owner.email,
  learning_issue: "CASE-88", edits: [], draft_edits: [] }));
await ledger.append(newEntry({ ...proxy, type: "verdict", state: "verdict", item, project: "CASE", revision: 341,
  verdict: "cannot_judge", required_read: read, cannot_judge_reason: reason, failure_key: key }));
const interrupted = new Error("Interrupted after fsync and before the report ledger append");
const cutLedger = { ...ledger, async append(row, options) {
  if (row.type === "report" && (await Bun.file(destination).text()).includes(reason)) throw interrupted;
  return ledger.append(row, options);
}};
try {
  await runDailyLearning(config, cutLedger, day);
  throw new Error("The interruption did not fire");
} catch (error) {
  if (error !== interrupted) throw error;
}
const before = (await ledger.readDays()).filter(({ type }) => type === "report");
const saved = await Bun.file(destination).text();
await runDailyLearning(config, ledger, day);
const after = (await ledger.readDays()).filter(({ type }) => type === "report");
console.log(JSON.stringify({ key, saved, before, after, final: await Bun.file(destination).text() }));`;
    const child = command(["-e", program], directory);
    const [exit, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(exit, stderr).toBe(0);
    const { key, saved, before, after, final } = JSON.parse(stdout);
    expect(JSON.parse(saved)).toMatchObject({ failure: { key, type: "cannot_judge" } });
    expect(before).toEqual([]);
    expect(final).toBe(saved);
    expect(after).toEqual([
      expect.objectContaining({ failure_key: key, delivery_file_written: true }),
    ]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
