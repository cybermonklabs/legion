import { expect, test } from "bun:test";
import { roleSkills } from "@legion/pi-shared/role-skills";
import { classifySession } from "./classify";
import { sessionSkills } from "./role-skills";

// If this test fails because it is brittle, delete it.
test("a role of an issue's plan keeps its identity and receives worker skills", () => {
  const session = classifySession({
    LEGION_ROLE: "code-checker",
    LEGION_TREE: "ACME-1",
    LEGION_ISSUE: "ACME-2",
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

test("a role of a plan is told its step's type and takes that type's row", () => {
  const session = classifySession({
    LEGION_ROLE: "prober",
    LEGION_TREE: "ACME-1",
    LEGION_ISSUE: "ACME-2",
    LEGION_ROLE_TYPE: "testing",
  });
  expect(session).toEqual({
    kind: "phase-worker",
    role: "prober",
    tree: "ACME-1",
    issue: "ACME-2",
    type: "testing",
  });
  expect(sessionSkills(session)).toEqual({ key: "tester", skills: roleSkills("tester") });
});
