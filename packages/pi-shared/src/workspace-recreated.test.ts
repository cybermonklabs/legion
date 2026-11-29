import { expect, test } from "bun:test";
import { noticeFields } from "@legion/test-fixtures/notice-fields";
import { WORKSPACE_RECREATED_VARIABLE, workspaceRecreatedNotice } from "./workspace-recreated";

test("a launcher that recreated the workspace earns a notice naming the issue's branch", () => {
  const notice = workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: "true" }, "REPO-43");
  expect(noticeFields(notice?.content ?? "")).toEqual({
    notice: "workspace recreated",
    issue: "REPO-43",
    branch: "legion/REPO-43",
  });
  expect(notice?.id).toMatch(/^[0-9a-f-]{36}$/);
});

// The words that say unpushed work was kept, which the notice never says: the daemon keeps no copy
// of a workspace.
const KEPT = [
  "put back",
  "saved",
  "restored",
  "as you left them",
  "holds nothing that was not pushed",
] as const;

// So the notice never says that work which was not pushed came back. Not even an older launcher
// that still sets LEGION_WORKSPACE_RESTORED earns another field.
test("the notice never says that work which was not pushed was kept", () => {
  for (const environment of [
    { [WORKSPACE_RECREATED_VARIABLE]: "true" },
    { [WORKSPACE_RECREATED_VARIABLE]: "true", LEGION_WORKSPACE_RESTORED: "true" },
  ]) {
    const content = workspaceRecreatedNotice(environment, "REPO-43")?.content ?? "";
    expect(Object.keys(noticeFields(content))).toEqual(["notice", "issue", "branch"]);
    for (const kept of KEPT) expect(content).not.toContain(kept);
  }
});

// The id is what a host tells this process's copies of the notice by, so two notices never share
// one.
test("each notice carries an id of its own", () => {
  const environment = { [WORKSPACE_RECREATED_VARIABLE]: "true" };
  const first = workspaceRecreatedNotice(environment, "REPO-43");
  const second = workspaceRecreatedNotice(environment, "REPO-43");
  expect(first?.id).not.toBe(second?.id);
});

test("a launcher that recreated nothing says nothing, and only `true` is recreated", () => {
  expect(workspaceRecreatedNotice({}, "REPO-43")).toBeUndefined();
  for (const value of ["", "false", "TRUE", "1"]) {
    expect(
      workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: value }, "REPO-43")
    ).toBeUndefined();
  }
});
