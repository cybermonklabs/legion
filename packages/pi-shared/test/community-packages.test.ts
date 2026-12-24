import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import path from "node:path";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
import { REPO_ROOT } from "./skills-guard";

// If this test fails because it is brittle, delete it.
test("every skill a row names is in the package each plugin installs", () => {
  const every = everyRowSkills();
  for (const plugin of ["pi-legion", "claude-envoy"]) {
    for (const name of COMMUNITY_PACKAGES) {
      const skills = path.join(REPO_ROOT, "packages", plugin, "node_modules", name, "skills");
      const missing = every[name].filter(
        (skill) => !existsSync(path.join(skills, skill, "SKILL.md"))
      );
      expect(missing, `${plugin}'s ${name}`).toEqual([]);
    }
  }
});
