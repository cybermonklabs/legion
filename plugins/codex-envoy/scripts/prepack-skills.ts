/**
 * Prepack transform for codex-envoy: runs after fronted-pack-skills.sh
 * stages raw copies into skills/.
 *
 * Applies the codexSkill transform to each staged skill, so skills with
 * disable-model-invocation: true get the Codex-native policy
 * (agents/openai.yaml with allow_implicit_invocation: false and interface
 * metadata), and that field is removed from the SKILL.md front matter.
 *
 * On failure, restores the staged skills to the fronted-pack-skills.sh
 * state (--restore) so the working tree is not left with a partial
 * transform.
 */

import { execSync } from "node:child_process";
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { codexSkill } from "../../../packages/claude-envoy/scripts/build";

const pluginRoot = resolve(import.meta.dir, "..");
const skillsDir = join(pluginRoot, "skills");
const restoreScript = resolve(pluginRoot, "..", "..", "scripts", "fronted-pack-skills.sh");

function restore(): void {
  try {
    execSync(`bash ${JSON.stringify(restoreScript)} --restore`, {
      cwd: pluginRoot,
      stdio: "inherit",
    });
  } catch {
    // best effort
  }
}

// The shared script has already staged the fronted skills into skills/.
// Apply the codexSkill transform to each.
try {
  for (const name of readdirSync(skillsDir)) {
    if (name === ".gitkeep") continue;
    const skillFile = join(skillsDir, name, "SKILL.md");
    const source = readFileSync(skillFile, "utf8");
    const { skill, openaiYaml } = codexSkill(name, source);
    if (skill !== source) {
      writeFileSync(skillFile, skill);
      chmodSync(skillFile, 0o644);
    }
    if (openaiYaml !== null) {
      const agents = join(skillsDir, name, "agents");
      mkdirSync(agents, { recursive: true });
      chmodSync(agents, 0o755);
      const openaiFile = join(agents, "openai.yaml");
      writeFileSync(openaiFile, openaiYaml);
      chmodSync(openaiFile, 0o644);
    }
  }
} catch (error) {
  restore();
  throw error;
}
