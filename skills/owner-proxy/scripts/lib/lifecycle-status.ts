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

export async function liveGrants(start: ProxyEntry | undefined) {
  const requests = new Map<string, { secret: string; permissions: string[] }>();
  if (Array.isArray(start?.grants)) {
    for (const row of start.grants) {
      const request = asObject(row);
      const id = request?.request_id;
      const secret = request?.secret;
      const permission = request?.permission;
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
  }
  if (requests.size === 0) return { grants: [] };
  const result = await captureCommand(["agent-secrets", "self", "--json"], { timeoutMs: 30_000 });
  if (result.code !== 0)
    return { grants: null, grants_error: `Broker grant list unavailable (exit ${result.code})` };
  let grants: unknown;
  try {
    grants = field(JSON.parse(result.stdout), "grants");
  } catch {
    return { grants: null, grants_error: "Broker grant list was not valid JSON" };
  }
  if (!Array.isArray(grants))
    return { grants: null, grants_error: "Broker reply had no grant list" };
  return {
    grants: grants.flatMap((row: unknown) => {
      const grant = asObject(row);
      const requestId = grant?.request_id;
      const request = typeof requestId === "string" ? requests.get(requestId) : undefined;
      if (!grant || !request || typeof grant.grant_id !== "string") return [];
      return [
        {
          ...request,
          grant_id: grant.grant_id,
          request_id: requestId,
          expires_at: grant.expires_at ?? null,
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
  return {
    active: state.active,
    stopped: Boolean(state.stop && !state.active),
    draining: Boolean(state.stop && !state.active && pending.length),
    pending,
    last_wake: wake ? { id: wake.id, at: wake.at } : null,
    sources,
    waiting,
    ...(await liveGrants(state.start)),
  };
}
