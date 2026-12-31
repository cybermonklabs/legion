import type { WakeState } from "../../lib/wake-state.ts";
import type { GitHubReadObservation } from "../registry.ts";

function requestIdentity(path: string): string {
  const url = new URL(path, "https://api.github.com");
  const pathname = url.pathname.replace(/^\/(repos|orgs)\/[^/]+(?:\/[^/]+)?/, (prefix) =>
    prefix.toLowerCase()
  );
  url.searchParams.sort();
  return pathname + url.search;
}

type ScopedObservation = { path: string; request: string; item?: string; error?: string };

export async function reportGitHubRequests(
  state: WakeState,
  kind: string,
  at: string,
  observations: readonly GitHubReadObservation[],
  item?: string
): Promise<readonly string[]> {
  const latest = new Map<string, ScopedObservation>();
  const failures: string[] = [];
  for (const observation of observations) {
    const request = requestIdentity(observation.request ?? observation.path);
    const subject = observation.item ?? item;
    const key = JSON.stringify([request, subject]);
    if (observation.error !== undefined) failures.push(observation.error);
    if (!latest.get(key)?.error || observation.error !== undefined)
      latest.set(key, { path: observation.path, request, item: subject, error: observation.error });
  }
  for (const { path, request, item, error } of latest.values()) {
    await state.observeGitHubRead(
      { kind, request, item },
      error === undefined
        ? { recovered: true }
        : { read: "request", at, message: error.includes(path) ? error : `${path}: ${error}` }
    );
  }
  return failures;
}

export function observedGitHubFailure(failures: readonly string[], cause: string): boolean {
  return failures.some((message) => cause.includes(message) || message.includes(cause));
}
