import type { ShadowDispatchFallback } from "../kinds/dispatch/shadow-compat.ts";
import { registeredKind, type Source, sourceScopeForMode } from "../kinds/registry.ts";
import { effectiveMode, KINDS, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { WakeScope } from "./wake-state-types.ts";

export function scopeSource(
  source: Source,
  config: ProxyConfig,
  records: () => readonly ProxyEntry[],
  claimedGraphAsks: () => Promise<ReadonlySet<string>>,
  dispatchFallback: ShadowDispatchFallback | undefined
): WakeScope | undefined {
  const kind = KINDS.find((candidate) => candidate === source.kind);
  const registration = registeredKind(source.kind);
  const mode: WakeScope["mode"] = kind
    ? (project) => effectiveMode(config, records(), kind, project)
    : () => (source.kind === "graph_items" ? config.graph.mode : "off");
  const scope = sourceScopeForMode(config, mode);
  if (source.kind === "approvals" || source.kind === "questions")
    scope.dispatchFallback = dispatchFallback;
  if (source.kind === "questions") scope.claimedGraphAsks = claimedGraphAsks;
  if (scope.projects?.length === 0) return undefined;
  const fromEvent = source.fromEvents;
  const namedRead = source.namedRead;
  const due = registration?.verdictDueMs;
  return {
    kind: source.kind,
    mode,
    cap: registration?.cap,
    verdictDueMs: typeof due === "function" ? due(config) : due,
    waiting: (continuation, observeRead, namedContinuations, checkpointPage) =>
      source.readWaiting(
        { ...scope, observeRead, namedContinuations, checkpointPage },
        continuation
      ),
    full: (continuation, observeRead, namedContinuations, checkpointPage) =>
      source.readFull({ ...scope, observeRead, namedContinuations, checkpointPage }, continuation),
    fullFromWaiting: source.fullFromWaiting,
    fromEvent: fromEvent ? (event) => fromEvent(event, scope) : undefined,
    namedRead: namedRead
      ? (delivery) => {
          const read = namedRead(delivery);
          return (
            read && {
              item: read.item,
              matchesItem: read.matchesItem?.bind(read),
              projectScope: read.projectScope,
              read: (continuation, observeRead) =>
                read.read({ ...scope, observeRead }, continuation),
            }
          );
        }
      : undefined,
    allowsWork: source.scopeWork?.(scope),
  };
}
