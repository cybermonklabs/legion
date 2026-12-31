import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { writeJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";

const now = Date.now();
const judgedAt = new Date(now).toISOString();
const basis = { kind: "proxy", session: "fixture", actor: "fixture" };

test("judging records the instruction revision and retirement changes the current revision", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-instructions-"));
  try {
    const configPath = join(directory, "config.yaml");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "fixture@example.test", github: "fixture" },
        ledger: join(directory, "ledger.md"),
        report_to: `file:${join(directory, "reports.jsonl")}`,
        model: "fixture-model",
        instructions: "Keep the review small.",
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const config = loadConfig(configPath);
    const line = newEntry({
      ...basis,
      type: "principle_line",
      at: new Date(now - 1000).toISOString(),
      line: "Check the checksum before accepting a backup.",
      project: "LAB",
      answer_links: ["dispatch://LAB-1/ask/fixture"],
    });
    const retired = newEntry({
      ...basis,
      type: "principle_retired",
      at: new Date(now + 1000).toISOString(),
      principle_id: line.id,
      reason: "owner_rejected",
    });
    const judged = await writeJudgeInstructions(directory, config, "LAB", [line], judgedAt);
    expect(judged).toMatch(/^[0-9a-f]{64}$/);
    expect(await Bun.file(join(directory, "instructions.json")).text()).toContain(line.id);
    expect(await writeJudgeInstructions(directory, config, "LAB", [line, retired], judgedAt)).toBe(
      judged
    );
    const current = await writeJudgeInstructions(directory, config, "LAB", [line, retired]);
    expect(current).not.toBe(judged);
    const legacy = newEntry({
      ...basis,
      type: "principle_retired",
      at: retired.at,
      line_id: line.id,
    });
    expect(await writeJudgeInstructions(directory, config, "LAB", [line, legacy])).toBe(current);
    expect(await Bun.file(join(directory, "instructions.json")).text()).not.toContain(line.id);
  } finally {
    await rm(directory, { recursive: true });
  }
});
