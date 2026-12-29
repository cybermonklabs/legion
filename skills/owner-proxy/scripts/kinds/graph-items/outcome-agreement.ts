import { Unreadable } from "../../lib/commands.ts";
import { DAY_MS } from "./day.ts";
import type { GraphEntry } from "./entry.ts";
import type { Outcome, OutcomeEvent, RecordOutcomes, UndatedOutcome } from "./outcome.ts";

export interface OutcomeReading {
  agreed: number;
  total: number;
  byVerdict: Record<Outcome, { agreed: number; total: number }>;
  none: number;
  undated: number;
  unreadable: number;
}

const OUTCOME_WINDOW_MS = 7 * DAY_MS;
function shadowVerdicts(
  entries: readonly GraphEntry[],
  window: { from: string; to: string }
): GraphEntry[] {
  return entries.filter(
    (e) =>
      e.state === "final" &&
      e.mode === "shadow" &&
      e.verdict !== null &&
      Date.parse(e.at) >= Date.parse(window.from) &&
      Date.parse(e.at) <= Date.parse(window.to)
  );
}

export function outcomeOf(entry: GraphEntry, events: readonly OutcomeEvent[]): OutcomeEvent | null {
  const at = Date.parse(entry.at);
  const holding = events
    .filter(
      (e) =>
        Date.parse(e.from) <= at &&
        at <= Date.parse(e.cut) &&
        Date.parse(e.at) >= at &&
        Date.parse(e.at) - at <= OUTCOME_WINDOW_MS
    )
    .sort((a, b) => Date.parse(a.cut) - Date.parse(b.cut));
  return holding[0] ?? null;
}

function undatedOf(entry: GraphEntry, undated: readonly UndatedOutcome[]): UndatedOutcome | null {
  const at = Date.parse(entry.at);
  const holding = undated
    .filter(
      (u) =>
        Date.parse(u.from) <= at &&
        Date.parse(u.at) >= at &&
        Date.parse(u.at) - at <= OUTCOME_WINDOW_MS
    )
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  return holding[0] ?? null;
}

export interface VerdictOutcome {
  entry: GraphEntry;
  event: OutcomeEvent | null;
  undated: UndatedOutcome | null;
  unreadable: string | null;
}

export async function verdictOutcomes(
  entries: readonly GraphEntry[],
  outcomesOf: (path: string) => Promise<RecordOutcomes>,
  window: { from: string; to: string }
): Promise<VerdictOutcome[]> {
  const rows: VerdictOutcome[] = [];
  for (const entry of shadowVerdicts(entries, window)) {
    try {
      const { events, undated } = await outcomesOf(entry.item);
      const event = outcomeOf(entry, events);
      rows.push({
        entry,
        event,
        undated: event === null ? undatedOf(entry, undated) : null,
        unreadable: null,
      });
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      rows.push({ entry, event: null, undated: null, unreadable: error.message });
    }
  }
  return rows;
}

export function agreementOf(rows: readonly VerdictOutcome[]): OutcomeReading {
  const reading: OutcomeReading = {
    agreed: 0,
    total: 0,
    byVerdict: {
      close: { agreed: 0, total: 0 },
      link: { agreed: 0, total: 0 },
      hand_on: { agreed: 0, total: 0 },
      ask: { agreed: 0, total: 0 },
    },
    none: 0,
    undated: 0,
    unreadable: 0,
  };
  for (const { entry, event, undated, unreadable } of rows) {
    if (unreadable !== null) {
      reading.unreadable += 1;
      continue;
    }
    if (event === null && undated !== null) {
      reading.undated += 1;
      continue;
    }
    if (event === null || entry.verdict === null) {
      reading.none += 1;
      continue;
    }
    const agreed = entry.verdict === event.outcome ? 1 : 0;
    reading.total += 1;
    reading.agreed += agreed;
    reading.byVerdict[entry.verdict].total += 1;
    reading.byVerdict[entry.verdict].agreed += agreed;
  }
  return reading;
}
