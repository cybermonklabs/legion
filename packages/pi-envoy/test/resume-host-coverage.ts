import { expect } from "bun:test";
import type { ResumeHostEvent } from "./resume-host-contract";
import { storedCoverage } from "./resume-host-stored-coverage";

/** Prove the actual backing bytes were all returned before admission permits any startup hook.
 * Only this session's own file contributes coverage. Offsets/bytes are never inferred. */
export function assertStoredCoverage(
  trace: readonly ResumeHostEvent[],
  file: string,
  storedBytes: number
) {
  const admission = trace.findIndex((event) => event.event === "admission");
  expect(admission, "the real SDK must report its final admission").toBeGreaterThan(-1);
  expect(trace[admission]!.loaded).toBe(true);
  expect(
    trace
      .slice(0, admission)
      .some((event) => event.event === "hook.begin" || event.event === "provider.request"),
    "FULL_HISTORY_BEFORE_FIRST_HOOK"
  ).toBe(false);
  const coverage = storedCoverage(trace.slice(0, admission), file, storedBytes);
  expect(
    coverage.ranges.length,
    "the actual host must report this file's real reads"
  ).toBeGreaterThan(0);
  expect(coverage.gap, "complete-history admission left an unread stored-byte gap").toBeUndefined();
  expect(
    coverage.covered,
    "every stored byte must be read before hooks, effects or a provider request"
  ).toBe(storedBytes);
  return {
    admission,
    storedBytes,
    coveredBeforeAdmission: coverage.covered,
    ranges: coverage.ranges,
    unplacedReads: coverage.unplaced,
  };
}

export function assertEffectsAfterAdmission(
  wire: readonly { readonly path: string; readonly tracePosition: number }[],
  boundary: number
) {
  const effects = wire.filter(
    (effect) =>
      effect.path === "/anthropic/v1/messages" ||
      effect.path === "/v1/roles/set" ||
      effect.path === "/v1/interests/subscribe" ||
      effect.path === "/v1/interests/unsubscribe" ||
      effect.path === "/v1/messages/publish" ||
      effect.path.endsWith("/accept") ||
      effect.path.endsWith("/reply") ||
      effect.path === "/api/v1/issues/PROOF-2/asks"
  );
  for (const effect of effects) expect(effect.tracePosition).toBeGreaterThanOrEqual(boundary);
  return effects;
}

/** The undeclared-reader policy runs after valid strict SDK admission, but still before hooks. */
export function assertPrefixBeforeFirstHook(trace: readonly ResumeHostEvent[]) {
  const first = trace.findIndex((event) => event.event === "hook.begin");
  const completed = trace.findIndex((event) => event.event === "load.end" && event.loaded);
  expect(first, "the genuine first startup hook must run").toBeGreaterThan(-1);
  expect(
    completed >= 0 && completed < first && trace[first]!.loaded,
    "FULL_HISTORY_BEFORE_FIRST_HOOK"
  ).toBe(true);
  expect(trace[completed]!.loads).toEqual({ partial: 1, full: 0, history: 1, recovery: 0 });
}
