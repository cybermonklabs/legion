import type { GitHubReviewDelivery } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { createGithubWireWakeDriver } from "./github-wire-wake-driver.ts";

export const api = "https://api.github.com";
export const owner = "example-owner";
export const fixtureTime = "2026-12-01T00:25:00Z";
export const reviewArrival = "2026-12-01T00:19:00Z";
export const faultKinds = ["503", "malformed", "cutoff"] as const;

export type DriverOptions = Parameters<typeof createGithubWireWakeDriver>[0];
export type Route = NonNullable<DriverOptions["routes"]>[number];
export type Reply = Route["responses"][number];
export type WakePath = "periodic" | "named";
export type Case = {
  name: string;
  url: string;
  stage: "discovery" | "packet";
  named: true | string;
  profile(): Promise<Profile> | Profile;
};

export type Profile = {
  options: Omit<DriverOptions, "routes">;
  responses: Map<string, Reply>;
  kind: "code_owner_reviews" | "deployments";
  item: string;
  sibling: string;
  delivery?: GitHubReviewDelivery;
  siblingDelivery?: GitHubReviewDelivery;
  malformed: Reply;
  failureScope?: "request";
  recoveredAction?: "approve" | "reject";
  absentWhenUnread?: boolean;
  malformedSiblingQueued?: boolean;
  provedJob?: number;
  recoveredArrival?: string;
  download?: true;
};

export function route(path: string, ...responses: Reply[]): Route {
  return { method: "GET", url: new URL(path, api).href, responses };
}

export function requiredReply(responses: ReadonlyMap<string, Reply>, path: string): Reply {
  const reply = responses.get(path);
  if (!reply) throw new Error(`Missing fixture response for ${path}`);
  return reply;
}

export function page(path: string, json: unknown): Reply {
  return { json, headers: { link: `<${api}${path}&page=2>; rel="next"` } };
}

export function addPagePair(
  responses: Map<string, Reply>,
  path: string,
  first: unknown,
  second: unknown
) {
  responses.set(path, page(path, first));
  responses.set(`${path}&page=2`, { json: second });
}

export function malformedEntry(reply: Reply, field?: string): Reply {
  const envelope = field ? (reply.json as Record<string, unknown>) : undefined;
  const rows = field ? envelope?.[field] : reply.json;
  const counted = typeof envelope?.total_count === "number";
  if (!Array.isArray(rows) || rows.length < (counted ? 2 : 1)) {
    throw new Error("A malformed collection fixture needs a valid same-page sibling");
  }
  const malformed = [null, ...rows.slice(counted ? 1 : 0)];
  return { ...reply, json: field ? { ...envelope, [field]: malformed } : malformed };
}
