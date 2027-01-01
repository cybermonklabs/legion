import {
  type Cursor,
  compareTime,
  type EvidenceItem,
  type GitHubConfig,
  type GitHubKind,
  githubHistory,
  type HistoryEvent,
  id,
  matching,
  object,
  ReadClient,
  type Row,
  recordTime,
  required,
  rows,
  SourceError,
  text,
  time,
} from "./record-model.ts";

const deliveryTypes = ["pull_request", "pull_request_review", "deployment_review", "workflow_run"];
const pageSize = 100;
const runListLimit = 1000;

function teamName(repo: string, team: Row): string {
  return `${repo.split("/")[0]}/${required(team.slug, "GitHub team slug")}`.toLowerCase();
}

function eventMember(repo: string, row: Row): string | null {
  if (row.requested_reviewer != null)
    return required(
      object(row.requested_reviewer, "GitHub reviewer").login,
      "GitHub reviewer login"
    ).toLowerCase();
  if (row.requested_team != null)
    return teamName(repo, object(row.requested_team, "GitHub review team"));
  return null;
}

function matchesOwner(config: GitHubConfig, member: string): boolean {
  return member === config.owner || config.teams.includes(member);
}

function reviewTargets(config: GitHubConfig, repo: string, pr: Row): string[] {
  const users = rows(pr.requested_reviewers, "GitHub requested reviewers");
  const teams = rows(pr.requested_teams, "GitHub requested teams");
  return [
    ...users.map((user) => required(user.login, "GitHub reviewer login").toLowerCase()),
    ...teams.map((team) => teamName(repo, team)),
  ].filter((member) => matchesOwner(config, member));
}

function deploymentTargets(config: GitHubConfig, repo: string, value: unknown): string[] {
  return rows(value, "GitHub deployment reviewers")
    .map((row) => {
      const reviewer = object(row.reviewer, "GitHub deployment reviewer");
      if (row.type === "User")
        return required(reviewer.login, "GitHub user reviewer").toLowerCase();
      if (row.type === "Team") return teamName(repo, reviewer);
      throw new SourceError("GitHub deployment reviewer has an unknown type");
    })
    .filter((member) => matchesOwner(config, member));
}

function runItem(
  repo: string,
  run: Row,
  environment: string,
  target: string,
  source_at: string | null
) {
  const { item, revision } = workflowRun(repo, run);
  return {
    item,
    partition: environment,
    revision,
    source_at,
    target,
    event_id: null,
  };
}

export function itemKey(row: EvidenceItem): string {
  return row.partition === undefined ? row.item : `${row.item}\n${row.partition}`;
}

export function reviewPartitions<T extends EvidenceItem>(row: T): T[] {
  if (row.partition !== undefined || row.target === null) return [row];
  return row.target.split(",").map((target) => ({ ...row, target, partition: target }));
}

interface Delivery {
  id: string;
  event: string;
  at: string;
  payload: Row;
}

interface DeploymentDecision {
  state: string;
  actor: { kind: "github"; id: string };
  environments: string[];
}

interface DeploymentApproval extends DeploymentDecision {
  comment: string | null;
}

export interface DeploymentAttemptCoverage {
  source: "native" | "event" | "snapshot";
  status: "active" | "succeeded" | "unsuccessful";
  conclusionPresent: boolean;
  gateOwner: "owner" | "other";
  approval: "matching" | "unrelated" | "missing";
  deliverySeen: boolean;
  window: "inside" | "outside";
}

export function deploymentRunCoverage(
  attempts: readonly DeploymentAttemptCoverage[]
): "ok" | "unknown" {
  if (attempts.length === 0) return "unknown";
  for (const attempt of attempts) {
    if (attempt.source !== "native") return "unknown";
    if (attempt.window === "outside") {
      if (attempt.conclusionPresent === (attempt.status === "active")) return "unknown";
      continue;
    }
    if (
      attempt.status !== "succeeded" ||
      !attempt.conclusionPresent ||
      attempt.gateOwner !== "owner" ||
      attempt.approval !== "matching" ||
      !attempt.deliverySeen
    )
      return "unknown";
  }
  return "ok";
}

interface DeploymentCompletion {
  type: "deployment_completion";
  item: string;
  revision: string;
  event_id: string;
  conclusion: string | null;
}

interface OtherDeploymentRequest {
  type: "deployment_other_request";
  item: string;
  revision: string;
  partition: string;
  event_id: string;
  source_at: string;
}

interface DeploymentRun {
  repo: string;
  item: string;
  revision: string;
  attempt: number;
  event_id: string | null;
  source: DeploymentAttemptCoverage["source"];
  window: "before" | "inside" | "after";
  outcome: DeploymentAttemptCoverage["status"] | "unknown";
  conclusion: string | null;
  completedDelivery?: DeploymentCompletion;
  conflictingCompletions?: true;
}

const activeRunStatuses: Readonly<Record<string, true>> = {
  in_progress: true,
  pending: true,
  queued: true,
  requested: true,
  waiting: true,
};
const completedRunConclusions: Readonly<Record<string, true>> = {
  action_required: true,
  cancelled: true,
  failure: true,
  neutral: true,
  skipped: true,
  stale: true,
  startup_failure: true,
  success: true,
  timed_out: true,
};

function workflowRunOutcome(run: Row): DeploymentRun["outcome"] {
  const status = text(run.status);
  if (status === "completed") {
    const conclusion = text(run.conclusion);
    if (
      conclusion === null ||
      !Object.hasOwn(completedRunConclusions, conclusion) ||
      !text(run.updated_at)
    )
      return "unknown";
    return conclusion === "success" ? "succeeded" : "unsuccessful";
  }
  if (status !== null && Object.hasOwn(activeRunStatuses, status) && run.conclusion == null)
    return "active";
  return "unknown";
}

function workflowRun(repo: string, run: Row): DeploymentRun {
  const runId = id(run.id, "GitHub run ID");
  const attempt = id(run.run_attempt, "GitHub run attempt");
  return {
    repo,
    item: `${repo}/actions/runs/${runId}`,
    revision: `${runId}:${attempt}`,
    attempt,
    event_id: null,
    source: "native",
    window: "inside",
    outcome: workflowRunOutcome(run),
    conclusion: text(run.conclusion),
  };
}

function observedRun(
  row: { item: string; revision: string | null; event_id: string | null },
  source: "event" | "snapshot"
): DeploymentRun {
  const [repo, runId] = row.item.split("/actions/runs/");
  const revision = required(row.revision, "GitHub deployment attempt revision");
  const [revisionId, value] = revision.split(":");
  const attempt = Number(value);
  if (!repo || runId !== revisionId || !Number.isSafeInteger(attempt) || attempt < 1)
    throw new SourceError("GitHub deployment observation has an invalid attempt identity");
  return {
    repo,
    item: row.item,
    revision,
    attempt,
    event_id: row.event_id,
    source,
    window: "inside",
    outcome: "unknown",
    conclusion: null,
  };
}

function nativeRun(
  repo: string,
  row: Row,
  start: string,
  end: string,
  observed?: DeploymentRun
): DeploymentRun {
  const run = workflowRun(repo, row);
  const startedAt = row.run_started_at ?? row.created_at;
  const began =
    startedAt == null ? null : time(startedAt, "GitHub workflow run attempt start time");
  if (run.outcome === "succeeded" || run.outcome === "unsuccessful") {
    const completed = time(row.updated_at, "GitHub workflow run attempt completion time");
    if (began !== null && compareTime(completed, began) < 0)
      throw new SourceError("GitHub workflow run attempt completion preceded its start");
    if (compareTime(completed, start) < 0) run.window = "before";
  }
  if (began !== null && compareTime(began, end) > 0) run.window = "after";
  run.event_id = observed?.event_id ?? null;
  const delivery = observed?.completedDelivery;
  if (delivery !== undefined) {
    run.completedDelivery = delivery;
    if (
      observed?.conflictingCompletions ||
      run.outcome === "active" ||
      run.window !== "inside" ||
      (delivery.conclusion !== null && delivery.conclusion !== run.conclusion)
    )
      throw new SourceError(
        "GitHub workflow run attempt metadata contradicts a completion delivery"
      );
  }
  return run;
}

function isDeploymentDecision(event: HistoryEvent): boolean {
  return (
    event.source_type === "deployment_review.approved" ||
    event.source_type === "deployment_review.rejected"
  );
}

export type DeploymentHistoryEvidence = {
  type: "deployment_history";
  source: "github";
  kind: "deployments";
  scope: string;
  item: string;
  revision: string;
  event_id: string | null;
  source_ref: string;
  observed_at: string;
  status: "ok" | "unknown";
  reason?: string;
  decisions: DeploymentDecision[];
};

function approvalCommentDigest(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0
    ? new Bun.CryptoHasher("sha256").update(value).digest("hex")
    : undefined;
}

function otherDeploymentRequest(
  requests: readonly OtherDeploymentRequest[],
  waits: readonly (EvidenceItem | HistoryEvent)[],
  revision: string | null,
  partition: string
): OtherDeploymentRequest | undefined {
  const matches = requests.filter(
    (row) => row.revision === revision && row.partition === partition
  );
  if (
    matches.length !== 1 ||
    waits.some((row) => row.revision === revision && row.partition === partition)
  )
    return;
  return matches[0];
}

function matchesDeploymentDecisions(
  approvals: readonly DeploymentApproval[],
  recorded: readonly HistoryEvent[],
  provenUnrelated: ReadonlySet<string>
): boolean {
  if (approvals.some(({ environments }) => environments.length === 0)) return false;
  const native = approvals.flatMap(({ state, actor, comment, environments }) =>
    environments.map((partition) => ({
      state,
      actor: actor.id.toLowerCase(),
      partition,
      comment: approvalCommentDigest(comment),
    }))
  );
  for (const event of recorded) {
    if (event.actor === null || event.partition === undefined) return false;
    const comment = event.approval_comment_digest;
    const actor = event.actor.id.toLowerCase();
    const state = event.source_type.slice("deployment_review.".length);
    const positions = native.flatMap((approval, i) =>
      approval.state === state &&
      approval.actor === actor &&
      approval.partition === event.partition &&
      (comment === undefined || comment === approval.comment)
        ? [i]
        : []
    );
    if (positions.length !== 1 || positions[0] === undefined) return false;
    native.splice(positions[0], 1);
  }
  return native.every(({ partition }) => provenUnrelated.has(partition));
}

function ownerDeploymentGates(run: DeploymentRun, waits: readonly (EvidenceItem | HistoryEvent)[]) {
  const observed = new Set<string>();
  const pending = new Set<string>();
  for (const row of waits) {
    if (row.revision !== run.revision || row.partition === undefined) continue;
    if (!("action" in row) || row.action === "arrival") {
      observed.add(row.partition);
      pending.add(row.partition);
    } else if (isDeploymentDecision(row) && row.actor !== null) {
      pending.delete(row.partition);
    }
  }
  return { observed, pending };
}

function deploymentStatusReason(
  run: DeploymentRun,
  outcome: DeploymentRun["outcome"],
  pending: boolean,
  approvalsKnown: boolean,
  hasOwnerGate: boolean,
  decisions: readonly DeploymentDecision[],
  readError?: string
): string {
  if (readError !== undefined)
    return `Could not reconcile GitHub approval history for ${run.item}. ${readError}`;
  if (outcome === "unknown")
    return `GitHub run ${run.item} has no verified status for attempt ${run.attempt}`;
  if (run.conclusion === "cancelled" && pending)
    return `GitHub run ${run.item} was cancelled while an owner gate waited for a decision`;
  if (outcome === "unsuccessful")
    return `GitHub run ${run.item} reached ${run.conclusion} and approval history cannot rule out unobserved owner gates`;
  if (!approvalsKnown)
    return `GitHub approval history for ${run.item} does not establish gate timing, reviewer eligibility, or decision attempt`;
  if (decisions.length === 0 && !hasOwnerGate)
    return `GitHub run ${run.item} has empty approval history and no observed owner gate for attempt ${run.attempt}`;
  if (outcome === "active")
    return `GitHub run ${run.item} has no terminal conclusion for attempt ${run.attempt}`;
  return `GitHub approval history for ${run.item} does not account for an owner gate for attempt ${run.attempt}`;
}

interface StreamState {
  seq: number;
  offset: number;
  stream: string | null;
  through: string | null;
}

export class GitHubRecorder {
  private client: ReadClient;
  private approvalReads = new Map<string, Promise<DeploymentApproval[]>>();
  private environmentReads = new Map<string, Promise<string[]>>();
  private reviewTimelineReads = new Map<string, Promise<Row[]>>();

  constructor(private config: GitHubConfig) {
    this.client = new ReadClient(config, "github");
  }

  async checkIdentity(): Promise<void> {
    const identity = object((await this.client.get("/user")).body, "GitHub user");
    if (!matching(identity.login, this.config.owner))
      throw new SourceError("GitHub owner mismatch");
  }

  async waiting(repo: string, kind: GitHubKind): Promise<EvidenceItem[]> {
    if (kind === "code_owner_reviews") {
      const prs = await this.pages(`/repos/${repo}/pulls?state=open`, "GitHub open pull requests");
      return prs.flatMap((pr) => {
        return reviewTargets(this.config, repo, pr).map((target) => ({
          item: `${repo}#${id(pr.number, "GitHub pull request number")}`,
          revision: required(
            object(pr.head, "GitHub pull request head").sha,
            "GitHub pull request SHA"
          ),
          source_at: null,
          target,
          partition: target,
          event_id: null,
        }));
      });
    }
    const result = new Map<string, EvidenceItem>();
    for (let page = 1; ; page += 1) {
      const path = `/repos/${repo}/actions/runs?status=waiting&per_page=${pageSize}&page=${page}`;
      const { body, headers } = await this.client.get(path);
      const list = object(body, "GitHub waiting workflow runs");
      if (id(list.total_count, "GitHub waiting workflow total") >= runListLimit) {
        throw new SourceError("GitHub waiting workflow run list reaches its 1,000-result bound");
      }
      const runs = rows(list.workflow_runs, "GitHub waiting workflow runs");
      for (const run of runs) {
        const pending = await this.client.get(
          `/repos/${repo}/actions/runs/${id(run.id, "GitHub run ID")}/pending_deployments`
        );
        for (const p of rows(pending.body, "GitHub pending deployments")) {
          const targets = deploymentTargets(this.config, repo, p.reviewers);
          if (targets.length === 0) continue;
          const env = required(
            object(p.environment, "GitHub deployment environment").name,
            "GitHub deployment environment name"
          );
          const item = runItem(repo, run, env, targets.join(","), null);
          result.set(itemKey(item), item);
        }
      }
      if (!this.hasNext(headers, runs.length)) return [...result.values()];
    }
  }

  async poll(
    cursor: Cursor,
    active: ReadonlyMap<string, HistoryEvent | EvidenceItem>,
    seen: ReadonlySet<string>,
    start: string,
    end: string | null,
    history: readonly HistoryEvent[],
    deploymentSnapshots: readonly EvidenceItem[],
    priorDeploymentEvidence: readonly Row[]
  ) {
    this.approvalReads.clear();
    this.environmentReads.clear();
    this.reviewTimelineReads.clear();
    const file = this.config.events_file === null ? null : Bun.file(this.config.events_file);
    if (file === null) return null;
    if (!(await file.exists())) throw new SourceError("GitHub App delivery journal is missing");
    const head = await file.slice(0, 65_536).text();
    const newline = head.indexOf("\n");
    if (newline === -1)
      throw new SourceError("GitHub App delivery journal has no complete manifest");
    const manifest = this.journalRow(head.slice(0, newline));
    const stream = required(manifest.stream_id, "GitHub App delivery stream ID");
    if (
      manifest.type !== "stream" ||
      (cursor.github_stream !== null && stream !== cursor.github_stream)
    ) {
      throw new SourceError("GitHub App delivery journal changed its stream identity");
    }
    if (
      compareTime(time(manifest.started_at, "GitHub App capture start"), start) > 0 ||
      !Array.isArray(manifest.repositories) ||
      ![...this.config.repositories, ...this.config.deploy_repositories].every((repo) =>
        (manifest.repositories as unknown[]).includes(repo)
      ) ||
      !Array.isArray(manifest.events) ||
      !deliveryTypes.every((event) => (manifest.events as unknown[]).includes(event))
    ) {
      throw new SourceError(
        "GitHub App delivery journal does not cover the window, repositories and required event types"
      );
    }
    const state: StreamState = {
      seq: cursor.github,
      offset: cursor.github_offset || Buffer.byteLength(head.slice(0, newline + 1)),
      stream,
      through: cursor.github_through,
    };
    if (file.size < state.offset)
      throw new SourceError("GitHub App delivery journal was truncated");
    const owned = new Map(active);
    const known = new Set(seen);
    const events: HistoryEvent[] = [];
    const deploymentCompletions: DeploymentCompletion[] = [];
    const deploymentOtherRequests: OtherDeploymentRequest[] = [];
    let count = 0;
    const lines = (await file.slice(state.offset).text()).split("\n");
    lines.pop();
    for (const line of lines) {
      const row = this.journalRow(line);
      const seq = id(row.seq, "GitHub App delivery sequence");
      if (seq !== state.seq + 1)
        throw new SourceError("GitHub App delivery journal has a sequence gap");
      state.seq = seq;
      state.offset += Buffer.byteLength(line) + 1;
      if (row.type === "horizon") {
        const through = time(row.through, "GitHub App delivery horizon");
        if (state.through !== null && compareTime(through, state.through) < 0)
          throw new SourceError("GitHub App delivery horizon regressed");
        state.through = through;
        continue;
      }
      if (row.type !== "delivery")
        throw new SourceError("GitHub App delivery journal has an unknown record type");
      const delivery: Delivery = {
        id: required(row.event_id, "GitHub delivery ID"),
        event: required(row.event, "GitHub delivery event"),
        at: time(row.delivered_at, "GitHub delivery timestamp"),
        payload: object(row.payload, "GitHub delivery payload"),
      };
      if (!deliveryTypes.includes(delivery.event)) continue;
      const repository =
        delivery.payload.repository ??
        object(delivery.payload.workflow_run, "GitHub delivery run").repository;
      const repo = required(
        object(repository, "GitHub delivery repository").full_name,
        "GitHub repository name"
      ).toLowerCase();
      const repositories = delivery.event.startsWith("pull_request")
        ? this.config.repositories
        : this.config.deploy_repositories;
      if (!repositories.includes(repo) || compareTime(delivery.at, start) <= 0) continue;
      if (delivery.event === "workflow_run" && delivery.payload.action === "completed") {
        const run = object(delivery.payload.workflow_run, "GitHub workflow run");
        const completedAt = time(run.updated_at, "GitHub run completion time");
        if (
          compareTime(completedAt, start) <= 0 ||
          (end !== null && compareTime(completedAt, end) > 0)
        )
          continue;
        const completion = workflowRun(repo, run);
        deploymentCompletions.push({
          type: "deployment_completion",
          item: completion.item,
          revision: completion.revision,
          event_id: delivery.id,
          conclusion: completion.conclusion,
        });
      }
      count += 1;
      const observed = await this.lifecycle(delivery, repo, owned, known, start);
      for (const event of observed) {
        if (
          compareTime(event.source_at, start) <= 0 ||
          (end !== null && compareTime(event.source_at, end) > 0)
        )
          continue;
        known.add(`${event.event_id}\n${itemKey(event)}`);
        if (event.source_type === "deployment_review.requested" && event.unmatched) {
          deploymentOtherRequests.push({
            type: "deployment_other_request",
            item: event.item,
            revision: required(event.revision, "GitHub deployment request revision"),
            partition: required(event.partition, "GitHub deployment request environment"),
            event_id: required(event.event_id, "GitHub deployment request delivery ID"),
            source_at: event.source_at,
          });
          continue;
        }
        events.push(event);
        if (event.kind === "code_owner_reviews") known.add(`${event.event_id}\n${event.item}`);
        if (event.source_ref) known.add(event.source_ref);
        if (event.unmatched) continue;
        if (event.action === "arrival") owned.set(itemKey(event), event);
        else owned.delete(itemKey(event));
      }
    }
    const deploymentHistory: DeploymentHistoryEvidence[] = [];
    const discoveryErrors = new Map<string, string>();
    if (end === null)
      return {
        events,
        count,
        state,
        deploymentCompletions,
        deploymentOtherRequests,
        deploymentHistory,
        discoveryErrors,
      };

    const deploymentEvents = [...history, ...events].filter(
      (event) => event.kind === "deployments"
    );
    const waits = [...deploymentSnapshots, ...deploymentEvents.filter((event) => !event.unmatched)];
    const runs = new Map<string, DeploymentRun>();
    for (const row of [...deploymentSnapshots, ...deploymentEvents]) {
      const source = "action" in row ? "event" : "snapshot";
      runs.set(`${row.item}\n${row.revision}`, observedRun(row, source));
    }
    const otherRequests = new Map<string, OtherDeploymentRequest>();
    for (const row of [
      ...priorDeploymentEvidence,
      ...deploymentCompletions,
      ...deploymentOtherRequests,
    ]) {
      const key = `${row.item}\n${row.revision}`;
      const evidence = {
        item: required(row.item, "GitHub deployment evidence item"),
        revision: required(row.revision, "GitHub deployment evidence revision"),
        event_id: text(row.event_id),
      };
      if (row.type === "deployment_other_request") {
        const request: OtherDeploymentRequest = {
          type: row.type,
          ...evidence,
          partition: required(row.partition, "GitHub deployment request environment"),
          event_id: required(row.event_id, "GitHub deployment request delivery ID"),
          source_at: time(row.source_at, "GitHub deployment request time"),
        };
        otherRequests.set(request.event_id, request);
      }
      if (row.type === "deployment_completion") {
        const completion: DeploymentCompletion = {
          type: "deployment_completion",
          ...evidence,
          event_id: required(row.event_id, "GitHub workflow completion delivery ID"),
          conclusion: text(row.conclusion),
        };
        const run = observedRun(evidence, "event");
        const previous = runs.get(key);
        const conclusion = previous?.completedDelivery?.conclusion ?? null;
        run.completedDelivery = conclusion === null ? completion : previous?.completedDelivery;
        if (
          previous?.conflictingCompletions ||
          (conclusion !== null &&
            completion.conclusion !== null &&
            conclusion !== completion.conclusion)
        )
          run.conflictingCompletions = true;
        runs.set(key, run);
      } else if (!runs.has(key)) {
        runs.set(key, observedRun(evidence, "event"));
      }
    }

    const startSecond = `${start.slice(0, 19)}Z`;
    for (const repo of this.config.deploy_repositories) {
      try {
        const list = await this.pages(
          `/repos/${repo}/actions/runs`,
          "GitHub workflow runs",
          "workflow_runs"
        );
        for (const row of list) {
          if (
            row.created_at != null &&
            compareTime(time(row.created_at, "GitHub workflow run creation time"), end) > 0
          )
            continue;
          const candidate = workflowRun(repo, row);
          const key = `${candidate.item}\n${candidate.revision}`;
          const observed = runs.get(key);
          try {
            runs.set(key, nativeRun(repo, row, startSecond, end, observed));
          } catch (error) {
            if (!(error instanceof SourceError)) throw error;
            runs.set(key, { ...(observed ?? candidate), outcome: "unknown" });
          }
        }
      } catch (error) {
        if (!(error instanceof SourceError)) throw error;
        discoveryErrors.set(repo, error.message);
      }
    }
    const attempts = await this.discoverRunAttempts(runs, startSecond, end, discoveryErrors);
    for (const group of attempts.values()) {
      const item = group[0]?.item;
      deploymentHistory.push(
        ...(await this.deploymentHistory(
          group,
          deploymentEvents.filter((event) => event.item === item && isDeploymentDecision(event)),
          waits.filter((event) => event.item === item),
          [...otherRequests.values()].filter((request) => request.item === item)
        ))
      );
    }
    return {
      events,
      count,
      state,
      deploymentCompletions,
      deploymentOtherRequests,
      deploymentHistory,
      discoveryErrors,
    };
  }

  private async discoverRunAttempts(
    runs: Map<string, DeploymentRun>,
    start: string,
    end: string,
    discoveryErrors: Map<string, string>
  ): Promise<Map<string, DeploymentRun[]>> {
    const latestByItem = new Map<string, DeploymentRun>();
    for (const run of runs.values()) {
      const latest = latestByItem.get(run.item);
      if (latest === undefined || run.attempt > latest.attempt) latestByItem.set(run.item, run);
    }

    const groups = new Map<string, DeploymentRun[]>();
    for (const { item, repo, revision, attempt: latestAttempt } of latestByItem.values()) {
      const runId = revision.split(":")[0];
      const group: DeploymentRun[] = [];
      groups.set(item, group);
      for (let attempt = latestAttempt; attempt > 0; attempt -= 1) {
        const revision = `${runId}:${attempt}`;
        const known = runs.get(`${item}\n${revision}`);
        let run = known;
        if (
          known?.source !== "native" ||
          known.outcome === "unknown" ||
          (attempt < latestAttempt && known.outcome === "active")
        ) {
          const path = `/repos/${item}/attempts/${attempt}`;
          try {
            const { body } = await this.client.get(path);
            run = nativeRun(repo, object(body, "GitHub workflow run attempt"), start, end, known);
            if (run.item !== item || run.attempt !== attempt)
              throw new SourceError(
                "GitHub workflow run attempt identity did not match the request"
              );
            if (run.outcome === "unknown" || (attempt < latestAttempt && run.outcome === "active"))
              throw new SourceError(
                "GitHub workflow run attempt status or conclusion was unavailable"
              );
          } catch (error) {
            if (!(error instanceof SourceError)) throw error;
            run = {
              ...(known ?? observedRun({ item, revision, event_id: null }, "event")),
              outcome: "unknown",
              window: "inside",
            };
            const reason = `Could not reconcile GitHub workflow run attempt ${path}. ${error.message}`;
            discoveryErrors.set(
              repo,
              [discoveryErrors.get(repo), reason].filter(Boolean).join("\n")
            );
          }
        }
        if (!run) throw new SourceError("GitHub workflow attempt was not enumerated");
        group.push(run);
        if (run.window === "before") {
          // Attempts are sequential. A native completion before the window bounds every older attempt.
          // Retain any older observation so a stale snapshot or conflicting delivery is still checked.
          for (let earlier = attempt - 1; earlier > 0; earlier -= 1) {
            const observed = runs.get(`${item}\n${runId}:${earlier}`);
            if (observed !== undefined) group.push(observed);
          }
          break;
        }
      }
    }
    return groups;
  }

  private journalRow(line: string): Row {
    try {
      return object(JSON.parse(line), "GitHub App delivery journal line");
    } catch {
      throw new SourceError("GitHub App delivery journal contains invalid JSON records");
    }
  }

  private hasNext(headers: Headers, count: number): boolean {
    if (count > pageSize) throw new SourceError("GitHub returned more rows than requested");
    const link = headers.get("link");
    return link === null ? count === pageSize : /;\s*rel="next"/.test(link);
  }

  private async pages(path: string, label: string, collection?: string): Promise<Row[]> {
    const all: Row[] = [];
    const workflowRunIds = new Set<number>();
    let workflowRunTotal: number | undefined;
    for (let page = 1; ; page += 1) {
      const { body, headers } = await this.client.get(
        `${path}${path.includes("?") ? "&" : "?"}per_page=${pageSize}&page=${page}`
      );
      const envelope = collection === undefined ? null : object(body, label);
      const list = rows(collection === undefined ? body : envelope?.[collection], label);
      if (collection === "workflow_runs") {
        const total = id(envelope?.total_count, "GitHub workflow run listing total_count");
        if (workflowRunTotal !== undefined && workflowRunTotal !== total)
          throw new SourceError(
            `GitHub workflow run listing total_count changed from ${workflowRunTotal} to ${total} while reading pages`
          );
        workflowRunTotal = total;
        for (const run of list) {
          const runId = id(run.id, "GitHub workflow run ID");
          if (workflowRunIds.has(runId))
            throw new SourceError(`GitHub workflow run listing repeated run ID ${runId}`);
          workflowRunIds.add(runId);
        }
      }
      all.push(...list);
      if (!this.hasNext(headers, list.length)) break;
    }
    if (workflowRunTotal !== undefined && workflowRunIds.size !== workflowRunTotal)
      throw new SourceError(
        `GitHub workflow run listing returned ${workflowRunIds.size} unique run IDs but reported ${workflowRunTotal}`
      );
    return all;
  }

  private approvals(item: string): Promise<DeploymentApproval[]> {
    const cached = this.approvalReads.get(item);
    if (cached !== undefined) return cached;
    const read = this.pages(`/repos/${item}/approvals`, "GitHub deployment approval history").then(
      (entries) =>
        entries.map((entry) => ({
          state: required(entry.state, "GitHub deployment approval state"),
          actor: {
            kind: "github" as const,
            id: required(
              object(entry.user, "GitHub deployment approval actor").login,
              "GitHub deployment approval actor login"
            ),
          },
          comment: typeof entry.comment === "string" ? entry.comment : null,
          environments: rows(entry.environments, "GitHub approved deployment environments").map(
            (environment) => required(environment.name, "GitHub environment name")
          ),
        }))
    );
    this.approvalReads.set(item, read);
    return read;
  }

  private environmentTargets(repo: string, environment: string): Promise<string[]> {
    const path = `/repos/${repo}/environments/${encodeURIComponent(environment)}`;
    const cached = this.environmentReads.get(path);
    if (cached !== undefined) return cached;
    const read = this.client.get(path).then(({ body }) => {
      const detail = object(body, "GitHub deployment environment");
      const rules = rows(detail.protection_rules, "GitHub environment protection rules");
      return rules.flatMap((rule) =>
        rule.type === "required_reviewers"
          ? deploymentTargets(this.config, repo, rule.reviewers)
          : []
      );
    });
    this.environmentReads.set(path, read);
    return read;
  }

  async deploymentReviewerTargets(repo: string): Promise<string[]> {
    const environments = await this.pages(
      `/repos/${repo}/environments`,
      "GitHub deployment environments",
      "environments"
    );
    const targets = await Promise.all(
      environments.map((environment) =>
        this.environmentTargets(repo, required(environment.name, "GitHub environment name"))
      )
    );
    return [...new Set(targets.flat())];
  }

  private async deploymentHistory(
    runs: readonly DeploymentRun[],
    recorded: readonly HistoryEvent[],
    waits: readonly (EvidenceItem | HistoryEvent)[],
    otherRequests: readonly OtherDeploymentRequest[]
  ): Promise<DeploymentHistoryEvidence[]> {
    const first = runs[0];
    if (first === undefined) return [];
    const { item, repo } = first;
    const attempts = runs.map((run) => {
      const gates = ownerDeploymentGates(run, waits);
      const conflictsWithWindow = run.window !== "inside" && gates.observed.size > 0;
      return {
        run,
        gates,
        outcome: conflictsWithWindow ? ("unknown" as const) : run.outcome,
        window:
          run.window === "inside" || conflictsWithWindow
            ? ("inside" as const)
            : ("outside" as const),
      };
    });
    let approvals: DeploymentApproval[] = [];
    let readError: string | undefined;
    let singleAttempt = false;
    if (attempts.some(({ window }) => window === "inside")) {
      try {
        approvals = await this.approvals(item);
        if (first.attempt === 1 && approvals.length > 0) {
          // Read the latest attempt after the run-wide approvals. The run list
          // and the attempt-specific endpoint cannot exclude a newer rerun.
          const { body } = await this.client.get(`/repos/${item}`);
          const latest = workflowRun(repo, object(body, "GitHub workflow run"));
          singleAttempt =
            latest.item === item &&
            latest.attempt === 1 &&
            latest.outcome === first.outcome &&
            latest.conclusion === first.conclusion;
        }
      } catch (error) {
        if (!(error instanceof SourceError)) throw error;
        readError = error.message;
      }
    }
    const recordedDecisionsAccountedFor = recorded.every((event) => {
      if (!event.unmatched) return true;
      if (event.partition === undefined) return false;
      const request = otherDeploymentRequest(otherRequests, waits, event.revision, event.partition);
      return request !== undefined && compareTime(request.source_at, event.source_at) <= 0;
    });
    const provenUnrelated = new Set<string>();
    if (singleAttempt) {
      // With one attempt, a solitary native approval can be tied to a recorded non-owner request.
      const partitions = approvals.flatMap(({ environments }) => environments);
      for (const partition of partitions) {
        if (
          partitions.indexOf(partition) === partitions.lastIndexOf(partition) &&
          !recorded.some((event) => event.partition === partition) &&
          otherDeploymentRequest(otherRequests, waits, first.revision, partition) !== undefined
        )
          provenUnrelated.add(partition);
      }
    }
    const decisions = approvals.map(({ state, actor, environments }) => ({
      state,
      actor,
      environments,
    }));
    const approvalKnown =
      singleAttempt &&
      readError === undefined &&
      recordedDecisionsAccountedFor &&
      matchesDeploymentDecisions(approvals, recorded, provenUnrelated);
    const assessed = attempts.map(({ run, gates, outcome, window }) => {
      const input: DeploymentAttemptCoverage = {
        source: run.source,
        status: outcome === "unknown" ? "active" : outcome,
        conclusionPresent: run.conclusion !== null,
        gateOwner: gates.observed.size > 0 ? "owner" : "other",
        deliverySeen: gates.observed.size > 0 && gates.pending.size === 0,
        approval:
          decisions.length > 0 && approvalKnown
            ? "matching"
            : decisions.length > 0
              ? "unrelated"
              : "missing",
        window,
      };
      const reason = deploymentStatusReason(
        run,
        outcome,
        gates.pending.size > 0,
        approvalKnown,
        gates.observed.size > 0,
        decisions,
        readError
      );
      return { run, input, reason };
    });
    const status = deploymentRunCoverage(assessed.map(({ input }) => input));
    return assessed.flatMap(({ run, input, reason }) => {
      const attemptStatus = status === "ok" ? status : deploymentRunCoverage([input]);
      // A missing ordinal already has a discovery error and no observed receipt.
      if (run.source === "event" && run.event_id === null) return [];
      if (input.window === "outside" && attemptStatus === "ok") return [];
      return [
        {
          type: "deployment_history",
          source: "github",
          kind: "deployments",
          scope: repo,
          item,
          revision: run.revision,
          event_id: run.event_id,
          source_ref: `/repos/${item}/approvals`,
          observed_at: recordTime(),
          status: attemptStatus,
          ...(attemptStatus === "unknown" ? { reason } : {}),
          decisions,
        },
      ];
    });
  }

  private async lifecycle(
    delivery: Delivery,
    repo: string,
    active: ReadonlyMap<string, HistoryEvent | EvidenceItem>,
    seen: ReadonlySet<string>,
    start: string
  ): Promise<HistoryEvent[]> {
    const { payload, event } = delivery;
    const action = required(payload.action, "GitHub delivery action");
    const kind: GitHubKind =
      event === "pull_request" || event === "pull_request_review"
        ? "code_owner_reviews"
        : "deployments";
    const observed_at = recordTime();
    const sender =
      event === "deployment_review"
        ? ((action === "requested" ? payload.requestor : payload.approver) ?? payload.sender)
        : payload.sender;
    const actor =
      sender == null
        ? null
        : {
            kind: "github",
            id: required(object(sender, "GitHub actor").login, "GitHub actor login"),
          };
    const base = {
      type: "event" as const,
      source: "github" as const,
      event_id: delivery.id,
      scope: repo,
      source_type: `${event}.${action}`,
      transport: githubHistory,
      observed_at,
      actor,
      kind,
    };
    if (kind === "code_owner_reviews") {
      const pr = object(payload.pull_request, "GitHub pull request delivery");
      const number = id(pr.number, "GitHub pull request number");
      const item = `${repo}#${number}`;
      if (seen.has(`${delivery.id}\n${item}`)) return [];
      const pending = [...active.values()].filter((row) => row.item === item);
      if (
        event === "pull_request" &&
        (action === "review_requested" || action === "review_request_removed")
      ) {
        const member = eventMember(repo, payload);
        if (member === null)
          throw new SourceError("GitHub review request delivery omitted original reviewer or team");
        if (!matchesOwner(this.config, member)) return [];
        const review = await this.reviewEvent(
          repo,
          number,
          action,
          member,
          actor?.id ?? null,
          delivery,
          seen
        );
        return [
          {
            ...base,
            item,
            target: member,
            partition: member,
            action: action === "review_requested" ? "arrival" : "close",
            revision: required(
              object(pr.head, "GitHub pull request head").sha,
              "GitHub pull request SHA"
            ),
            ...review,
          },
        ];
      }
      if (event === "pull_request" && action === "closed") {
        return pending.map((prior) => ({
          ...prior,
          ...base,
          action: "close",
          source_at: time(pr.closed_at, "GitHub pull request close time"),
        }));
      }
      if (event === "pull_request_review" && action === "submitted") {
        const review = object(payload.review, "GitHub submitted review");
        const reviewActor =
          review.user == null
            ? actor
            : {
                kind: "github",
                id: required(
                  object(review.user, "GitHub submitted review author").login,
                  "GitHub submitted review author login"
                ),
              };
        const login = reviewActor?.id.toLowerCase();
        const reviewId = id(review.id, "GitHub submitted review ID");
        if (reviewId === 0) throw new SourceError("GitHub submitted review ID must be positive");
        const submittedAt = time(review.submitted_at, "GitHub review submission time");
        const stillRequested = new Set(reviewTargets(this.config, repo, pr));
        const cleared = pending.filter(
          (row) => row.target !== null && !stillRequested.has(row.target)
        );
        let paired = cleared.find((row) => row.target === login);
        if (login !== undefined && !pending.some((row) => row.target === login)) {
          const sole = cleared.length === 1 ? cleared[0] : undefined;
          if (sole?.target && this.config.teams.includes(sole.target)) {
            const timeline = await this.reviewTimeline(`/repos/${repo}/issues/${number}/timeline`);
            const removed = timeline.some((entry) => {
              if (
                entry.event !== "review_request_removed" ||
                eventMember(repo, entry) !== sole.target
              )
                return false;
              const removedAt = time(entry.created_at, "GitHub review request timeline time");
              return (
                compareTime(removedAt, sole.source_at ?? start) >= 0 &&
                compareTime(removedAt, submittedAt) <= 0
              );
            });
            if (!removed) paired = sole;
          }
        }
        const unmatched = {
          item,
          revision: required(
            object(pr.head, "GitHub pull request head").sha,
            "GitHub pull request SHA"
          ),
          target: null,
          unmatched: true as const,
        };
        return [
          {
            ...(paired ?? unmatched),
            ...base,
            actor: reviewActor,
            action: "close",
            source_at: submittedAt,
            review_id: String(reviewId),
          },
        ];
      }
      return [];
    }
    if (event === "workflow_run" && action !== "completed") return [];
    if (event === "deployment_review" && !["requested", "approved", "rejected"].includes(action))
      return [];
    const job =
      payload.workflow_run == null && payload.workflow_job_run != null
        ? object(payload.workflow_job_run, "GitHub deployment workflow job")
        : null;
    const run =
      job === null
        ? object(payload.workflow_run, "GitHub workflow run")
        : { id: job.run_id, run_attempt: job.run_attempt };
    const identity = runItem(repo, run, "", this.config.owner, null);
    const candidates = [...active].filter(
      ([key, prior]) =>
        prior.item === identity.item &&
        prior.revision === identity.revision &&
        !seen.has(`${delivery.id}\n${key}`)
    );
    if (event === "workflow_run") {
      return candidates.map(([, prior]) => ({
        ...prior,
        ...base,
        action: "close",
        source_at: time(run.updated_at, "GitHub run completion time"),
      }));
    }
    if (action === "requested") {
      const environment = required(payload.environment, "GitHub deployment review environment");
      const item = { ...identity, partition: environment };
      if (seen.has(`${delivery.id}\n${itemKey(item)}`)) return [];
      const targets = deploymentTargets(this.config, repo, payload.reviewers);
      if (Array.isArray(payload.reviewers) && payload.reviewers.length === 0) return [];
      return [
        {
          ...item,
          ...base,
          target: targets.length > 0 ? targets.join(",") : null,
          ...(targets.length === 0 ? { unmatched: true as const } : {}),
          action: "arrival",
          source_at: time(payload.since, "GitHub deployment review request time"),
        },
      ];
    }
    const environment = text(payload.environment);
    let names = environment === null ? [] : [environment];
    if (environment === null && actor !== null) {
      try {
        const matches = (await this.approvals(identity.item)).filter(
          (entry) =>
            entry.state === action &&
            matching(entry.actor.id, actor.id) &&
            (typeof payload.comment !== "string" || entry.comment === payload.comment)
        );
        if (matches.length === 1) names = matches[0]?.environments ?? [];
      } catch (error) {
        if (!(error instanceof SourceError)) throw error;
      }
    }
    const close = {
      ...base,
      action: "close" as const,
      source_at: delivery.at,
      time_basis: "github_delivery" as const,
      approval_comment_digest: approvalCommentDigest(payload.comment),
    };
    return (names.length === 0 ? [undefined] : [...new Set(names)]).flatMap<HistoryEvent>(
      (name) => {
        const prior = candidates.find(([, row]) => row.partition === name)?.[1];
        if (prior !== undefined) return [{ ...prior, ...close }];
        const unmatched = {
          ...close,
          item: identity.item,
          revision: identity.revision,
          ...(name === undefined ? {} : { partition: name }),
          target: null,
          unmatched: true as const,
        };
        return seen.has(`${delivery.id}\n${itemKey(unmatched)}`) ? [] : [unmatched];
      }
    );
  }

  private reviewTimeline(path: string): Promise<Row[]> {
    const cached = this.reviewTimelineReads.get(path);
    if (cached !== undefined) return cached;
    const read = this.pages(path, "GitHub pull request timeline");
    this.reviewTimelineReads.set(path, read);
    return read;
  }

  private async reviewEvent(
    repo: string,
    number: number,
    action: string,
    member: string,
    sender: string | null,
    delivery: Delivery,
    seen: ReadonlySet<string>
  ) {
    const path = `/repos/${repo}/issues/${number}/timeline`;
    const timeline = await this.reviewTimeline(path);
    const candidates = timeline
      .filter(
        (event) =>
          event.event === action &&
          eventMember(repo, event) === member &&
          (sender === null || matching(object(event.actor, "GitHub timeline actor").login, sender))
      )
      .map((event) => ({
        source_at: time(event.created_at, "GitHub review request timeline time"),
        source_ref: `${path}#${id(event.id, "GitHub timeline event ID")}`,
      }))
      .filter(
        (entry) => compareTime(entry.source_at, delivery.at) <= 0 && !seen.has(entry.source_ref)
      );
    candidates.sort((a, b) => compareTime(b.source_at, a.source_at));
    const match = candidates[0];
    if (
      match === undefined ||
      (candidates[1] !== undefined && compareTime(match.source_at, candidates[1].source_at) === 0)
    ) {
      throw new SourceError("GitHub delivery has no unambiguous original-reviewer timeline event");
    }
    return match;
  }
}
