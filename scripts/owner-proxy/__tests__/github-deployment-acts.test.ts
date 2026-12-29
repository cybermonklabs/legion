import { expect, test } from "bun:test";
import {
  prepareGitHubAct,
  verifyGitHubAct,
  verifyGitHubUndo,
} from "../../../skills/owner-proxy/scripts/kinds/github/acts.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type {
  ActContext,
  ActWrite,
  PreparedAct,
} from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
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
  const writes: ActWrite[] = [];
  const afterRead = new Map<string, () => void>();
  const read: GitHubRead = async (_config, repository, route) => {
    expect(repository).toBe(repo);
    calls.push(route);
    const respond = (body: unknown) => {
      const response = Response.json(body);
      const change = afterRead.get(route);
      afterRead.delete(route);
      change?.();
      return response;
    };
    const request = route.slice(path.length);
    if (request === `/actions/runs?${orderQuery}`)
      return respond({ total_count: runRows.length, workflow_runs: runRows });
    for (const source of [old, next]) {
      const { id, head_sha: sha, run_attempt: attempt } = source;
      const sourcePath = `/actions/runs/${id}`;
      if (request === sourcePath) return respond(source);
      if (request === `${sourcePath}/pending_deployments`) return respond(gates.get(id));
      if (request === `${sourcePath}/approvals?per_page=100`) return respond(history.get(id));
      if (request === `/deployments?sha=${sha}&environment=stage&per_page=100`) {
        return respond([{ id: 200 + id, environment: "stage", sha }]);
      }
      if (request === `/deployments/${200 + id}/statuses?per_page=100`) {
        return respond([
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
      if (request === `/actions/jobs/${jobId(id)}`) return respond(job);
      if (request === `${sourcePath}/attempts/${attempt}/jobs?per_page=100`) {
        return respond({ total_count: 1, jobs: [job] });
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
  function send(write: ActWrite, recordAttempt = true) {
    expect(write.path).toBe(actionPath);
    expect(write.method).toBe("POST");
    const { state, environment_ids, comment } = write.body;
    expect(environment_ids).toEqual([8]);
    expect(state === "approved" || state === "rejected").toBe(true);
    expect(typeof comment).toBe("string");
    writes.push(write);
    if (!gates.get(41)?.length) return new Response(null, { status: 422 });
    history.get(41)?.push({
      id: 6192 + writes.length - 1,
      user: owner,
      environments: [environment],
      state,
      comment,
      ...(recordAttempt && { run_attempt: old.run_attempt }),
    });
    if (state === "rejected") gates.set(41, []);
    return Response.json([{ id: 241, environment: "stage", sha: oldSha }]);
  }
  return {
    old,
    next,
    runRows,
    gates,
    history,
    jobNames,
    calls,
    writes,
    read,
    send,
    afterRead,
    plantApprovedReplacement,
  };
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
  expect(f.send(ready.write).ok).toBe(true);
  f.gates.set(41, []);
  f.old.status = "in_progress";

  const checked = await verifyGitHubAct(context, f.read);
  expect(checked).toMatchObject({ status: "confirmed", receipt: { source_id: "6192" } });
  expect(checked).not.toHaveProperty("undo");
});

test("detects a newer same-job run after the final read and rejects only the still-pending old gate", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.calls.at(-1)).toBe(`${path}/actions/runs/41`);
  f.plantApprovedReplacement();
  expect(f.send(ready.write).ok).toBe(true);
  f.old.status = "in_progress";
  const verified = await verifyGitHubAct(context, f.read);
  expect(verified).toMatchObject({
    status: "stale",
    receipt: {
      link: oldItem,
      read_back: { review: { id: 6192, ...approval }, replacement: newItem, outcome: "pending" },
    },
    undo: {
      path: actionPath,
      method: "POST",
      body: { state: "rejected", environment_ids: [environment.id] },
    },
  });
  if (verified.status !== "stale" || !verified.undo)
    throw new Error("Expected a rejection request");
  const reversal = { ...approval, state: "rejected", comment: "An independent review" };
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({
    confirmed: false,
  });
  f.history.get(41)?.push(reversal);
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({
    confirmed: false,
  });
  expect(f.send(verified.undo).ok).toBe(true);
  expect(await verifyGitHubUndo(context, verified.undo, f.read)).toMatchObject({
    confirmed: true,
    read_back: {
      review: { id: 6193, state: "rejected", run_attempt: 1 },
      judged_attempt: 1,
    },
  });
  expect(f.writes).toEqual([ready.write, verified.undo]);
});

test("stale deployment preserves a replacement-attempt rejection without confirming it", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  const checked = await verifyGitHubAct(context, f.read);
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a rejection request");
  f.old.run_attempt = 2;
  expect(f.send(checked.undo).ok).toBe(true);
  expect(await verifyGitHubUndo(context, checked.undo, f.read)).toMatchObject({
    confirmed: false,
    read_back: {
      review: { id: 6193, state: "rejected", run_attempt: 2 },
      judged_attempt: 1,
      run: { attempt: 2 },
    },
  });
});

test("stale deployment does not offer rejection if its gate closes during the last job read", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  f.old.status = "in_progress";
  f.afterRead.set(`${path}/actions/runs/42/attempts/1/jobs?per_page=100`, () => {
    f.afterRead.set(`${path}/actions/runs/41/attempts/1/jobs?per_page=100`, () => {
      f.gates.set(41, []);
    });
  });

  const checked = await verifyGitHubAct(context, f.read);
  expect(f.gates.get(41)).toEqual([]);
  expect(checked).not.toHaveProperty("undo");
  expect(checked).toMatchObject({
    status: "stale",
    receipt: {
      source_id: "6192",
      read_back: { replacement: newItem, outcome: "released" },
    },
  });
  expect(f.writes).toEqual([ready.write]);
});

test("stale deployment does not use approval from a replacement that reruns during read-back", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  f.afterRead.set(`${path}/actions/runs/42/attempts/1/jobs?per_page=100`, () => {
    f.next.run_attempt = 2;
    f.next.status = "waiting";
    f.gates.set(42, pending);
  });

  const checked = await verifyGitHubAct(context, f.read);
  expect(f.next.run_attempt).toBe(2);
  expect(checked).not.toHaveProperty("undo");
  expect(checked).toMatchObject({
    status: "unknown",
    read_back: { review: { id: 6192, run_attempt: 1 }, judged_attempt: 1 },
  });
  expect(f.writes).toEqual([ready.write]);
});

test("stale deployment does not use approval history while the replacement gate is still pending", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  f.gates.set(42, pending);

  const checked = await verifyGitHubAct(context, f.read);
  expect(checked).toMatchObject({ status: "confirmed", receipt: { source_id: "6192" } });
  expect(checked).not.toHaveProperty("undo");
});

test("stale deployment retains an attempt-less rejection without confirming or repeating it", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  const checked = await verifyGitHubAct(context, f.read);
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a rejection request");
  expect(f.send(checked.undo, false).ok).toBe(true);

  expect(await verifyGitHubUndo(context, checked.undo, f.read)).toMatchObject({
    confirmed: false,
    read_back: {
      review: { id: 6193, state: "rejected", comment: checked.undo.body.comment },
      judged_attempt: 1,
      run: { attempt: 1 },
    },
  });
  const rechecked = await verifyGitHubAct(context, f.read);
  expect(rechecked).toMatchObject({
    status: "stale",
    receipt: {
      source_id: "6192",
      read_back: {
        outcome: "unconfirmed_rejection",
        observed_rejections: [{ id: 6193 }],
      },
    },
  });
  expect(rechecked).not.toHaveProperty("undo");
  expect(f.writes).toHaveLength(2);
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
  const prepared = await prepareGitHubAct(context, f.read);
  expect(prepared).toEqual(ready);
  if (prepared.status !== "ready") throw new Error("Expected an approval request");
  f.old.run_attempt = 2;
  expect(f.send(prepared.write).ok).toBe(true);
  const acceptedOnRerun = {
    ...approval,
    id: 6192,
    run_attempt: 2,
  };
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
