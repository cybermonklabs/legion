import { mkdir } from "node:fs/promises";
import { join } from "node:path";

interface HistoricalSkillFixture {
  repository: string;
  revision: string;
  path: string;
  skill: string;
  reference: string;
  otherPath: string;
  otherSkill: string;
}
const pending = new Map<string, Promise<HistoricalSkillFixture>>();

export function historicalSkillFixture(root: string): Promise<HistoricalSkillFixture> {
  const existing = pending.get(root);
  if (existing) return existing;
  const result = (async () => {
    const repository = join(root, "repository"),
      config = join(root, "jj-config.toml");
    await mkdir(repository, { recursive: true });
    await Bun.write(
      config,
      '[user]\nname = "Approval eval fixture"\nemail = "fixture@example.invalid"\n'
    );
    const run = async (args: string[]) => {
      const child = Bun.spawn(["jj", ...args], {
        cwd: repository,
        env: { ...process.env, JJ_CONFIG: config },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [text, error, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      if (code) throw new Error(`History fixture: jj ${args[0]} failed: ${error}`);
      return text.trim();
    };
    await run(["git", "init", "--colocate", repository]);
    const path = "skills/synthetic-policy";
    const skill = `---
name: synthetic-policy
description: A synthetic policy for previous-skill staging tests.
---

# Synthetic policy

Read references/decision-policy.md, then decide from the supplied evidence.
`;
    const reference = "# Decision policy\nUse the recorded decision and cite its source.\n";
    await Bun.write(join(repository, path, "SKILL.md"), skill);
    await Bun.write(join(repository, path, "references/decision-policy.md"), reference);
    const otherPath = "skills/test-policy",
      otherSkill = "# Test policy\nUse the recorded owner decision.\n";
    await Bun.write(join(repository, otherPath, "SKILL.md"), otherSkill);
    await run(["commit", "-m", "Add historical skill fixtures"]);
    const revision = await run(["log", "-r", "@-", "--no-graph", "-T", "commit_id"]);
    return { repository, revision, path, skill, reference, otherPath, otherSkill };
  })();
  pending.set(root, result);
  return result;
}
