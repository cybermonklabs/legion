import type {
  JsonValue,
  SourceItem,
  SourceReadObservation,
  SourceResult,
} from "../kinds/registry.ts";
import { asObject } from "./json.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import { isJsonValue } from "./wake-source-inputs.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import { readStatus, type SourceHistory, sourceStatusHealthy } from "./wake-source-status.ts";
import type { WakeRuntime, WakeScope } from "./wake-state-types.ts";

export interface NamedSourceHistory {
  kind: string;
  item: string;
  revision?: JsonValue;
  continuation: JsonValue;
}

export function namedSourceHistory(value: unknown): NamedSourceHistory | undefined {
  const fields = asObject(value);
  if (!fields) return;
  const { kind, item, revision, continuation } = fields;
  if (typeof kind !== "string" || typeof item !== "string" || !isJsonValue(continuation)) return;
  return { kind, item, continuation, ...(isJsonValue(revision) && { revision }) };
}

export function priorSourceRead(
  kind: string,
  path: SourceReadPath,
  history: readonly SourceHistory[]
) {
  const named = new Map<string, JsonValue>();
  let scan: JsonValue | undefined;
  let incomplete = false;
  for (let index = history.length - 1; index >= 0; index--) {
    const entry = history[index];
    const status = readStatus(asObject(asObject(entry.sources)?.[kind]), path);
    if (sourceStatusHealthy(status)) break;
    const partial = asObject(status?.partial);
    if (!incomplete && partial) {
      incomplete = true;
      if (partial.continuation !== null && isJsonValue(partial.continuation)) {
        scan = partial.continuation;
        break;
      }
    }
    const checkpoint = namedSourceHistory(entry.source_named_history);
    if (checkpoint?.kind === kind && !named.has(checkpoint.item)) {
      named.set(checkpoint.item, checkpoint.continuation);
    }
  }
  return { scan, incomplete, named: named.size ? Object.fromEntries(named) : undefined };
}

export async function readPopulation(
  runtime: WakeRuntime,
  scope: WakeScope,
  path: SourceReadPath,
  history: readonly SourceHistory[],
  checkpointPage: (items: readonly SourceItem[], at: string, startedAt: string) => Promise<void>
): Promise<SourceRead> {
  checkWakeDeadline();
  const startedAt = (runtime.clock?.() ?? runtime.now).toISOString();
  const requests: SourceReadObservation[] = [];
  const { scan, named } = priorSourceRead(scope.kind, path, history);
  const method = path === "reconcile" ? "full" : "waiting";
  let result: SourceResult;
  try {
    result = await scope[method](
      scan,
      (observation) => requests.push(observation),
      named,
      (items) => checkpointPage(items, (runtime.clock?.() ?? runtime.now).toISOString(), startedAt)
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    result = { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
  checkWakeDeadline();
  const at = (runtime.clock?.() ?? runtime.now).toISOString();
  if (result.ok && (!Array.isArray(result.items) || result.count !== result.items.length)) {
    result = { ok: false, error: "Source count does not match its keys" };
  }
  return { result, at, startedAt, ...(requests.length > 0 && { requests }) };
}
