import { randomUUID } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import { z } from "zod";

const RECORD_NAME = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const RefusedRemovalSchema = z.object({
  topics: z.array(z.string()),
  short_keys: z.array(z.string()),
  restored_topics: z.array(z.string()).optional(),
  owned_topics: z.array(z.string()).optional(),
});

export interface RefusedRemovals {
  readonly topics: readonly string[];
  readonly shortKeys: readonly string[];
  readonly restoredTopics?: readonly string[];
  readonly ownedTopics?: readonly string[];
}

export interface RecordedRefusedRemovals extends RefusedRemovals {
  readonly records: readonly string[];
}

function refusedRemovalsDirectory(env: NodeJS.ProcessEnv, sessionID: string): string {
  return join(sessionDirectory(env, sessionID), "refused-removals");
}

export function recordRefusedRemovals(
  env: NodeJS.ProcessEnv,
  sessionID: string,
  refused: RefusedRemovals
): string {
  const directory = refusedRemovalsDirectory(env, sessionID);
  const record = `${JSON.stringify({
    topics: refused.topics,
    short_keys: refused.shortKeys,
    ...(refused.restoredTopics === undefined ? {} : { restored_topics: refused.restoredTopics }),
    ...(refused.ownedTopics === undefined ? {} : { owned_topics: refused.ownedTopics }),
  })}\n`;
  const name = randomUUID();
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  writeAtomically(join(directory, name), record);
  return name;
}

export function readRefusedRemovals(
  env: NodeJS.ProcessEnv,
  sessionID: string
): RecordedRefusedRemovals | undefined {
  const directory = refusedRemovalsDirectory(env, sessionID);
  let names: string[];
  try {
    names = readdirSync(directory);
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined;
    throw error;
  }
  const topics = new Set<string>();
  const shortKeys = new Set<string>();
  const restoredTopics = new Set<string>();
  const ownedTopics = new Set<string>();
  const records: string[] = [];
  for (const name of names.filter((entry) => RECORD_NAME.test(entry)).sort()) {
    let text: string;
    try {
      text = readFileSync(join(directory, name), "utf8");
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue;
      throw error;
    }
    const record = RefusedRemovalSchema.parse(JSON.parse(text));
    for (const topic of record.topics) topics.add(topic);
    for (const key of record.short_keys) shortKeys.add(key);
    for (const topic of record.restored_topics ?? []) restoredTopics.add(topic);
    for (const topic of record.owned_topics ?? []) ownedTopics.add(topic);
    records.push(name);
  }
  return records.length === 0
    ? undefined
    : {
        topics: [...topics],
        shortKeys: [...shortKeys],
        ...(restoredTopics.size === 0 ? {} : { restoredTopics: [...restoredTopics] }),
        ...(ownedTopics.size === 0 ? {} : { ownedTopics: [...ownedTopics] }),
        records,
      };
}

export function forgetRefusedRemovals(
  env: NodeJS.ProcessEnv,
  sessionID: string,
  read: Pick<RecordedRefusedRemovals, "records">
): void {
  const directory = refusedRemovalsDirectory(env, sessionID);
  for (const name of read.records) rmSync(join(directory, name), { force: true });
}
