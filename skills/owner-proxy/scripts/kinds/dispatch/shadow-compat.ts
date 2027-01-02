import { effectiveMode, KINDS, type ProxyConfig } from "../../lib/config.ts";
import { askPath, waitingOnPerson } from "../../lib/dispatch-ask.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { checkWakeDeadline } from "../../lib/wake-deadline.ts";
import type { WakeRuntime } from "../../lib/wake-state.ts";
import type { EventIndexRow, SourceScope } from "../registry.ts";
import { object, text, timestamp, type WireKind } from "./shape.ts";
import { type DispatchRead, precedingDispatchCut } from "./transport.ts";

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
  receiptUrl(route: string): string;
  request(
    read: DispatchRead,
    config: ProxyConfig,
    route: string,
    filters: readonly string[],
    asOf?: string,
    scope?: Pick<SourceScope, "projects" | "excludeProjects">
  ): Promise<unknown>;
  unknown(route: string, filters: readonly string[], event: number, reason: string): Promise<void>;
}

export function shadowDispatchFallback(
  declared: string | undefined,
  dispatchUrl: string | undefined,
  decidingScope: () => string | undefined,
  append: (receipt: ShadowReadReceipt) => Promise<void>
): ShadowDispatchFallback | undefined {
  if (declared === undefined) return undefined;
  const baseUrl = dispatchUrl?.replace(/\/+$/, "");
  const origin = baseUrl ? new URL(baseUrl).origin : undefined;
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
    receiptUrl(route) {
      const url = new URL(route.slice(1), `${baseUrl}/`);
      url.username = "";
      url.password = "";
      return url.href;
    },
    async request(read, config, route, filters, asOf, scope) {
      const requireUnrestrictedRead = () => {
        requireShadow();
        const projects = Object.keys(config.projects);
        const dispatchKinds = ["approvals", "questions"] as const;
        if (
          scope?.projects !== undefined ||
          scope?.excludeProjects?.length ||
          dispatchKinds.some(
            (kind) =>
              effectiveMode(config, [], kind) === "off" ||
              projects.some((project) => effectiveMode(config, [], kind, project) === "off")
          )
        ) {
          throw new Error(
            `Dispatch ${origin} requires scoped reads when an Inbox kind or project is off`
          );
        }
        checkWakeDeadline();
      };
      requireUnrestrictedRead();
      await append({ origin, route, filters, state: "requested" });
      requireUnrestrictedRead();
      return read(config, route, asOf);
    },
    unknown(route, filters, event_id, reason) {
      checkWakeDeadline();
      return append({ origin, route, filters, state: "unknown", event_id, reason });
    },
  };
}

function decidingDispatchScope(config: ProxyConfig, records: readonly ProxyEntry[]) {
  if (config.graph.mode === "decide") return "graph_items";
  const projects = new Set(Object.keys(config.projects));
  for (const { type, project } of records) {
    if (type === "round" && project) projects.add(project);
  }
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

export function isAskLifecycleEvent(type: string): boolean {
  return Object.hasOwn(ASK_EVENTS, type);
}

export function shadowEventKind(type: string, row: Record<string, unknown> | undefined) {
  const kind = object(row?.payload)?.kind;
  if (isAskLifecycleEvent(type) && (kind === "question" || kind === "approval")) return kind;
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
  const owner = waitingOnPerson(row);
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
) {
  const detail = event.shadowDetail;
  const ask = object(detail?.row.payload);
  const id = text(ask?.id);
  if (!detail || !ask || !id || !UUID.test(id)) {
    throw new Error(`Dispatch v1 event ${event.id} has no ask identifier`);
  }
  const known = waitingOnOwner(ask, scope.config);
  const { row, pageUrl } = detail;
  const receipt = { event_url: pageUrl, event_id: event.id };
  if (known !== null) return known ? { row, receipt } : undefined;
  const at = timestamp(row.created_at, "event time");
  const closed = ask.state === "answered" || ask.state === "resolved";
  const cut = closed ? precedingDispatchCut(at) : at;
  const route = `${askPath(id)}?${new URLSearchParams({ as_of: cut })}`;
  const filters = [...shadowFilters(scope, kind), `${closed ? "before" : "at"} event:${event.id}`];
  const unknown = async (reason: string) => {
    await fallback.unknown(route, filters, event.id, reason);
    throw new Error(`Cannot verify Dispatch event ${event.id}: ${reason}`);
  };
  const historical = object(await fallback.request(read, scope.config, route, filters, cut, scope));
  if (
    !historical ||
    historical.id !== id ||
    historical.kind !== kind ||
    historical.state !== (closed ? "open" : ask.state) ||
    historical.created_at !== ask.created_at ||
    (historical.edited_at ?? null) !== (ask.edited_at ?? null) ||
    (!closed && object(historical.answer)?.at !== object(ask.answer)?.at)
  ) {
    return unknown("ask at the cut does not match the event");
  }
  if (waitingOnPerson(historical) === null) return;
  const eligible = waitingOnOwner(historical, scope.config);
  if (eligible === null) return unknown("owner or turn unavailable at the cut");
  if (!eligible) return;
  return {
    row,
    receipt: {
      ...receipt,
      ...(closed && { pre_close_url: fallback.receiptUrl(route) }),
    },
  };
}
