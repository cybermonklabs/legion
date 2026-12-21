import { z } from "zod";
import type { CutRead, PresentAnswer } from "./dispatch-capture";
import { parseInstant } from "./production-dispatch";
import { issueKey } from "./record-values";
import { stringsOf } from "./transcript";

export const MEMORY = [
  ["memory-guard", /memory guard.{0,100}(?:stopp?ed|ended|kill|terminat)/is],
  ["exit-137", /(?:exit(?:ed)?(?: code| status)?[=:\s]+|status[=:\s]+)137\b/i],
  [
    "container-oom",
    /OOMKilled|(?:container|pod).{0,90}(?:killed for memory|out.of.memory|killed because it used more than.{0,100}memory limit)/is,
  ],
  [
    "declared-or-measured",
    /(?:need|require|use|measur|peak).{0,90}\d+(?:\.\d+)?\s*(?:GiB|GB|MiB|MB)\b/is,
  ],
  ["assistant-line", /^\s*SEPARATE-POD [A-Z][A-Z0-9]+-\d+ \S+ \S/m],
  ["fits", /(?:fits|fit|headroom|to spare|within).{0,60}(?:GiB|MiB|memory limit|pod)/is],
] as const;

export type MemorySignal = (typeof MEMORY)[number][0];

export function memorySignals(
  text: string,
  assistantLine = false,
  exit137 = false
): MemorySignal[] {
  return MEMORY.filter(([name, pattern]) => {
    if (name === "assistant-line" && !assistantLine) return false;
    return pattern.test(text) || (name === "exit-137" && exit137);
  }).map(([name]) => name);
}

// The v1 log applies the historical cut and its safe horizon before paging by id.
const EVENT_LIMIT = 1_000;
const HANDOFF_LIMIT = 20; // v2's include=body bound
const EventId = z.number().int().positive();
const Timestamp = z.string().refine((at) => parseInstant(at) !== undefined);
const Phase = z.string().min(1);
const EventPage = z.array(
  z.object({
    id: EventId,
    type: z.string(),
    created_at: z.string().transform((at) => parseInstant(at)),
    issue_key: z.unknown(),
    payload: z.unknown(),
  })
);
const RecordedHandoff = z.object({
  id: EventId,
  issue_key: issueKey,
  payload: z.object({ handoff_id: z.uuid(), phase: Phase, version: z.number().int().positive() }),
});
const Handoff = z.object({
  id: z.uuid(),
  issue_key: issueKey,
  phase: Phase,
  version: z.number().int().positive(),
  author: z.object({ id: z.string().min(1) }),
  step_session: z.string().min(1).optional(),
  created_at: Timestamp,
  body: z.string(),
});
const HandoffPage = z.object({
  items: z.array(z.unknown()),
  total: z.number().int().nonnegative(),
  limit: z.literal(HANDOFF_LIMIT),
  offset: z.number().int().nonnegative(),
});
const HandoffBody = z.record(z.string(), z.unknown());

interface HandoffRef {
  issue: string;
  id: string;
  event: number;
}
interface ReadFailure {
  route?: string;
  issue?: string;
  id?: string;
  event?: number;
  reason: string;
  status?: number;
  code?: string;
}

async function readCut(atCut: CutRead, route: string, cut: string) {
  const result = await atCut([route], cut).catch(() => undefined);
  const read = result?.answers.find((answer) => answer.path === route);
  if (read?.status === 200) return { raw: "body" in read ? json(read.body) : undefined };
  const refusal = result?.uncaptured.find((answer) => answer.path === route);
  const failure: ReadFailure = refusal
    ? { route, reason: "cut-not-served", code: refusal.code }
    : { route, reason: "cut-read-failed", status: read?.status };
  return { failure };
}

function json(body: string): unknown {
  try {
    return JSON.parse(body);
  } catch {
    return undefined;
  }
}

/** Candidate ids come from the handoff's own record, not from text search or transcript hits. */
export async function searchHandoffs(
  cut: string,
  { atCut, present }: { atCut: CutRead; present: (route: string) => Promise<PresentAnswer> }
) {
  const until = parseInstant(cut);
  if (until === undefined) throw new Error("the handoff search requires an RFC 3339 cut");
  const beganAt = new Date().toISOString();
  const unreadable: ReadFailure[] = [];
  const candidates: (HandoffRef & {
    at: string;
    phase: string;
    version: number;
    session: string;
    signals: MemorySignal[];
  })[] = [];
  const byIssue = new Map<string, Map<string, HandoffRef & { phase: string; version: number }>>();
  let eventPages = 0;
  let bodyPages = 0;
  let eventsRead = 0;
  let inventoried = 0;
  let bodiesRead = 0;
  let after = 0;
  for (;;) {
    const route = `/api/v1/events/log?after=${after}&limit=${EVENT_LIMIT}`;
    const { raw, failure } = await readCut(atCut, route, cut);
    if (failure !== undefined) {
      unreadable.push(failure);
      break;
    }
    const page = EventPage.safeParse(raw);
    if (
      !page.success ||
      page.data.length > EVENT_LIMIT ||
      page.data.some(
        (row, i, rows) =>
          row.id <= (rows[i - 1]?.id ?? after) ||
          row.created_at === undefined ||
          row.created_at > until
      )
    ) {
      unreadable.push({ route, reason: "invalid-event-page" });
      break;
    }
    eventPages++;
    eventsRead += page.data.length;
    for (const row of page.data) {
      if (row.type !== "handoff.recorded") continue;
      const event = RecordedHandoff.safeParse(row);
      if (!event.success) {
        unreadable.push({ route, event: row.id, reason: "invalid-handoff-event" });
        continue;
      }
      const {
        issue_key: issue,
        payload: { handoff_id: id, phase, version },
      } = event.data;
      let handoffs = byIssue.get(issue);
      if (handoffs === undefined) {
        handoffs = new Map();
        byIssue.set(issue, handoffs);
      }
      if (handoffs.has(id)) {
        unreadable.push({ route, issue, id, event: row.id, reason: "duplicate-handoff-event" });
        continue;
      }
      handoffs.set(id, { issue, id, event: row.id, phase, version });
      inventoried++;
    }
    after = page.data.at(-1)?.id ?? after;
    if (page.data.length < EVENT_LIMIT) break;
  }

  // The handoff list has no historical read. Use the cut's event ids and each body's creation
  // time to bound it. The at-cut ids also expose vanished or skipped bodies in this present read.
  for (const [issue, pending] of byIssue) {
    for (let offset = 0; pending.size !== 0; offset += HANDOFF_LIMIT) {
      const route = `/api/v2/issues/${encodeURIComponent(issue)}/handoffs?include=body&sort=created_at&limit=${HANDOFF_LIMIT}&offset=${offset}`;
      const read = await present(route).catch(() => undefined);
      if (read?.status !== 200) {
        unreadable.push({ route, issue, reason: "handoff-page-unreadable", status: read?.status });
        break;
      }
      const page = HandoffPage.safeParse(json(read.body));
      if (
        !page.success ||
        page.data.offset !== offset ||
        page.data.items.length !== Math.min(HANDOFF_LIMIT, Math.max(0, page.data.total - offset))
      ) {
        unreadable.push({ route, issue, reason: "invalid-handoff-page" });
        break;
      }
      bodyPages++;
      for (const raw of page.data.items) {
        const row = Handoff.safeParse(raw);
        if (!row.success || row.data.issue_key !== issue) {
          unreadable.push({ route, issue, reason: "invalid-handoff-row" });
          continue;
        }
        const { id, created_at: at, phase, version, step_session, author, body } = row.data;
        const ref = pending.get(id);
        if (ref === undefined) continue;
        pending.delete(id);
        const source = { issue, id, event: ref.event };
        const instant = parseInstant(at);
        if (
          phase !== ref.phase ||
          version !== ref.version ||
          instant === undefined ||
          instant > until
        ) {
          unreadable.push({ ...source, reason: "handoff-does-not-match-event" });
          continue;
        }
        const text = HandoffBody.safeParse(json(body));
        if (!text.success) {
          unreadable.push({ ...source, reason: "invalid-handoff-body" });
          continue;
        }
        bodiesRead++;
        const signals = memorySignals(stringsOf(text.data).join("\n"), true);
        if (signals.length > 0) {
          candidates.push({
            ...source,
            at,
            phase,
            version,
            session: step_session ?? author.id,
            signals,
          });
        }
      }
      if (offset + page.data.items.length >= page.data.total) break;
    }
    for (const { id, event } of pending.values())
      unreadable.push({ issue, id, event, reason: "missing-body" });
  }
  if (eventsRead === 0 && unreadable.length === 0)
    unreadable.push({ reason: "empty-event-inventory" });
  return {
    cut,
    beganAt,
    endedAt: new Date().toISOString(),
    complete: unreadable.length === 0,
    eventPages,
    lastEvent: after,
    eventsRead,
    inventoried,
    bodyPages,
    bodiesRead,
    candidates,
    unreadable,
  };
}

const SEARCH_LIMIT = 50;
const SearchHit = z.object({
  kind: z.enum(["issue", "document", "comment", "ask", "message"]),
  id: z.string().min(1),
  owner: z.object({
    kind: z.enum(["issue", "document"]),
    key: issueKey.optional(),
    project: z.string().optional(),
    slug: z.string().optional(),
    artifact_id: z.uuid().optional(),
  }),
  block_id: z.string().optional(),
});
const SearchPage = z.object({
  results: z.array(SearchHit),
  total: z.number().int().nonnegative(),
  reachable: z.number().int().nonnegative(),
  limit: z.literal(SEARCH_LIMIT),
  offset: z.number().int().nonnegative(),
  degraded: z.enum(["embedder_unavailable", "meaning_timeout", "indexes_building"]).optional(),
  total_capped: z.boolean().optional(),
});

/** Keep the candidates and the server's coverage counters, not its excerpts or error bodies. */
export async function searchDispatchText(cut: string, queries: readonly string[], atCut: CutRead) {
  const records = [];
  for (const query of queries) {
    const beganAt = new Date().toISOString();
    const candidates: z.infer<typeof SearchHit>[] = [];
    const pages = [];
    const unreadable: ReadFailure[] = [];
    const seen = new Set<string>();
    for (let offset = 0; ; offset += SEARCH_LIMIT) {
      const params = new URLSearchParams({
        q: query,
        limit: String(SEARCH_LIMIT),
        offset: String(offset),
      });
      const route = `/api/v1/search/results?${params}`;
      const { raw, failure } = await readCut(atCut, route, cut);
      if (failure !== undefined) {
        unreadable.push(failure);
        break;
      }
      const page = SearchPage.safeParse(raw);
      if (
        !page.success ||
        page.data.offset !== offset ||
        page.data.results.length !==
          Math.min(SEARCH_LIMIT, Math.max(0, page.data.reachable - offset))
      ) {
        unreadable.push({ route, reason: "invalid-search-page" });
        break;
      }
      const { results, total, reachable, degraded, total_capped } = page.data;
      pages.push({ route, offset, total, reachable, degraded, total_capped });
      for (const hit of results) {
        const key = `${hit.kind}/${hit.id}`;
        if (seen.has(key)) unreadable.push({ route, id: hit.id, reason: "duplicate-search-hit" });
        else candidates.push(hit);
        seen.add(key);
      }
      if (offset + results.length >= reachable) break;
    }
    const complete =
      unreadable.length === 0 &&
      pages.every(
        ({ total, reachable, degraded, total_capped }) =>
          total <= reachable && !degraded && !total_capped
      );
    records.push({
      query,
      cut,
      beganAt,
      endedAt: new Date().toISOString(),
      complete,
      pages,
      candidates,
      unreadable,
    });
  }
  return records;
}
