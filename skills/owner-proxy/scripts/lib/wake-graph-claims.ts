import { type Source, sourceScopeForMode } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";

export function graphClaims(
  config: ProxyConfig,
  source: Pick<Source, "claimDispatchQuestions"> | undefined
) {
  const empty = new Set<string>();
  async function read(): Promise<ReadonlySet<string>> {
    if (config.graph.mode === "off" || !source?.claimDispatchQuestions) return empty;
    try {
      return await source.claimDispatchQuestions(
        sourceScopeForMode(config, () => config.graph.mode)
      );
    } catch {
      return empty;
    }
  }
  let current: Promise<ReadonlySet<string>> | undefined;
  return () => (current ??= read());
}
