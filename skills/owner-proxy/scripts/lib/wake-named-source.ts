import type { SourceDelivery, SourceReadObservation } from "../kinds/registry.ts";
import type { SourceObservation, WakeSourceCheckpoints } from "./wake-checkpoint.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import { hasSourceReadFailure, type WakeReadObservations } from "./wake-read-observations.ts";
import { type NamedSourceHistory, namedSourceHistory } from "./wake-source-progress.ts";
import { stableRevision, type WakeState } from "./wake-state.ts";

export interface NamedWakeRead {
  observation?: SourceObservation;
  history?: NamedSourceHistory;
  ambiguities?: Record<string, readonly string[]>;
}

export async function readNamedSource(
  state: WakeState,
  delivery: SourceDelivery,
  checkpoints: WakeSourceCheckpoints,
  observations: WakeReadObservations
): Promise<NamedWakeRead> {
  checkWakeDeadline();
  for (const scope of state.runtime.sources) {
    const named = scope.namedRead?.(delivery);
    if (!named) continue;
    const matchesItem = (item: string) => named.matchesItem?.(item) ?? item === named.item;
    const previous = state.records
      .filter(({ type }) => type === "wake")
      .map((row) => namedSourceHistory(row.source_named_history))
      .findLast((entry) => entry?.kind === scope.kind && entry.item === named.item);
    const requests: SourceReadObservation[] = [];
    const now = () => (state.runtime.clock?.() ?? state.runtime.now).toISOString();
    let result: Awaited<ReturnType<typeof named.read>>;
    try {
      result = await named.read(previous?.continuation ?? undefined, (read) => requests.push(read));
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      result = { item: null, failure: error instanceof Error ? error.message : String(error) };
    }
    checkWakeDeadline();
    const at = now();
    observations.add(
      scope.kind,
      at,
      requests.map((read) =>
        read.item !== undefined && matchesItem(read.item) ? { ...read, item: named.item } : read
      ),
      named.item
    );
    if (!result) return {};
    if (result.item && !matchesItem(result.item.item)) {
      observations.named(scope.kind, named.item, at, "The source returned a different item");
      return {};
    }
    const { continuation, failure, projectAmbiguity } = result;
    const [item] = result.item ? await checkpoints.save(scope, "event", at, [result.item]) : [];
    const revision = result.revision === undefined ? item?.revision : result.revision;
    const sameRevision =
      revision === undefined ||
      (previous?.revision !== undefined &&
        stableRevision(previous.revision) === stableRevision(revision));
    const history = {
      kind: scope.kind,
      item: named.item,
      revision: revision === undefined && failure ? previous?.revision : revision,
      continuation:
        continuation === undefined && failure && sameRevision
          ? (previous?.continuation ?? null)
          : (continuation ?? null),
    };
    const related = requests.filter(({ item }) => item === undefined || matchesItem(item));
    if (failure && !hasSourceReadFailure(related, failure)) {
      observations.named(scope.kind, named.item, at, failure);
    } else if (
      !failure &&
      history.continuation === null &&
      !related.some(({ error }) => error !== undefined)
    ) {
      observations.named(scope.kind, named.item, at);
    }
    return {
      observation: item && { scope, path: "event", at, item },
      history,
      ambiguities: projectAmbiguity && { [named.projectScope ?? named.item]: projectAmbiguity },
    };
  }
  return {};
}
