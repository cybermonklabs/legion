// The readers of the kinds whose carry rule folds them (`*_CARRY`, `fold`), over a session's entries
// as written and over a resume record's carried entries plus the entries from the cut on: each fold
// built with the rule's own `fold` (`carriedByRule`), and each reader giving the same answer for
// what it reads at a resume. A fold keeps 72 hours where the reader's window is 72 hours, so a
// reader's answer is compared for what lies inside that window.
import { describe, expect, test } from "bun:test";
import { DELIVERY_LEDGER_TTL_MS, type LedgerSnapshot } from "@legion/envoy-client/delivery-ledger";
import type { CarryRuleDeclaration } from "@legion/pi-shared/carry-rules";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type { CarryEntry } from "@legion/pi-shared/pi-types";
import { carriedByRule } from "@legion/pi-shared/test/carry-census";
import {
  branchTimes,
  CARD_DELIVERED_CARRY,
  CARD_DELIVERED_ENTRY,
  recordedDeliveries,
} from "./card-age";
import {
  ENVOY_MESSAGE_CARRY,
  heldReplayNotices,
  REPLAY_DELIVERED_CARRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_CARRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_CARRY,
  REPLAY_STATE_ENTRY,
  replaySnapshot,
} from "./missed-messages";

const HOUR = 3_600_000;
const START = Date.parse("2026-12-01T00:00:00.000Z");
const SESSION = "ses-carry";
/** The compaction's cut: the entries of the first 90 hours lie before it. */
const CUT_HOUR = 90;
const COMPACTION = START + CUT_HOUR * HOUR;
/** When the resumed process reads. */
const RESUME = START + 100 * HOUR;
const FOLDED: readonly CarryRuleDeclaration[] = [
  CARD_DELIVERED_CARRY,
  REPLAY_DELIVERED_CARRY,
  REPLAY_STATE_CARRY,
  REPLAY_NOTICE_CARRY,
  ENVOY_MESSAGE_CARRY,
];

let sequence = 0;
function entry(at: number, fields: Record<string, unknown>): CarryEntry {
  sequence += 1;
  return {
    id: `e${sequence}`,
    parentId: sequence === 1 ? null : `e${sequence - 1}`,
    timestamp: new Date(at).toISOString(),
    ...fields,
  };
}
const custom = (at: number, customType: string, data: unknown) =>
  entry(at, { type: "custom", customType, data });

/**
 * A role session of 100 hours: each hour a card with its delivery record and its ledger record and
 * an assistant reply; every 7th card's ledger record lost to a process that ended (its card alone
 * says it was written), every 11th card's delivery record lost, every 5th card's delivery recorded
 * again with a clock difference, a record of a frame known by its dedupe key alone each 13 hours, a
 * ledger state each 9 hours, and a replay notice held each 6 hours and handed 3 hours later but
 * for every 4th.
 */
function session(): CarryEntry[] {
  sequence = 0;
  const entries: CarryEntry[] = [];
  for (let hour = 0; hour < 100; hour += 1) {
    const at = START + hour * HOUR;
    const event = `evt-${hour}`;
    entries.push(
      entry(at, {
        type: "custom_message",
        customType: ENVOY_MESSAGE,
        content: `envoy:\n  id: ${event}\n---\ncard ${hour}`,
        display: true,
        details: { event_id: event, envoyCard: `card-${hour}` },
      })
    );
    if (hour % 11 !== 3) {
      entries.push(custom(at + 1_000, CARD_DELIVERED_ENTRY, { event_id: event, at: at + 500 }));
    }
    if (hour % 7 !== 2) {
      entries.push(custom(at + 2_000, REPLAY_DELIVERED_ENTRY, { event_id: event, at: at + 1_500 }));
    }
    if (hour % 5 === 0 && hour % 11 !== 3) {
      entries.push(
        custom(at + 3_000, CARD_DELIVERED_ENTRY, {
          event_id: event,
          at: at + 500,
          clock_offset: 40,
        })
      );
    }
    if (hour % 13 === 4) {
      entries.push(custom(at + 4_000, REPLAY_DELIVERED_ENTRY, { dedupe_key: `key-${hour}`, at }));
    }
    if (hour % 9 === 0) {
      entries.push(custom(at + 5_000, REPLAY_STATE_ENTRY, { topics: [`topic-${hour}`] }));
    }
    if (hour % 6 === 0) {
      entries.push(
        custom(at + 6_000, REPLAY_NOTICE_ENTRY, { id: `n-${hour}`, content: `gap ${hour}` })
      );
    }
    if (hour % 6 === 3 && hour % 24 !== 15) {
      entries.push(custom(at + 6_000, REPLAY_NOTICE_ENTRY, { id: `n-${hour - 3}`, handed: true }));
    }
    entries.push(
      entry(at + 30 * 60_000, {
        type: "message",
        message: { role: "assistant", content: [{ type: "text", text: `reply ${hour}` }] },
      })
    );
  }
  return entries;
}

/** The newest `message`/`custom_message` time on the path up to and including each entry. */
function pathTimes(entries: readonly CarryEntry[]): Map<unknown, number> {
  const times = new Map<unknown, number>();
  let newest: number | undefined;
  for (const each of entries) {
    if (each.type === "message" || each.type === "custom_message") {
      const stamp = Date.parse(String(each.timestamp));
      newest = Math.max(newest ?? stamp, stamp);
    }
    if (newest !== undefined) times.set(each.id, newest);
  }
  return times;
}

/** The entries before the cut as a record of `rules` carries them, in file order, then the rest. */
function resumed(
  entries: readonly CarryEntry[],
  rules: readonly CarryRuleDeclaration[]
): CarryEntry[] {
  const cut = entries.findIndex((each) => Date.parse(String(each.timestamp)) >= COMPACTION);
  const before = entries.slice(0, cut);
  const times = pathTimes(before);
  const order = new Map(before.map((each, index) => [each.id, index]));
  const carried = rules.flatMap(({ name, spec }) =>
    carriedByRule(
      spec,
      before.filter((each) => each.customType === name),
      { sessionId: SESSION, now: COMPACTION, pathTime: (each) => times.get(each.id) }
    )
  );
  carried.sort((a, b) => (order.get(a.id) ?? 0) - (order.get(b.id) ?? 0));
  return [...carried, ...entries.slice(cut)];
}

/** What the ledger keeps of a snapshot at `now` (`DeliveryLedger.restore`): the records of the
 *  last 72 hours that name a frame, by time; and the state. */
function restored(snapshot: LedgerSnapshot, now: number) {
  return {
    state: snapshot.state,
    ledger: snapshot.ledger
      .filter(
        (record) =>
          now - record.at < DELIVERY_LEDGER_TTL_MS &&
          (record.event_id !== undefined || record.dedupe_key !== undefined)
      )
      .map((record) => `${record.at} ${record.event_id ?? ""} ${record.dedupe_key ?? ""}`)
      .sort(),
  };
}

/** `times` without the times of the 72 hours before the compaction or older. */
function inWindow<T>(times: Map<string, T>, time: (value: T) => number): [string, T][] {
  return [...times]
    .filter(([, value]) => time(value) > COMPACTION - DELIVERY_LEDGER_TTL_MS)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}

describe("the readers of a folded kind read a resume record's fold as the entries it folded", () => {
  const entries = session();
  const carried = resumed(entries, FOLDED);

  test("the record holds one entry for each folded kind, beside the replay state", () => {
    const before = carried.filter((each) => Date.parse(String(each.timestamp)) < COMPACTION);

    expect(before.map((each) => each.customType).sort()).toEqual(
      [
        CARD_DELIVERED_ENTRY,
        ENVOY_MESSAGE,
        REPLAY_DELIVERED_ENTRY,
        REPLAY_NOTICE_ENTRY,
        REPLAY_STATE_ENTRY,
      ].sort()
    );
  });

  test("the replay ledger's restore (records, written cards, state)", () => {
    expect(restored(replaySnapshot(carried, RESUME), RESUME)).toEqual(
      restored(replaySnapshot(entries, RESUME), RESUME)
    );
    expect(restored(replaySnapshot(carried, RESUME), RESUME).ledger.length).toBeGreaterThan(70);
  });

  test("the held replay notices", () => {
    expect(heldReplayNotices(carried)).toEqual(heldReplayNotices(entries));
    expect(heldReplayNotices(entries).length).toBeGreaterThan(3);
  });

  test("each card's recorded delivery on the branch", () => {
    const full = inWindow(recordedDeliveries(entries), (delivery) => delivery.at);

    expect(inWindow(recordedDeliveries(carried), (delivery) => delivery.at)).toEqual(full);
    expect(full.some(([, delivery]) => delivery.clockOffset === 40)).toBe(true);
  });

  test("each card's time from its ledger record or its place on the branch", () => {
    const full = inWindow(branchTimes(entries), (at) => at);

    expect(inWindow(branchTimes(carried), (at) => at)).toEqual(full);
    expect(full.length).toBeGreaterThan(80);
  });
});
