import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { prepareJudgeInputs } from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import { writeJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";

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

test("judges in the same project receive only lessons for their own repository", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-repository-lesson-"));
  try {
    const configPath = join(directory, "config.yaml");
    const ledger = join(directory, "ledger.md");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "fixture@example.test", github: "fixture" },
        ledger,
        model: "fixture-model",
        kinds: {
          approvals: "off",
          code_owner_reviews: "shadow",
          deployments: "off",
          questions: "shadow",
        },
      })
    );
    const config = loadConfig(configPath);
    const line = newEntry({
      ...basis,
      type: "principle_line",
      project: "LAB",
      line: "Verify that backups restore.",
    });
    const plan = newEntry({
      ...basis,
      type: "principle_target",
      project: "LAB",
      principle_id: line.id,
      publication_id: line.id,
      target: { kind: "github", repo: "example/one", path: "ARCHITECTURE.md" },
    });
    for (const [kind, repository, expected] of [
      ["code_owner_reviews", "Example/One", [line.id]],
      ["code_owner_reviews", "example/two", []],
      ["questions", "example/one", [line.id]],
      ["questions", "example/two", []],
    ] as const) {
      const issue = "LAB-2";
      const item =
        kind === "questions"
          ? `dispatch://${issue}/ask/c31b9371-5ac2-4949-b333-64b7ea1d6f06`
          : `https://github.com/${repository}/pull/1`;
      const work = {
        kind,
        item,
        project: "LAB",
        entry_id: null,
        revision: null,
        arrived: new Date().toISOString(),
        free_at: null,
        mode: "shadow" as const,
        packetDir: directory,
      };
      await writeFile(
        join(directory, "facts.json"),
        JSON.stringify({
          item: { ...work, ...(kind === "questions" ? { issue } : { repository }) },
          facts: {
            subject:
              kind === "questions" ? DISPATCH_QUESTION_SUBJECT : "Should this release proceed?",
            evidence: [
              { link: `dispatch://${issue}`, text: JSON.stringify({ resolved_repo: repository }) },
            ],
          },
          withheld: [],
        })
      );
      await prepareJudgeInputs(
        directory,
        {
          work,
          configPath,
          ledger,
          checkout: directory,
          started: work.arrived,
          session: "fixture",
          standalone: true,
        },
        config,
        [line, plan]
      );
      const instructions = await Bun.file(join(directory, "instructions.json")).json();
      expect(instructions.learned.map((entry: { id: string }) => entry.id)).toEqual(expected);
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
