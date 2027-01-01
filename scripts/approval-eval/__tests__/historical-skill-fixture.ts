import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

async function readJujutsu(repository: string, config: string, args: string[]) {
  const home = dirname(config);
  const child = Bun.spawn(["jj", ...args], {
    cwd: repository,
    env: {
      PATH: process.env.PATH,
      TMPDIR: process.env.TMPDIR,
      HOME: home,
      XDG_CONFIG_HOME: home,
      JJ_CONFIG: config,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [text, error, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code) throw new Error(`History fixture: jj ${args[0]} failed: ${error}`);
  return text;
}

export interface ArchivedSkillSnapshot {
  previousSkill: string;
  files: [string, string][];
}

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
    const run = (args: string[]) => readJujutsu(repository, config, args);
    const path = "skills/synthetic-policy";
    const skill = `---
name: synthetic-policy
description: A synthetic policy for previous-skill staging tests.
---

# Synthetic policy

Read references/decision-policy.md, then decide from the supplied evidence.
`;
    const reference = "# Decision policy\nUse the recorded decision and cite its source.\n";
    const otherPath = "skills/test-policy",
      otherSkill = "# Test policy\nUse the recorded owner decision.\n";
    await Promise.all([
      Bun.write(
        config,
        `[user]
name = "Approval eval fixture"
email = "fixture@example.invalid"

[debug]
commit-timestamp = "2026-01-01T00:00:00Z"
randomness-seed = 42
`
      ),
      Bun.write(join(repository, path, "SKILL.md"), skill),
      Bun.write(join(repository, path, "references/decision-policy.md"), reference),
      Bun.write(join(repository, otherPath, "SKILL.md"), otherSkill),
    ]);
    await run(["git", "init", "--colocate", repository]);
    const revision = (await run(["log", "-r", "@", "--no-graph", "-T", "commit_id"])).trim();
    return { repository, revision, path, skill, reference, otherPath, otherSkill };
  })();
  pending.set(root, result);
  return result;
}

export async function archivedSkillSnapshot(root: string): Promise<ArchivedSkillSnapshot> {
  const { repository, revision, path } = await historicalSkillFixture(root);
  const revset = `commit_id(${revision})`;
  const read = (...args: string[]) =>
    readJujutsu(repository, join(root, "jj-config.toml"), ["--ignore-working-copy", ...args]);
  const paths = (await read("file", "list", "-r", revset, path))
    .split("\n")
    .filter((file) => file.startsWith(`${path}/`));
  if (!paths.includes(`${path}/SKILL.md`)) throw new Error("The archived skill has no SKILL.md");
  const files = await Promise.all(
    paths.map(
      async (file): Promise<[string, string]> => [
        file,
        await read("file", "show", "-r", revset, file),
      ]
    )
  );
  return { previousSkill: `${revset}:${path}`, files };
}

if (import.meta.main) {
  const output = Bun.argv[2];
  if (!output) throw new Error("Expected the archive snapshot output path");
  const root = await mkdtemp(join(tmpdir(), "c8-history-"));
  try {
    await Bun.write(output, JSON.stringify(await archivedSkillSnapshot(root)));
  } finally {
    await rm(root, { recursive: true, force: true });
  }
}
