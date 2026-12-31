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
  const runId = id(run.id, "GitHub run ID");
  const attempt = id(run.run_attempt, "GitHub run attempt");
  return {
    item: `${repo}/actions/runs/${runId}`,
    partition: environment,
    revision: `${runId}:${attempt}`,
    source_at,
    target,
    event_id: null,
  };
}

export function itemKey(row: EvidenceItem & { partition?: string }): string {
  return row.partition === undefined ? row.item : `${row.item}\n${row.partition}`;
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

interface WorkflowCompletion {
  repo: string;
  item: string;
  revision: string;
  attempt: number;
  event_id: string;
}

export type DeploymentHistoryEvidence = {
  type: "deployment_history";
  source: "github";
  kind: "deployments";
  scope: string;
  item: string;
  revision: string;
  event_id: string;
  source_ref: string;
  observed_at: string;
  status: "ok" | "unknown";
  reason?: string;
  decisions: DeploymentDecision[];
};

function reconcilesDecisions(
  completion: WorkflowCompletion,
  decisions: DeploymentDecision[],
  recorded: readonly HistoryEvent[]
): boolean {
  if (decisions.length === 0) return true;
  const available = new Map<string, { current: number; earlier: number }>();
  for (const event of recorded) {
    if (event.actor === null || event.partition === undefined) continue;
    const attempt = Number(event.revision?.split(":")[1]);
    if (!Number.isSafeInteger(attempt) || attempt > completion.attempt) continue;
    const state = event.source_type.slice("deployment_review.".length);
    const key = JSON.stringify([state, event.actor.id.toLowerCase(), event.partition]);
    const counts = available.get(key) ?? { current: 0, earlier: 0 };
    if (event.revision === completion.revision) counts.current += 1;
    else counts.earlier += 1;
    available.set(key, counts);
  }
  let current = false;
  const matched = decisions.every(
    ({ state, actor, environments }) =>
      environments.length > 0 &&
      environments.every((environment) => {
        const counts = available.get(JSON.stringify([state, actor.id.toLowerCase(), environment]));
        if (!counts) return false;
        if (counts.earlier > 0) {
          counts.earlier -= 1;
          return true;
        }
        if (counts.current === 0) return false;
        counts.current -= 1;
        current = true;
        return true;
      })
  );
  return matched && current;
}

interface StreamState {
  seq: number;
  offset: number;
  stream: string | null;
  through: string | null;
}

export class GitHubRecorder {
  private client: ReadClient;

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
        const targets = reviewTargets(this.config, repo, pr);
        if (targets.length === 0) return [];
        return [
          {
            item: `${repo}#${id(pr.number, "GitHub pull request number")}`,
            revision: required(
              object(pr.head, "GitHub pull request head").sha,
              "GitHub pull request SHA"
            ),
            source_at: null,
            target: targets.join(","),
            event_id: null,
          },
        ];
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
    history: readonly HistoryEvent[]
  ) {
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
    const completions: WorkflowCompletion[] = [];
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
        const { item, revision } = runItem(repo, run, "", this.config.owner, null);
        completions.push({
          repo,
          item,
          revision,
          attempt: id(run.run_attempt, "GitHub run attempt"),
          event_id: delivery.id,
        });
      }
      count += 1;
      const observed = await this.lifecycle(delivery, repo, owned, known);
      for (const event of observed) {
        if (
          compareTime(event.source_at, start) <= 0 ||
          (end !== null && compareTime(event.source_at, end) > 0)
        )
          continue;
        events.push(event);
        known.add(`${event.event_id}\n${itemKey(event)}`);
        if (event.source_ref) known.add(event.source_ref);
        if (event.action === "arrival") owned.set(itemKey(event), event);
        else owned.delete(itemKey(event));
      }
    }
    const deploymentHistory: DeploymentHistoryEvidence[] = [];
    if (completions.length > 0) {
      const byRun = new Map<string, HistoryEvent[]>(completions.map(({ item }) => [item, []]));
      for (const event of [...history, ...events]) {
        if (
          event.source_type === "deployment_review.approved" ||
          event.source_type === "deployment_review.rejected"
        ) {
          byRun.get(event.item)?.push(event);
        }
      }
      for (const completion of completions) {
        deploymentHistory.push(
          await this.deploymentHistory(completion, byRun.get(completion.item) ?? [])
        );
      }
    }
    return { events, count, state, deploymentHistory };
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

  private async pages(path: string, label: string): Promise<Row[]> {
    const all: Row[] = [];
    for (let page = 1; ; page += 1) {
      const { body, headers } = await this.client.get(
        `${path}${path.includes("?") ? "&" : "?"}per_page=${pageSize}&page=${page}`
      );
      const list = rows(body, label);
      all.push(...list);
      if (!this.hasNext(headers, list.length)) return all;
    }
  }

  private async deploymentHistory(
    completion: WorkflowCompletion,
    recorded: readonly HistoryEvent[]
  ): Promise<DeploymentHistoryEvidence> {
    const { repo, item, revision, event_id } = completion;
    const source_ref = `/repos/${item}/approvals`;
    const evidence = {
      type: "deployment_history" as const,
      source: "github" as const,
      kind: "deployments" as const,
      scope: repo,
      item,
      revision,
      event_id,
      source_ref,
      observed_at: recordTime(),
    };
    try {
      const { body, headers } = await this.client.get(source_ref);
      const entries = rows(body, "GitHub deployment approval history");
      const decisions = entries.map(
        (entry): DeploymentDecision => ({
          state: required(entry.state, "GitHub deployment approval state"),
          actor: {
            kind: "github",
            id: required(
              object(entry.user, "GitHub deployment approval actor").login,
              "GitHub deployment approval actor login"
            ),
          },
          environments: rows(entry.environments, "GitHub approved deployment environments").map(
            (environment) => required(environment.name, "GitHub environment name")
          ),
        })
      );
      if (/;\s*rel="next"/.test(headers.get("link") ?? "")) {
        return {
          ...evidence,
          decisions,
          status: "unknown",
          reason: `GitHub approval history for ${item} was incomplete`,
        };
      }
      if (!reconcilesDecisions(completion, decisions, recorded)) {
        return {
          ...evidence,
          decisions,
          status: "unknown",
          reason: `GitHub approval history for ${item} does not establish gate timing, reviewer eligibility, or decision attempt`,
        };
      }
      return { ...evidence, decisions, status: "ok" };
    } catch (error) {
      if (!(error instanceof SourceError)) throw error;
      return {
        ...evidence,
        decisions: [],
        status: "unknown",
        reason: `GitHub approval history for ${item} was unreadable. ${error.message}`,
      };
    }
  }

  private async lifecycle(
    delivery: Delivery,
    repo: string,
    active: ReadonlyMap<string, HistoryEvent | EvidenceItem>,
    seen: ReadonlySet<string>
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
      const prior = active.get(item);
      if (
        event === "pull_request" &&
        (action === "review_requested" || action === "review_request_removed")
      ) {
        const member = eventMember(repo, payload);
        if (member === null)
          throw new SourceError("GitHub review request delivery omitted original reviewer or team");
        if (!matchesOwner(this.config, member)) return [];
        if (
          action === "review_request_removed" &&
          (prior === undefined || reviewTargets(this.config, repo, pr).length > 0)
        )
          return [];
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
            action: action === "review_requested" ? "arrival" : "close",
            revision: required(
              object(pr.head, "GitHub pull request head").sha,
              "GitHub pull request SHA"
            ),
            ...review,
          },
        ];
      }
      if (prior === undefined) return [];
      if (event === "pull_request" && action === "closed") {
        return [
          {
            ...prior,
            ...base,
            action: "close",
            source_at: time(pr.closed_at, "GitHub pull request close time"),
          },
        ];
      }
      if (
        event === "pull_request_review" &&
        action === "submitted" &&
        reviewTargets(this.config, repo, pr).length === 0
      ) {
        const review = object(payload.review, "GitHub submitted review");
        const reviewId = id(review.id, "GitHub submitted review ID");
        if (reviewId === 0) throw new SourceError("GitHub submitted review ID must be positive");
        return [
          {
            item,
            revision: prior.revision,
            target: prior.target,
            ...base,
            action: "close",
            source_at: time(review.submitted_at, "GitHub review submission time"),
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
      if (targets.length === 0) return [];
      return [
        {
          ...item,
          ...base,
          target: targets.join(","),
          action: "arrival",
          source_at: time(payload.since, "GitHub deployment review request time"),
        },
      ];
    }
    if (candidates.length === 0) return [];
    const environment = text(payload.environment);
    let affected = candidates;
    if (environment !== null)
      affected = candidates.filter(([, row]) => row.partition === environment);
    else if (candidates.length > 1) {
      const path = `/repos/${identity.item}/approvals`;
      const history = await this.pages(path, "GitHub deployment approval history");
      const matches = history.filter(
        (entry) =>
          entry.state === action &&
          actor !== null &&
          matching(object(entry.user, "GitHub deployment approval actor").login, actor.id) &&
          typeof payload.comment === "string" &&
          entry.comment === payload.comment
      );
      if (matches.length !== 1)
        throw new SourceError("GitHub deployment review close has no unambiguous approval history");
      const names = rows(matches[0]?.environments, "GitHub approved deployment environments").map(
        (entry) => required(entry.name, "GitHub environment name")
      );
      affected = candidates.filter(
        ([, row]) => row.partition !== undefined && names.includes(row.partition)
      );
      if (affected.length === 0)
        throw new SourceError("GitHub approval history did not confirm a waiting environment");
    }
    return affected.map(([, prior]) => ({
      ...prior,
      ...base,
      action: "close",
      source_at: delivery.at,
      time_basis: "github_delivery",
    }));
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
    const timeline = await this.pages(path, "GitHub pull request timeline");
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
