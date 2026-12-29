import type { ProxyConfig } from "../../lib/config.ts";
import { type ProxyEntry, utcTime } from "../../lib/entry.ts";
import { field, stringField } from "../../lib/json.ts";
import { openLedger } from "../../lib/ledger.ts";
import {
  type ProjectAmbiguities,
  type ProjectIndex,
  projectsForGitHub,
  scopeProjectWork,
} from "../github/projects.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type {
  GitHubReviewDelivery,
  GitHubReviewEventResult,
  Source,
  SourceItem,
  SourceResult,
  SourceScope,
} from "../registry.ts";
import {
  type PullTarget,
  pullBinding,
  pullTarget,
  readPull,
  repositoryName,
  reviewRows,
  teamName,
} from "./review-api.ts";
import { batches, boundedRead, orgInScope, projectFor } from "./scope.ts";
import { searchReviews } from "./search.ts";

interface ReviewDependencies {
  read: GitHubRead;
  projects(): Promise<ProjectIndex>;
  records(config: ProxyConfig): Promise<readonly ProxyEntry[]>;
}

function reviewers(config: ProxyConfig, repository: string, pull: unknown): Set<string> {
  const users = field(pull, "requested_reviewers");
  const teams = field(pull, "requested_teams");
  if (!Array.isArray(users) || !Array.isArray(teams))
    throw new Error("GitHub did not return the requested reviewers");
  const owner = config.owner.github.toLowerCase();
  const active = new Set<string>();
  for (const user of users) {
    const login = stringField(user, "login").toLowerCase();
    if (!login) throw new Error("GitHub returned a requested reviewer without a login");
    if (login === owner) active.add(login);
  }
  for (const team of teams) {
    const name = teamName(team, repository);
    if (!name) throw new Error("GitHub returned a requested team without a slug");
    if (config.github.teams.some((allowed) => allowed.toLowerCase() === name)) active.add(name);
  }
  return active;
}

async function requestArrival(
  read: GitHubRead,
  config: ProxyConfig,
  repository: string,
  number: number,
  active: Set<string>
) {
  const latest = new Map<string, { at: string; requested: boolean }>();
  for await (const event of reviewRows(
    read,
    config,
    repository,
    `/repos/${repository}/issues/${number}/events?per_page=100`
  )) {
    const action = field(event, "event");
    if (action !== "review_requested" && action !== "review_request_removed") continue;
    const name =
      teamName(field(event, "requested_team"), repository) ||
      stringField(field(event, "requested_reviewer"), "login").toLowerCase();
    if (!active.has(name)) continue;
    const at = utcTime(field(event, "created_at"), "review request time");
    const prior = latest.get(name);
    if (!prior || Date.parse(at) >= Date.parse(prior.at)) {
      latest.set(name, { at, requested: action === "review_requested" });
    }
  }
  const waiting = [...latest.values()].filter(({ requested }) => requested).map(({ at }) => at);
  waiting.sort((left, right) => Date.parse(left) - Date.parse(right));
  if (waiting.length !== active.size || !waiting[0]) {
    throw new Error(`GitHub review request time is unreadable for ${repository}#${number}`);
  }
  return waiting[0];
}

function ownerPublications(records: readonly ProxyEntry[]): Set<string> {
  return new Set(
    records.flatMap((entry) => {
      if (
        entry.type !== "principle_update" ||
        entry.destination !== "github" ||
        !entry.principle_id ||
        typeof entry.link !== "string"
      ) {
        return [];
      }
      return pullTarget(entry.link) ? [entry.link.toLowerCase()] : [];
    })
  );
}

async function readPending(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget,
  project: string
): Promise<SourceItem | null> {
  const pull = await readPull(read, config, target);
  const { item, head, state } = pullBinding(pull, target);
  if (state !== "open") return null;
  const active = reviewers(config, target.repository, pull);
  if (!active.size) return null;
  const arrived = await requestArrival(read, config, target.repository, target.number, active);
  return { item, project, revision: head, arrived };
}

export function createReviewSource({
  read = readAsGitHubOwner,
  projects = projectsForGitHub,
  records = (config) => openLedger(config.ledger).readDays(),
}: Partial<ReviewDependencies> = {}) {
  async function readWaiting(scope: SourceScope): Promise<SourceResult> {
    if (scope.projects?.length === 0 || !scope.config.github.orgs.length)
      return { ok: true, count: 0, items: [] };
    try {
      const scopedRead = boundedRead(read);
      const index = await projects();
      const ambiguities: ProjectAmbiguities = {};
      for (const repository of index.keys()) projectFor(scope, index, repository, ambiguities);
      const candidates = await searchReviews(scopedRead, scope, index);
      const pending = await batches(candidates, (candidate) =>
        readPending(scopedRead, scope.config, candidate, candidate.project)
      );
      const items = pending.filter((item) => item !== null);
      if (items.length) {
        const own = ownerPublications(await records(scope.config));
        for (const item of items) if (own.has(item.item.toLowerCase())) item.ownerWait = true;
      }
      return {
        ok: true,
        count: items.length,
        items,
        ...(Object.keys(ambiguities).length > 0 && { project_ambiguities: ambiguities }),
      };
    } catch (error) {
      return { ok: false, error: error instanceof Error ? error.message : String(error) };
    }
  }

  async function readGitHubEvent(
    scope: SourceScope,
    event: GitHubReviewDelivery
  ): Promise<GitHubReviewEventResult> {
    const { repository, number } = event;
    if (
      scope.projects?.length === 0 ||
      !repositoryName.test(repository) ||
      !orgInScope(scope.config, repository.split("/")[0])
    )
      return { item: null };
    const ambiguities: ProjectAmbiguities = {};
    const project = projectFor(scope, await projects(), repository, ambiguities);
    const projectAmbiguity = ambiguities[repository.toLowerCase()];
    if (!project) return { item: null, projectAmbiguity };
    if (!Number.isSafeInteger(number) || number < 1)
      throw new Error("GitHub review delivery has an invalid pull request number");
    const target = { repository, number };
    const item = await readPending(boundedRead(read), scope.config, target, project);
    if (item && ownerPublications(await records(scope.config)).has(item.item.toLowerCase()))
      item.ownerWait = true;
    return { item, projectAmbiguity };
  }

  function scopeWork(scope: SourceScope, readProjects = projects) {
    return scopeProjectWork(readProjects, (item, index) => {
      const target = pullTarget(item);
      return target ? projectFor(scope, index, target.repository) : undefined;
    });
  }

  return { readWaiting, readFull: readWaiting, readGitHubEvent, scopeWork } satisfies Omit<
    Source,
    "kind"
  >;
}

export const reviewSource = createReviewSource();
