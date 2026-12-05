import { expect, test } from "bun:test";
import { LEGACY_LEGION_SKILLS, roleSkills } from "@legion/pi-shared/role-skills";
import { classifySession } from "./classify";
import { sessionSkills } from "./role-skills";

for (const profile of ["legacy", "rebuilt"] as const) {
  test(`a deployment-defined role keeps its claim identity under ${profile}`, () => {
    const session = classifySession({
      LEGION_ROLE: "code-checker",
      LEGION_TREE: "ACME-1",
      LEGION_ISSUE: "ACME-2",
      LEGION_ROLE_PROFILE: profile,
    });
    expect(session).toEqual({
      kind: "phase-worker",
      role: "code-checker",
      tree: "ACME-1",
      issue: "ACME-2",
    });
    const selected = sessionSkills(session, profile).skills;
    expect(selected.legion).toEqual(
      profile === "legacy" ? LEGACY_LEGION_SKILLS : roleSkills("implementer").legion
    );
    expect(selected.superpowers).toEqual([]);
    expect(selected["compound-engineering"]).toEqual([]);
  });
}
