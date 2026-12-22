import path from "node:path";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";
import type { SubscribeResult } from "@legion/envoy-client/transport";
import type { AgentRef } from "@oh-my-pi/pi-coding-agent";

export interface SubagentTopicTarget {
  readonly topics: Map<string, number>;
  readonly open: () => boolean;
  readonly deliver: (frame: ConsumerFrame, direct?: RenderInboundResult) => void | Promise<void>;
}

export interface SubagentTopicRelay {
  subscribe(
    target: SubagentTopicTarget,
    topics: readonly string[]
  ): Promise<{
    readonly answer: SubscribeResult;
    readonly added: string[];
    readonly already: string[];
    readonly refused: string[];
  }>;
  directAddress(target: SubagentTopicTarget, childID: string): Promise<string | undefined>;
  confirmsLegacyReplyAddress(): boolean;
  attachDirect(target: SubagentTopicTarget, childID: string): void;
  detachDirect(target: SubagentTopicTarget, childID: string): Promise<void>;
  unsubscribe(target: SubagentTopicTarget, topics: readonly string[]): Promise<string[]>;
}

interface EnvoySessionRecord {
  readonly sessionID: string;
  readonly topicRelay?: SubagentTopicRelay;
}

/**
 * A task subagent borrows the top-level session's relay. Extension instances have separate
 * closures even when they share a process, so the owning relay is recorded here once.
 *
 * It is a map, not one slot: an ACP host runs several top-level sessions in one process, each
 * `kind: "main"`, and a single slot would hand a subagent whichever of them last started or
 * switched. The key is OMP's own subagent layout — a subagent's transcript sits inside a
 * directory named after its parent's transcript file minus `.jsonl`, the same layout the subagent
 * check's transcript fallback reads (`transcriptSaysSubagent` in
 * `@legion/pi-shared/subagent-session`) — so a subagent resolves its own parent by walking that
 * layout up.
 */
const ENVOY_SESSIONS = Symbol.for("legion.pi-envoy.envoy-session");

interface GlobalEnvoySessionStore {
  [key: symbol]: Map<string, EnvoySessionRecord> | undefined;
}

const store = globalThis as unknown as GlobalEnvoySessionStore;

function recordedSessions(): Map<string, EnvoySessionRecord> {
  const existing = store[ENVOY_SESSIONS];
  if (existing !== undefined) return existing;
  const created = new Map<string, EnvoySessionRecord>();
  store[ENVOY_SESSIONS] = created;
  return created;
}

/**
 * Publish this top-level session, replacing whatever this instance recorded before.
 *
 * Returns the key written, which the caller hands back as `previousKey` next time: a session
 * whose id or transcript path changes (`/fork`, `/handoff`, `/new`, a resume) must leave no
 * entry behind under its old key, or a later subagent walking that path up would be handed an
 * id its parent has retired. The same call with no transcript and no id — what
 * `session_shutdown` makes — deletes the entry and records nothing, so a subagent that outlives
 * its parent names no dead session.
 *
 * A session whose host has not minted its id yet is still recorded, under its transcript path,
 * with the empty id it has: its subagents must resolve *it* and report no address until the
 * heartbeat's drift heal fills the id in, rather than fall through to another live session.
 */
export function recordEnvoySession(entry: {
  readonly previousKey: string | undefined;
  readonly sessionFile: string | undefined;
  readonly sessionID: string;
  readonly topicRelay?: SubagentTopicRelay;
}): string | undefined {
  const sessions = recordedSessions();
  // A transcript path is absolute, so the id-based key of a session with no transcript on disk
  // (SQL storage, `--no-session`) can never be mistaken for one a walk-up would produce. With
  // neither a transcript nor an id there is nothing to key on, and nothing to record.
  const key =
    entry.sessionFile ?? (entry.sessionID === "" ? undefined : `session:${entry.sessionID}`);
  if (entry.previousKey !== undefined && entry.previousKey !== key) {
    sessions.delete(entry.previousKey);
  }
  if (key === undefined) return undefined;
  sessions.set(key, { sessionID: entry.sessionID, topicRelay: entry.topicRelay });
  return key;
}

/**
 * The top-level session that spawned the subagent whose transcript is `sessionFile`, or `""`
 * when this process cannot say.
 *
 * The walk is OMP's layout: `<parent>.jsonl` sits beside the directory holding `<parent>/`'s
 * subagent transcripts, and a subagent of a subagent nests one level deeper, so each step takes
 * the transcript's directory and appends `.jsonl` until a recorded session matches.
 *
 * When that resolves nothing — no transcript path at all, or no recorded session along it — one
 * recorded session is used only when it is the only one in the process and it has an id, where
 * there is nothing it could be confused with. Anything else reports no address: a subagent that
 * names an unrelated live session sends its peers to a session that never spawned it, which is
 * worse than a subagent that admits it has no reply address.
 */
export function resolveEnvoySession(sessionFile: string | undefined): string {
  return resolveEnvoySessionRecord(sessionFile)?.sessionID ?? "";
}

// An absent record has no address. A known parent without capability evidence is not legacy.
export function resolveLegacyReplyAddress(sessionFile: string | undefined): string | undefined {
  const parent = resolveEnvoySessionRecord(sessionFile);
  if (!parent?.sessionID) return "";
  return parent.topicRelay?.confirmsLegacyReplyAddress() ? parent.sessionID : undefined;
}

function resolveEnvoySessionRecord(
  sessionFile: string | undefined
): EnvoySessionRecord | undefined {
  const direct = transcriptParent(sessionFile);
  if (direct !== undefined) return direct;
  const sessions = recordedSessions();
  return sessions.size === 1 ? sessions.values().next().value : undefined;
}

export function resolveSubagentTopicRelay(
  sessionFile: string | undefined,
  childID: string,
  roster: readonly AgentRef[] | undefined
): SubagentTopicRelay | undefined {
  // The host roster can resolve ancestry without a transcript on disk, even with several roots.
  let ref = roster?.find((agent) => agent.session?.sessionManager.getSessionId() === childID);
  if (ref !== undefined && "parentId" in ref) {
    for (let remaining = roster?.length ?? 0; ref !== undefined && remaining > 0; remaining--) {
      if (ref.kind === "main") {
        const root = ref.session?.sessionManager.getSessionId();
        if (!root) return undefined;
        for (const record of recordedSessions().values()) {
          if (record.sessionID === root) return record.topicRelay;
        }
        return undefined;
      }
      const parent: unknown = "parentId" in ref ? ref.parentId : undefined;
      ref = roster?.find((agent) => agent.id === parent);
    }
    return undefined;
  }
  // With no ancestry API, a matching transcript ancestor proves ownership. The looser
  // fallback for displaying a reply address is not enough to borrow a session's relay.
  return transcriptParent(sessionFile)?.topicRelay;
}

function transcriptParent(sessionFile: string | undefined): EnvoySessionRecord | undefined {
  const sessions = recordedSessions();
  for (let candidate = sessionFile; candidate !== undefined; ) {
    const directory = path.dirname(candidate);
    const parent = `${directory}.jsonl`;
    if (parent === candidate) break;
    const recorded = sessions.get(parent);
    if (recorded !== undefined) return recorded;
    // The filesystem root is its own parent; stop rather than walking it forever.
    if (path.dirname(directory) === directory) break;
    candidate = parent;
  }
  return undefined;
}

// The record outlives every extension instance in the process; a suite that boots several
// sessions in one process clears it between tests. Production callers never call this.
export function resetEnvoySessionsForTests(): void {
  delete store[ENVOY_SESSIONS];
}
