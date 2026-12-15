import { expect, test } from "bun:test";
import { roleSkills } from "@legion/pi-shared/role-skills";
import { classifySession } from "./classify";
import { sessionSkills } from "./role-skills";

for (const profile of [undefined, "legacy", "rebuilt"] as const) {
  test(`a deployment-defined role keeps its identity and rebuilt skills with ${profile ?? "no profile"}`, () => {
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
    const selected = sessionSkills(session).skills;
    expect(selected.legion).toEqual(roleSkills("implementer").legion);
    expect(selected.superpowers).toEqual([]);
    expect(selected["compound-engineering"]).toEqual([]);
  });
}

test("a sub-owner keeps its claim role and receives its declared role's skills", () => {
  for (const ownerRole of ["architect", "tester"] as const) {
    const session = classifySession({
      LEGION_ROLE: "sub-owner",
      LEGION_OWNER_ROLE: ownerRole,
      LEGION_TREE: "ACME-1",
      LEGION_ISSUE: "ACME-2",
    });
    expect(session).toEqual({ kind: "phase-worker", role: "sub-owner", ownerRole, tree: "ACME-1", issue: "ACME-2" });
    expect(sessionSkills(session).skills).toEqual(roleSkills(ownerRole));
  }
  expect(() => classifySession({
    LEGION_ROLE: "sub-owner", LEGION_TREE: "ACME-1", LEGION_ISSUE: "ACME-2",
  })).toThrow("LEGION_OWNER_ROLE");
});
