import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
const issue = "dispatch://LAB-9";
const ownerSession = "00000000-0000-4000-8000-000000000001";

async function probe(code: string) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-report-recovery-"));
  try {
    const origin = attestDispatchFixture(directory, "http://127.0.0.1:1");
    await writeFile(
      join(directory, "dispatch"),
      '#!/bin/sh\nprintf "sent\\n" >> "$XDG_STATE_HOME/posted"\nprintf \'{"id":"unexpected"}\\n\'\n',
      { mode: 0o700 }
    );
    const child = Bun.spawnSync([process.execPath, "--eval", code], {
      env: {
        ...process.env,
        ...origin,
        PATH: `${directory}:${process.env.PATH}`,
        XDG_STATE_HOME: directory,
        OMP_SESSION_ID: ownerSession,
      },
    });
    expect(child.exitCode, child.stderr.toString()).toBe(0);
    return JSON.parse(child.stdout.toString());
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

const fileSetup = `
import { mkdir, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { runReportPath } from ${JSON.stringify(join(lib, "run-report-file.ts"))};
const path = runReportPath();
await mkdir(dirname(path), { recursive: true, mode: 0o700 });
`;

test.each(["invalid JSON", "invalid checkpoint"] as const)(
  "a malformed report line (%s) is preserved and reported once while valid siblings finish",
  async (damage) => {
    const result = await probe(`
${fileSetup}
import { deliverFailure } from ${JSON.stringify(join(lib, "failure-report.ts"))};
import { WakeState } from ${JSON.stringify(join(lib, "wake-state.ts"))};
import { retryWakeReports } from ${JSON.stringify(join(lib, "wake-reports.ts"))};

const now = new Date();
const config = {
  owner: { email: "owner@example.com", github: "owner" },
  ledger: join(process.env.XDG_STATE_HOME, "ledger.md"),
  report_to: ${JSON.stringify(issue)},
};
const malformed = ${JSON.stringify(damage)} === "invalid JSON"
  ? "{broken middle line"
  : JSON.stringify({
      type: "report",
      delivery_scope: JSON.stringify([config.owner.email, config.owner.github, config.ledger, process.env.DISPATCH_URL, config.report_to]),
      delivery_key: "broken-report-checkpoint",
      delivery_body: "This body cannot be replayed without a complete checkpoint",
      failure: { type: "missed_event", message: "No valid arrival" },
    });
const original = '{"type":"fixture_before"}\\n' + malformed + '\\n{"type":"fixture_after"}\\n';
await writeFile(path, original, { mode: 0o600 });
const sent = [];
let id = 0;
const state = new WakeState({
  config, now, records: [], sources: [], alwaysAsk: [], session: process.env.OMP_SESSION_ID,
  append: async (fields) => ({ ...fields, id: String(++id), at: now.toISOString() }),
  report: (failure, previous) => deliverFailure(config, failure, undefined, async (delivery) => {
    sent.push(delivery.body);
    return "receipt-" + sent.length;
  }, previous),
});
await state.report({ type: "missed_event", key: "fixture-missed-event", item: "LAB-3", message: "A valid sibling report" });
let recoveryError;
try {
  await retryWakeReports(state);
  await retryWakeReports(state);
} catch (error) {
  recoveryError = String(error);
}
const text = await Bun.file(path).text();
const diagnostics = text.split("\\n").filter((line) => {
  try {
    return JSON.parse(line)?.type === "report_row_unreadable";
  } catch {
    return false;
  }
}).length;
console.log(JSON.stringify({ sent, recoveryError, preserved: text.startsWith(original), diagnostics }));
`);
    expect(result.recoveryError).toBeUndefined();
    expect(result.preserved).toBe(true);
    expect(result.sent).toEqual([
      expect.stringContaining("A valid sibling report"),
      expect.stringMatching(/reports\.jsonl.*line 2/i),
    ]);
    expect(result.diagnostics).toBe(1);
  }
);

test("an unreadable create attempt journal never admits a new POST", async () => {
  const result = await probe(`
${fileSetup}
import { sendFailure } from ${JSON.stringify(join(lib, "failure-delivery.ts"))};
const damaged = '{"type":"dispatch_create_st';
const journal = path + '.dispatch-creates.jsonl';
await writeFile(journal, damaged, { mode: 0o600 });
let error;
try {
  await sendFailure({ channel: "comment", issue: ${JSON.stringify(issue)}, key: "fixture:previous-attempt", body: "A previously attempted report" });
} catch (caught) {
  error = String(caught);
}
console.log(JSON.stringify({ error, posted: await Bun.file(join(process.env.XDG_STATE_HOME, "posted")).exists(), checkpoint: await Bun.file(journal).text(), damaged }));
`);
  expect(result.posted).toBe(false);
  expect(result.checkpoint).toBe(result.damaged);
  expect(result.error).toContain("create");
});

test("a committed create is reported once across old and new journal formats", async () => {
  const result = await probe(`
${fileSetup}
import { appendRunReportOnce as appendOnce } from ${JSON.stringify(join(lib, "run-report-file.ts"))};
const failureType = "dispatch_committed_unattributed";
const historical = { type: failureType, failure_key: "old" };
const unrelated = { type: "report", kind: "proxy", state: "unknown", failure_type: "read", failure_key: "new" };
await writeFile(path, [historical, unrelated].map((row) => JSON.stringify(row) + "\\n").join(""), { mode: 0o600 });
const report = { type: "report", kind: "proxy", state: "committed_unattributed", failure_type: failureType };
await appendOnce({ ...report, failure_key: "old" });
await Promise.all([appendOnce({ ...report, failure_key: "new" }), appendOnce({ ...report, failure_key: "new" })]);
console.log(JSON.stringify((await Bun.file(path).text()).trim().split("\\n").map((line) => JSON.parse(line))));
`);
  expect(
    result.map((row: { failure_key: string; state?: string }) => [
      row.failure_key,
      row.state ?? null,
    ])
  ).toEqual([
    ["old", null],
    ["new", "unknown"],
    ["new", "committed_unattributed"],
  ]);
});

test("a restarted report comment keeps the original body, key, and session", async () => {
  const result = await probe(`
${fileSetup}
import { dispatchCreateAttempt } from ${JSON.stringify(join(lib, "dispatch-create-attempt.ts"))};
import { dispatchCreateStore } from ${JSON.stringify(join(lib, "run-report-file.ts"))};
const route = "/api/v1/issues/FIXTURE-9/comments";
const identity = { origin: process.env.DISPATCH_URL, path: route, key: "fixture-comment" };
const rows = [
  { ...identity, type: "dispatch_create_attempt", session: process.env.OMP_SESSION_ID,
    body: { body: "Review this wake failure." } },
  { ...identity, type: "dispatch_create_started", at: Date.now() },
];
await writeFile(path + ".dispatch-creates.jsonl",
  rows.map((row) => JSON.stringify(row) + "\\n").join(""), { mode: 0o600 });
process.env.OMP_SESSION_ID = "00000000-0000-4000-8000-000000000002";
const replay = await dispatchCreateAttempt(route, identity.key, {
  body: "Changed configuration.",
}, undefined, undefined, undefined, dispatchCreateStore);
console.log(JSON.stringify({ body: replay.body, key: replay.key, actor: replay.actor }));
`);
  expect(result).toEqual({
    body: { body: "Review this wake failure." },
    key: "fixture-comment",
    actor: { kind: "session", id: ownerSession },
  });
});
