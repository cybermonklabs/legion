import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;

test("learning evidence includes the first shadow answer after readiness and identifies an empty interval", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learning-evidence-"));
  try {
    const target = join(dir, "record.md");
    const config = join(dir, "owner-proxy.yaml");
    const ledger = openLedger(target);
    const readiness = "2026-01-01T10:00:00.000Z";
    const answerAt = "2026-01-01T10:01:00.000Z";
    const before = "2026-01-01T09:59:00.000Z";
    const readAt = "2026-01-02T10:00:00.000Z";
    const operator = { actor: "agent:fixture", session: "fixture" };
    await writeFile(
      config,
      `owner:\n  email: owner@example.test\n  github: example-owner\nmodel: example/model\nledger: ${target}\nreport_to: file:${join(dir, "reports.jsonl")}\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`
    );
    await ledger.append(newEntry({ ...operator, kind: "proxy", type: "wake", at: before }));
    const answer = await ledger.append(
      newEntry({
        ...operator,
        kind: "questions",
        type: "owner_answer",
        project: "SMOKE",
        item: "dispatch://SMOKE-297/ask/bf570c38-b5d4-41a9-a0cf-41a8e928f290",
        revision: null,
        mode: "shadow",
        at: answerAt,
        owner_answer: { selected: ["Hold"], at: answerAt },
      })
    );
    const later = await ledger.append(
      newEntry({ ...operator, kind: "proxy", type: "wake", at: readAt })
    );
    const read = (from: string) => {
      const result = Bun.spawnSync([
        process.execPath,
        cli,
        "--config",
        config,
        "learning-evidence",
        "--from",
        from,
      ]);
      if (result.exitCode !== 0)
        throw new Error(result.stderr.toString() || result.stdout.toString());
      return JSON.parse(result.stdout.toString());
    };
    expect(read(readiness)).toMatchObject({
      from: readiness,
      first_recorded_at: answerAt,
      last_recorded_at: readAt,
      status: "observed",
      entries: [answer, later],
    });
    expect(read("2026-01-03T00:00:00.000Z")).toMatchObject({
      status: "unknown",
      first_recorded_at: null,
      entries: [],
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
