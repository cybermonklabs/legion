import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";

const StateIssues = z.looseObject({ issues: z.record(z.string(), z.looseObject({})) });

export function stateAtPhase(
  phase: string,
  record: Record<string, unknown> = {}
): Record<string, unknown> {
  const state = StateIssues.parse(
    JSON.parse(
      readFileSync(
        path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/state.json"),
        "utf8"
      )
    )
  );
  return {
    ...state,
    issues: { ...state.issues, "LEGION-208": { ...state.issues["LEGION-208"], phase, ...record } },
  };
}

export function answersNever(): {
  readonly route: (init: RequestInit | undefined) => Promise<Response>;
  readonly signals: (AbortSignal | undefined)[];
} {
  const signals: (AbortSignal | undefined)[] = [];
  const route = (init: RequestInit | undefined): Promise<Response> => {
    const signal = init?.signal ?? undefined;
    signals.push(signal);
    const open = Promise.withResolvers<Response>();
    signal?.addEventListener("abort", () => open.reject(signal.reason), { once: true });
    return open.promise;
  };
  return { route, signals };
}
