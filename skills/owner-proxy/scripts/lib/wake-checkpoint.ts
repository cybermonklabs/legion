import type { JsonValue, SourceItem } from "../kinds/registry.ts";
import { asObject } from "./json.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import {
  type Discovery,
  itemKey,
  stableRevision,
  type WakeScope,
  type WakeState,
} from "./wake-state.ts";

export interface SourceObservation {
  scope: WakeScope;
  path: Discovery;
  item: SourceItem;
  at: string;
}

export function observationKey(kind: string, item: SourceItem): string {
  return JSON.stringify([kind, item.item, item.project, stableRevision(item.revision)]);
}

export async function discoverObservations(state: WakeState, observations: SourceObservation[]) {
  const latestObservation = new Map<string, number>();
  for (const entry of state.records) {
    if (typeof entry.item !== "string") continue;
    const at =
      entry.type === "handled"
        ? entry.event_at
        : entry.type === "found"
          ? entry.found_at
          : undefined;
    if (typeof at !== "string") continue;
    const key = itemKey(entry.kind, entry.item);
    const timestamp = Date.parse(at);
    if (timestamp > (latestObservation.get(key) ?? -Infinity)) {
      latestObservation.set(key, timestamp);
    }
  }
  for (const { scope, path, item, at } of observations.sort((a, b) => a.at.localeCompare(b.at))) {
    checkWakeDeadline();
    const key = itemKey(scope.kind, item.item);
    const observedAt = Date.parse(at);
    if (observedAt < (latestObservation.get(key) ?? -Infinity)) continue;
    await state.discover(scope, item, path, undefined, at);
    latestObservation.set(key, observedAt);
  }
}

export class WakeSourceCheckpoints {
  readonly resumed: SourceObservation[] = [];
  readonly ids: string[] = [];
  private readonly saved = new Map<string, boolean>();

  constructor(private readonly state: WakeState) {
    const completed = new Set<unknown>();
    for (const record of state.records) {
      if (record.type === "wake" && Array.isArray(record.source_checkpoints)) {
        for (const id of record.source_checkpoints) completed.add(id);
      }
    }
    const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
    for (const record of state.records) {
      if (record.type !== "source_read" || completed.has(record.id)) continue;
      const scope = scopes.get(record.kind);
      const batch = asObject(record.observations);
      const { path, at, items } = batch ?? {};
      if (
        !scope ||
        (path !== "waiting_read" && path !== "reconcile" && path !== "gap" && path !== "event") ||
        typeof at !== "string" ||
        !Array.isArray(items)
      )
        continue;
      this.ids.push(record.id);
      for (const item of items as SourceItem[]) {
        this.resumed.push({ scope, path, item, at });
        const key = observationKey(scope.kind, item);
        this.saved.set(key, this.saved.get(key) === true || item.ownerWait === true);
      }
    }
  }

  async save(scope: WakeScope, path: Discovery, at: string, items: readonly SourceItem[]) {
    const fresh = items.filter((item) => {
      if (scope.mode(item.project) === "off") return false;
      const key = observationKey(scope.kind, item);
      const saved = this.saved.get(key);
      if (saved === true || (saved === false && !item.ownerWait)) return false;
      const recorded = this.state.latest.get(itemKey(scope.kind, item.item));
      if (
        recorded?.project === item.project &&
        recorded.revision !== undefined &&
        stableRevision(recorded.revision as JsonValue) === stableRevision(item.revision) &&
        (!item.ownerWait || recorded.owner_wait === true)
      )
        return false;
      this.saved.set(key, item.ownerWait === true);
      return true;
    });
    if (fresh.length === 0) return;
    const entry = await this.state.append({
      type: "source_read",
      kind: scope.kind,
      observations: { path, at, items: fresh },
    });
    this.ids.push(entry.id);
  }
}
