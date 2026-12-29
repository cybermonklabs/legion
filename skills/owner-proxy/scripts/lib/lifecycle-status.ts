import { captureCommand } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";
import { itemPhases, lifecycleState, stopWork } from "./lifecycle-state.ts";

const WAITING = [
  "found",
  "judging",
  "retry",
  "owner_wait",
  "verdict",
  "intent",
  "sending",
  "sent",
  "next_due",
  "follow_claim",
];

export interface GrantReceipt {
  secret: string;
  permissions: string[];
  grant_id: string;
  request_id: string;
  expires_at: string | null;
}

interface GrantStatus {
  grants: GrantReceipt[] | null;
  pending?: string[];
  grants_error?: string;
}

export function grantRequestsFor(
  start: ProxyEntry | undefined,
  records: readonly ProxyEntry[]
): Record<string, unknown>[] {
  return [
    ...(Array.isArray(start?.grants) ? start.grants : []),
    ...records.filter((entry) => entry.type === "grant_request" && entry.start_id === start?.id),
  ].flatMap((row: unknown) => {
    const fields = asObject(row);
    return fields ? [fields] : [];
  });
}

export async function liveGrants(
  start: ProxyEntry | undefined,
  records: readonly ProxyEntry[] = [],
  requireBrokerRead = false,
  session?: string
): Promise<GrantStatus> {
  const requests = new Map<string, { secret: string; permissions: string[] }>();
  for (const row of grantRequestsFor(start, records)) {
    const { request_id: id, secret, permission } = row;
    if (
      typeof id !== "string" ||
      typeof secret !== "string" ||
      (permission !== "read" && permission !== "write")
    )
      continue;
    const group = requests.get(id) ?? { secret, permissions: [] };
    if (!group.permissions.includes(permission)) group.permissions.push(permission);
    requests.set(id, group);
  }
  if (!requireBrokerRead && requests.size === 0) return { grants: [], pending: [] };
  const result = await captureCommand(["agent-secrets", "self", "--json"], { timeoutMs: 30_000 });
  if (result.code !== 0)
    return { grants: null, grants_error: `Broker grant list unavailable (exit ${result.code})` };
  let resultBody: unknown;
  try {
    resultBody = JSON.parse(result.stdout);
  } catch {
    return { grants: null, grants_error: "Broker grant list was not valid JSON" };
  }
  const grants = field(resultBody, "grants");
  const pending = field(resultBody, "pending_requests");
  if (!Array.isArray(grants))
    return { grants: null, grants_error: "Broker reply had no grant list" };
  return {
    pending: Array.isArray(pending)
      ? pending.flatMap((row: unknown) => {
          const holder = field(row, "session_id");
          if (session && typeof holder === "string" && holder !== session) return [];
          const id = field(row, "request_id");
          return typeof id === "string" ? [id] : [];
        })
      : undefined,
    grants: grants.flatMap((row: unknown) => {
      const grant = asObject(row);
      if (!grant || typeof grant.request_id !== "string" || typeof grant.grant_id !== "string")
        return [];
      if (session && typeof grant.session_id === "string" && grant.session_id !== session)
        return [];
      const request = requests.get(grant.request_id);
      const expires = grant.expires_at;
      if (!request || (expires !== null && typeof expires !== "string")) return [];
      return [
        {
          ...request,
          grant_id: grant.grant_id,
          request_id: grant.request_id,
          expires_at: expires,
        },
      ];
    }),
  };
}

export async function statusOf(records: readonly ProxyEntry[]) {
  const state = lifecycleState(records);
  let wake: ProxyEntry | undefined;
  const sources: Record<string, unknown> = {};
  for (const entry of records) {
    if (entry.kind !== "proxy" || entry.type !== "wake") continue;
    wake = entry;
    Object.assign(sources, asObject(entry.sources));
  }
  const latest = new Map<string, ProxyEntry>();
  for (const { entry } of itemPhases(records)) {
    const key = JSON.stringify([entry.kind, entry.item]);
    const prior = latest.get(key);
    if (!prior || prior.at < entry.at || (prior.at === entry.at && prior.id < entry.id))
      latest.set(key, entry);
  }
  const waiting = [...latest.values()]
    .filter((entry) => WAITING.includes(entry.type))
    .map((entry) => ({
      item: entry.item,
      kind: entry.kind,
      project: entry.project,
      revision: entry.revision,
      phase: entry.type,
    }));
  const pending = stopWork(records);
  const { pending: _requests, ...grants } = await liveGrants(state.start, records);
  return {
    active: state.active,
    stopped: Boolean(state.stop && !state.active),
    draining: Boolean(state.stop && !state.active && pending.length),
    pending,
    last_wake: wake ? { id: wake.id, at: wake.at } : null,
    sources,
    waiting,
    ...grants,
  };
}
