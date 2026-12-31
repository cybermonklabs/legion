import type { ProxyConfig } from "../../lib/config.ts";
import { type ProxyEntry, utcTime } from "../../lib/entry.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { observeGitHubReadFailure } from "../github/source-deadline.ts";
import { type GitHubRead, githubPage } from "../github/transport.ts";
import type { SourceItem, SourceScope } from "../registry.ts";
import {
  type PullTarget,
  pullBinding,
  pullPath,
  pullTarget,
  readPull,
  teamName,
} from "./review-api.ts";
import { ReviewScanDeadline } from "./scope.ts";

export function reviewReadLabel(target: PullTarget, read: "arrival" | "verification"): string {
  return `GitHub review ${read} for ${target.repository}#${target.number}`;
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

export type ArrivalCursor = {
  binding: string;
  revision: string;
  page: number;
  latest: Record<string, { at: string; requested: boolean }>;
};

class ReviewHistoryPageUnreadable extends Error {}

function resumeArrival(
  saved: unknown,
  binding: string,
  revision: string,
  active: Set<string>
): ArrivalCursor {
  const page = field(saved, "page");
  if (
    field(saved, "binding") !== binding ||
    field(saved, "malformed") === true ||
    typeof page !== "number" ||
    !Number.isSafeInteger(page) ||
    page < 1
  )
    return { page: 1, binding, revision, latest: {} };
  const latest: ArrivalCursor["latest"] = Object.create(null);
  for (const [name, row] of Object.entries(asObject(field(saved, "latest")) ?? {})) {
    const at = stringField(row, "at");
    const requested = field(row, "requested");
    if (active.has(name) && Number.isFinite(Date.parse(at)) && typeof requested === "boolean")
      latest[name] = { at, requested };
  }
  return { page, binding, revision, latest };
}

async function requestArrival(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget,
  active: Set<string>,
  cursor: ArrivalCursor,
  observe: SourceScope["observeGitHubRead"]
) {
  const { repository, number } = target;
  const item = `https://github.com/${repository}/pull/${number}`;
  const label = reviewReadLabel(target, "arrival");
  const latest = new Map(Object.entries(cursor.latest));
  const base = `/repos/${repository}/issues/${number}/events?per_page=100`;
  while (true) {
    const path = cursor.page === 1 ? base : `${base}&page=${cursor.page}`;
    const { body, next } = await githubPage(read, config, repository, path)
      .then(({ body, next }) => {
        if (!Array.isArray(body)) throw new Error("GitHub review request history is not a list");
        if (next && (next !== String(cursor.page + 1) || body.length === 0))
          throw new Error("GitHub review request history returned an invalid next page");
        return { body, next };
      })
      .catch((error) => {
        observeGitHubReadFailure(observe, path, label, error, item);
        if (error instanceof ReviewScanDeadline) throw error;
        const message = error instanceof Error ? error.message : String(error);
        throw new ReviewHistoryPageUnreadable(message, { cause: error });
      });
    let malformed = false;
    for (const event of body) {
      const action = stringField(event, "event");
      if (!action) {
        malformed = true;
        continue;
      }
      if (action !== "review_requested" && action !== "review_request_removed") continue;
      const name =
        teamName(field(event, "requested_team"), repository) ||
        stringField(field(event, "requested_reviewer"), "login").toLowerCase();
      if (!name) malformed = true;
      if (!active.has(name)) continue;
      try {
        const at = utcTime(field(event, "created_at"), "review request time");
        const prior = latest.get(name);
        if (!prior || Date.parse(at) >= Date.parse(prior.at))
          latest.set(name, { at, requested: action === "review_requested" });
      } catch {
        malformed = true;
      }
    }
    if (malformed) {
      const message = "GitHub returned unreadable request history";
      observe?.({ path, item, error: `${label}: ${message}` });
      throw new ReviewHistoryPageUnreadable(message);
    }
    observe?.({ path, item });
    if (!next) break;
    cursor.page += 1;
    cursor.latest = Object.fromEntries(latest);
  }
  const waiting = [...latest.values()].filter(({ requested }) => requested).map(({ at }) => at);
  waiting.sort((left, right) => Date.parse(left) - Date.parse(right));
  if (waiting.length !== active.size || !waiting[0])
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
  saved?: unknown,
  observe?: SourceScope["observeGitHubRead"]
): Promise<PendingReview> {
  const path = pullPath(target);
  const requestedItem = `https://github.com/${target.repository}/pull/${target.number}`;
  const { item, head, base, active } = await readPull(read, config, target)
    .then((pull) => {
      const binding = pullBinding(pull, target);
      const active =
        binding.state === "open" ? reviewers(config, target.repository, pull) : new Set<string>();
      return { ...binding, active };
    })
    .catch((error) => {
      observeGitHubReadFailure(
        observe,
        path,
        reviewReadLabel(target, "verification"),
        error,
        requestedItem
      );
      throw error;
    });
  observe?.({ path, item: requestedItem });
  if (!active.size) return { item: null };
  const observedAt = new Date().toISOString();
  const cursor = resumeArrival(
    saved,
    JSON.stringify([item, head, base, [...active].sort()]),
    head,
    active
  );
  try {
    const arrived = await requestArrival(read, config, target, active, cursor, observe);
    return { item: { item, project, revision: head, arrived } };
  } catch (error) {
    const failure = error instanceof Error ? error.message : String(error);
    if (error instanceof ReviewScanDeadline) {
      return { item: null, ...(error.path !== undefined && { failure }), continuation: cursor };
    }
    return {
      failure,
      ...(error instanceof ReviewHistoryPageUnreadable && { continuation: cursor }),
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
