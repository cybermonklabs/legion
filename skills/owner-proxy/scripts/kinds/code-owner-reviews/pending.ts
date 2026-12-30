import type { ProxyConfig } from "../../lib/config.ts";
import { type ProxyEntry, utcTime } from "../../lib/entry.ts";
import { field, stringField } from "../../lib/json.ts";
import type { GitHubRead } from "../github/transport.ts";
import type { SourceItem } from "../registry.ts";
import {
  type PullTarget,
  pullBinding,
  pullTarget,
  readPull,
  reviewRows,
  teamName,
} from "./review-api.ts";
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

export async function readPending(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget,
  project: string,
  arrivalError?: (cause: string) => void
): Promise<SourceItem | null> {
  const pull = await readPull(read, config, target);
  const { item, head, state } = pullBinding(pull, target);
  if (state !== "open") return null;
  const active = reviewers(config, target.repository, pull);
  if (!active.size) return null;
  const observedAt = new Date().toISOString();
  try {
    const arrived = await requestArrival(read, config, target.repository, target.number, active);
    return { item, project, revision: head, arrived };
  } catch (error) {
    if (error instanceof ReviewScanDeadline) throw error;
    arrivalError?.(error instanceof Error ? error.message : String(error));
    return {
      item,
      project,
      revision: head,
      arrived: null,
      observed_at: observedAt,
      observation_source: `/repos/${target.repository}/pulls/${target.number}`,
    };
  }
}
