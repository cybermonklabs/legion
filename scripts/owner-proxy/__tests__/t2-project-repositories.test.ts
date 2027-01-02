import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { readProjectRepositories } from "../../../skills/owner-proxy/scripts/lib/lifecycle-projects.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const source = new URL(
  "../../../skills/owner-proxy/scripts/lib/lifecycle-projects.ts",
  import.meta.url
).href;

function project(key: string, defaultRepository?: string) {
  return {
    key,
    name: key,
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
    created_at: "2026-12-01T12:00:00Z",
    ...(defaultRepository && { default_repository: defaultRepository }),
  };
}

async function readProjects(firstPage: unknown, secondPage: unknown) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-projects-v2-"));
  try {
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
case "$*" in
  'api --path /api/v2/projects?limit=200') printf '%s\\n' "$FIRST_PAGE" ;;
  'api --path /api/v2/projects?limit=37&page_token=abc%2B123') printf '%s\\n' "$SECOND_PAGE" ;;
  *) printf 'Unexpected route: %s\\n' "$*" >&2; exit 88 ;;
esac
`,
      { mode: 0o700 }
    );
    return await runInPrivateJudgeWorker<Record<string, string>>(
      `import { readProjectRepositories } from ${JSON.stringify(source)};
parentPort.postMessage(await readProjectRepositories());`,
      privateJudgeEnvironment(directory, {
        FIRST_PAGE: JSON.stringify(firstPage),
        SECOND_PAGE: JSON.stringify(secondPage),
      })
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

const firstPage = {
  items: [project("ALPHA", "example/alpha"), project("OTHER")],
  total: 2,
  next: "/api/v2/projects?limit=37&page_token=abc%2B123",
};

test("the project repository map includes every page of the final project list", async () => {
  expect(
    await readProjects(firstPage, {
      items: [project("ZETA", "example/zeta")],
      total: 3,
      next: null,
    })
  ).toEqual({ ALPHA: "example/alpha", ZETA: "example/zeta" });
});

test("a project page without a continuation field cannot supply a repository map", async () => {
  await expect(readProjects({ items: firstPage.items, total: 2 }, null)).rejects.toThrow(
    "list of project repositories"
  );
});

test("the injected project reader never follows a continuation to a different resource", async () => {
  const paths: string[] = [];
  await expect(
    readProjectRepositories(async (path) => {
      paths.push(path);
      return {
        body: { ...firstPage, next: "/api/v2/issues?page_token=wrong" },
        headers: new Headers(),
      };
    })
  ).rejects.toThrow("Invalid Dispatch project continuation");
  expect(paths).toEqual(["/api/v2/projects?limit=200"]);
});
