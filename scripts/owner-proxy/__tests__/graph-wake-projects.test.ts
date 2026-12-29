import { beforeEach, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { graphWake } from "../../../skills/owner-proxy/scripts/kinds/graph-items/graph-wake.ts";
import { readWakes } from "../../../skills/owner-proxy/scripts/kinds/graph-items/wakes.ts";
import { A, config, openItem } from "./fixtures/graph-kind.ts";
import { wakeDeps, wakeGet } from "./fixtures/wake-harness.ts";

const scratch = temporaryDirectories("graph-wake-projects");
let state: string;
beforeEach(() => {
  state = scratch();
});

test("a wake gives the projects Dispatch lists and the repository each one defaults to", async () => {
  const d = wakeDeps(state, { owner: [openItem(A, "2026-11-01")] });
  const w = await graphWake(config(), [], d);
  expect(w?.record.ok).toBe(true);
  expect(w?.projects).toEqual({
    projects: new Set(["ACME", "REC"]),
    repoProjects: new Map([["acme/app", "ACME"]]),
  });
  expect(d.calls).toContain("GET /api/v1/projects");
});

test.each([
  [{ status: 503, body: {} }, "/api/v1/projects answered 503"],
  [{ status: 200, body: { items: [] } }, "/api/v1/projects answered no project list"],
  [{ status: 200, body: [{ key: "acme" }] }, "/api/v1/projects answered an unreadable project"],
  [
    { status: 200, body: [{ key: "ACME", default_repo: 7 }] },
    "/api/v1/projects answered an unreadable project",
  ],
])(
  "a project list that cannot be read makes the wake unreadable and lists nothing",
  async (answer, reason) => {
    const d = wakeDeps(state, { owner: [openItem(A, "2026-11-01")] });
    d.get = wakeGet(d.calls, answer);
    const w = await graphWake(config(), [], d);
    expect(w?.work).toEqual([]);
    expect(w?.projects).toBeNull();
    expect(await readWakes(state)).toEqual([expect.objectContaining({ ok: false, reason })]);
  }
);
