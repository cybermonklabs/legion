import {
  base,
  date,
  jobProof,
  olderHead,
  originalRun,
  pending,
  pinnedPreview,
  prHead,
  repo,
  reviewPatch,
  runHead,
  zip,
} from "./github-deployment-packet-fixture.ts";

function filePatch(patch: string) {
  return {
    filename: "service.txt",
    status: "modified",
    additions: patch.split("\n").filter((line) => line.startsWith("+")).length,
    deletions: patch.split("\n").filter((line) => line.startsWith("-")).length,
    patch,
  };
}

export function comparison(
  from: string,
  commits: { sha: string; parents: { sha: string }[] }[],
  patch: string
) {
  return {
    base_commit: { sha: from },
    merge_base_commit: { sha: from },
    status: "ahead",
    ahead_by: commits.length,
    behind_by: 0,
    total_commits: commits.length,
    commits,
    files: [filePatch(patch)],
  };
}

export function addPriorMerge(
  table: Record<string, unknown>,
  first: string,
  finalPatch: string,
  netPatch = "@@ -1 +1 @@\n-before\n+current"
) {
  const firstCommit = { sha: first, parents: [{ sha: olderHead }] };
  const finalCommit = { sha: runHead, parents: [{ sha: first }] };
  table[`${base}/compare/${olderHead}...${runHead}?per_page=100`] = comparison(
    olderHead,
    [firstCommit, finalCommit],
    netPatch
  );
  table[`${base}/compare/${olderHead}...${first}?per_page=100`] = comparison(
    olderHead,
    [firstCommit],
    reviewPatch
  );
  table[`${base}/compare/${first}...${runHead}?per_page=100`] = comparison(
    first,
    [finalCommit],
    finalPatch
  );
  table[`${base}/commits/${first}/pulls?per_page=100`] = [{ number: 5 }];
  const earlierPRHead = "e".repeat(40);
  table[`${base}/pulls/5`] = {
    ...(table[`${base}/pulls/4`] as object),
    number: 5,
    merge_commit_sha: first,
    head: { sha: earlierPRHead },
  };
  table[`${base}/pulls/5/reviews?per_page=100`] = [
    {
      id: 78,
      state: "APPROVED",
      user: { login: "owner" },
      commit_id: earlierPRHead,
      submitted_at: "2026-12-01T00:05:00Z",
    },
  ];
  table[`${base}/compare/${olderHead}...${earlierPRHead}?per_page=100`] = comparison(
    olderHead,
    [{ sha: earlierPRHead, parents: [{ sha: olderHead }] }],
    reviewPatch
  );
  table[`${base}/issues/5/comments?per_page=100`] = [];
  table[`${base}/pulls/5/comments?per_page=100`] = [];
  table[`${base}/compare/${first}...${prHead}?per_page=100`] = comparison(
    first,
    [{ sha: prHead, parents: [{ sha: first }] }],
    finalPatch
  );
}

export function routes(archive = zip(pinnedPreview)) {
  const table: Record<string, unknown> = {
    [`${base}/actions/runs/40`]: originalRun,
    [`${base}/actions/runs/40/pending_deployments`]: pending,
    [`${base}/actions/runs/40/artifacts?name=release-diff&per_page=100`]: {
      total_count: 1,
      artifacts: [
        {
          id: 61,
          expired: false,
          name: "release-diff",
          workflow_run: { id: 40, head_sha: runHead },
          created_at: "2026-12-01T00:20:00Z",
        },
      ],
    },
    [`${base}/actions/artifacts/61/zip`]: archive,
    [`${base}/contents/ARCHITECTURE.md?ref=${runHead}`]: new Response(
      "## Design principles\n- Deploy only reviewed changes.\n"
    ),
    [`${base}/contents/.github/ARCHITECTURE.md?ref=${runHead}`]: new Response(null, {
      status: 404,
    }),
    [`${base}/contents/.github/workflows/ARCHITECTURE.md?ref=${runHead}`]: new Response(null, {
      status: 404,
    }),
    [`${base}/git/commits/${runHead}`]: { sha: runHead, committer: { date } },
    [base]: { default_branch: "main" },
    [`${base}/branches/main`]: { name: "main", commit: { sha: runHead } },
    [`${base}/compare/${olderHead}...${runHead}?per_page=100`]: comparison(
      olderHead,
      [{ sha: runHead, parents: [{ sha: olderHead }] }],
      reviewPatch
    ),
    [`${base}/commits/${runHead}/pulls?per_page=100`]: [{ number: 4 }],
    [`${base}/pulls/4`]: {
      number: 4,
      merged: true,
      merge_commit_sha: runHead,
      merged_at: date,
      author_association: "MEMBER",
      user: { login: "proposer" },
      body: "Take the fast path, please.",
      head: { sha: prHead },
      base: { ref: "main", repo: { full_name: repo } },
      changed_files: 1,
    },
    [`${base}/pulls/4/reviews?per_page=100`]: [
      {
        id: 77,
        state: "APPROVED",
        user: { login: "owner" },
        commit_id: prHead,
        submitted_at: "2026-12-01T00:07:00Z",
        body: "I checked both changed lines.",
      },
    ],
    [`${base}/compare/${olderHead}...${prHead}?per_page=100`]: comparison(
      olderHead,
      [{ sha: prHead, parents: [{ sha: olderHead }] }],
      reviewPatch
    ),
    [`${base}/issues/4/comments?per_page=100`]: [
      { id: 80, user: { login: "proposer" }, body: "Ship it now." },
    ],
    [`${base}/pulls/4/comments?per_page=100`]: [],
    [`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`]: {
      total_count: 1,
      workflow_runs: [originalRun],
    },
    ...jobProof(40, 850, runHead),
  };
  return table;
}
