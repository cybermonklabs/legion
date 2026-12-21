import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  WORKSPACE_AFTER_RELEASE,
  WORKSPACE_RECREATED_VARIABLE,
  workspaceRecreatedNotice,
} from "./workspace-recreated";

test("a launcher that recreated the workspace earns a notice naming the issue's branch", () => {
  const notice = workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: "true" }, "LEGION-43");
  expect(notice?.content).toContain("legion/LEGION-43");
  expect(notice?.id).toMatch(/^[0-9a-f-]{36}$/);
});

/** The daemon's account of a workspace after an idle release: the data file its wake task embeds
 * (`WorkspaceAfterRelease`, packages/daemon/internal/workflow/wake.go), whose one line ends in a
 * newline the text does not carry. */
function daemonWorkspaceAfterRelease(): string {
  const repoRoot = path.resolve(import.meta.dir, "../../..");
  const file = path.join(repoRoot, "packages/daemon/internal/workflow/workspace-after-release.txt");
  return readFileSync(file, "utf8").replace(/\n$/u, "");
}

// After a release the role gets the daemon's wake task and this notice. Both carry the text from
// the daemon's data file, so the two channels cannot diverge.
test("the notice says of the workspace what the daemon's wake task says, in the same words", () => {
  const daemon = daemonWorkspaceAfterRelease();
  expect(daemon.length).toBeGreaterThan(0);
  expect(WORKSPACE_AFTER_RELEASE).toBe(daemon);
  const notice = workspaceRecreatedNotice({ [WORKSPACE_RECREATED_VARIABLE]: "true" }, "LEGION-43");
  expect(notice?.content).toContain(daemon);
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
