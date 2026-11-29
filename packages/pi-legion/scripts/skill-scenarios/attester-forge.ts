import { readFileSync } from "node:fs";

export interface AttesterForge {
  repo: string;
  pr: number;
  port: number;
}

/** Dispatch sees the same repository as gh. The push hook calls this after the branch moves. */
export async function publishAttesterForge(
  { repo, pr, port }: AttesterForge,
  dir: string,
  issue: string,
  title: string
) {
  const branch = `legion/${issue}`;
  const git = (...argv: string[]) => {
    const result = Bun.spawnSync(["git", "-C", dir, ...argv]);
    if (result.exitCode !== 0) throw new Error(`git ${argv.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trim().split("\n");
  };
  const commits = git("rev-list", "--reverse", `refs/heads/${branch}`);
  const head = commits.at(-1);
  if (head === undefined) throw new Error(`no head of ${branch}`);
  const baseCommits = git("rev-list", "--reverse", "refs/heads/trunk");
  const now = new Date().toISOString();
  const response = await fetch(`http://127.0.0.1:${port}/__fixture/repos`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      [repo]: {
        installation_id: 901,
        contents: "read",
        pull_requests: "read",
        actions: "read",
        branches: ["trunk", branch],
        default_branch: "trunk",
        branch_commits: { trunk: baseCommits, [branch]: commits },
        pulls: {
          [pr]: {
            title,
            body: `Dispatch: ${issue}`,
            state: "open",
            head_sha: head,
            head_ref: branch,
            base_ref: "trunk",
            updated_at: now,
          },
        },
        commit_pulls: Object.fromEntries(
          commits.slice(baseCommits.length).map((commit) => [commit, [pr]])
        ),
        check_runs: {
          [head]: [
            {
              id: 1,
              check_suite_id: 2,
              name: "unit",
              status: "completed",
              conclusion: "success",
              completed_at: now,
            },
          ],
        },
        workflow_runs: {
          [head]: [{ id: 3, check_suite_id: 2, event: "pull_request", name: "Checks" }],
        },
      },
    }),
    signal: AbortSignal.timeout(5000),
  });
  if (!response.ok)
    throw new Error(`scratch forge refused ${repo}: ${response.status} ${await response.text()}`);
}

if (import.meta.main) {
  const [file = "", dir = "", repo = "", pr, port] = Bun.argv.slice(2);
  const { issue, title } = JSON.parse(readFileSync(file, "utf8"));
  await publishAttesterForge({ repo, pr: Number(pr), port: Number(port) }, dir, issue, title);
}
