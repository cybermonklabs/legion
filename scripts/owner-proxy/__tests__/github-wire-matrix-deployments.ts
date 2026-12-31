import {
  base,
  environment,
  item,
  job,
  jobProof,
  olderHead,
  origin,
  originalRun,
  pending,
  pinnedPreview,
  preview,
  repo,
  runHead,
  workflow,
  zip,
} from "./github-deployment-packet-fixture.ts";
import { routes } from "./github-deployment-packet-routes.ts";
import {
  addPagePair,
  type Case,
  fixtureTime,
  malformedEntry,
  owner,
  type Profile,
  type Reply,
  requiredReply,
} from "./github-wire-matrix-cases.ts";

const siblingRepo = "example/other-service";
const archive = `${base}/actions/artifacts/61/zip`;
const waiting = `${base}/actions/runs?status=waiting&per_page=100`;
const run = `${base}/actions/runs/40`;
const pendingPath = `${run}/pending_deployments`;
const order = `${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`;
const approvals = `${base}/actions/runs/41/approvals?per_page=100`;
const proofList = `${base}/deployments?sha=${runHead}&environment=sandbox&per_page=100`;
const statuses = `${base}/deployments/340/statuses?per_page=100`;
const jobs = `${run}/attempts/1/jobs?per_page=100`;
const prior = `${base}/deployments?environment=sandbox&per_page=100`;
const priorJob = `${base}/actions/jobs/849`;
const workflowFile = `${base}/contents/${workflow}?ref=${olderHead}`;
const signedActions = "https://results.actions.githubusercontent.com/artifact.zip?sig=fixture";
const signedAzure = "https://previewfixture.blob.core.windows.net/actions/artifact.zip?sig=fixture";
const named =
  "A named GitHub review event only runs code-owner review discovery and cannot queue a deployment judge.";
const nextRun = {
  ...originalRun,
  id: 41,
  run_number: 10,
  head_sha: olderHead,
  created_at: "2026-12-01T00:21:00Z",
  status: "completed",
  event: "push",
};
const gateRows = pending.map((gate) => ({
  ...gate,
  reviewers: [{ type: "User", reviewer: { login: owner } }],
}));

async function deploymentProfile(
  options: { artifact?: string; unpinned?: boolean; download?: string } = {}
) {
  const { artifact = "release-diff", unpinned, download = signedActions } = options;
  const fixture = routes(zip(unpinned ? preview : pinnedPreview));
  const originalArtifacts = fixture[`${run}/artifacts?name=release-diff&per_page=100`] as {
    artifacts: { name: string }[];
  };
  const responses = new Map<string, Reply>();
  for (const [path, value] of Object.entries(fixture)) {
    if (path !== `${run}/artifacts?name=release-diff&per_page=100`) {
      responses.set(
        path,
        value instanceof Response
          ? { status: value.status, body: new Uint8Array(await value.arrayBuffer()) }
          : { json: value }
      );
    }
  }
  const artifactPath = `${run}/artifacts?name=${artifact}&per_page=100`;
  responses.set(artifactPath, {
    json: {
      total_count: 1,
      artifacts: originalArtifacts.artifacts.map((row) => ({ ...row, name: artifact })),
    },
  });
  responses.set(waiting, { json: { total_count: 1, workflow_runs: [originalRun] } });
  responses.set(pendingPath, { json: gateRows });
  const archiveBody = requiredReply(responses, archive);
  responses.set(archive, { status: 302, headers: { location: download } });
  responses.set(download, archiveBody);
  const siblingDownload = "https://results.actions.githubusercontent.com/artifact.zip?sig=sibling";
  responses.set(
    siblingDownload,
    unpinned ? { body: new Uint8Array(await zip(pinnedPreview).arrayBuffer()) } : archiveBody
  );
  for (const [path, reply] of [...responses]) {
    if (!path.startsWith(base)) continue;
    const json = JSON.stringify(reply.json)?.replaceAll(repo, siblingRepo);
    const siblingPath = path.replace(base, `/repos/${siblingRepo}`);
    if (path === archive) {
      responses.set(siblingPath, { status: 302, headers: { location: siblingDownload } });
      continue;
    }
    responses.set(siblingPath, json === undefined ? reply : { ...reply, json: JSON.parse(json) });
  }
  return {
    options: {
      now: fixtureTime,
      kinds: { deployments: "shadow" as const, code_owner_reviews: "off" as const },
      github: {
        orgs: ["example"],
        teams: [],
        deploy_repositories: [
          { repository: siblingRepo, preview_artifact: artifact },
          artifact === "preview" ? repo : { repository: repo, preview_artifact: artifact },
        ],
      },
      projectRepositories: { WIRE: repo, SIBLING: siblingRepo },
    },
    responses,
    item: item.item,
    sibling: item.item.replace(repo, siblingRepo),
  } satisfies Omit<Profile, "malformed" | "receiptClue">;
}

function addPrior(responses: Map<string, Reply>) {
  responses.set(prior, {
    json: [{ id: 339, environment: "sandbox", sha: olderHead, created_at: "2026-12-01T00:01:00Z" }],
  });
  responses.set(`${base}/deployments/339/statuses?per_page=100`, {
    json: [
      {
        state: "success",
        creator: { login: "github-actions[bot]", type: "Bot" },
        environment: "sandbox",
        created_at: "2026-12-01T00:02:00Z",
        log_url: `${origin}/actions/runs/39/job/849`,
      },
    ],
  });
  responses.set(`${base}/actions/runs/39`, {
    json: {
      ...originalRun,
      id: 39,
      run_number: 8,
      status: "completed",
      head_sha: olderHead,
      created_at: "2026-12-01T00:01:00Z",
    },
  });
  responses.set(priorJob, {
    json: {
      id: 849,
      name: job,
      run_id: 39,
      run_attempt: 1,
      head_sha: olderHead,
      status: "completed",
      conclusion: "success",
      completed_at: "2026-12-01T00:02:00Z",
    },
  });
}

function configureGatePages(responses: Map<string, Reply>, target: string, later: boolean) {
  if (!later && target !== jobs) return;
  if (target === proofList) {
    const existing = requiredReply(responses, proofList).json as { id: number }[];
    const other = { ...existing[0], id: 500 };
    addPagePair(responses, proofList, [other], existing);
    responses.set(`${base}/deployments/500/statuses?per_page=100`, { json: [] });
  } else if (target === statuses) {
    const existing = requiredReply(responses, statuses).json;
    addPagePair(
      responses,
      statuses,
      [
        {
          state: "queued",
          environment: "sandbox",
          creator: { login: "fixture-user", type: "User" },
        },
      ],
      existing
    );
  } else {
    const existing = requiredReply(responses, jobs).json as { jobs: { id: number }[] };
    const other = { ...existing.jobs[0], id: 999, name: "Read-only validation" };
    if (later) {
      addPagePair(
        responses,
        jobs,
        { total_count: 3, jobs: [{ ...other, id: 998 }] },
        { total_count: 3, jobs: [other, ...existing.jobs] }
      );
    } else responses.set(jobs, { json: { total_count: 2, jobs: [other, ...existing.jobs] } });
  }
}

function addApprovalHistory(responses: Map<string, Reply>, later: boolean, fallback: boolean) {
  responses.set(order, { json: { total_count: 2, workflow_runs: [originalRun, nextRun] } });
  const approved = {
    state: "approved",
    environments: [environment],
    user: { login: "approver" },
    submitted_at: nextRun.created_at,
  };
  const unrelated = { ...approved, environments: [{ id: 6, name: "unrelated" }] };
  if (later) addPagePair(responses, approvals, [unrelated], [approved]);
  else responses.set(approvals, { json: [approved] });
  for (const [path, json] of Object.entries(jobProof(41, 851, olderHead, "completed")))
    responses.set(path, { json });
  if (fallback) {
    responses.set(`${base}/deployments?sha=${olderHead}&environment=sandbox&per_page=100`, {
      json: [],
    });
    const yaml = `jobs:\n  deploy:\n    name: ${job}\n    environment: sandbox\n`;
    responses.set(workflowFile, {
      json: {
        type: "file",
        path: workflow,
        encoding: "base64",
        size: yaml.length,
        content: Buffer.from(yaml).toString("base64"),
      },
    });
  }
}

const deployments: Case[] = [];
for (const url of [waiting, `${waiting}&page=2`, pendingPath]) {
  deployments.push({
    name: "deployment discovery",
    url,
    stage: "discovery",
    named,
    async profile() {
      const profile = await deploymentProfile();
      const { responses } = profile;
      if (url !== pendingPath) {
        const other = { ...originalRun, id: 44, run_number: 13, head_sha: olderHead };
        const entries = [other, originalRun];
        responses.set(`${base}/actions/runs/44/pending_deployments`, { json: [] });
        if (url.endsWith("page=2")) {
          const previous = { ...other, id: 43, run_number: 12 };
          addPagePair(
            responses,
            waiting,
            { total_count: 3, workflow_runs: [previous] },
            { total_count: 3, workflow_runs: entries }
          );
          responses.set(`${base}/actions/runs/43/pending_deployments`, { json: [] });
        } else responses.set(waiting, { json: { total_count: 2, workflow_runs: entries } });
      }
      return {
        ...profile,
        malformed: malformedEntry(
          requiredReply(responses, url),
          url === pendingPath ? undefined : "workflow_runs"
        ),
        receiptClue: /waiting deployments in example\/service|pending gates for example\/service/,
        absentWhenUnread: true,
        malformedSiblingQueued: true,
      };
    },
  });
}

for (const first of [proofList, statuses, jobs]) {
  for (const url of [first, `${first}&page=2`]) {
    deployments.push({
      name: "deployment gate proof",
      url,
      stage: "discovery",
      named,
      async profile() {
        const profile = await deploymentProfile();
        configureGatePages(profile.responses, first, url !== first);
        return {
          ...profile,
          malformed: malformedEntry(
            requiredReply(profile.responses, url),
            first === jobs ? "jobs" : undefined
          ),
          receiptClue: item.item,
          provedJob: 850,
        };
      },
    });
  }
}

for (const url of [order, `${order}&page=2`, approvals, `${approvals}&page=2`, workflowFile]) {
  deployments.push({
    name: "deployment ordering and newer gate",
    url,
    stage: "packet",
    named,
    async profile() {
      const profile = await deploymentProfile();
      const { responses } = profile;
      let malformed: Reply;
      if (url.startsWith(order)) {
        const other = { ...nextRun, path: ".github/workflows/unrelated.yml" };
        const entries = [other, originalRun];
        if (url !== order) {
          addPagePair(
            responses,
            order,
            { total_count: 3, workflow_runs: [{ ...other, id: 42, run_number: 11 }] },
            { total_count: 3, workflow_runs: entries }
          );
        } else responses.set(order, { json: { total_count: 2, workflow_runs: entries } });
        malformed = malformedEntry(requiredReply(responses, url), "workflow_runs");
      } else {
        addApprovalHistory(responses, url.endsWith("page=2"), url === workflowFile);
        malformed =
          url === workflowFile
            ? { json: { type: "symlink" } }
            : malformedEntry(requiredReply(responses, url));
      }
      return { ...profile, malformed, receiptClue: /order|approval|workflow|listing/i };
    },
  });
}

for (const artifact of ["release-diff", "preview"]) {
  const first = `${run}/artifacts?name=${artifact}&per_page=100`;
  for (const url of [first, `${first}&page=2`]) {
    deployments.push({
      name: `deployment ${artifact} artifacts`,
      url,
      stage: "packet",
      named,
      async profile() {
        const profile = await deploymentProfile({ artifact });
        const { responses } = profile;
        const original = requiredReply(responses, first).json as { artifacts: object[] };
        const unmatched = { ...original.artifacts[0], id: 77, name: "other-artifact" };
        const entries = [unmatched, ...original.artifacts];
        if (url !== first) {
          addPagePair(
            responses,
            first,
            { total_count: 3, artifacts: [{ ...unmatched, id: 76 }] },
            { total_count: 3, artifacts: entries }
          );
        } else responses.set(first, { json: { total_count: 2, artifacts: entries } });
        return {
          ...profile,
          malformed: malformedEntry(requiredReply(responses, url), "artifacts"),
          receiptClue: /artifact|preview/i,
        };
      },
    });
  }
}

const singletonProof: readonly (readonly [string, string, string?, RegExp?])[] = [
  ["current run", run],
  ["repository default branch", base],
  ["branch tip", `${base}/branches/main`],
  ["deployed file comparison", `${base}/compare/${olderHead}...${runHead}?per_page=100`, "files"],
  ["pulls associated with commit", `${base}/commits/${runHead}/pulls?per_page=100`, "rows"],
  ["prior deployment list", prior, "rows"],
  ["prior successful job", priorJob],
  ["archive API", archive, undefined, /artifact|preview|ZIP/i],
  ["Actions archive download", signedActions, undefined, /artifact|preview|ZIP/i],
  ["Azure Blob archive download", signedAzure, undefined, /artifact|preview|ZIP/i],
];
for (const [name, url, collection, clue] of singletonProof) {
  deployments.push({
    name: `deployment ${name}`,
    url,
    stage: "packet",
    named,
    async profile() {
      const unpinned = url === prior || url === priorJob;
      const download = url === signedAzure ? signedAzure : signedActions;
      const profile = await deploymentProfile({ unpinned, download });
      if (unpinned) addPrior(profile.responses);
      const malformed = collection
        ? malformedEntry(
            requiredReply(profile.responses, url),
            collection === "rows" ? undefined : collection
          )
        : url === archive || url === download
          ? { body: Uint8Array.of(255) }
          : { json: null };
      return {
        ...profile,
        malformed,
        receiptClue: clue ?? /deployment|preview|comparison/i,
        ...(url === download && { download: true as const, deadlineRead: archive }),
      };
    },
  });
}

export const deploymentCases = deployments;
