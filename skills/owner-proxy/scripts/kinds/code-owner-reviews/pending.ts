import type { ProxyConfig } from "../../lib/config.ts";
import { type ProxyEntry, utcTime } from "../../lib/entry.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { type GitHubRead, githubPage } from "../github/transport.ts";
import type { SourceItem } from "../registry.ts";
import { type PullTarget, pullBinding, pullTarget, readPull, teamName } from "./review-api.ts";
import { ReviewScanDeadline } from "./scope.ts";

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

export type ArrivalCursor = {
  binding: string;
  revision: string;
  page: number;
  latest: Record<string, { at: string; requested: boolean }>;
  malformed: boolean;
};

function resumeArrival(
  saved: unknown,
  binding: string,
  revision: string,
  active: Set<string>
): ArrivalCursor {
  const page = field(saved, "page");
  if (
    field(saved, "binding") !== binding ||
    typeof page !== "number" ||
    !Number.isSafeInteger(page) ||
    page < 1
  )
    return { page: 1, binding, revision, latest: {}, malformed: false };
  const latest: ArrivalCursor["latest"] = Object.create(null);
  for (const [name, row] of Object.entries(asObject(field(saved, "latest")) ?? {})) {
    const at = stringField(row, "at");
    const requested = field(row, "requested");
    if (active.has(name) && Number.isFinite(Date.parse(at)) && typeof requested === "boolean")
      latest[name] = { at, requested };
  }
  return { page, binding, revision, latest, malformed: field(saved, "malformed") === true };
}

async function requestArrival(
  read: GitHubRead,
  config: ProxyConfig,
  { repository, number }: PullTarget,
  active: Set<string>,
  cursor: ArrivalCursor
) {
  const latest = new Map(Object.entries(cursor.latest));
  const path = `/repos/${repository}/issues/${number}/events?per_page=100`;
  while (true) {
    const { body, next } = await githubPage(
      read,
      config,
      repository,
      cursor.page === 1 ? path : `${path}&page=${cursor.page}`
    );
    if (!Array.isArray(body)) throw new Error("GitHub review request history is not a list");
    if (next && (next !== String(cursor.page + 1) || body.length === 0))
      throw new Error("GitHub review request history returned an invalid next page");
    for (const event of body) {
      const action = stringField(event, "event");
      if (!action) {
        cursor.malformed = true;
        continue;
      }
      if (action !== "review_requested" && action !== "review_request_removed") continue;
      const name =
        teamName(field(event, "requested_team"), repository) ||
        stringField(field(event, "requested_reviewer"), "login").toLowerCase();
      if (!name) cursor.malformed = true;
      if (!active.has(name)) continue;
      try {
        const at = utcTime(field(event, "created_at"), "review request time");
        const prior = latest.get(name);
        if (!prior || Date.parse(at) >= Date.parse(prior.at))
          latest.set(name, { at, requested: action === "review_requested" });
      } catch {
        cursor.malformed = true;
      }
    }
    if (!next) break;
    cursor.page += 1;
    cursor.latest = Object.fromEntries(latest);
  }
  const waiting = [...latest.values()].filter(({ requested }) => requested).map(({ at }) => at);
  waiting.sort((left, right) => Date.parse(left) - Date.parse(right));
  if (cursor.malformed || waiting.length !== active.size || !waiting[0])
    throw new Error(`GitHub review request time is unreadable for ${repository}#${number}`);
  return waiting[0];
}

export function ownerPublications(records: readonly ProxyEntry[]): Set<string> {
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

interface PendingReview {
  item: SourceItem | null;
  failure?: string;
  continuation?: ArrivalCursor;
}

export async function readPending(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget,
  project: string,
  saved?: unknown
): Promise<PendingReview> {
  const pull = await readPull(read, config, target);
  const { item, head, base, state } = pullBinding(pull, target);
  if (state !== "open") return { item: null };
  const active = reviewers(config, target.repository, pull);
  if (!active.size) return { item: null };
  const observedAt = new Date().toISOString();
  const cursor = resumeArrival(
    saved,
    JSON.stringify([item, head, base, [...active].sort()]),
    head,
    active
  );
  try {
    const arrived = await requestArrival(read, config, target, active, cursor);
    return { item: { item, project, revision: head, arrived } };
  } catch (error) {
    const failure = error instanceof Error ? error.message : String(error);
    if (error instanceof ReviewScanDeadline) return { item: null, failure, continuation: cursor };
    return {
      failure,
      item: {
        item,
        project,
        revision: head,
        arrived: null,
        observed_at: observedAt,
        observation_source: `/repos/${target.repository}/pulls/${target.number}`,
      },
    };
  }
}
