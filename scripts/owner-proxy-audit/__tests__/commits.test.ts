import { expect, test } from "bun:test";
import {
  auditHarness,
  COMMITS,
  type CommitRow,
  E_A,
  SHADOW,
  shadowArgs,
} from "./fixtures/graph-items-audit.ts";

const { run, repo, writeRuns, writeSnapshot } = auditHarness();

test("check-shadow fails naming a commit with the session prefix", async () => {
  const planted: CommitRow = {
    sha: "3333333333333333333333333333333333333333",
    commit: {
      message: `record put questions/a.md\n\nSession: owner-proxy.graph_items.${E_A}\n`,
      committer: { date: "2026-12-10T02:00:00Z" },
    },
  };
  const state = writeRuns();
  const fromGithub = await run(shadowArgs(state, writeSnapshot()), {
    commits: [...COMMITS, planted],
    records: SHADOW,
  });
  expect(fromGithub.output).toContain(
    `FAIL: commit ${planted.sha} at 2026-12-10T02:00:00Z holds "Session: owner-proxy.graph_items."`
  );
  expect(fromGithub.code).toBe(1);

  // The same check over a repository on disk, whose third commit is a write of the kind.
  const fromGit = await run(shadowArgs(state, writeSnapshot(), ["--git-dir", repo.dir]), {
    records: SHADOW,
  });
  expect(fromGit.output).toContain(`FAIL: commit ${repo.kindCommit} at`);
  expect(fromGit.output).toContain("commits read: 3");
  expect(fromGit.code).toBe(1);
});

test("check-shadow fails naming a commit whose session line names no entry of the kind", async () => {
  const unlisted: CommitRow = {
    sha: "5555555555555555555555555555555555555555",
    commit: {
      message: "record put questions/a.md\n\nSession: owner-proxy.graph_items.no-entry\n",
      committer: { date: "2026-12-10T03:30:00Z" },
    },
  };
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    commits: [...COMMITS, unlisted],
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: commit ${unlisted.sha} at 2026-12-10T03:30:00Z holds "Session: owner-proxy.graph_items."`
  );
  expect(r.code).toBe(1);
});
