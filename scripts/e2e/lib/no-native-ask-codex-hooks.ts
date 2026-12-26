import { stripVTControlCharacters } from "node:util";
import { blocks, type Fields, fields, text } from "./live-conversation-runtime";

export type HookAbort = { thread: string; hook: string };
export type HookAudit = {
  aborts: HookAbort[];
  wires: Set<string>;
  panes: Set<string>;
  execLogs: Set<string>;
};

const message = "hook exited without a status code";

export function nativeHookAbort(packet: Fields, seen: Set<string>): HookAbort | undefined {
  if (packet.method !== "hook/completed") return undefined;
  const params = fields(packet.params);
  const run = fields(params.run);
  if (!blocks(run.entries).some((entry) => entry.kind === "error" && entry.text === message)) {
    return undefined;
  }
  const key = JSON.stringify([params.threadId, params.turnId, run.id, packet.emittedAtMs]);
  if (seen.has(key)) return undefined;
  seen.add(key);
  return { thread: text(params.threadId) || "unobserved", hook: text(run.eventName) };
}

export function renderedHookAborts(output: string, bodies: readonly Fields[]): HookAbort[] {
  const matching = Array.from(
    stripVTControlCharacters(output).matchAll(/hook\s+exited\s+without\s+a\s+status\s+code/gu)
  );
  if (!matching.length) return [];
  const threads = new Set(
    bodies
      .filter((body) => fields(fields(body.text).format).type !== "json_schema")
      .map((body) => text(fields(body.client_metadata).session_id ?? body.prompt_cache_key))
      .filter(Boolean)
  );
  const thread = [...threads].join(",") || "unobserved";
  return matching.map(() => ({ thread, hook: "native console" }));
}
