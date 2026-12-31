import { datedNanoseconds } from "./dated-time.ts";
import type { EligibleSample } from "./sample-types.ts";

const HOUR_NS = 3_600_000_000_000n;

export function samplingAge(
  arrivedAt: string,
  sourceObservedAt: string | undefined
): EligibleSample["age"] {
  const arrival = datedNanoseconds(arrivedAt);
  const observation = datedNanoseconds(sourceObservedAt);
  if (arrival === null || observation === null || arrival > observation) {
    throw new Error("An eligible sample needs a source observation at or after its source arrival");
  }
  const elapsed = observation - arrival;
  if (elapsed < HOUR_NS) return "under_1h";
  if (elapsed < 24n * HOUR_NS) return "1h_to_24h";
  return "24h_or_more";
}
