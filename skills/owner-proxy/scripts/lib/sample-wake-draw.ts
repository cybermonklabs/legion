import { randomUUID } from "node:crypto";
import { isDeepStrictEqual } from "node:util";
import type { JsonValue } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { type Ledger, LedgerConflictError } from "./ledger.ts";
import { samplingAge } from "./sample-age.ts";
import { checkShare, chooseSamples, sampleIdentityKey } from "./sample-population.ts";
import { SHADOW_KINDS, type ShadowKind } from "./sample-types.ts";
import { administrativeAskFilter } from "./wake-owner-holds.ts";
import { itemKey, stableRevision } from "./wake-state.ts";

export interface DurableSampleDraw extends ProxyEntry {
  type: "sample_draw";
  kind: ShadowKind;
  item: string;
  revision: Exclude<ProxyEntry["revision"], undefined>;
  mode: "shadow" | "decide";
  rate: number;
  sampled: boolean;
  found_id?: string;
  sampling_wake_id?: string;
}

export function asSampleDraw(entry: ProxyEntry): DurableSampleDraw | undefined {
  if (entry.type !== "sample_draw") return;
  if (
    !SHADOW_KINDS.some((kind) => kind === entry.kind) ||
    typeof entry.item !== "string" ||
    entry.revision === undefined ||
    (entry.mode !== "shadow" && entry.mode !== "decide") ||
    typeof entry.rate !== "number" ||
    typeof entry.sampled !== "boolean" ||
    (entry.found_id !== undefined && (typeof entry.found_id !== "string" || !entry.found_id)) ||
    (entry.sampling_wake_id !== undefined &&
      (typeof entry.sampling_wake_id !== "string" || !entry.sampling_wake_id))
  )
    throw new Error(`Invalid sample draw ${entry.id}`);
  checkShare(entry.rate);
  if ((entry.rate === 0 && entry.sampled) || (entry.rate === 1 && !entry.sampled)) {
    throw new Error(`Sample draw ${entry.id} contradicts its rate`);
  }
  return entry as DurableSampleDraw;
}

export function findSampleDraw(
  records: readonly ProxyEntry[],
  identity: Pick<ProxyEntry, "item" | "revision">,
  kind: string
): DurableSampleDraw | undefined {
  let draw: DurableSampleDraw | undefined;
  for (const entry of records) {
    if (
      entry.kind !== kind ||
      entry.item !== identity.item ||
      entry.type !== "sample_draw" ||
      !isDeepStrictEqual(entry.revision, identity.revision)
    )
      continue;
    if (draw) throw new Error(`Multiple sample draws for ${entry.item}`);
    draw = asSampleDraw(entry);
  }
  return draw;
}

export function sampleDrawDecision(
  records: readonly ProxyEntry[],
  item: Pick<ProxyEntry, "kind" | "item" | "revision">
): "undrawn" | "selected" | "unselected" {
  const draw = findSampleDraw(records, item, item.kind);
  return draw ? (draw.sampled ? "selected" : "unselected") : "undrawn";
}

const closesFound: Record<string, true> = {
  judging: true,
  verdict: true,
  owner_wait: true,
  cancelled: true,
  owner_answer: true,
  confirmed: true,
};

export async function recordWakeSampleDraws(
  input: { config: ProxyConfig; ledger: Ledger; session: string; now: Date },
  random = Math.random,
  sampleAsks: ReadonlySet<string>,
  recorded: ReadonlySet<string>
): Promise<void> {
  const { config, ledger, session, now } = input;
  const records = await ledger.readDays();
  const excluded = administrativeAskFilter(records);
  const waiting = new Map<string, ProxyEntry>();
  for (const entry of records) {
    if (!entry.item || !SHADOW_KINDS.some((kind) => kind === entry.kind)) continue;
    const key = itemKey(entry.kind, entry.item);
    if (entry.type === "found") waiting.set(key, entry);
    else if (
      (Object.hasOwn(closesFound, entry.type) ||
        (entry.type === "handled" && entry.state === "closed")) &&
      isDeepStrictEqual(waiting.get(key)?.revision, entry.revision)
    )
      waiting.delete(key);
  }
  const samplingWakeId = randomUUID();
  for (const found of waiting.values()) {
    const kind = SHADOW_KINDS.find((value) => value === found.kind);
    if (
      !kind ||
      !found.item ||
      found.revision === undefined ||
      found.owner_wait === true ||
      excluded(kind, found.item) ||
      (kind === "questions" && sampleAsks.has(found.item)) ||
      findSampleDraw(records, found, kind) ||
      typeof found.source_observed_at !== "string" ||
      typeof found.arrived !== "string"
    )
      continue;
    const identity = {
      key: found.item,
      kind,
      revision: stableRevision(found.revision as JsonValue),
    };
    if (recorded.has(sampleIdentityKey(identity))) continue;
    const mode = effectiveMode(config, records, kind, found.project);
    if (mode === "off") continue;
    samplingAge(found.arrived, found.source_observed_at);
    const proposal = asSampleDraw(
      newEntry({
        type: "sample_draw",
        kind: found.kind,
        item: found.item,
        revision: found.revision,
        project: found.project,
        mode,
        session,
        actor: `agent:${session}`,
        at: now.toISOString(),
        rate: config.sample,
        sampled: chooseSamples([found], config.sample, random).length === 1,
        found_id: found.id,
        sampling_wake_id: samplingWakeId,
      })
    );
    if (!proposal) throw new Error("Could not build the sample draw");
    let persisted: DurableSampleDraw | undefined;
    try {
      persisted = findSampleDraw([await ledger.append(proposal)], proposal, proposal.kind);
    } catch (error) {
      if (!(error instanceof LedgerConflictError)) throw error;
      persisted = findSampleDraw(await ledger.readDays(), proposal, proposal.kind);
      if (!persisted) throw error;
    }
    if (!persisted) throw new Error(`The ledger did not return the sample draw for ${found.item}`);
  }
}
