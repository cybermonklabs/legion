import { expect, test } from "bun:test";
import { openOwnWorkPull } from "../staging-run";

const repo = "sjawhar/legion-smoke";
const branch = "legion/SNTEST-1.work";
const commit = "a".repeat(40);
const driver = "sjawhar-agent[bot]";
const run = {
  target: {
    mode: "single-node",
    dispatch: "http://127.0.0.1:8090",
    project: "SNTEST",
    repo,
    github: "https://api.github.com",
  },
  issue: "SNTEST-1",
  title: "[staging-run test-author-pass fixture]",
  branches: [],
  pulls: [],
  captured: false,
};

test.each([
  { baseBranch: undefined, expected: "main" },
  { baseBranch: "fixtures/review", expected: "fixtures/review" },
])(
  "opens the recorded pushed head as the proof driver on $expected",
  async ({ baseBranch, expected }) => {
    const calls: { method: string; path: string; body: unknown }[] = [];
    const response = {
      number: 12,
      user: { login: driver },
      head: { sha: commit, ref: branch, repo: { full_name: repo } },
      base: { ref: expected, repo: { full_name: repo } },
    };
    const call = async (
      _target: typeof run.target,
      path: string,
      method = "GET",
      body?: unknown
    ) => {
      calls.push({ method, path, body });
      if (calls.length === 1) return { default_branch: "main" };
      if (calls.length === 2) return { ref: `refs/heads/${branch}`, object: { sha: commit } };
      return response;
    };
    const configured = { ...run, target: { ...run.target, baseBranch } };
    await expect(openOwnWorkPull(configured, branch, commit, driver, call)).resolves.toEqual(
      response
    );
    expect(calls.filter(({ method }) => method !== "GET")).toEqual([
      {
        method: "POST",
        path: `repos/${repo}/pulls`,
        body: {
          title: "test: independent work SNTEST-1",
          body: "Dispatch: SNTEST-1",
          head: branch,
          base: expected,
          draft: false,
        },
      },
    ]);
  }
);

test("refuses a foreign branch or a moved head before requesting a write", async () => {
  const calls: { method: string; path: string }[] = [];
  const call = async (_target: typeof run.target, path: string, method = "GET") => {
    calls.push({ method, path });
    if (calls.length === 1) return { default_branch: "main" };
    return { ref: `refs/heads/${branch}`, object: { sha: "b".repeat(40) } };
  };
  await expect(openOwnWorkPull(run, "legion/OTHER-2.work", commit, driver, call)).rejects.toThrow(
    "fixture branch"
  );
  expect(calls).toHaveLength(0);
  await expect(openOwnWorkPull(run, branch, commit, driver, call)).rejects.toThrow("pushed head");
  expect(calls.map(({ method }) => method)).toEqual(["GET", "GET"]);
});
