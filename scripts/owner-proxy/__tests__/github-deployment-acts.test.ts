import { expect, test } from "bun:test";
import {
  prepareGitHubAct,
  verifyGitHubAct,
  verifyGitHubUndo,
} from "../../../skills/owner-proxy/scripts/kinds/github/acts.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ActContext, PreparedAct } from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const repo = "example/service";
const path = "/repos/example/service";
const base = "https://github.com/example/service/actions/runs";
const text = "Approve this run.\n\nOwner proxy act intent (judge session).";
const oldItem = `${base}/41#environment-8`;
const newItem = `${base}/42#environment-8`;
const actionPath = `${path}/actions/runs/41/pending_deployments`;
const created = "2026-12-01T00:00:00Z";
const later = "2026-12-01T00:01:00Z";
const oldSha = "a".repeat(40);
const newSha = "b".repeat(40);
const workflow = ".github/workflows/deploy.yml";
const environment = { id: 8, name: "stage", created_at: created };
const oldRevision = {
  run_id: 41,
  run_attempt: 1,
  head: oldSha,
  environment_id: 8,
  environment: "stage",
  workflow_file: workflow,
  job_id: 821,
  job_name: "Deploy",
};
const newRevision = { ...oldRevision, run_id: 42, head: newSha, job_id: 822 };
const owner = { login: "Example-Owner", id: 27 };
const pending = [
  { environment, current_user_can_approve: true, reviewers: [{ type: "User", reviewer: owner }] },
];
const approval = { user: owner, comment: text, environments: [environment], state: "approved" };
const entry = {
  type: "intent",
  kind: "deployments",
  id: "intent",
  session: "session",
  judge_session: "session",
  actor: "session",
  at: created,
  item: oldItem,
  revision: oldRevision,
  action: "approve",
};
const github: ProxyConfig["github"] = { orgs: ["example"], teams: [], deploy_repositories: [repo] };
const config = {
  owner: { email: "owner@example.com", github: "example-owner" },
  github,
} as ProxyConfig;
const context: ActContext = { config, entry, records: [], text };

function run(id: number, head: string, createdAt: string) {
  return {
    id,
    run_attempt: 1,
    run_number: id,
    workflow_id: 94,
    path: workflow,
    head_sha: head,
    status: "waiting",
    created_at: createdAt,
    event: "push",
  };
}

function fixture() {
  const old = run(41, oldSha, created);
  const next = run(42, newSha, later);
  const runRows = [old];
  const orderQuery = new URLSearchParams({ created: `>=${created}`, per_page: "100" });
  const gates = new Map([
    [41, pending],
    [42, pending],
  ]);
  const history = new Map<number, Record<string, unknown>[]>([
    [41, []],
    [42, []],
  ]);
  const jobNames = new Map([
    [41, "Deploy"],
    [42, "Deploy"],
  ]);
  const jobId = (id: number) => (id === 41 ? 821 : 822);
  const calls: string[] = [];
  const read: GitHubRead = async (_config, repository, route) => {
    expect(repository).toBe(repo);
    calls.push(route);
    const request = route.slice(path.length);
    if (request === `/actions/runs?${orderQuery}`)
      return Response.json({ total_count: runRows.length, workflow_runs: runRows });
    for (const source of [old, next]) {
      const { id, head_sha: sha, run_attempt: attempt } = source;
      const sourcePath = `/actions/runs/${id}`;
      if (request === sourcePath) return Response.json(source);
      if (request === `${sourcePath}/pending_deployments`) return Response.json(gates.get(id));
      if (request === `${sourcePath}/approvals?per_page=100`) return Response.json(history.get(id));
      if (request === `/deployments?sha=${sha}&environment=stage&per_page=100`) {
        return Response.json([{ id: 200 + id, environment: "stage", sha }]);
      }
      if (request === `/deployments/${200 + id}/statuses?per_page=100`) {
        return Response.json([
          {
            id: 340 + id,
            state: "waiting",
            environment: "stage",
            created_at: created,
            creator: { login: "github-actions[bot]", type: "Bot" },
            log_url: `${base}/${id}/job/${jobId(id)}`,
          },
        ]);
      }
      const job = {
        id: jobId(id),
        run_id: id,
        run_attempt: attempt,
        head_sha: sha,
        name: jobNames.get(id),
        status: gates.get(id)?.length ? "waiting" : "in_progress",
      };
      if (request === `/actions/jobs/${jobId(id)}`) return Response.json(job);
      if (request === `${sourcePath}/attempts/${attempt}/jobs?per_page=100`) {
        return Response.json({ total_count: 1, jobs: [job] });
      }
    }
    throw new Error(`Unexpected GitHub read ${route}`);
  };
  function plantApprovedReplacement() {
    runRows.push(next);
    next.status = "in_progress";
    gates.set(next.id, []);
    history.set(next.id, [{ ...approval, id: 6721, comment: "The newer run was approved" }]);
  }
  return { old, next, runRows, gates, history, jobNames, calls, read, plantApprovedReplacement };
}

const ready = {
  status: "ready",
  write: {
    path: actionPath,
    method: "POST",
    body: { state: "approved", environment_ids: [8], comment: text },
  },
} satisfies PreparedAct;

test("a newer waiting run cannot supersede an already accepted approval", async () => {
  const f = fixture();
  expect((await prepareGitHubAct(context, f.read)).status).toBe("ready");
  f.runRows.push(f.next);
  f.old.status = "in_progress";
  f.history.set(41, [{ ...approval, id: 6720 }]);

  const checked = await verifyGitHubAct(context, f.read);
  expect(checked).toMatchObject({ status: "confirmed", receipt: { source_id: "6720" } });
  expect(checked).not.toHaveProperty("undo");
});

test("detects a newer same-job run after the final read and rejects only the still-pending old gate", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.calls.at(-1)).toBe(`${path}/actions/runs/41`);
  f.plantApprovedReplacement();
  f.old.status = "in_progress";
  f.history.set(41, [approval]);
  const verified = await verifyGitHubAct(context, f.read);
  expect(verified).toMatchObject({
    status: "stale",
    receipt: {
      link: oldItem,
      read_back: { review: approval, replacement: newItem, outcome: "pending" },
    },
    undo: {
      path: actionPath,
      method: "POST",
      body: { state: "rejected", environment_ids: [environment.id] },
    },
  });
  if (verified.status !== "stale" || !verified.undo)
    throw new Error("Expected a rejection request");
  const reversal = { ...approval, state: "rejected", comment: verified.undo.body.comment };
  f.old.run_attempt = 2;
  const misdirected = { ...reversal, id: 6193, run_attempt: 2 };
  f.history.set(41, [approval, misdirected]);
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({
    confirmed: false,
    read_back: { review: misdirected, judged_attempt: 1, run: { attempt: 2 } },
  });
  f.old.run_attempt = 1;
  f.history.set(41, [approval]);
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({
    confirmed: false,
  });
  f.history.set(41, [approval, { ...reversal, comment: "An independent review" }]);
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({
    confirmed: false,
  });
  f.history.set(41, [approval, reversal]);
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({ confirmed: true });
});

test("records a released stale approval without inventing a native review ID or timestamp", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  f.plantApprovedReplacement();
  f.gates.set(41, []);
  f.old.status = "in_progress";
  f.history.set(41, [approval]);
  const checked = await verifyGitHubAct(context, f.read);
  expect(checked).toMatchObject({
    status: "stale",
    reason: expect.stringContaining(newItem),
    receipt: {
      link: oldItem,
      read_back: { review: approval, replacement: newItem, outcome: "released" },
    },
  });
  expect(checked).not.toHaveProperty("undo");
  if (checked.status === "stale") {
    expect(checked.receipt).toMatchObject({
      source_id: "41/1/8:Owner proxy act intent (judge session).",
      source_id_kind: "intent_marker",
    });
    expect(checked.receipt).not.toHaveProperty("acted_at");
  }
});

test("does not confirm a different writer with the same login", async () => {
  const f = fixture();
  f.history.set(41, [{ ...approval, comment: text.replace("judge session", "judge other") }]);
  expect(await verifyGitHubAct(context, f.read)).toMatchObject({ status: "unknown" });
  f.history.set(41, [approval]);
  expect(await verifyGitHubAct(context, f.read)).toMatchObject({ status: "confirmed" });
});

test("preserves evidence of a write accepted during a rerun of the same deployment", async () => {
  const f = fixture();
  expect((await prepareGitHubAct(context, f.read)).status).toBe("ready");
  f.old.run_attempt = 2;
  const acceptedOnRerun = { ...approval, id: 6192, run_attempt: 2 };
  f.history.set(41, [acceptedOnRerun]);
  const checked = await verifyGitHubAct(context, f.read);
  expect(checked).toMatchObject({
    status: "stale",
    receipt: { source_id: "6192", read_back: { review: acceptedOnRerun, judged_attempt: 1 } },
  });
  expect(checked).not.toHaveProperty("undo");
});

test("keeps the matched source decision when GitHub cannot identify its attempt", async () => {
  const f = fixture();
  expect((await prepareGitHubAct(context, f.read)).status).toBe("ready");
  f.old.run_attempt = 2;
  f.history.set(41, [approval]);
  expect(await verifyGitHubAct(context, f.read)).toMatchObject({
    status: "unknown",
    read_back: { review: approval, judged_attempt: 1, run: { attempt: 2 } },
  });
});

test("requires the exact dependency item and revision confirmed approved and still supported by the source", async () => {
  const f = fixture();
  f.runRows.push(f.next);
  const depends_on = { item: newItem, revision: newRevision };
  const rejecting = { ...context, entry: { ...entry, action: "reject", depends_on } };
  const approvedReplacement = {
    ...approval,
    comment: "Approve replacement.\n\nOwner proxy act replacement (judge session-2).",
  };
  const confirmed = {
    ...entry,
    ...depends_on,
    type: "confirmed",
    id: "confirmed",
    action: "approve",
    read_back: { review: approvedReplacement },
  };
  expect(await prepareGitHubAct({ ...rejecting, records: [confirmed] }, f.read)).toMatchObject({
    status: "wait",
  });
  f.history.set(42, [approvedReplacement]);
  expect(await prepareGitHubAct({ ...rejecting, records: [confirmed] }, f.read)).toMatchObject({
    status: "ready",
  });
  f.gates.set(42, []);
  f.next.status = "in_progress";
  f.history.set(42, [approval]);
  expect(await prepareGitHubAct({ ...rejecting, records: [confirmed] }, f.read)).toMatchObject({
    status: "changed",
  });
  f.history.set(42, [approvedReplacement]);
  expect(
    await prepareGitHubAct(
      { ...rejecting, records: [{ ...confirmed, revision: { ...newRevision, run_attempt: 2 } }] },
      f.read
    )
  ).toMatchObject({ status: "wait" });
  expect(
    await prepareGitHubAct(
      { ...rejecting, records: [{ ...confirmed, item: `${base}/43#environment-8` }] },
      f.read
    )
  ).toMatchObject({ status: "wait" });
  expect(await prepareGitHubAct({ ...rejecting, records: [confirmed] }, f.read)).toEqual({
    status: "ready",
    write: {
      path: actionPath,
      method: "POST",
      body: { state: "rejected", environment_ids: [8], comment: text },
    },
  });
  f.next.run_attempt = 2;
  expect(await prepareGitHubAct({ ...rejecting, records: [confirmed] }, f.read)).toMatchObject({
    status: "changed",
  });
});

test("ignores a newer run of a different job and refuses a newer run of the judged job", async () => {
  const f = fixture();
  f.runRows.push(f.next);
  f.jobNames.set(42, "Other job");
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  f.jobNames.set(42, "Deploy");
  expect(await prepareGitHubAct(context, f.read)).toMatchObject({
    status: "changed",
    reason: expect.stringContaining(newItem),
  });
});
