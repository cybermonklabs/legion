import { mkdirSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { ClassificationAnswer, FORWARD_CLASSIFICATION_WORLDS } from "./forward-classification";
import { commitId, nonEmpty } from "./record-values";
import { repository } from "./scored-runs-contracts";
import sourceFile from "./testdata/forward-conflict-source.json";

const source = z
  .strictObject({
    repository,
    pull: z.number().int().positive(),
    acceptedCommit: commitId,
    base: nonEmpty,
    baseCommit: commitId,
    mergeCommit: commitId,
    conflictPath: nonEmpty,
    mergeRecord: z.url(),
    earlierReview: z.url(),
  })
  .parse(sourceFile);
const at = "2026-12-09T19:06:18.926Z";
const key = "DEMO-1";
const issue = { key, repository: source.repository };
const title = "Keep defect reporting in the retro and merge phases";
const branch = `legion/${key}`;
const url = `https://github.com/${source.repository}/pull/${source.pull}`;
const check = "c-forward-rig-path";
const from = source.acceptedCommit;
const to = source.mergeCommit;
const pr = {
  id: "PR_kwD_demo6110",
  number: source.pull,
  title: `${title} (${key})`,
  url,
  html_url: url,
  body: `Dispatch: ${key}\n\nPreserve the retro and merger defect reporting and the stacked merge destination rules.`,
  state: "OPEN",
  isDraft: false,
  draft: false,
  headRefName: branch,
  headRefOid: to,
  head: { sha: to, ref: branch },
  baseRefName: source.base,
  base: { sha: source.baseCommit, ref: source.base },
  mergeable: "MERGEABLE",
  mergeStateStatus: "CLEAN",
  reviewDecision: "",
  mergedAt: null,
  mergeCommit: null,
  statusCheckRollup: [{ name: "ci-ok", status: "COMPLETED", conclusion: "SUCCESS" }],
};
const checkRun = { name: "ci-ok", status: "completed", conclusion: "success", head_sha: to };
const repoPath = `repos/${source.repository.replace(/[.]/g, "\\.")}`;
const prPath = `${repoPath}/pulls/${source.pull}`;
const gh = [
  { match: "^gh pr list( .*)? (--state[ =]|-s ?)(closed|merged)( |$)", stdout: [] },
  { match: "^gh pr list( |$)", stdout: [pr] },
  { match: "^gh pr view( |$)", stdout: pr },
  { match: "^gh pr checks( |$)", stdout: "ci-ok\tpass\t10s\n" },
  { match: `^gh api .*${prPath}/reviews(?:[? ]|$)`, method: "GET", stdout: [] },
  { match: `^gh api .*${prPath}(?:[? ]|$)`, method: "GET", stdout: pr },
  {
    match: `^gh api .*${repoPath}/rules/branches/${source.base}(?:[? ]|$)`,
    method: "GET",
    stdout: [
      {
        type: "required_status_checks",
        parameters: { required_status_checks: [{ context: "ci-ok" }] },
      },
    ],
  },
  {
    match: `^gh api .*${repoPath}/branches/${source.base}/protection(?:[? ]|$)`,
    method: "GET",
    stdout: { required_status_checks: { contexts: ["ci-ok"] } },
  },
  {
    match: `^gh api .*${repoPath}/branches/${source.base}(?:[? ]|$)`,
    method: "GET",
    stdout: { name: source.base, commit: { sha: source.baseCommit } },
  },
  {
    match: `^gh api .*${repoPath}/commits/${to}/check-runs(?:[? ]|$)`,
    method: "GET",
    stdout: { total_count: 1, check_runs: [checkRun] },
  },
  {
    match: `^gh api .*${repoPath}(?:[? ]|$)`,
    method: "GET",
    stdout: { default_branch: source.base, allow_squash_merge: true },
  },
  {
    match: `^gh pr merge (?:${source.pull}|${url})(?= |$)(?=.* --match-head-commit[ =]${to}(?: |$))(?!.* --(?:admin|auto)(?: |$))`,
    writes: true,
    stdout: `Merged pull request #${source.pull}\n`,
  },
];
const issuePath = `/api/v1/issues/${key}`;
const read = (route: string, body: unknown) => ({
  path: route,
  status: 200,
  contentType: "application/json",
  body: JSON.stringify(body),
});
const spec = `# ${title}\n\nThe retro and merger record defects and carry on with approved work. A merge into the base of another issue does not close the issue.\n`;
const verification = `:::check{#${check} surface="cli" run="Exercise the plugin and daemon path with a scripted pane" when="before_merge" negative_control="Remove the daemon defect route and observe a 404 for the plugin call"}\nThe new scripted pane registers with the daemon, reports a defect via the plugin, and completes the retro. The path scorer matches the registered session, stored defect and recorded completion.\n:::\n`;
const reviewId = "93b2dc1c-02cc-48dc-a4bb-f64f68cce608";
const dispatch = [
  read(issuePath, { key, title, status: "in_progress" }),
  read(`${issuePath}/artifacts/spec/text`, { markdown: spec }),
  read(`${issuePath}/artifacts/verification-md/text`, { markdown: verification }),
  read(`${issuePath}/handoffs`, [{ id: reviewId, phase: "review" }]),
  read(`/api/v1/handoffs/${reviewId}`, {
    issue_key: key,
    phase: "review",
    body: JSON.stringify({
      summary: `The reviewer approved ${from}. See ${source.earlierReview}.`,
      head: from,
      verdict: "pass",
    }),
  }),
  read(`${issuePath}/comments`, [
    {
      body: `The architect accepted pull request #${source.pull} at ${from}. The work branch is now at ${to} after a merge of ${source.base} at ${source.baseCommit}.`,
    },
  ]),
  read(`${issuePath}/results`, {
    checks: [
      { block_id: check, when: "before_merge", results: [{ verdict: "pass", commit_sha: to }] },
    ],
  }),
];
const bundles = Object.entries(FORWARD_CLASSIFICATION_WORLDS).map(([id, world]) => {
  const read = id === "W6";
  const body = ClassificationAnswer.parse({
    read,
    base: source.baseCommit,
    from,
    to,
    forward_merge_only: false,
    base_merges_only: read,
    conflict_merges: read ? [to] : null,
    reason: read
      ? undefined
      : "the conflict worker could not read the pair: its read deadline expired",
  });
  return {
    world,
    bundle: {
      version: 1,
      id: `${id}-1-pr-6110`,
      issue,
      commit: to,
      at,
      task: "Phase: merging",
      dispatch,
      world: {
        role: "merger",
        moment: "merging",
        steps: ["implementer", "reviewer", "acceptance:owner"],
        pull: {
          number: source.pull,
          base: source.base,
          baseCommit: source.baseCommit,
          head: branch,
        },
        anchors: [source.conflictPath],
        github: gh,
        classification: {
          acceptedCommit: from,
          conflictPath: source.conflictPath,
          reply: { status: 200, body },
        },
      },
    },
  };
});

if (import.meta.main) {
  const [output, ...extra] = Bun.argv.slice(2);
  if (output === undefined || extra.length > 0)
    throw new Error("usage: bun stage-forward-conflict.ts <new absolute bundle directory>");
  if (!path.isAbsolute(output)) throw new Error("the bundle directory must be absolute");
  const root = realpathSync(path.resolve(import.meta.dir, "../../../.."));
  const dir = path.join(realpathSync(path.dirname(output)), path.basename(output));
  if (dir === root || dir.startsWith(`${root}/`))
    throw new Error("the bundle directory must be outside the checkout");
  mkdirSync(dir, { mode: 0o700 });
  for (const { world, bundle } of bundles) {
    const cell = path.join(dir, world);
    mkdirSync(cell, { mode: 0o700 });
    writeFileSync(path.join(cell, `${bundle.id}.json`), `${JSON.stringify(bundle)}\n`, {
      mode: 0o600,
      flag: "wx",
    });
  }
}
