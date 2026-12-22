import { expect, test } from "bun:test";
import { WORKSPACE_RECREATED_VARIABLE, workspaceRecreatedNotice } from "./workspace-recreated";

test("a launcher that recreated the workspace earns a notice naming the issue's branch", () => {
  const notice = workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: "true" }, "LEGION-43");
  expect(notice?.content).toContain("legion/LEGION-43");
  expect(notice?.id).toMatch(/^[0-9a-f-]{36}$/);
});

// The daemon keeps no copy of a workspace, so the notice never says that work which was not pushed
// came back, nor that nothing unpushed was lost.
test("the notice never says that work which was not pushed was kept, nor that none was lost", () => {
  const notice = workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: "true" }, "LEGION-43");
  const content = notice?.content ?? "";
  expect(content).not.toContain("put back");
  expect(content).not.toContain("saved");
  expect(content).not.toContain("as you left them");
  expect(content).not.toContain("holds nothing that was not pushed");
  expect(content).toContain("work you had not pushed is gone");
});

// An older launcher's restored marker does not change a recreated-workspace notice.
test("the legacy restored variable does not change the notice", () => {
  const current = workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: "true" }, "LEGION-43");
  const legacy = workspaceRecreatedNotice(
    { [WORKSPACE_RECREATED_VARIABLE]: "true", LEGION_WORKSPACE_RESTORED: "true" },
    "LEGION-43"
  );
  expect(current).toBeDefined();
  expect(legacy?.content).toBe(current?.content);
});

// The id is what a host tells this process's copies of the notice by, so two notices never share
// one.
test("each notice carries an id of its own", () => {
  const environment = { [WORKSPACE_RECREATED_VARIABLE]: "true" };
  const first = workspaceRecreatedNotice(environment, "LEGION-43");
  const second = workspaceRecreatedNotice(environment, "LEGION-43");
  expect(first?.id).not.toBe(second?.id);
});

test("a launcher that recreated nothing says nothing, and only `true` is recreated", () => {
  expect(workspaceRecreatedNotice({}, "LEGION-43")).toBeUndefined();
  for (const value of ["", "false", "TRUE", "1"]) {
    expect(
      workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: value }, "LEGION-43")
    ).toBeUndefined();
  }
});
