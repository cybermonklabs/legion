/**
 * Prepack for codex-envoy: stage fronted skills via the shared script,
 * then apply the codexSkill transform so disable-model-invocation skills
 * get the Codex-native policy (openai.yaml with allow_implicit_invocation).
 *
 * postpack (--restore) delegates to the shared script, which removes
 * the staged copies and restores .gitkeep.
 */
import { readdirSync, readFileSync, writeFileSync, mkdirSync } from "node:fs"
import { join, resolve } from "node:path"
import { codexSkill } from "../../../packages/claude-envoy/scripts/build"

const pluginRoot = resolve(import.meta.dir, "..")
const skillsDir = join(pluginRoot, "skills")

// The shared script has already staged the fronted skills into skills/
// (called from the shell wrapper). Apply the codexSkill transform to each.
for (const name of readdirSync(skillsDir)) {
  if (name === ".gitkeep") continue
  const skillFile = join(skillsDir, name, "SKILL.md")
  let source: string
  try {
    source = readFileSync(skillFile, "utf8")
  } catch {
    continue
  }
  const { skill, openaiYaml } = codexSkill(name, source)
  if (skill !== source) writeFileSync(skillFile, skill)
  if (openaiYaml !== null) {
    const agents = join(skillsDir, name, "agents")
    mkdirSync(agents, { recursive: true })
    writeFileSync(join(agents, "openai.yaml"), openaiYaml)
  }
}
