import { readInboundCard } from "@legion/envoy-client/inbound-card";
import { z } from "zod";
import { type MemorySignal, memorySignals } from "./pod-wish-dispatch";
import { parseInstant } from "./production-dispatch";
import { contentText, type SessionEntry, TextContent } from "./transcript";

interface TranscriptRef {
  source: "store" | "archive";
  database: string;
  file: string;
  session: string;
  turn: string | undefined;
  entry: string;
  at: string;
}

interface MemoryEntry extends TranscriptRef {
  kind: "transcript";
  role: string | undefined;
  claim: string | undefined;
  signals: MemorySignal[];
}

interface DeathNotice extends TranscriptRef {
  kind: "worker-died";
  issue: string;
  workerRole?: string;
  workerClaim?: string;
  signals: MemorySignal[];
  unreadable?: true;
}

export type TranscriptFinding = MemoryEntry | DeathNotice;

const CLAIM = /^legion-[a-z0-9]+-([a-z][a-z0-9]*-[0-9]+)-([a-z][a-z0-9-]{0,31})$/;
const SUMMARY = /^worker-died on ([A-Z][A-Z0-9]*-[0-9]+)$/;
const ClaimEntry = z.object({ role: z.string(), session_id: z.string() });
const Notice = z.object({
  kind: z.literal("worker-died"),
  role: z.string().optional(),
  claim: z.string().optional(),
  reason: z.string().optional(),
  failure: z
    .object({ cause: z.string(), detail: z.string().optional(), death: z.string().optional() })
    .optional(),
});

export function recordedClaim(entry: SessionEntry, session: string): string | undefined {
  const result = ClaimEntry.safeParse(entry.data);
  return result.success && result.data.session_id === session && CLAIM.test(result.data.role)
    ? result.data.role
    : undefined;
}

function isMemoryEnd(signal: MemorySignal): boolean {
  return signal === "memory-guard" || signal === "exit-137" || signal === "container-oom";
}

/** Read the daemon's notice as Envoy writes it. It is not a Dispatch event or ordinary prose. */
export function readWorkerDeath(entry: SessionEntry, ref: TranscriptRef): DeathNotice | undefined {
  if (entry.type !== "custom_message" || entry.customType !== "envoy-message") return undefined;
  const content = TextContent.safeParse(entry.content);
  const text = content.success ? contentText(content.data) : undefined;
  if (!text?.includes("worker-died")) return undefined;
  const card = readInboundCard(text);
  if (card?.from !== "agent" || card.dispatch || card.summary === undefined) return undefined;
  const issue = SUMMARY.exec(card.summary)?.[1];
  if (issue === undefined) return undefined;
  const result = Notice.safeParse(card.structured);
  if (!result.success) return { ...ref, kind: "worker-died", issue, signals: [], unreadable: true };
  const { claim: workerClaim, role: workerRole, failure, reason } = result.data;
  const signals = memorySignals([failure?.death, failure?.detail, reason].join("\n")).filter(
    isMemoryEnd
  );
  return { ...ref, kind: "worker-died", issue, workerRole, workerClaim, signals };
}

type Prior = { at: bigint; ref: TranscriptRef & { signals: MemorySignal[] } };

/** A link is evidence to inspect, not proof that the two records report the same kill. */
export function pairWorkerDeaths(rows: readonly TranscriptFinding[]) {
  const priors = new Map<string, Prior[]>();
  const notices: DeathNotice[] = [];
  for (const row of rows) {
    if (row.kind === "worker-died") {
      notices.push(row);
      continue;
    }
    if (row.claim === undefined || row.role !== "toolResult") continue;
    const signals = row.signals.filter(isMemoryEnd);
    if (signals.length === 0) continue;
    const [, issue, role] = CLAIM.exec(row.claim) ?? [];
    if (issue === undefined || role === undefined) continue;
    const { source, database, file, session, turn, entry, at } = row;
    const instant = parseInstant(at);
    if (instant === undefined) throw new Error("the memory entry has an invalid timestamp");
    const prior = {
      at: instant,
      ref: { source, database, file, session, turn, entry, at, signals },
    };
    for (const key of [row.claim, `${issue.toUpperCase()}/${role}`]) {
      const indexed = `${database}/${key}`;
      const bucket = priors.get(indexed);
      if (bucket === undefined) priors.set(indexed, [prior]);
      else bucket.push(prior);
    }
  }
  for (const bucket of priors.values())
    bucket.sort((left, right) => (left.at < right.at ? -1 : left.at > right.at ? 1 : 0));
  return notices.map(({ workerClaim, ...notice }) => {
    const key =
      workerClaim ??
      (notice.workerRole === undefined ? undefined : `${notice.issue}/${notice.workerRole}`);
    const bucket = key === undefined ? undefined : priors.get(`${notice.database}/${key}`);
    const at = parseInstant(notice.at);
    if (at === undefined) throw new Error("the worker-died notice has an invalid timestamp");
    let lo = 0;
    let hi = bucket?.length ?? 0;
    while (lo < hi) {
      const mid = Math.floor((lo + hi) / 2);
      const prior = bucket?.[mid];
      if (prior !== undefined && prior.at < at) lo = mid + 1;
      else hi = mid;
    }
    const priorMemory = lo === 0 ? undefined : bucket?.[lo - 1]?.ref;
    return {
      ...notice,
      priorMemory,
      candidate: !notice.unreadable && (notice.signals.length > 0 || priorMemory !== undefined),
    };
  });
}
