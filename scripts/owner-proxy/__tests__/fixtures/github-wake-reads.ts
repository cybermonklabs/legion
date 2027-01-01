import type {
  Source,
  SourceReadObservation,
  SourceScope,
} from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { WakeScope } from "../../../../skills/owner-proxy/scripts/lib/wake-state-types.ts";

export function githubWakeReads(
  source: Pick<Source, "readWaiting" | "readFull" | "namedRead">,
  scope: SourceScope
): Pick<WakeScope, "waiting" | "full" | "namedRead"> {
  const readScope = (
    observeRead?: (observation: SourceReadObservation) => void,
    namedContinuations?: SourceScope["namedContinuations"]
  ): SourceScope => ({ ...scope, observeRead, namedContinuations });
  return {
    waiting: (continuation, observeRead, namedContinuations) =>
      source.readWaiting(readScope(observeRead, namedContinuations), continuation),
    full: (continuation, observeRead, namedContinuations) =>
      source.readFull(readScope(observeRead, namedContinuations), continuation),
    namedRead: (delivery) => {
      const named = source.namedRead?.(delivery);
      if (!named) return undefined;
      const { item, projectScope, matchesItem } = named;
      return {
        item,
        projectScope,
        matchesItem,
        read: (continuation, observeRead) => named.read(readScope(observeRead), continuation),
      };
    },
  };
}
