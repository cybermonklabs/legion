import { effectiveMode, KINDS, type ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import type { WakeRuntime } from "../../lib/wake-state.ts";
import type { EventIndexRow, SourceScope } from "../registry.ts";
import { object, text, timestamp, type WireKind } from "./shape.ts";
import type { DispatchRead } from "./transport.ts";

const ASK_EVENTS: Record<string, true> = {
  "ask.opened": true,
  "ask.answered": true,
  "ask.edited": true,
  "ask.resolved": true,
  "ask.handed_back": true,
  "ask.asked_of": true,
  "ask.anchor_refreshed": true,
};
const UUID = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i;

interface ShadowReadReceipt {
  origin: string;
  route: string;
  filters: readonly string[];
  state: "requested" | "unknown";
  event_id?: number;
  reason?: string;
}

export interface ShadowDispatchFallback {
  request(
    read: DispatchRead,
    config: ProxyConfig,
    route: string,
    filters: readonly string[],
    asOf?: string
  ): Promise<unknown>;
  unknown(route: string, filters: readonly string[], event: number, reason: string): Promise<void>;
}

// Temporary compatibility for an explicitly declared pre-stack deployment.
export function shadowDispatchFallback(
  declared: string | undefined,
  dispatchUrl: string | undefined,
  decidingScope: () => string | undefined,
  append: (receipt: ShadowReadReceipt) => Promise<void>
): ShadowDispatchFallback | undefined {
  if (declared === undefined) return undefined;
  const origin = dispatchUrl ? new URL(dispatchUrl).origin : undefined;
  if (!origin || declared !== origin || !/^https?:\/\//.test(origin)) {
    throw new Error("OWNER_PROXY_SHADOW_DISPATCH_ORIGIN must equal the DISPATCH_URL origin");
  }
  const requireShadow = () => {
    const scope = decidingScope();
    if (scope) {
      throw new Error(
        `Dispatch ${origin} requires scoped /api/v2/events/{id} before ${scope} can decide`
      );
    }
  };
  return {
    async request(read, config, route, filters, asOf) {
      requireShadow();
      await append({ origin, route, filters, state: "requested" });
      requireShadow();
      return read(config, route, asOf);
    },
    unknown(route, filters, event_id, reason) {
      return append({ origin, route, filters, state: "unknown", event_id, reason });
    },
  };
}

function decidingDispatchScope(config: ProxyConfig, records: readonly ProxyEntry[]) {
  if (config.graph.mode === "decide") return "graph_items";
  const projects = Object.keys(config.projects);
  for (const kind of KINDS) {
    if (effectiveMode(config, records, kind) === "decide") return kind;
    for (const project of projects) {
      if (effectiveMode(config, records, kind, project) === "decide")
        return `${kind} in ${project}`;
    }
  }
}

export function configuredShadowDispatchFallback(
  config: ProxyConfig,
  records: () => readonly ProxyEntry[],
  append: WakeRuntime["append"]
) {
  return shadowDispatchFallback(
    process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN,
    process.env.DISPATCH_URL?.trim(),
    () => decidingDispatchScope(config, records()),
    async (receipt) => {
      await append({ kind: "proxy", type: "source_read", ...receipt });
    }
  );
}

export function shadowEventKind(type: string, row: Record<string, unknown> | undefined) {
  const kind = object(row?.payload)?.kind;
  if (Object.hasOwn(ASK_EVENTS, type) && (kind === "question" || kind === "approval")) return kind;
}

export function shadowFilters(scope: SourceScope, kind: WireKind): string[] {
  return [
    "owner",
    "human turn",
    `kind:${kind}`,
    ...(scope.projects ? [`projects:${scope.projects.join(",")}`] : []),
    ...(scope.excludeProjects?.length
      ? [`exclude projects:${scope.excludeProjects.join(",")}`]
      : []),
  ];
}

export function waitingOnOwner(row: Record<string, unknown>, config: ProxyConfig): boolean | null {
  const owner = text(row.waiting_on_person);
  const turn = row.waiting_on;
  if (!owner || (turn !== "human" && turn !== "agent")) return null;
  return turn === "human" && owner.toLowerCase() === config.owner.email.toLowerCase();
}

export async function shadowEventDetail(
  read: DispatchRead,
  fallback: ShadowDispatchFallback,
  scope: SourceScope,
  event: EventIndexRow,
  kind: WireKind
): Promise<unknown> {
  const row = event.shadowDetail;
  const ask = object(row?.payload);
  const id = text(ask?.id);
  if (!row || !ask || !id || !UUID.test(id)) {
    throw new Error(`Dispatch v1 event ${event.id} has no ask identifier`);
  }
  const known = waitingOnOwner(ask, scope.config);
  if (known !== null) return known ? row : undefined;
  const at = timestamp(row.created_at, "event time");
  const route = `/api/v1/asks/${id}?${new URLSearchParams({ as_of: at })}`;
  const filters = [...shadowFilters(scope, kind), `at event:${event.id}`];
  const historical = object(
    object(await fallback.request(read, scope.config, route, filters, at))?.ask
  );
  if (
    !historical ||
    historical.id !== id ||
    historical.kind !== kind ||
    historical.state !== ask.state ||
    (historical.edited_at ?? null) !== (ask.edited_at ?? null) ||
    object(historical.answer)?.at !== object(ask.answer)?.at
  ) {
    await fallback.unknown(route, filters, event.id, "ask at the cut does not match the event");
    return undefined;
  }
  const eligible = waitingOnOwner(historical, scope.config);
  if (eligible === null) {
    await fallback.unknown(route, filters, event.id, "owner or turn unavailable at the cut");
  }
  return eligible === true ? row : undefined;
}
