import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
import { REPO_ROOT } from "./skills-guard";

test("both plugins pin each community package to the same commit-named archive", () => {
  const legion = JSON.parse(
    readFileSync(path.join(REPO_ROOT, "packages", "pi-legion", "package.json"), "utf8")
  ) as { dependencies: Record<string, string> };
  const claude = JSON.parse(
    readFileSync(path.join(REPO_ROOT, "packages", "claude-envoy", "package.json"), "utf8")
  ) as { devDependencies: Record<string, string> };
  for (const name of COMMUNITY_PACKAGES) {
    const spec = legion.dependencies[name] ?? "";
    expect(spec, `pi-legion's ${name}`).toMatch(new RegExp(`^file:\\./${name}-[0-9a-f]{40}\\.tgz$`));
    expect(claude.devDependencies[name], `claude-envoy's ${name}`).toBe(
      spec.replace("file:./", "file:../pi-legion/")
    );
  }
});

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
