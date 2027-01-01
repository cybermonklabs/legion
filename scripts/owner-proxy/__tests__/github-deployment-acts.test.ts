import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  deploymentWriteSourceId,
  refreshDeploymentRejection,
} from "../../../skills/owner-proxy/scripts/kinds/github/act-deployment.ts";
import * as githubActs from "../../../skills/owner-proxy/scripts/kinds/github/acts.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import { runReleasedAct } from "../../../skills/owner-proxy/scripts/lib/act-send.ts";
import {
  actText as releasedActText,
  transitionAct,
} from "../../../skills/owner-proxy/scripts/lib/act-state.ts";
import type {
  ActContext,
  ActWrite,
  PreparedAct,
} from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { sealInstructions } from "../../../skills/owner-proxy/scripts/lib/instruction-seal.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

const { prepareGitHubAct, verifyGitHubAct, verifyGitHubUndo } = githubActs;

const repo = "example/service";
const path = "/repos/example/service";
const base = "https://github.com/example/service/actions/runs";
const actText = "Approve this run.";
const text = `${actText}\n\nThe owner's proxy wrote this.\n\nOwner proxy act intent (judge session).`;
const sourceId = "41/8:Owner proxy act intent (judge session).";
const reversalComment =
  "Approve this run.\n\nOwner proxy act intent (judge session).\n\nThe owner's proxy rejects this superseded deployment.\n\nWritten by the owner's proxy, an agent that acts for the owner.";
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
  intent_id: "intent",
  session: "session",
  judge_session: "session",
  actor: "session",
  at: created,
  item: oldItem,
  revision: oldRevision,
  action: "approve",
  act_text: actText,
};
const github: ProxyConfig["github"] = { orgs: ["example"], teams: [], deploy_repositories: [repo] };
const config = {
  owner: { email: "owner@example.com", github: "example-owner" },
  github,
} as ProxyConfig;
const context: ActContext = { config, entry, records: [], text };

function accepted(ctx = context): ActContext {
  return {
    ...ctx,
    entry: {
      ...ctx.entry,
      type: "sent",
      token_id: "deployment-token",
      write_source_id: sourceId,
      http_status: 200,
    },
  };
}

function acceptedReversal(ctx: ActContext, write: ActWrite): ActContext {
  return {
    ...ctx,
    entry: {
      ...ctx.entry,
      undo_state: "sending",
      undo_write: write,
      undo_judge_session: ctx.entry.session,
      undo_token_id: "reversal-token",
      undo_http_status: 200,
    },
  };
}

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
  const jobId = (id: number, attempt: number) => (id === 41 ? 821 : 822) + (attempt - 1) * 100;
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
            log_url: `${base}/${id}/job/${jobId(id, attempt)}`,
          },
        ]);
      }
      const job = {
        id: jobId(id, attempt),
        run_id: id,
        run_attempt: attempt,
        head_sha: sha,
        name: jobNames.get(id),
        status: gates.get(id)?.length ? "waiting" : "in_progress",
      };
      if (request === `/actions/jobs/${jobId(id, attempt)}`) return respond(job);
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
    history.set(next.id, [{ ...approval, comment: "The newer run was approved" }]);
  }
  function send(write: ActWrite) {
    expect(write.path).toBe(actionPath);
    expect(write.method).toBe("POST");
    const { state, environment_ids, comment } = write.body;
    expect(environment_ids).toEqual([8]);
    expect(state === "approved" || state === "rejected").toBe(true);
    expect(typeof comment).toBe("string");
    writes.push(write);
    if (!gates.get(41)?.length) return new Response(null, { status: 422 });
    history.get(41)?.push({
      user: owner,
      environments: [environment],
      state,
      comment,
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

test.each(["gate release", "jobs read failure"] as const)(
  "keeps the proved run decision when attempt evidence is interrupted by %s",
  async (change) => {
    const f = fixture();
    const prepared = await prepareGitHubAct(context, f.read);
    if (prepared.status !== "ready") throw new Error("Expected an approval request");
    expect(f.send(prepared.write).ok).toBe(true);
    const jobsPath = `${path}/actions/runs/41/attempts/1/jobs?per_page=100`;
    if (change === "gate release")
      f.afterRead.set(actionPath, () => {
        f.gates.set(41, []);
        f.old.status = "in_progress";
      });
    const reads: string[] = [];
    const read: GitHubRead = (config, repository, route) => {
      reads.push(route);
      return change === "jobs read failure" && route === jobsPath
        ? Promise.resolve(new Response(null, { status: 502 }))
        : f.read(config, repository, route);
    };
    const checked = await verifyGitHubAct(accepted(), read);
    expect(reads).toContain(jobsPath);
    expect(checked).toMatchObject({
      status: "confirmed",
      reason: expect.any(String),
      receipt: { link: oldItem, read_back: { review: approval, attempt_attribution: "unknown" } },
    });
    if (checked.status !== "confirmed") throw new Error("Expected a confirmed run decision");
    expect(checked.receipt.read_back).not.toHaveProperty("approved_attempt");
    expect(checked).not.toHaveProperty("undo");
  }
);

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

  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(checked).toMatchObject({
    status: "confirmed",
    receipt: {
      source_id_kind: "intent_marker",
      read_back: { approved_attempt: 1, review: approval },
    },
  });
  expect(checked).not.toHaveProperty("undo");
});

test.each(["before the POST", "after the POST", "during read-back"] as const)(
  "rejects the still-pending gate when a different same-job run approves %s",
  async (order) => {
    const f = fixture();
    expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
    expect(f.calls.at(-1)).toBe(`${path}/actions/runs/41`);
    if (order === "before the POST") f.plantApprovedReplacement();
    expect(f.send(ready.write).ok).toBe(true);
    if (order === "after the POST") f.plantApprovedReplacement();
    if (order === "during read-back")
      f.afterRead.set(`${path}/actions/runs/41/approvals?per_page=100`, f.plantApprovedReplacement);
    f.old.status = "in_progress";

    const sent = accepted();
    const checked = await verifyGitHubAct(sent, f.read);
    expect(checked).toMatchObject({
      status: "stale",
      reason: expect.any(String),
      receipt: {
        source_id_kind: "intent_marker",
        link: oldItem,
        read_back: {
          review: approval,
          approved_attempt: 1,
          attempt_condition: "unsupported",
          replacement: newItem,
          outcome: "pending",
        },
      },
    });
    if (checked.status !== "stale" || !checked.undo)
      throw new Error("Expected a recorded rejection");
    const reversal = {
      ...sent,
      entry: { ...sent.entry, type: "stale_caught", read_back: checked.receipt.read_back },
    };
    expect(await githubActs.refreshGitHubUndo(reversal, checked.undo, f.read)).toBe(true);
    expect(f.send(checked.undo).ok).toBe(true);
    expect(f.writes).toEqual([
      ready.write,
      {
        ...ready.write,
        body: {
          state: "rejected",
          environment_ids: [8],
          comment: reversalComment,
        },
      },
    ]);
    const reversed = acceptedReversal(reversal, checked.undo);
    expect((await verifyGitHubUndo(reversed, checked.undo, f.read)).confirmed).toBe(true);
  }
);

test("a gate release during the last reversal job read prevents a rejection POST", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  f.old.status = "in_progress";
  const sent = accepted();
  const observed = await verifyGitHubAct(sent, f.read);
  if (observed.status !== "stale" || !observed.undo)
    throw new Error("Expected the still-pending original gate to qualify before refresh");
  const reversal = {
    ...sent,
    entry: { ...sent.entry, type: "stale_caught", read_back: observed.receipt.read_back },
  };
  f.afterRead.set(`${path}/actions/runs/41/attempts/1/jobs?per_page=100`, () => {
    f.gates.set(41, []);
  });
  if (await githubActs.refreshGitHubUndo(reversal, observed.undo, f.read)) f.send(observed.undo);
  expect(f.writes).toEqual([ready.write]);
  const released = await verifyGitHubAct(reversal, f.read);
  expect(released).toMatchObject({
    status: "stale",
    reason: expect.stringContaining(newItem),
    receipt: { read_back: { outcome: "released" } },
  });
  expect(released).not.toHaveProperty("undo");
});

test.each(["forward", "compensating"] as const)(
  "blocks %s rejection when replacement approval becomes stale during the original job read",
  async (kind) => {
    const f = fixture();
    if (kind === "compensating") {
      expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
      expect(f.send(ready.write).ok).toBe(true);
    }
    f.plantApprovedReplacement();
    const review = { ...approval, comment: "The newer run was approved" };
    let tryRejection: () => Promise<void>;
    if (kind === "forward") {
      const depends_on = { item: newItem, revision: newRevision };
      const confirmed = {
        ...entry,
        ...depends_on,
        type: "confirmed",
        id: "replacement-confirmed",
        read_back: {
          review,
          run: { id: 42, attempt: 1, head: newSha, workflowFile: workflow },
          approved_attempt: 1,
          environment,
          job: { id: 822, name: "Deploy" },
        },
      };
      const rejecting = {
        ...context,
        entry: { ...entry, action: "reject", depends_on },
        records: [confirmed],
      };
      const prepared = await prepareGitHubAct(rejecting, f.read);
      if (prepared.status !== "ready")
        throw new Error(`Expected a prepared rejection: ${prepared.reason}`);
      tryRejection = async () => {
        if ((await refreshDeploymentRejection(rejecting, prepared.write, f.read)) === true)
          f.send(prepared.write);
      };
    } else {
      const sent = accepted();
      const observed = await verifyGitHubAct(sent, f.read);
      if (observed.status !== "stale" || !observed.undo)
        throw new Error("Expected the still-pending original gate to qualify before refresh");
      const reversal = {
        ...sent,
        entry: { ...sent.entry, type: "stale_caught", read_back: observed.receipt.read_back },
      };
      const write = observed.undo;
      tryRejection = async () => {
        const refreshed = await githubActs
          .refreshGitHubUndo(reversal, write, f.read)
          .catch(() => false);
        if (refreshed) f.send(write);
      };
    }

    const originalJobs = `${path}/actions/runs/41/attempts/1/jobs?per_page=100`;
    const replacementHistory = `${path}/actions/runs/42/approvals?per_page=100`;
    f.afterRead.set(originalJobs, () => {
      f.history.set(42, [
        review,
        { ...review, state: "rejected", comment: "Reject the replacement" },
      ]);
    });
    const beforeRefresh = f.calls.length;
    await tryRejection();

    expect(f.writes).toEqual(kind === "forward" ? [] : [ready.write]);
    const reads = f.calls.slice(beforeRefresh);
    const originalJobRead = reads.indexOf(originalJobs);
    expect(originalJobRead).toBeGreaterThanOrEqual(0);
    expect(reads.slice(originalJobRead + 1)).toContain(replacementHistory);
  }
);

async function releasedDeploymentFixture(
  directory: string,
  operation: "send" | "reverse",
  principlesPath?: string
) {
  const f = fixture();
  f.plantApprovedReplacement();
  const project = "DEMO";
  const grant = { name: "FIXTURE_GITHUB_WRITE", id: "fixture-grant" };
  const credential = "fixture-github-credential";
  const configPath = join(directory, "proxy.json");
  const ledgerPath = join(directory, "ledger.md");
  await Bun.write(
    configPath,
    JSON.stringify({
      owner: config.owner,
      ledger: ledgerPath,
      report_to: `file:${join(directory, "reports.jsonl")}`,
      model: "fixture",
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: "off",
        deployments: "decide",
      },
      github,
      credentials: { github: { example: { write: grant.name } } },
      ...(principlesPath && { principles: { path: principlesPath } }),
    })
  );
  await writeFile(
    join(directory, "dispatch"),
    `#!/bin/sh
[ "$#" = 3 ] && [ "$1" = api ] && [ "$2" = --path ] && [ "$3" = /api/v1/projects ] || exit 4
printf '%s\\n' '${JSON.stringify([{ key: project, default_repo: repo }])}'\n`,
    { mode: 0o700 }
  );
  const loaded = loadConfig(configPath);
  const ledger = openLedger(ledgerPath);
  const { session } = entry;
  const kind = "deployments";
  const append = (fields: Record<string, unknown>) =>
    ledger.append(newEntry({ session, actor: session, ...fields }));
  await appendDecideMeasurements(ledger, loaded, kind, session);
  const start = await append({ type: "start", kind: "proxy", state: "active" });
  const recordGrants = (canWrite: boolean) =>
    append({
      type: "grant_status",
      kind: "proxy",
      start_id: start.id,
      config_at: loaded.changed_at,
      read_grants: { [grant.name]: "fixture-read-grant" },
      read_grant_expiries: { [grant.name]: null },
      write_grants: canWrite ? { [grant.name]: grant.id } : {},
      write_grant_expiries: canWrite ? { [grant.name]: null } : {},
    });
  await recordGrants(true);
  const depends_on = { item: newItem, revision: newRevision };
  if (operation === "send") {
    await append({
      ...depends_on,
      type: "confirmed",
      kind,
      project,
      mode: "decide",
      action: "approve",
      judge_session: session,
      token_id: "fixture-replacement-token",
      source_id: "fixture-replacement-approval",
      read_back: { review: f.history.get(42)?.[0] },
    });
  }
  let instructionsRevision: string | undefined;
  if (operation === "send" || principlesPath !== undefined) {
    await append({
      type: "sample_draw",
      kind,
      project,
      item: oldItem,
      revision: oldRevision,
      mode: "decide",
      rate: 0,
      sampled: false,
    });
    const { revision } = await readJudgeInstructions(loaded, project, await ledger.readDays());
    instructionsRevision = revision;
  }
  const intent = newEntry({
    ...entry,
    id: undefined,
    at: undefined,
    project,
    state: "intent",
    mode: "decide",
    ...sealInstructions(instructionsRevision, []),
  });
  const boundIntent = { ...intent, intent_id: intent.id };
  let source: ProxyEntry;
  let undo: ActWrite | undefined;
  if (operation === "send") {
    source = await ledger.append({ ...boundIntent, action: "reject", depends_on });
  } else {
    const original = {
      config: loaded,
      entry: boundIntent,
      records: [],
      text: releasedActText(boundIntent),
    };
    f.history.set(41, [{ ...approval, comment: original.text }]);
    f.old.status = "in_progress";
    const sent = {
      ...accepted(original).entry,
      write_source_id: deploymentWriteSourceId(original),
    };
    const observed = await verifyGitHubAct({ ...original, entry: sent }, f.read);
    if (observed.status !== "stale" || !observed.undo)
      throw new Error("Expected the still-pending original gate to qualify for reversal");
    undo = observed.undo;
    source = await append({
      ...sent,
      id: undefined,
      at: undefined,
      type: "stale_caught",
      state: "undo_pending",
      undo_state: "pending",
      undo_write: undo,
      read_back: observed.receipt.read_back,
    });
  }

  const posts: string[] = [];
  async function run(
    afterRead?: (route: string, response: Response) => Promise<void>,
    authenticatedUser = owner
  ) {
    const fetch = globalThis.fetch;
    const originalPath = process.env.PATH;
    const originalState = process.env.XDG_STATE_HOME;
    try {
      process.env.PATH = directory;
      process.env.XDG_STATE_HOME = directory;
      globalThis.fetch = Object.assign(
        async (input: string | URL | Request, init?: RequestInit) => {
          const url = new URL(input instanceof Request ? input.url : input);
          if (url.origin !== "https://api.github.com")
            throw new Error(`Unexpected origin ${url.origin}`);
          const route = `${url.pathname}${url.search}`;
          if (init?.method === "POST") {
            posts.push(route);
            return f.send({ path: route, method: "POST", body: JSON.parse(String(init.body)) });
          }
          if (route === "/user") return Response.json(authenticatedUser);
          const response = await f.read(loaded, repo, route);
          await afterRead?.(route, response);
          return response;
        },
        { preconnect: fetch.preconnect }
      );
      return await runReleasedAct(
        operation,
        configPath,
        grant,
        source.id,
        session,
        credential,
        undo && JSON.stringify(undo)
      );
    } finally {
      globalThis.fetch = fetch;
      if (originalPath === undefined) delete process.env.PATH;
      else process.env.PATH = originalPath;
      if (originalState === undefined) delete process.env.XDG_STATE_HOME;
      else process.env.XDG_STATE_HOME = originalState;
    }
  }
  return { f, ledger, append, source, run, posts, withdrawGrant: () => recordGrants(false) };
}

test.each([
  { operation: "send", change: "stop", reason: "The proxy is stopped" },
  { operation: "reverse", change: "stop", reason: "The proxy is stopped" },
  {
    operation: "reverse",
    change: "grant withdrawal",
    reason: "The released write grant changed before sending.",
  },
  { operation: "reverse", change: "shadow mode", reason: "The item is no longer in decide" },
] as const)(
  "released deployment $operation refuses $change recorded during the final gate read",
  async ({ operation, change, reason }) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-deployment-stop-"));
    try {
      const { f, ledger, append, source, run, posts, withdrawGrant } =
        await releasedDeploymentFixture(directory, operation);

      const sendingPhase =
        operation === "send"
          ? { type: "sending" }
          : { type: "stale_caught", state: "undo_pending", undo_state: "sending" };
      const finalGateRead = operation === "send" ? 3 : 4;
      let gateReadsWhileSending = 0;
      let gateBoundary: unknown;
      const result = await run(async (route, response) => {
        if (route === actionPath) {
          const phase = (await ledger.readDays()).findLast(
            (row) => row.intent_id === source.intent_id
          );
          const sending =
            operation === "send" ? phase?.type === "sending" : phase?.undo_state === "sending";
          if (sending && ++gateReadsWhileSending === finalGateRead) {
            gateBoundary = {
              phase,
              reads: f.calls.slice(-2),
              gate: await response.clone().json(),
            };
            if (change === "stop") {
              await append({ type: "stop", kind: "proxy" });
            } else if (change === "grant withdrawal") {
              await withdrawGrant();
            } else {
              await append({ type: "mode_hold", kind: source.kind, project: source.project });
            }
          }
        }
      });
      expect(gateBoundary).toMatchObject({
        phase: sendingPhase,
        reads: [`${path}/actions/runs/41`, actionPath],
        gate: pending,
      });
      expect(posts).toEqual([]);
      const rows = await ledger.readDays();
      if (change === "stop") expect(rows.some((row) => row.type === "stop")).toBe(true);
      const terminal = rows.findLast((row) => row.intent_id === source.intent_id);
      if (operation === "send") {
        expect(result.status).toBe("cancelled");
        expect("entry" in result && result.entry).toBe(terminal?.id);
        expect(terminal).toMatchObject({
          type: "cancelled",
          act_failure: "pre_send_failure",
          reason,
        });
      } else {
        expect(result).toEqual({ status: reason });
        expect(terminal).toMatchObject({
          type: "stale_caught",
          undo_state: "not_sent",
          undo_reason: reason,
        });
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("released deployment reverse refuses a credential for a different owner", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-deployment-owner-"));
  try {
    const { run, posts } = await releasedDeploymentFixture(directory, "reverse");
    const result = await run(undefined, { login: "other-owner", id: 28 }).catch(
      (error: unknown) => error
    );
    expect(posts).toEqual([]);
    expect(result).toMatchObject({
      message: "The released act credential belongs to a different owner",
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("changed deployment instructions apply only to forward sends", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-deployment-instructions-"));
  try {
    const principlesPath = join(directory, "principles.md");
    const forwardDir = join(directory, "forward");
    const reversalDir = join(directory, "reversal");
    await mkdir(forwardDir);
    await mkdir(reversalDir);
    await Bun.write(principlesPath, "Use the verified deployment gate.\n");
    const forward = await releasedDeploymentFixture(forwardDir, "send", principlesPath);
    const reversal = await releasedDeploymentFixture(reversalDir, "reverse", principlesPath);
    expect(forward.source.instructions_revision).toEqual(expect.any(String));
    expect(reversal.source.instructions_revision).toBe(forward.source.instructions_revision);
    await Bun.write(principlesPath, "Wait for the owner to review the rollback plan.\n");

    const refused = await forward.run();
    expect(forward.posts).toEqual([]);
    const cancelled = (await forward.ledger.readDays()).findLast(
      (row) => row.intent_id === forward.source.intent_id
    );
    expect(refused.status).toBe("cancelled");
    expect("entry" in refused && refused.entry).toBe(cancelled?.id);
    expect(cancelled).toMatchObject({
      type: "cancelled",
      state: "retry",
      act_failure: "pre_send_failure",
      authority_cause: "instructions_changed",
    });

    expect(await reversal.run()).toEqual({ status: "sending" });
    expect(reversal.posts).toEqual([actionPath]);
    expect(reversal.f.writes).toMatchObject([
      {
        path: actionPath,
        method: "POST",
        body: {
          state: "rejected",
          environment_ids: [8],
          comment: expect.stringContaining("rejects this superseded deployment."),
        },
      },
    ]);
    const recorded = (await reversal.ledger.readDays()).findLast(
      (row) => row.intent_id === reversal.source.intent_id
    );
    expect(recorded).toMatchObject({
      type: "stale_caught",
      undo_state: "sending",
      undo_http_status: 200,
      undo_write: reversal.f.writes[0],
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("rejects pending approved attempt two when a different newer run approves", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  f.old.run_attempt = 2;
  const refreshed = await githubActs.refreshGitHubAct(context, ready.write, f.read);
  expect(refreshed).toEqual({ ...ready, observed_attempt: 2 });
  if (refreshed.status !== "ready") throw new Error("Expected an approval request");
  expect(f.send(refreshed.write).ok).toBe(true);
  f.plantApprovedReplacement();

  const observed = accepted({ ...context, entry: { ...entry, write_observed_attempt: 2 } });
  const checked = await verifyGitHubAct(observed, f.read);
  const rejection: ActWrite = {
    path: actionPath,
    method: "POST",
    body: {
      state: "rejected",
      environment_ids: [8],
      comment: reversalComment,
    },
  };
  expect(checked).toMatchObject({
    status: "stale",
    receipt: {
      link: oldItem,
      read_back: {
        review: approval,
        judged_attempt: 1,
        approved_attempt: 2,
        job: { id: 921, name: "Deploy" },
        replacement: newItem,
        outcome: "pending",
      },
    },
    undo: rejection,
  });
  if (checked.status !== "stale" || !checked.undo)
    throw new Error("Expected a rejection for the still-pending approved attempt");
  const reversal = {
    ...observed,
    entry: { ...observed.entry, type: "stale_caught", read_back: checked.receipt.read_back },
  };
  if (await githubActs.refreshGitHubUndo(reversal, checked.undo, f.read)) f.send(checked.undo);
  expect(f.writes).toEqual([ready.write, rejection]);
  const reversed = acceptedReversal(reversal, checked.undo);
  expect(await verifyGitHubUndo(reversed, checked.undo, f.read)).toMatchObject({
    confirmed: true,
    read_back: {
      run: { attempt: 2 },
      review: { state: "rejected", comment: rejection.body.comment },
    },
  });
});

test.each([
  { undo_http_status: undefined },
  { undo_http_status: 422 },
  { undo_judge_session: "other-session" },
  { undo_token_id: undefined },
  { undo_write: undefined },
])("does not attribute a rejection with reversal evidence %j", async (invalid) => {
  const f = fixture();
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  const sent = accepted();
  const observed = await verifyGitHubAct(sent, f.read);
  if (observed.status !== "stale" || !observed.undo)
    throw new Error("Expected a rejection for the superseded pending gate");
  const reversal = {
    ...sent,
    entry: { ...sent.entry, type: "stale_caught", read_back: observed.receipt.read_back },
  };
  expect(f.send(observed.undo).ok).toBe(true);
  const proved = acceptedReversal(reversal, observed.undo);
  expect((await verifyGitHubUndo(proved, observed.undo, f.read)).confirmed).toBe(true);
  const unproved = { ...proved, entry: { ...proved.entry, ...invalid } };
  expect((await verifyGitHubUndo(unproved, observed.undo, f.read)).confirmed).toBe(false);
});

test("does not attribute a recorded rejection to the original attempt when GitHub reruns the run", async () => {
  const f = fixture();
  const rejection: ActWrite = {
    path: actionPath,
    method: "POST",
    body: {
      state: "rejected",
      environment_ids: [8],
      comment: `${text}\n\nThe owner's proxy rejects this superseded deployment.`,
    },
  };
  f.old.run_attempt = 2;
  expect(f.send(rejection).ok).toBe(true);
  const reversed = acceptedReversal(accepted(), rejection);
  expect(await verifyGitHubUndo(reversed, rejection, f.read)).toMatchObject({
    confirmed: false,
    read_back: {
      review: { comment: rejection.body.comment, state: "rejected" },
      judged_attempt: 1,
      run: { attempt: 2 },
    },
  });
});

test("records the original job release when its gate closes during replacement read-back", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  f.old.status = "in_progress";
  f.afterRead.set(`${path}/actions/runs/42/attempts/1/jobs?per_page=100`, () => {
    f.gates.set(41, []);
  });

  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(f.gates.get(41)).toEqual([]);
  expect(checked).not.toHaveProperty("undo");
  expect(checked).toMatchObject({
    status: "stale",
    reason: expect.stringContaining(newItem),
    receipt: {
      source_id_kind: "intent_marker",
      read_back: { replacement: newItem, outcome: "released" },
    },
  });
  expect(f.writes).toEqual([ready.write]);
});

test("a released job keeps its receipt without a notice when the replacement run started after the accepted approval", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.gates.set(41, []);
  f.old.status = "in_progress";
  f.plantApprovedReplacement();
  const checked = await verifyGitHubAct(
    accepted({ ...context, entry: { ...entry, write_accepted_at: "2026-12-01T00:00:30Z" } }),
    f.read
  );
  expect(checked).toMatchObject({
    status: "confirmed",
    receipt: { link: oldItem, read_back: { replacement: newItem, outcome: "released" } },
  });
  expect(checked).not.toHaveProperty("reason");
  expect(checked).not.toHaveProperty("undo");
  expect(f.writes).toEqual([ready.write]);
});

test.each([true, false])(
  "uses exact replacement job and actor evidence for a replacement on attempt two (%s)",
  async (sameActor) => {
    const f = fixture();
    expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
    expect(f.send(ready.write).ok).toBe(true);
    f.plantApprovedReplacement();
    f.next.run_attempt = 2;
    const review = { ...approval, comment: "The replacement's exact decision marker." };
    f.history.set(42, [
      { ...review, user: sameActor ? owner : { login: "other-maintainer", id: 85 } },
    ]);
    const receipt = newEntry({
      ...entry,
      id: undefined,
      type: "confirmed",
      state: "confirmed",
      mode: "decide",
      item: newItem,
      revision: { ...newRevision, run_attempt: 2, job_id: 922 },
      read_back: {
        review,
        run: { id: 42, attempt: 2, head: newSha, workflowFile: workflow },
        approved_attempt: 2,
        environment,
        job: { id: 922, name: "Deploy" },
      },
    });
    const result = await verifyGitHubAct({ ...accepted(), records: [receipt] }, f.read);
    if (sameActor) {
      expect(result).toMatchObject({
        status: "stale",
        undo: { body: { state: "rejected", environment_ids: [8] } },
      });
    } else {
      expect(result).toMatchObject({ status: "confirmed", receipt: { link: oldItem } });
      expect(result).not.toHaveProperty("undo");
    }
    expect(f.writes).toEqual([ready.write]);
  }
);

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

  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(f.next.run_attempt).toBe(2);
  expect(checked).not.toHaveProperty("undo");
  expect(checked).toMatchObject({
    status: "confirmed",
    reason: expect.any(String),
    receipt: {
      read_back: { review: approval, approved_attempt: 1, supersession: "lookup_failed" },
    },
  });
  expect(f.writes).toEqual([ready.write]);
});

test("stale deployment does not use approval history while the replacement gate is still pending", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  f.plantApprovedReplacement();
  f.gates.set(42, pending);

  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(checked).toMatchObject({
    status: "confirmed",
    receipt: { source_id_kind: "intent_marker", read_back: { review: approval } },
  });
  expect(checked).not.toHaveProperty("undo");
});

test("keeps a confirmed deployment decision if the replacement list read fails", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  const read: GitHubRead = (config, repository, route) =>
    route.startsWith(`${path}/actions/runs?`)
      ? Promise.resolve(new Response(null, { status: 502 }))
      : f.read(config, repository, route);
  const checked = await verifyGitHubAct(accepted(), read);
  expect(checked).toMatchObject({
    status: "confirmed",
    reason: expect.any(String),
    receipt: {
      link: oldItem,
      read_back: { review: approval, job: { id: 821 }, supersession: "lookup_failed" },
    },
  });
  expect(checked).not.toHaveProperty("undo");
});

test("records a released stale approval without inventing a native review ID or timestamp", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  f.plantApprovedReplacement();
  f.gates.set(41, []);
  f.old.status = "in_progress";
  f.history.set(41, [approval]);
  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(checked).toMatchObject({
    status: "stale",
    reason: expect.stringContaining(newItem),
    receipt: {
      link: oldItem,
      read_back: { review: approval, replacement: newItem, outcome: "released" },
    },
  });
  expect(checked).not.toHaveProperty("undo");
  if (checked.status !== "stale") throw new Error("Expected the released job's stale receipt");
  expect(checked.receipt).toMatchObject({
    source_id: sourceId,
    source_id_kind: "intent_marker",
  });
  expect(checked.receipt).not.toHaveProperty("acted_at");
});

test("does not confirm a different writer with the same login", async () => {
  const f = fixture();
  f.history.set(41, [{ ...approval, comment: text.replace("judge session", "judge other") }]);
  expect(await verifyGitHubAct(accepted(), f.read)).toMatchObject({ status: "unknown" });
  f.history.set(41, [approval]);
  expect(await verifyGitHubAct(accepted(), f.read)).toMatchObject({ status: "confirmed" });
});

test.each([
  { token_id: undefined },
  { judge_session: "other-session" },
  { write_source_id: undefined },
  { write_source_id: "42/8:Owner proxy act intent (judge session)." },
  { http_status: undefined },
  { http_status: 422 },
])("does not attribute an exact GitHub review with send evidence %j", async (invalid) => {
  const f = fixture();
  f.history.set(41, [approval]);
  const sent = accepted();
  const unproved = { ...sent, entry: { ...sent.entry, ...invalid } };
  expect(await verifyGitHubAct(unproved, f.read)).toMatchObject({ status: "unknown" });
  expect(await verifyGitHubAct(sent, f.read)).toMatchObject({
    status: "confirmed",
    receipt: { source_id: sourceId, token_id: "deployment-token" },
  });
});

test("keeps matching review history without confirming an unproved receiving attempt", async () => {
  const f = fixture();
  const prepared = await prepareGitHubAct(context, f.read);
  if (prepared.status !== "ready") throw new Error("Expected an approval request");
  f.old.run_attempt = 2;
  expect(deploymentWriteSourceId(context)).toBe(sourceId);
  expect(f.send(prepared.write).ok).toBe(true);
  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(checked).toMatchObject({
    status: "unknown",
    read_back: {
      review: approval,
      judged_attempt: 1,
      run: { attempt: 2 },
      attempt_attribution: "unknown",
      write_binding: "run_and_environment",
    },
  });
  expect(checked).not.toHaveProperty("receipt");
  expect(checked).not.toHaveProperty("undo");
});

test("keeps the original attempt independently proved before a rerun during the replacement lookup", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  expect(f.send(ready.write).ok).toBe(true);
  const query = new URLSearchParams({ created: `>=${created}`, per_page: "100" });
  f.afterRead.set(`${path}/actions/runs?${query}`, () => {
    f.old.run_attempt = 2;
  });
  const checked = await verifyGitHubAct(accepted(), f.read);
  expect(checked).toMatchObject({
    status: "confirmed",
    reason: expect.any(String),
    receipt: {
      read_back: {
        review: approval,
        approved_attempt: 1,
        job: { id: 821 },
        current_run: { attempt: 2 },
      },
    },
  });
  expect(checked).not.toHaveProperty("undo");
});

test("attributes the approval to a different attempt when matching pre-POST and source observations prove it", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  f.old.run_attempt = 2;
  const refreshed = await githubActs.refreshGitHubAct(context, ready.write, f.read);
  expect(refreshed).toEqual({ ...ready, observed_attempt: 2 });
  expect(f.send(ready.write).ok).toBe(true);
  const observed = accepted({ ...context, entry: { ...entry, write_observed_attempt: 2 } });
  const checked = await verifyGitHubAct(observed, f.read);
  expect(checked).toMatchObject({
    status: "confirmed",
    reason: expect.any(String),
    receipt: {
      link: oldItem,
      source_id: sourceId,
      read_back: { review: approval, judged_attempt: 1, approved_attempt: 2, job: { id: 921 } },
    },
  });
  expect(checked).not.toHaveProperty("undo");
  if (checked.status !== "confirmed") throw new Error("Expected a confirmed deployment decision");
  const directory = await mkdtemp(join(tmpdir(), "deployment-act-receipt-"));
  try {
    const ledgerPath = join(directory, "ledger.md");
    const ledger = openLedger(ledgerPath);
    const sent = await ledger.append(
      newEntry({ ...observed.entry, id: undefined, type: "sent", state: "sent", mode: "decide" })
    );
    await transitionAct(ledger, sent, sent.session, "confirmed", { ...checked.receipt });
    expect((await openLedger(ledgerPath).readDays()).at(-1)).toMatchObject({
      type: "confirmed",
      read_back: { approved_attempt: 2, attempt_condition: "unsupported" },
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each(["environment ID", "head SHA", "workflow path"] as const)(
  "refresh refuses a prepared deployment when the %s changes before the send",
  async (changed) => {
    const f = fixture();
    expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
    if (changed === "environment ID") {
      f.gates.set(41, [{ ...pending[0], environment: { ...environment, id: 9 } }]);
    } else if (changed === "head SHA") {
      f.old.head_sha = newSha;
    } else {
      f.old.path = ".github/workflows/other-deploy.yml";
    }
    const refreshed = await githubActs.refreshGitHubAct(context, ready.write, f.read);
    if (refreshed.status === "ready") f.send(refreshed.write);
    expect(refreshed.status).toBe(changed === "environment ID" ? "answered" : "changed");
    expect(f.writes).toEqual([]);
    expect(f.history.get(41)).toEqual([]);
  }
);

test("refresh refuses a deployment when GitHub reruns between the gate and run reads", async () => {
  const f = fixture();
  expect(await prepareGitHubAct(context, f.read)).toEqual(ready);
  f.afterRead.set(actionPath, () => {
    f.old.run_attempt = 2;
  });
  const refreshed = await githubActs.refreshGitHubAct(context, ready.write, f.read);
  if (refreshed.status === "ready") f.send(refreshed.write);
  expect(refreshed).toEqual({
    status: "rerun",
    reason: expect.any(String),
    observed_attempt: 2,
  });
  expect(f.writes).toEqual([]);
});

test("does not confirm a native decision when the source changes the judged SHA", async () => {
  const f = fixture();
  expect((await prepareGitHubAct(context, f.read)).status).toBe("ready");
  f.old.head_sha = f.next.head_sha;
  f.history.set(41, [approval]);
  expect(await verifyGitHubAct(accepted(), f.read)).toMatchObject({
    status: "unknown",
    read_back: { review: approval, run: { head: f.next.head_sha } },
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
  const withReceipt = { ...rejecting, records: [confirmed] };
  const prepared = await prepareGitHubAct(withReceipt, f.read);
  expect(prepared).toEqual({
    status: "ready",
    write: {
      path: actionPath,
      method: "POST",
      body: { state: "rejected", environment_ids: [8], comment: text },
    },
  });
  if (prepared.status !== "ready") throw new Error("Expected the original run to be rejectable");
  f.old.run_attempt = 2;
  expect(await githubActs.refreshGitHubAct(withReceipt, prepared.write, f.read)).toMatchObject({
    status: "ready",
    observed_attempt: 2,
  });
  const finalContext = {
    ...withReceipt,
    entry: { ...rejecting.entry, write_observed_attempt: 2 },
  };
  expect(await refreshDeploymentRejection(finalContext, prepared.write, f.read)).toBe(true);
  f.afterRead.set(`${path}/actions/runs/42/approvals?per_page=100`, () => {
    f.afterRead.set(`${path}/actions/runs/41`, () => {
      f.gates.set(41, []);
    });
  });
  expect(await refreshDeploymentRejection(finalContext, prepared.write, f.read)).toBe(false);
  f.gates.set(41, pending);
  f.old.run_attempt = 3;
  expect(await refreshDeploymentRejection(finalContext, prepared.write, f.read)).toMatchObject({
    status: "rerun",
    observed_attempt: 3,
  });
  f.next.run_attempt = 2;
  const refreshed = await githubActs.refreshGitHubAct(withReceipt, prepared.write, f.read);
  if (refreshed.status === "ready") f.send(refreshed.write);
  expect(f.writes).toEqual([]);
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
