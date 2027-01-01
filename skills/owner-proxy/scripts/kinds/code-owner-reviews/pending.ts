import type { ProxyConfig } from "../../lib/config.ts";
import { utcTime } from "../../lib/entry.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { timestampMicros } from "../../lib/timestamp.ts";
import { githubSourceObservedAt, observeGitHubReadFailure } from "../github/source-deadline.ts";
import type { GitHubSourceScope } from "../github/source-observation.ts";
import { type GitHubRead, GitHubReadError, githubPage } from "../github/transport.ts";
import type { SourceItem } from "../registry.ts";
import {
  activeReviewers,
  type PullTarget,
  pullBinding,
  pullPath,
  readPullResponse,
  teamName,
} from "./review-api.ts";
import { ReviewScanDeadline } from "./scope.ts";

export function reviewReadLabel(target: PullTarget, read: "arrival" | "verification"): string {
  return `GitHub review ${read} for ${target.repository}#${target.number}`;
}

export type ArrivalCursor = {
  binding: string;
  revision: string;
  page: number;
  pull_observed_at?: string;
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
  const pullObservedAt = stringField(saved, "pull_observed_at");
  return {
    page,
    binding,
    revision,
    latest,
    ...(timestampMicros(pullObservedAt) !== undefined && { pull_observed_at: pullObservedAt }),
  };
}

async function requestArrival(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget,
  active: Set<string>,
  cursor: ArrivalCursor,
  observe: GitHubSourceScope["observeGitHubRead"]
) {
  const { repository, number } = target;
  const item = `https://github.com/${repository.toLowerCase()}/pull/${number}`;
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
  observe?: GitHubSourceScope["observeGitHubRead"],
  listedAt?: string
): Promise<PendingReview> {
  const path = pullPath(target);
  const requestedItem = `https://github.com/${target.repository.toLowerCase()}/pull/${target.number}`;
  function verificationFailed(error: unknown): never {
    observeGitHubReadFailure(
      observe,
      path,
      reviewReadLabel(target, "verification"),
      error,
      requestedItem
    );
    throw error;
  }
  const { item, head, base, active, date, responsePath } = await readPullResponse(
    read,
    config,
    target
  )
    .then(({ body, date, path: responsePath }) => {
      const binding = pullBinding(body, target);
      const active =
        binding.state === "open"
          ? activeReviewers(config, target.repository, body)
          : new Set<string>();
      return { ...binding, active, date, responsePath };
    })
    .catch(verificationFailed);
  const cursor = resumeArrival(
    saved,
    JSON.stringify([item, head, base, [...active].sort()]),
    head,
    active
  );
  let pullObservedAt: string | undefined;
  let dateError: unknown;
  try {
    pullObservedAt = githubSourceObservedAt(responsePath, date);
  } catch (error) {
    dateError = error;
  }
  const firstPullObservedAt = cursor.pull_observed_at ?? pullObservedAt;
  if (firstPullObservedAt !== undefined) cursor.pull_observed_at = firstPullObservedAt;
  else if (timestampMicros(listedAt) === undefined) return verificationFailed(dateError);

  observe?.({ path, item: requestedItem });
  if (!active.size) return { item: null };
  const observedItem = { item, project, revision: head };
  const observedAt = new Date().toISOString();
  let arrived: string;
  try {
    arrived = await requestArrival(read, config, target, active, cursor, observe);
  } catch (error) {
    const failure = error instanceof Error ? error.message : String(error);
    if (error instanceof ReviewScanDeadline) {
      return { item: null, ...(error.path !== undefined && { failure }), continuation: cursor };
    }
    return {
      failure,
      ...(error instanceof ReviewHistoryPageUnreadable && { continuation: cursor }),
      item: {
        ...observedItem,
        arrived: null,
        observed_at: observedAt,
        observation_source: path,
      },
    };
  }
  const arrivalTime = timestampMicros(arrived);
  const sourceObservedAt = [listedAt, firstPullObservedAt, pullObservedAt].find((at) => {
    const observedTime = timestampMicros(at);
    return observedTime !== undefined && arrivalTime !== undefined && observedTime >= arrivalTime;
  });
  if (sourceObservedAt === undefined) {
    return verificationFailed(
      dateError ?? new GitHubReadError(responsePath, "Date header precedes the review request")
    );
  }
  return { item: { ...observedItem, arrived, source_observed_at: sourceObservedAt } };
}
