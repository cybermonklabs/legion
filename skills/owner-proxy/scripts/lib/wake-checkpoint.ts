import type { JsonValue, SourceItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { compareDispatchReplies, compareDispatchRequests, requestMicros } from "./judge-request.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import { scopedRead, scopedSourceItems, sourceTime } from "./wake-source-inputs.ts";
import {
  type SourceRead,
  type SourceReadPath,
  type SourceReadReceipt,
  SourceReceiptStore,
} from "./wake-source-receipts.ts";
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
  startedAt?: string;
  sourceFailure?: string;
}

export function observationKey(kind: string, item: SourceItem): string {
  return JSON.stringify([
    kind,
    item.item,
    item.project,
    stableRevision(item.revision),
    requestMicros(item.revision_arrived)?.toString(),
    item.request_seq,
    ...(item.last_reply_at == null ? [] : [requestMicros(item.last_reply_at)?.toString()]),
  ]);
}

export async function discoverObservations(state: WakeState, observations: SourceObservation[]) {
  const latestObservation = new Map<string, number>();
  const eventTimes = new Map<number, string>();
  for (const entry of state.records) {
    if (
      entry.type === "handled" &&
      typeof entry.event_id === "number" &&
      typeof entry.event_at === "string"
    ) {
      eventTimes.set(entry.event_id, entry.event_at);
    }
  }
  for (const entry of state.records) {
    if (typeof entry.item !== "string") continue;
    const at =
      entry.type === "handled"
        ? entry.event_at
        : entry.type === "found"
          ? ((typeof entry.event_id === "number" ? eventTimes.get(entry.event_id) : undefined) ??
            entry.found_at)
          : undefined;
    if (typeof at !== "string") continue;
    const key = itemKey(entry.kind, entry.item);
    const timestamp = Date.parse(at);
    if (timestamp > (latestObservation.get(key) ?? -Infinity)) {
      latestObservation.set(key, timestamp);
    }
  }
  for (const { scope, path, item, at, startedAt, sourceFailure } of observations.sort(
    (a, b) => (a.startedAt ?? a.at).localeCompare(b.startedAt ?? b.at) || a.at.localeCompare(b.at)
  )) {
    checkWakeDeadline();
    const key = itemKey(scope.kind, item.item);
    const observedAt = Date.parse(startedAt ?? at);
    if (observedAt < (latestObservation.get(key) ?? -Infinity)) continue;
    await state.discover(scope, item, path, undefined, at, sourceFailure);
    latestObservation.set(key, observedAt);
  }
}

export class WakeSourceCheckpoints {
  readonly resumed: SourceObservation[] = [];
  readonly ids: string[] = [];
  readonly resumedReads: SourceReadReceipt[] = [];
  private readonly local: SourceReceiptStore | undefined;
  private readonly saved = new Map<string, boolean>();
  private saving = Promise.resolve();
  private readonly issues: ProxyFailure[] = [];

  constructor(private readonly state: WakeState) {
    const completed = new Set<unknown>();
    for (const record of state.records) {
      if (record.type === "wake" && Array.isArray(record.source_checkpoints)) {
        for (const id of record.source_checkpoints) completed.add(id);
      }
    }
    const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
    const { config, githubDelivery } = state.runtime;
    if (config && !githubDelivery) {
      this.local = new SourceReceiptStore(config);
      const { receipts, issues } = this.local.pending(completed, new Set(scopes.keys()));
      for (const issue of issues) this.noteIssue(`receipt:${issue.id}`, issue.kind);
      for (const receipt of receipts) {
        const scope = scopes.get(receipt.kind);
        if (!scope) continue;
        const { read, invalid } = scopedRead(scope, receipt);
        if (read.invalidItems) this.noteIssue(`receipt:${receipt.id}`, receipt.kind, receipt.at);
        if (!invalid) this.ids.push(receipt.id);
        this.resumedReads.push({ ...receipt, ...read });
      }
    }
    for (const record of state.records) {
      if (record.type !== "source_read" || completed.has(record.id)) continue;
      const scope = scopes.get(record.kind);
      if (!scope) continue;
      const batch = asObject(record.observations);
      const { path, at, startedAt, items } = batch ?? {};
      if (
        (path !== "waiting_read" && path !== "reconcile" && path !== "gap" && path !== "event") ||
        !sourceTime(at) ||
        !Array.isArray(items)
      ) {
        this.noteIssue(`ledger:${record.id}`, scope.kind, record.at);
        continue;
      }
      const scoped = scopedSourceItems(scope, items);
      const validStart = sourceTime(startedAt) ? startedAt : undefined;
      if (scoped.invalid || (startedAt !== undefined && !validStart))
        this.noteIssue(`ledger:${record.id}`, scope.kind, at);
      this.ids.push(record.id);
      for (const item of scoped.items) {
        this.resumed.push({
          scope,
          path,
          item,
          at,
          startedAt: validStart,
        });
        const key = observationKey(scope.kind, item);
        this.saved.set(key, this.saved.get(key) === true || item.ownerWait === true);
      }
    }
  }

  async reportIssues() {
    for (const issue of this.issues) await this.state.report(issue);
  }

  private noteIssue(id: string, kind?: string, at = this.state.at) {
    this.issues.push({
      type: "source_checkpoint_unreadable",
      key: `source_checkpoint_unreadable:${id}`,
      at,
      kind,
      message: `A saved source checkpoint${kind ? ` for ${kind}` : ""} could not be read. Checkpoint ${id}.`,
    });
  }

  async capture(scope: WakeScope, path: SourceReadPath, read: SourceRead): Promise<void> {
    if (!this.local) {
      if (read.result.ok) await this.save(scope, path, read.at, read.result.items, read.startedAt);
      if (read.invalidItems)
        this.noteIssue(`read:${scope.kind}:${path}:${read.at}`, scope.kind, read.at);
      return;
    }
    const id = this.local.save({ ...read, kind: scope.kind, path, wakeAt: this.state.at });
    if (read.invalidItems) this.noteIssue(`receipt:${id}`, scope.kind, read.at);
    this.ids.push(id);
  }

  save(
    scope: WakeScope,
    path: Discovery,
    at: string,
    items: readonly SourceItem[],
    startedAt?: string
  ) {
    const saved = this.saving.then(() => this.saveObservations(scope, path, at, items, startedAt));
    this.saving = saved.then(
      () => {},
      () => {}
    );
    return saved;
  }

  private async saveObservations(
    scope: WakeScope,
    path: Discovery,
    at: string,
    items: readonly SourceItem[],
    startedAt?: string
  ) {
    const scoped = scopedSourceItems(scope, items);
    if (scoped.invalid) this.noteIssue(`read:${scope.kind}:${path}:${at}`, scope.kind, at);
    const committing = new Map<string, boolean>();
    const fresh = scoped.items.filter((item) => {
      const key = observationKey(scope.kind, item);
      const saved = committing.get(key) ?? this.saved.get(key);
      if (saved === true || (saved === false && !item.ownerWait)) return false;
      const itemId = itemKey(scope.kind, item.item);
      const recorded = this.state.latest.get(itemId);
      if (
        recorded?.project === item.project &&
        recorded.revision !== undefined &&
        stableRevision(recorded.revision as JsonValue) === stableRevision(item.revision) &&
        compareDispatchRequests(item, recorded) <= 0 &&
        compareDispatchReplies(item.last_reply_at, this.state.found.get(itemId)?.last_reply_at) <=
          0 &&
        (!item.ownerWait || recorded.owner_wait === true)
      )
        return false;
      committing.set(key, item.ownerWait === true);
      return true;
    });
    if (fresh.length > 0) {
      const entry = await this.state.append({
        type: "source_read",
        kind: scope.kind,
        observations: { path, at, items: fresh, ...(startedAt && { startedAt }) },
      });
      this.ids.push(entry.id);
      for (const [key, ownerWait] of committing) this.saved.set(key, ownerWait);
    }
    return scoped.items;
  }
}
